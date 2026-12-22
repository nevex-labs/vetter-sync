package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"vetter-sync/agent/internal/syncer"
	"vetter-sync/agent/internal/update"
)

// checkInterval es cada cuánto se consulta el release. La tarea corre cada 15
// minutos; el manifiesto se mira una vez por día.
const checkInterval = 24 * time.Hour

// maxAttempts es cuántas corridas seguidas puede fallar una versión nueva antes
// de volver a la anterior.
const maxAttempts = 3

// selfUpdate consulta el release firmado y, si hay una versión mayor, deja el
// binario nuevo para la próxima corrida. Nunca corta el sync: si algo falla,
// se loguea y se sigue con lo que hay.
func selfUpdate(ctx context.Context, dir string, logger *slog.Logger) bool {
	if updatePublicKey == "" {
		return false
	}

	exe, err := os.Executable()
	if err != nil {
		logger.Warn("update: no se pudo ubicar el ejecutable", "err", err)

		return false
	}

	return selfUpdateAt(ctx, dir, exe, logger, latestRelease)
}

func selfUpdateAt(
	ctx context.Context,
	dir, exe string,
	logger *slog.Logger,
	load func(context.Context, *http.Client) (update.Release, error),
) bool {
	checkedPath := filepath.Join(dir, "update.checked")
	attempts := attemptsPath(dir)
	pending := update.HasPrevious(exe)

	// Si la versión nueva falló tres corridas seguidas, vuelve la anterior.
	if pending && readCounter(attempts) >= maxAttempts {
		previous := readUpdateStatus(dir)

		if err := update.Restore(exe); err != nil {
			logger.Warn("update: no se pudo restaurar la versión anterior", "err", err)
			writeUpdateStatus(dir, "rollback_failed", previous.Target)
		} else {
			logger.Warn("update: la versión nueva falló tres veces, restaurada la anterior")
			writeUpdateStatus(dir, "rolled_back", previous.Target)
		}

		writeCounter(attempts, 0)

		return false
	}

	if pending {
		writeCounter(attempts, readCounter(attempts)+1)
	}

	if time.Since(update.CheckedAt(checkedPath)) < checkInterval {
		return false
	}

	client := &http.Client{Timeout: 30 * time.Second}

	release, err := load(ctx, client)
	if err != nil {
		logger.Warn("update: no se pudo leer el release", "err", err)
		writeUpdateStatus(dir, "check_failed", "")

		return false
	}

	if !update.Newer(release.Version, version) {
		_ = update.MarkChecked(checkedPath, time.Now())
		writeUpdateStatus(dir, "up_to_date", release.Version)

		return false
	}

	if release.MinContract > 0 && release.MinContract > syncer.Contract {
		logger.Warn("update: el release pide un contrato más nuevo", "release", release.Version,
			"min_contract", release.MinContract, "agente", syncer.Contract)
		writeUpdateStatus(dir, "contract_too_new", release.Version)

		return false
	}

	if err := update.Download(ctx, client, release, exe, exe+".new"); err != nil {
		logger.Warn("update: no se pudo bajar la versión", "err", err)
		writeUpdateStatus(dir, "download_failed", release.Version)

		return false
	}

	if err := update.Rotate(exe); err != nil {
		logger.Warn("update: no se pudo instalar la versión", "err", err)
		writeUpdateStatus(dir, "install_failed", release.Version)

		return false
	}

	_ = update.MarkChecked(checkedPath, time.Now())
	writeCounter(attempts, 0)
	writeUpdateStatus(dir, "installed", release.Version)
	logger.Info("update: instalada, la próxima corrida la usa", "version", release.Version)

	return true
}

// latestRelease baja y valida el manifiesto del último release.
func latestRelease(ctx context.Context, client *http.Client) (update.Release, error) {
	manifest, signature, err := update.Fetch(ctx, client)
	if err != nil {
		return update.Release{}, fmt.Errorf("consultar el release: %w", err)
	}

	release, err := update.Decode(manifest, signature, updatePublicKey)
	if err != nil {
		return update.Release{}, fmt.Errorf("manifiesto rechazado: %w", err)
	}

	return release, nil
}

func readCounter(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}

	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}

	return n
}

func writeCounter(path string, n int) {
	_ = os.WriteFile(path, []byte(strconv.Itoa(n)), 0o600)
}

func attemptsPath(dir string) string {
	return filepath.Join(dir, "update.attempts")
}

func updateStatusPath(dir string) string {
	return filepath.Join(dir, "update.status")
}

type updateStatus struct {
	CheckedAt string `json:"checked_at,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
	Target    string `json:"target,omitempty"`
}

func writeUpdateStatus(dir, outcome, target string) {
	data, err := json.Marshal(updateStatus{
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
		Outcome:   outcome,
		Target:    target,
	})
	if err != nil {
		return
	}

	_ = os.WriteFile(updateStatusPath(dir), data, 0o600)
}

func readUpdateStatus(dir string) updateStatus {
	var status updateStatus

	data, err := os.ReadFile(updateStatusPath(dir))
	if err != nil {
		return status
	}

	_ = json.Unmarshal(data, &status)

	return status
}

func currentUpdateState(dir string) *syncer.UpdateState {
	status := readUpdateStatus(dir)
	state := &syncer.UpdateState{
		Outcome:  status.Outcome,
		Target:   status.Target,
		Attempts: readCounter(attemptsPath(dir)),
	}

	if checked := update.CheckedAt(filepath.Join(dir, "update.checked")); !checked.IsZero() {
		state.CheckedAt = checked.UTC().Format(time.RFC3339)
	}

	if status.CheckedAt > state.CheckedAt {
		state.CheckedAt = status.CheckedAt
	}

	if exe, err := os.Executable(); err == nil {
		state.Pending = update.HasPrevious(exe)
	}

	return state
}

func finishUpdate(exe, dir string, installed bool, runErrors []string, logger *slog.Logger) {
	if installed || len(runErrors) > 0 {
		return
	}

	commitUpdate(exe, dir, logger)
}

func commitUpdate(exe, dir string, logger *slog.Logger) {
	if err := update.Commit(exe); err != nil {
		logger.Warn("update: no se pudo confirmar la versión nueva", "err", err)
	}

	writeCounter(attemptsPath(dir), 0)
}

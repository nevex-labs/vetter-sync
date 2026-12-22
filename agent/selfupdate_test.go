package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vetter-sync/agent/internal/update"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestSelfUpdateAtCuentaElIntentoDeUnaVersionPendiente(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	exe := filepath.Join(dir, "vetter-agent-task.exe")
	writeFile(t, exe, "nuevo")
	writeFile(t, exe+".old", "viejo")

	if err := update.MarkChecked(filepath.Join(dir, "update.checked"), time.Now()); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer

	selfUpdateAt(context.Background(), dir, exe, slog.New(slog.NewJSONHandler(&logs, nil)), nil)

	if got := readCounter(attemptsPath(dir)); got != 1 {
		t.Errorf("intentos = %d, quería 1", got)
	}

	if got := readFile(t, exe); got != "nuevo" {
		t.Errorf("ejecutable = %q, quería nuevo", got)
	}
}

func TestSelfUpdateAtRestauraTrasTresIntentosFallidos(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	exe := filepath.Join(dir, "vetter-agent-task.exe")
	writeFile(t, exe, "nuevo")
	writeFile(t, exe+".old", "viejo")
	writeCounter(attemptsPath(dir), 3)

	var logs bytes.Buffer

	selfUpdateAt(context.Background(), dir, exe, slog.New(slog.NewJSONHandler(&logs, nil)), nil)

	if got := readFile(t, exe); got != "viejo" {
		t.Errorf("ejecutable = %q, quería viejo", got)
	}

	if got := readCounter(attemptsPath(dir)); got != 0 {
		t.Errorf("intentos = %d, quería 0", got)
	}

	if !strings.Contains(logs.String(), "restaurada la anterior") {
		t.Errorf("log sin restauración: %s", logs.String())
	}

	if status := readUpdateStatus(dir); status.Outcome != "rolled_back" {
		t.Errorf("status = %+v, quería rolled_back", status)
	}
}

func TestSelfUpdateNoConfirmaLaMismaCorridaQueInstala(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	exe := filepath.Join(dir, "vetter-agent.exe")
	writeFile(t, exe, "v1")

	body := []byte("v2")
	sum := sha256.Sum256(body)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)

	release := update.Release{
		Version: "0.3.0",
		URL:     server.URL,
		SHA256:  hex.EncodeToString(sum[:]),
	}

	load := func(context.Context, *http.Client) (update.Release, error) {
		return release, nil
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	installed := selfUpdateAt(context.Background(), dir, exe, logger, load)

	if !installed {
		t.Fatal("debía instalar la versión nueva")
	}

	if got := readFile(t, exe); got != "v2" {
		t.Errorf("ejecutable = %q, quería v2", got)
	}

	if got := readFile(t, exe+".old"); got != "v1" {
		t.Errorf("respaldo = %q, quería v1", got)
	}

	finishUpdate(exe, dir, installed, nil, logger)

	if !update.HasPrevious(exe) {
		t.Fatal("la corrida que instaló no puede confirmar la versión nueva")
	}

	next := selfUpdateAt(context.Background(), dir, exe, logger, load)

	if next {
		t.Fatal("la segunda corrida no instala nada")
	}

	if got := readCounter(attemptsPath(dir)); got != 1 {
		t.Errorf("intentos = %d, quería 1", got)
	}

	finishUpdate(exe, dir, next, []string{"CLIENTES: error"}, logger)

	if !update.HasPrevious(exe) || readCounter(attemptsPath(dir)) != 1 {
		t.Error("una corrida con errores de tablas no tiene que confirmar la versión")
	}

	finishUpdate(exe, dir, next, nil, logger)

	if update.HasPrevious(exe) {
		t.Error("una corrida exitosa tiene que borrar el respaldo")
	}

	if got := readCounter(attemptsPath(dir)); got != 0 {
		t.Errorf("intentos = %d, quería 0", got)
	}
}

func TestCommitUpdateLimpiaElRespaldoYElContador(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	exe := filepath.Join(dir, "vetter-agent-task.exe")
	writeFile(t, exe, "nuevo")
	writeFile(t, exe+".old", "viejo")
	writeFile(t, exe+".bad", "roto")
	writeCounter(attemptsPath(dir), 2)

	var logs bytes.Buffer

	commitUpdate(exe, dir, slog.New(slog.NewJSONHandler(&logs, nil)))

	for _, suffix := range []string{".old", ".bad"} {
		if _, err := os.Stat(exe + suffix); !os.IsNotExist(err) {
			t.Errorf("%s quedó en disco (err=%v)", suffix, err)
		}
	}

	if got := readCounter(attemptsPath(dir)); got != 0 {
		t.Errorf("intentos = %d, quería 0", got)
	}

	if got := readFile(t, exe); got != "nuevo" {
		t.Errorf("ejecutable = %q, quería nuevo", got)
	}
}

func TestSelfUpdateAtMarcaUpToDate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	exe := filepath.Join(dir, "vetter-agent.exe")
	writeFile(t, exe, "v1")

	load := func(context.Context, *http.Client) (update.Release, error) {
		return update.Release{Version: version}, nil
	}

	selfUpdateAt(context.Background(), dir, exe, slog.New(slog.NewTextHandler(io.Discard, nil)), load)

	status := readUpdateStatus(dir)
	if status.Outcome != "up_to_date" || status.Target != version {
		t.Errorf("status = %+v", status)
	}
}

package syncer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"vetter-sync/agent/internal/dbf"
)

// maxAgentError es el largo del texto que se manda en agent_error. El Worker
// lo trunca igual; acá se corta para no mandar de más.
const maxAgentError = 500

// TableReport son los conteos de una tabla en una corrida. Sin valores.
type TableReport struct {
	Table      string `json:"tabla"`
	Unchanged  bool   `json:"sin_cambios"`
	Rows       int    `json:"filas"`
	Deleted    int    `json:"borradas"`
	Pending    int    `json:"pendientes"`
	Sent       int    `json:"enviadas"`
	Confirmed  int    `json:"confirmadas"`
	Changed    int    `json:"cambiadas"`
	Rejected   int    `json:"rechazadas"`
	Duplicates int    `json:"ids_duplicados"`
	EmptyKey   int    `json:"sin_id"`
	Missing    int    `json:"desaparecidas"`
	Error      string `json:"error,omitempty"`
}

// Summary es el resultado de una corrida.
type Summary struct {
	Tables []TableReport
	// Outbox son las filas confirmadas al vaciar el outbox al empezar.
	Outbox RunRows
	// Errors son fallas: la corrida sale con 1.
	Errors []string
	// Warnings van al panel igual que los errores, pero no cambian el código de
	// salida: la copia divergente es crónica y no rompe el sync.
	Warnings []string
}

// Runner arma y manda los lotes. Client es nil en --dry-run.
type Runner struct {
	Config Config
	// Version es la del binario: si cambia, la próxima corrida lee todas las
	// tablas aunque los DBF no hayan cambiado.
	Version string
	Client  *Client
	Logger  *slog.Logger
	DryRun  bool
	// Report es el resumen que viaja en el heartbeat. nil en tests viejos.
	Report *RunReport
}

// Run hace una corrida completa. Devuelve error solo si hay que cortar
// (snapshot ilegible, 401); los problemas de una tabla quedan en el Summary y
// viajan en agent_error con el heartbeat.
func (r *Runner) Run(ctx context.Context) (Summary, error) {
	started := time.Now()
	snap, err := LoadSnapshot(r.Config.Snapshot)
	if err != nil {
		return Summary{}, err
	}

	var summary Summary

	serverDown := false

	if !r.DryRun {
		var problem string

		serverDown, summary.Outbox, problem, err = r.flushOutbox(ctx, &snap)
		if problem != "" {
			summary.Errors = append(summary.Errors, "outbox: "+problem)
		}

		if err != nil {
			return summary, r.finish(&snap, err)
		}
	}

	state := runState{budget: r.Config.MaxRowsPerRun, serverDown: serverDown}

	for _, table := range Tables() {
		report, err := r.syncTable(ctx, table, &snap, &state)
		summary.Tables = append(summary.Tables, report)

		if report.Error != "" {
			summary.Errors = append(summary.Errors, table+": "+report.Error)
		}

		if err != nil {
			return summary, r.finish(&snap, err)
		}
	}

	// Las tablas se leyeron con esta versión: la próxima corrida puede volver a
	// confiar en los mtime.
	snap.Version = r.Version

	serverDown = state.serverDown

	// Divergencia entre el UNC y lo que escribe el Vetter de esta PC. Va como
	// aviso: se ve en el panel y no hace fallar la corrida, porque la divergencia
	// es crónica hasta que la clínica cambie dónde escribe Vetter.
	if r.Config.MirrorPath != "" {
		summary.Warnings = append(summary.Warnings, mirrorDifferences(r.Config.ZPath, r.Config.MirrorPath)...)
	}

	if r.DryRun {
		return summary, nil
	}

	if serverDown {
		summary.Errors = append(summary.Errors, "servidor o red caídos: pendientes en el outbox")
	}

	r.fillRun(&summary, started)

	if serverDown {
		return summary, r.finish(&snap, nil)
	}

	if err := r.heartbeat(ctx, append(summary.Errors, summary.Warnings...)); err != nil {
		return summary, r.finish(&snap, err)
	}

	return summary, r.finish(&snap, nil)
}

func (r *Runner) fillRun(summary *Summary, started time.Time) {
	if r.Report == nil {
		return
	}

	if r.Report.StartedAt == "" {
		r.Report.StartedAt = started.UTC().Format(time.RFC3339)
	}

	r.Report.DurationMS = time.Since(started).Milliseconds()
	r.Report.Outbox = OutboxSize(r.Config.CopyDir)
	r.Report.Warnings = summary.Warnings

	sent := summary.Outbox.Sent
	confirmed := summary.Outbox.Confirmed
	changed := summary.Outbox.Changed
	rejected := summary.Outbox.Rejected

	for _, table := range summary.Tables {
		sent += table.Sent
		confirmed += table.Confirmed
		changed += table.Changed
		rejected += table.Rejected
	}

	r.Report.Rows = RunRows{Sent: sent, Confirmed: confirmed, Changed: changed, Rejected: rejected}

	if len(summary.Errors) > 0 {
		r.Report.Result = "partial"
		r.Report.Error = agentError(summary.Errors)
	} else {
		r.Report.Result = "ok"
	}
}

// runState es lo que se arrastra de una tabla a la siguiente en una corrida.
type runState struct {
	budget     int
	serverDown bool
}

// syncTable lee una tabla y manda lo pendiente dentro del presupuesto de la
// corrida. La tabla se da por cerrada (size, mtime) solo si se confirmó todo.
func (r *Runner) syncTable(ctx context.Context, table string, snap *Snapshot, state *runState) (TableReport, error) {
	report, pending, stamp := r.prepare(table, snap)

	if r.DryRun || report.Error != "" || report.Unchanged {
		return report, nil
	}

	take := min(state.budget, len(pending))
	state.budget -= take

	if state.serverDown {
		take = 0
	}

	sent, down, err := r.sendRows(ctx, snap, pending[:take], &report)
	report.Sent, report.Confirmed = take, sent
	state.serverDown = state.serverDown || down

	if err != nil {
		return report, err
	}

	if sent == len(pending) && stamp != nil {
		snap.Files[table] = *stamp
	}

	return report, nil
}

func (r *Runner) finish(snap *Snapshot, cause error) error {
	if r.DryRun {
		return cause
	}

	if err := snap.Save(r.Config.Snapshot); err != nil {
		return errors.Join(cause, err)
	}

	return cause
}

// prepare copia la tabla, la parsea y devuelve las filas cuyo hash no está
// confirmado en el snapshot. stamp es nil si la copia no fue estable.
func (r *Runner) prepare(table string, snap *Snapshot) (TableReport, []Row, *FileStamp) {
	report := TableReport{Table: table}

	key := r.Config.Keys[table]
	if key == "" {
		report.Error = "sin key en config.keys: no se adivina"
		r.Logger.Error("tabla sin key", "tabla", table)

		return report, nil, nil
	}

	src, err := findTable(r.Config.ZPath, table)
	if err != nil {
		report.Error = "DBF no encontrado"
		r.Logger.Error("tabla no encontrada", "tabla", table, "err", err)

		return report, nil, nil
	}

	if !r.DryRun && snap.Version == r.Version {
		if stamp, err := stampOf(src); err == nil && snap.Files[table] == stamp {
			report.Unchanged = true
			r.Logger.Info("tabla sin cambios", "tabla", table)

			return report, nil, nil
		}
	}

	local, err := copyTable(src, r.Config.CopyDir, table)
	if err != nil {
		report.Error = "no se pudo copiar el DBF"
		r.Logger.Error("copia", "tabla", table, "err", err)

		return report, nil, nil
	}

	if !local.Stable {
		r.Logger.Warn("el DBF cambió durante la copia", "tabla", table)
	}

	pending, err := collect(local.Path, table, key, snap, &report)
	if err != nil {
		report.Error = "no se pudo leer la copia"
		r.Logger.Error("parser", "tabla", table, "err", err)

		return report, nil, nil
	}

	r.Logger.Info("tabla leída", "tabla", table, "filas", report.Rows, "borradas", report.Deleted,
		"pendientes", report.Pending, "ids_duplicados", report.Duplicates, "sin_id", report.EmptyKey,
		"desaparecidas", report.Missing)

	if !local.Stable {
		return report, pending, nil
	}

	return report, pending, &local.Stamp
}

// collect lee la copia y arma las filas. Un `vetter_id` repetido no se colapsa:
// viaja con `row_key` = `id#2`, `id#3`… y la fila viva se queda la clave base,
// para que el dominio proyecte la viva y la repetida quede guardada.
// assignRowKeys deja la última viva con la clave base (lo mismo que mandaba la
// 0.1.1) y numera las demás con `#n`. Así la primera corrida de esta versión no
// cambia el contenido de la clave base y no reproyecta nada.
func assignRowKeys(rows []Row, id string, at []int) {
	base := at[len(at)-1]

	for _, i := range at {
		if !rows[i].Deleted {
			base = i
		}
	}

	n := 1

	for _, i := range at {
		if i == base {
			continue
		}

		n++
		rows[i].RowKey = fmt.Sprintf("%s#%d", id, n)
	}
}

func collect(path, table, key string, snap *Snapshot, report *TableReport) ([]Row, error) {
	positions := map[string][]int{}
	rows := make([]Row, 0, 64)
	parts := strings.Split(key, "+")

	err := dbf.ReadRows(path, func(raw dbf.Row) error {
		report.Rows++

		if raw.Deleted {
			report.Deleted++
		}

		id := vetterID(raw.Values, parts)
		if id == "" {
			report.EmptyKey++
			return nil
		}

		hash, err := Hash(raw.Values, raw.Deleted)
		if err != nil {
			return err
		}

		row := Row{Tabla: table, VetterID: id, RowKey: id, Hash: hash, Deleted: raw.Deleted, Data: raw.Values}

		if len(positions[id]) > 0 {
			report.Duplicates++
		}

		positions[id] = append(positions[id], len(rows))
		rows = append(rows, row)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("leer %s: %w", table, err)
	}

	for id, at := range positions {
		if len(at) > 1 {
			assignRowKeys(rows, id, at)
		}
	}

	pending := rows[:0]

	for _, row := range rows {
		if snap.Rows[rowKey(table, row.RowKey)] != row.Hash {
			pending = append(pending, row)
		}
	}

	prefix := table + "|"

	present := make(map[string]bool, len(rows))

	for _, row := range rows {
		present[row.RowKey] = true
	}

	for stored := range snap.Rows {
		if id, ok := strings.CutPrefix(stored, prefix); ok {
			if !present[id] {
				report.Missing++
			}
		}
	}

	report.Pending = len(pending)

	return pending, nil
}

// vetterID arma el id con los campos de la key: "1524", "1524/2" o, con una
// key compuesta "A+B", los valores unidos por "|". Si falta alguno, no hay id.
func vetterID(values map[string]any, fields []string) string {
	parts := make([]string, 0, len(fields))

	for _, field := range fields {
		part := formatID(values[strings.TrimSpace(field)])
		if part == "" {
			return ""
		}

		parts = append(parts, part)
	}

	return strings.Join(parts, "|")
}

func formatID(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return ""
	}
}

type batchOutcome struct {
	confirmed int
	changed   int
	rejected  int
	problem   string
}

func joinProblems(problems ...string) string {
	kept := make([]string, 0, len(problems))

	for _, problem := range problems {
		if problem != "" {
			kept = append(kept, problem)
		}
	}

	return strings.Join(kept, "; ")
}

func addTableProblem(report *TableReport, problem string) {
	if problem == "" {
		return
	}

	if report.Error == "" {
		report.Error = problem

		return
	}

	report.Error += "; " + problem
}

// sendRows manda en lotes de 200 y confirma en el snapshot solo lo que el
// Worker respondió con 200. Devuelve cuántas filas quedaron confirmadas y si
// el servidor quedó caído (lo pendiente va al outbox).
func (r *Runner) sendRows(
	ctx context.Context,
	snap *Snapshot,
	rows []Row,
	report *TableReport,
) (int, bool, error) {
	confirmed := 0

	for start := 0; start < len(rows); start += MaxBatchRows {
		batch := rows[start:min(start+MaxBatchRows, len(rows))]

		outcome, err := r.sendSplitting(ctx, snap, batch)
		confirmed += outcome.confirmed
		report.Changed += outcome.changed
		report.Rejected += outcome.rejected
		addTableProblem(report, outcome.problem)

		switch {
		case err == nil:
		case errors.Is(err, ErrUnauthorized):
			r.Logger.Error("401: se corta la corrida, revisar el pareo")
			return confirmed, false, err
		case errors.Is(err, ErrServer):
			r.Logger.Error("servidor o red caídos tras reintentos", "err", err)

			addRejectedProblem(report)

			if err := r.toOutbox(rows[start:]); err != nil {
				return confirmed, true, err
			}

			return confirmed, true, nil
		default:
			return confirmed, false, err
		}
	}

	addRejectedProblem(report)

	return confirmed, false, nil
}

func rejectedProblem(count int) string {
	if count <= 0 {
		return ""
	}

	label := "filas rechazadas"
	if count == 1 {
		label = "fila rechazada"
	}

	return fmt.Sprintf("%d %s por el servidor", count, label)
}

func addRejectedProblem(report *TableReport) {
	addTableProblem(report, rejectedProblem(report.Rejected))
}

// sendSplitting manda un lote y, si es demasiado grande (413), lo parte a la
// mitad. Un 400 se loguea y se sigue: es un bug del agente.
func (r *Runner) sendSplitting(
	ctx context.Context,
	snap *Snapshot,
	batch []Row,
) (batchOutcome, error) {
	if len(batch) == 0 {
		return batchOutcome{}, nil
	}

	resp, err := r.Client.Send(ctx, Batch{Rows: batch})

	switch {
	case err == nil:
		for _, row := range batch {
			snap.Rows[rowKey(row.Tabla, row.RowKey)] = row.Hash
		}

		r.Logger.Info("lote enviado", "tabla", batch[0].Tabla, "filas", len(batch),
			"changed", resp.Changed, "unchanged", resp.Unchanged, "rejected", resp.Rejected)

		if err := snap.Save(r.Config.Snapshot); err != nil {
			return batchOutcome{}, err
		}

		return batchOutcome{
			confirmed: len(batch),
			changed:   resp.Changed,
			rejected:  resp.Rejected,
		}, nil
	case errors.Is(err, ErrTooLarge) && len(batch) > 1:
		half := len(batch) / 2
		r.Logger.Warn("413: se parte el lote", "tabla", batch[0].Tabla, "filas", len(batch))

		first, err := r.sendSplitting(ctx, snap, batch[:half])
		if err != nil {
			return first, err
		}

		second, err := r.sendSplitting(ctx, snap, batch[half:])
		if err != nil {
			return first, err
		}

		return batchOutcome{
			confirmed: first.confirmed + second.confirmed,
			changed:   first.changed + second.changed,
			rejected:  first.rejected + second.rejected,
			problem:   joinProblems(first.problem, second.problem),
		}, nil
	case errors.Is(err, ErrTooLarge):
		r.Logger.Error("413 con una sola fila: no entra", "tabla", batch[0].Tabla, "vetter_id", batch[0].VetterID)
		return batchOutcome{problem: "413: fila demasiado grande"}, nil
	case errors.Is(err, ErrBadRequest):
		r.Logger.Error("400: lote mal armado, se sigue", "tabla", batch[0].Tabla, "filas", len(batch))
		return batchOutcome{problem: "400: lote mal armado"}, nil
	default:
		return batchOutcome{}, err
	}
}

func (r *Runner) heartbeat(ctx context.Context, problems []string) error {
	batch := Batch{AgentError: agentError(problems), Run: r.Report}

	resp, err := r.Client.Send(ctx, batch)
	if err != nil {
		r.Logger.Error("heartbeat", "err", err)

		if errors.Is(err, ErrUnauthorized) {
			return err
		}

		return nil
	}

	if r.Report != nil {
		r.Report.Delivered = resp.RunRecorded
	}

	r.Logger.Info("heartbeat", "received", resp.Received, "agent_error", batch.AgentError != "")

	return nil
}

// agentError arma el texto corto del panel. Solo nombres de tabla y causas
// genéricas: nunca valores.
func agentError(problems []string) string {
	text := strings.Join(problems, "; ")

	if len(text) > maxAgentError {
		text = strings.ToValidUTF8(text[:maxAgentError], "")
	}

	return text
}

// ReportFailure manda {"rows":[],"agent_error":...} cuando la corrida no pudo
// ni empezar (share caído, contrato distinto). Es el mejor esfuerzo: si
// tampoco hay red, queda en el log.
func ReportFailure(
	ctx context.Context,
	client *Client,
	logger *slog.Logger,
	problem string,
	run *RunReport,
) bool {
	if client == nil || client.Secret == "" {
		return false
	}

	// Sin reintentos: si la corrida ya falló, no se queda esperando.
	once := *client
	once.Backoff = nil

	resp, err := once.Send(ctx, Batch{AgentError: agentError([]string{problem}), Run: run})
	if err != nil {
		logger.Error("no se pudo reportar agent_error", "err", err)

		return false
	}

	if run != nil {
		run.Delivered = resp.RunRecorded
	}

	return resp.RunRecorded
}

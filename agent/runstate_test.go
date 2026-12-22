package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"vetter-sync/agent/internal/syncer"
	"vetter-sync/agent/internal/update"
)

func TestGapSeAcumulaYSeLimpia(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	second := first.Add(15 * time.Minute)

	if readGap(dir) != nil {
		t.Fatal("sin archivo no hay gap")
	}

	recordGap(dir, "endpoint", first)

	gap := readGap(dir)
	if gap == nil || gap.Runs != 1 || gap.Stage != "endpoint" {
		t.Fatalf("gap = %+v", gap)
	}

	if gap.From != "2026-12-22T12:00:00Z" || gap.To != gap.From {
		t.Errorf("from/to = %q/%q", gap.From, gap.To)
	}

	recordGap(dir, "share", second)

	gap = readGap(dir)
	if gap == nil || gap.Runs != 2 || gap.Stage != "share" {
		t.Fatalf("gap acumulado = %+v", gap)
	}

	if gap.From != "2026-12-22T12:00:00Z" || gap.To != "2026-12-22T12:15:00Z" {
		t.Errorf("from/to = %q/%q", gap.From, gap.To)
	}

	clearGap(dir)

	if readGap(dir) != nil {
		t.Error("clearGap no borró el gap")
	}
}

func TestSettleGapConRunEntregadaLimpia(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	recordGap(dir, "endpoint", start)

	settleGap(dir, &syncer.RunReport{Delivered: true, Stage: "sync"}, start.Add(time.Minute))

	if readGap(dir) != nil {
		t.Error("una corrida entregada tiene que limpiar el gap")
	}
}

func TestSettleGapConRunNoEntregadaSuma(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	settleGap(dir, &syncer.RunReport{Delivered: false, Stage: "sync"}, start)

	gap := readGap(dir)
	if gap == nil || gap.Runs != 1 || gap.Stage != "sync" {
		t.Fatalf("gap = %+v", gap)
	}
}

func TestCurrentUpdateStateLeeArchivos(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeUpdateStatus(dir, "up_to_date", "0.3.8")
	writeCounter(attemptsPath(dir), 2)

	if err := update.MarkChecked(
		filepath.Join(dir, "update.checked"),
		time.Date(2099, 12, 22, 15, 0, 0, 0, time.UTC),
	); err != nil {
		t.Fatal(err)
	}

	state := currentUpdateState(dir)
	if state.Outcome != "up_to_date" || state.Target != "0.3.8" || state.Attempts != 2 {
		t.Errorf("state = %+v", state)
	}

	if state.CheckedAt != "2099-12-22T15:00:00Z" {
		t.Errorf("checkedAt = %q", state.CheckedAt)
	}
}

func TestBeginRunMarcaLaAnteriorInterrumpida(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	beginRun(dir, first)

	if _, err := os.Stat(activePath(dir)); err != nil {
		t.Fatalf("no quedó la marca activa: %v", err)
	}

	second := first.Add(15 * time.Minute)
	beginRun(dir, second)

	gap := readGap(dir)
	if gap == nil || gap.Runs != 1 || gap.Stage != "interrupted" {
		t.Fatalf("gap = %+v", gap)
	}

	if gap.From != "2026-12-22T12:00:00Z" || gap.To != gap.From {
		t.Errorf("from/to = %q/%q", gap.From, gap.To)
	}
}

func TestSettleGapLimpiaLaMarcaActiva(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	beginRun(dir, start)

	settleGap(dir, &syncer.RunReport{Delivered: false, Stage: "endpoint"}, start)

	if _, err := os.Stat(activePath(dir)); !os.IsNotExist(err) {
		t.Errorf("la marca activa quedó en disco: %v", err)
	}

	if readGap(dir) == nil {
		t.Error("falta el gap de la corrida fallida")
	}
}

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"vetter-sync/agent/internal/syncer"
)

func gapPath(dir string) string {
	return filepath.Join(dir, "run.gap")
}

func activePath(dir string) string {
	return filepath.Join(dir, "run.active")
}

type activeRun struct {
	StartedAt string `json:"started_at"`
}

func beginRun(dir string, started time.Time) {
	if data, err := os.ReadFile(activePath(dir)); err == nil {
		var previous activeRun

		if json.Unmarshal(data, &previous) == nil && previous.StartedAt != "" {
			if at, err := time.Parse(time.RFC3339, previous.StartedAt); err == nil {
				recordGap(dir, "interrupted", at)
			}
		}

		_ = os.Remove(activePath(dir))
	}

	data, err := json.Marshal(activeRun{StartedAt: started.UTC().Format(time.RFC3339)})
	if err != nil {
		return
	}

	_ = os.WriteFile(activePath(dir), data, 0o600)
}

func clearActive(dir string) {
	_ = os.Remove(activePath(dir))
}

func readGap(dir string) *syncer.GapState {
	var gap syncer.GapState

	data, err := os.ReadFile(gapPath(dir))
	if err != nil {
		return nil
	}

	if err := json.Unmarshal(data, &gap); err != nil || gap.Runs <= 0 {
		return nil
	}

	return &gap
}

func writeGap(dir string, gap syncer.GapState) {
	data, err := json.Marshal(gap)
	if err != nil {
		return
	}

	_ = os.WriteFile(gapPath(dir), data, 0o600)
}

func recordGap(dir, stage string, at time.Time) {
	next := readGap(dir)

	if next == nil {
		next = &syncer.GapState{From: at.UTC().Format(time.RFC3339)}
	}

	next.Runs++
	next.To = at.UTC().Format(time.RFC3339)
	next.Stage = stage

	writeGap(dir, *next)
}

func clearGap(dir string) {
	_ = os.Remove(gapPath(dir))
}

func settleGap(dir string, run *syncer.RunReport, at time.Time) {
	clearActive(dir)

	if run.Delivered {
		clearGap(dir)

		return
	}

	recordGap(dir, run.Stage, at)
}

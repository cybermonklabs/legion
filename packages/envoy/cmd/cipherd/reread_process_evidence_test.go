//go:build rereadprocess

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func rereadRequiredRows() []string {
	rows := []string{"inputs", "cleanup"}
	for _, stage := range []string{"list", "describe", "value"} {
		for _, property := range []string{"started", "sdk-reachable", "full-refresh-completed", "observation-no-store-read"} {
			rows = append(rows, stage+"/"+property)
		}
		for _, name := range rereadNames(stage) {
			for _, property := range []string{"gate-entered", "http-before-release", "http-complete", "obsolete-http-completed", "cached-retained"} {
				rows = append(rows, stage+"/"+name+"/"+property)
			}
			if stage == "describe" {
				rows = append(rows, stage+"/"+name+"/changed-answer-anchor")
			}
		}
	}
	return rows
}

func rereadControlRows(label string) (fails, passes []string) {
	fails, passes = []string{}, []string{}
	for _, stage := range []string{"list", "describe", "value"} {
		for _, name := range rereadNames(stage) {
			switch label {
			case "writer-lock":
				fails = append(fails, stage+"/"+name+"/http-before-release")
			case "obsolete-metadata":
				if stage != "value" {
					fails = append(fails, stage+"/"+name+"/cached-retained")
				}
			}
		}
	}
	for _, row := range rereadRequiredRows() {
		if !slices.Contains(fails, row) {
			passes = append(passes, row)
		}
	}
	return fails, passes
}

type rereadEvidence struct {
	file               *os.File
	label, action      string
	seen               map[string]string
	expected, mustFail []string
	order              int
	head               *rereadInputs
	cleaned            []string
}

func (e *rereadEvidence) row(t *testing.T, id, verdict string, observed any) {
	t.Helper()
	if _, duplicate := e.seen[id]; duplicate {
		t.Fatalf("duplicate reread evidence row %s", id)
	}
	e.seen[id] = verdict
	e.order++
	line, err := json.Marshal(map[string]any{"label": e.label, "action": e.action, "row": id, "verdict": verdict,
		"order": e.order, "at": time.Now().UTC().Format(time.RFC3339Nano), "observed": observed})
	if err == nil {
		_, err = e.file.Write(append(line, '\n'))
	}
	if err == nil {
		err = e.file.Sync()
	}
	if err != nil {
		e.seen[id] = "UNKNOWN"
		t.Fatal("UNKNOWN: cannot persist safe reread evidence")
	}
	// Fail the native test in finish, after cleanup. Until then t.Failed identifies
	// errors outside these rows, even when a control already has expected failures.
}

func (e *rereadEvidence) judge(t *testing.T, id string, ok bool, observed any) {
	t.Helper()
	verdict := "PASS"
	if !ok {
		verdict = "FAIL"
	}
	e.row(t, id, verdict, observed)
}

// Registered before any cleanup. Missing rows and native errors outside required
// assertions remain UNKNOWN; an expected causal failure never masks them.
func (e *rereadEvidence) finish(t *testing.T) {
	if t.Failed() {
		e.row(t, "driver", "UNKNOWN", "test or cleanup failed outside a required assertion")
	}
	for _, id := range e.expected {
		if _, seen := e.seen[id]; !seen {
			e.row(t, id, "UNKNOWN", "prerequisite or earlier operation did not finish")
		}
	}
	failed, unknown := []string{}, []string{}
	for id, verdict := range e.seen {
		switch verdict {
		case "FAIL":
			failed = append(failed, id)
		case "UNKNOWN":
			unknown = append(unknown, id)
		}
	}
	slices.Sort(failed)
	slices.Sort(unknown)
	want := slices.Clone(e.mustFail)
	slices.Sort(want)
	verdict, control := "PASS", "not-applicable"
	if len(unknown) != 0 {
		verdict = "UNKNOWN"
	} else if len(failed) != 0 {
		verdict = "FAIL"
	}
	if e.action == "run" && e.label != "head" {
		control = "NOT_CAUGHT"
		if e.head != nil && len(unknown) == 0 && len(want) != 0 && slices.Equal(want, failed) && e.seen["cleanup"] == "PASS" {
			control = "CAUGHT"
		}
	}
	if verdict != "PASS" {
		t.Errorf("%s: reread evidence has %d failed and %d unknown rows (see safe evidence)", verdict, len(failed), len(unknown))
	}
	line, err := json.Marshal(map[string]any{"label": e.label, "action": e.action, "row": "summary", "verdict": verdict,
		"required": e.expected, "failed": failed, "unknown": unknown, "control": control, "cleanup_finished": e.seen["cleanup"] == "PASS"})
	if err == nil {
		_, err = e.file.Write(append(line, '\n'))
	}
	if err == nil {
		err = e.file.Sync()
	}
	e.finishFile(t, err)
}

func (e *rereadEvidence) finishFile(t *testing.T, err error) {
	t.Helper()
	if closeErr := e.file.Close(); err != nil || closeErr != nil {
		// Invalidate the file if possible. A filesystem that refuses both attempts
		// requires panic's native exit 2, never the accepted caught-control exit 1.
		if renameErr := os.Rename(e.file.Name(), e.file.Name()+".incomplete"); renameErr != nil {
			if removeErr := os.Remove(e.file.Name()); removeErr != nil {
				panic("UNKNOWN: cannot invalidate unpersisted terminal reread evidence")
			}
		}
		t.Error("UNKNOWN: cannot persist terminal reread evidence")
	}
}

func rereadPassingHead(t *testing.T, capture string, control rereadInputs, driver string) *rereadInputs {
	t.Helper()
	if !filepath.IsAbs(capture) {
		t.Fatal("a control run requires absolute REREAD_HEAD_CAPTURE with complete passing head evidence")
	}
	exit, err := os.ReadFile(filepath.Join(capture, "test-exit-code"))
	if err != nil || strings.TrimSpace(string(exit)) != "0" {
		t.Fatal("head evidence needs its externally recorded zero test-exit-code")
	}
	raw, err := os.ReadFile(filepath.Join(capture, "evidence.jsonl"))
	if err != nil {
		t.Fatal("missing head evidence")
	}
	seen := map[string]bool{}
	var head rereadInputs
	terminal := false
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var row struct {
			Label, Action, Row, Verdict string
			Observed                    json.RawMessage
			Required, Failed, Unknown   []string
			Control                     string
			CleanupFinished             bool `json:"cleanup_finished"`
		}
		if json.Unmarshal([]byte(line), &row) != nil || row.Label != "head" || row.Action != "run" || row.Verdict != "PASS" || terminal || seen[row.Row] {
			t.Fatal("head evidence is incomplete, duplicated or not passing")
		}
		seen[row.Row] = true
		if row.Row == "inputs" {
			var observed struct {
				Manifest rereadInputs `json:"manifest"`
				Driver   string       `json:"driver_sha256"`
			}
			if json.Unmarshal(row.Observed, &observed) != nil {
				t.Fatal("head inputs observation is not a manifest object")
			}
			head = observed.Manifest
			if observed.Driver != driver || head.DriverSHA256 != driver {
				t.Fatal("head and control must use identical driver bytes")
			}
		}
		terminal = row.Row == "summary"
		if terminal && (!slices.Equal(row.Required, rereadRequiredRows()) || len(row.Failed) != 0 || len(row.Unknown) != 0 || !row.CleanupFinished || row.Control != "not-applicable") {
			t.Fatal("head lacks a complete passing terminal summary")
		}
	}
	if !terminal || len(seen) != len(rereadRequiredRows())+1 {
		t.Fatal("head lacks the exact terminal reread row set")
	}
	for _, row := range rereadRequiredRows() {
		if !seen[row] {
			t.Fatal("head lacks required reread row " + row)
		}
	}
	fails, passes := rereadControlRows("head")
	if head.Label != "head" || head.SourceRoot != control.SourceRoot || head.Candidate != control.Candidate || head.Effective != head.Candidate ||
		head.Baseline != control.Baseline || head.Head != control.Head || len(head.Overlay) != 0 ||
		!slices.Equal(head.MustFail, fails) || !slices.Equal(head.MustPass, passes) ||
		head.Binaries["broker"].SHA256 == "" || head.Binaries["broker"].SHA256 == control.Binaries["broker"].SHA256 {
		t.Fatal("control is not a private mutation of this exact passing candidate")
	}
	return &head
}

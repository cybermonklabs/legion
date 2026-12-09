//go:build rereadprocess

package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// These are the published exact control failure sets (11 writer-lock and 6 obsolete-metadata
// rows), written out independently of rereadControlRows, which the driver's manifests carry.
func rereadContractFailures(label string) []string {
	var rows []string
	switch label {
	case "writer-lock":
		for _, name := range []string{"list/SERVED", "list/ABSENT", "list/REFUSED", "describe/SERVED", "describe/ABSENT",
			"describe/REFUSED", "value/SERVED", "value/ABSENT", "value/REFUSED", "value/TYPE_SERVED", "value/TYPE_REFUSED"} {
			rows = append(rows, name+"/http-before-release")
		}
	case "obsolete-metadata":
		for _, name := range []string{"list/SERVED", "list/ABSENT", "list/REFUSED", "describe/SERVED", "describe/ABSENT", "describe/REFUSED"} {
			rows = append(rows, name+"/cached-retained")
		}
	}
	slices.Sort(rows)
	return rows
}

// TestRereadEvidenceRejectsUninvalidatableTerminal drives the real evidence writer in child test
// processes for the passing head and both exact control failure sets. A complete terminal record
// keeps raw exit 0 for head and 1 for a caught control. A terminal write failure leaves only an
// invalidated file without a summary. A real close error whose file can be neither renamed nor
// removed leaves a complete readable PASS or CAUGHT candidate, so its raw exit must be 2, which
// neither the head's zero nor a caught control's one accepts.
func TestRereadEvidenceRejectsUninvalidatableTerminal(t *testing.T) {
	t.Parallel()
	// Every evidence row is decoded once into these fields; only the summary row's are kept.
	type terminalSummary struct {
		Row, Verdict, Control     string
		Required, Failed, Unknown []string
		CleanupFinished           bool `json:"cleanup_finished"`
	}
	for _, label := range []string{"head", "writer-lock", "obsolete-metadata"} {
		t.Run(label, func(t *testing.T) {
			required, failures := rereadRequiredRows(), rereadContractFailures(label)
			for _, fault := range []string{"none", "terminal", "terminal-invalidation"} {
				t.Run(fault, func(t *testing.T) {
					capture := rereadRunEvidenceContract(t, label, fault)
					path := filepath.Join(capture, "evidence.jsonl")
					if fault == "terminal" {
						if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("unpersisted terminal evidence remains consumable: %v", err)
						}
						path += ".incomplete"
					}
					raw, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					var summary terminalSummary
					seen := map[string]string{}
					terminal := false
					for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
						var row struct {
							Label, Action string
							terminalSummary
						}
						if err := json.Unmarshal([]byte(line), &row); err != nil {
							t.Fatal(err)
						}
						if terminal || seen[row.Row] != "" || row.Label != label || row.Action != "run" {
							t.Fatalf("duplicate, foreign or post-summary evidence row: %s", line)
						}
						seen[row.Row] = row.Verdict
						if row.Row == "summary" {
							summary = row.terminalSummary
							terminal = true
						}
					}
					for _, id := range required {
						want := "PASS"
						if slices.Contains(failures, id) {
							want = "FAIL"
						}
						if seen[id] != want {
							t.Errorf("required row %s = %q, want %s", id, seen[id], want)
						}
					}
					if fault == "terminal" {
						if terminal || len(seen) != 72 {
							t.Fatalf("invalidated evidence has %d rows (summary %v), want the 72 required rows and no summary", len(seen), terminal)
						}
						return
					}
					wantVerdict, wantControl := "PASS", "not-applicable"
					if label != "head" {
						wantVerdict, wantControl = "FAIL", "CAUGHT"
					}
					// For terminal-invalidation the complete candidate remains readable.
					// Only the raw exit 2 checked by rereadRunEvidenceContract rejects it.
					if !terminal || len(seen) != 73 || summary.Verdict != wantVerdict || summary.Control != wantControl ||
						!slices.Equal(summary.Failed, failures) || len(summary.Unknown) != 0 ||
						!slices.Equal(summary.Required, required) || !summary.CleanupFinished {
						t.Fatalf("got %d rows and terminal %+v; want 73 rows, verdict=%s control=%s failed=%v and no unknown row",
							len(seen), summary, wantVerdict, wantControl, failures)
					}
				})
			}
		})
	}
}

func rereadRunEvidenceContract(t *testing.T, label, fault string) string {
	t.Helper()
	capture := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// An anchored test selection cannot run the parent again, even without TestMain.
	cmd := exec.CommandContext(testwait.Context(t), self, "-test.run=^TestRereadEvidenceContractChild$", "-test.count=1")
	cmd.Dir = capture
	cmd.Env = append(rereadChildEnv(t), "REREAD_EVIDENCE_CONTRACT_CAPTURE="+capture,
		"REREAD_EVIDENCE_CONTRACT_LABEL="+label, "REREAD_EVIDENCE_CONTRACT_FAULT="+fault)
	output, err := cmd.CombinedOutput()
	wantExit := 1
	if label == "head" && fault == "none" {
		wantExit = 0
	}
	if fault == "terminal-invalidation" {
		wantExit = 2
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantExit || err != nil && wantExit == 0 {
		t.Fatalf("evidence child exit: %v (%v), want %d\n%s", cmd.ProcessState, err, wantExit, output)
	}
	return capture
}

// The child writes through the real evidence writer, with real testing failures and filesystem
// errors, so the parent inspects its raw native exit status without failing intentionally itself.
func TestRereadEvidenceContractChild(t *testing.T) {
	t.Parallel()
	capture := os.Getenv("REREAD_EVIDENCE_CONTRACT_CAPTURE")
	if capture == "" {
		return
	}
	label, fault := os.Getenv("REREAD_EVIDENCE_CONTRACT_LABEL"), os.Getenv("REREAD_EVIDENCE_CONTRACT_FAULT")
	file, err := os.OpenFile(filepath.Join(capture, "evidence.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	fails, _ := rereadControlRows(label)
	e := &rereadEvidence{file: file, label: label, action: "run", seen: map[string]string{},
		expected: rereadRequiredRows(), mustFail: fails}
	if label != "head" {
		// Stands for the complete passing head that rereadPassingHead accepted.
		e.head = &rereadInputs{}
	}
	if fault == "terminal-invalidation" {
		// The proc alias writes the real capture file but cannot be renamed or
		// removed, even by root. Keep its owner descriptor open through cleanup.
		alias, err := os.OpenFile(filepath.Join("/proc/self/fd", strconv.FormatUint(uint64(file.Fd()), 10)), os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		e.file = alias
		t.Cleanup(func() { _ = file.Close() })
	}
	t.Cleanup(func() {
		e.finish(t)
		if fault == "terminal-invalidation" {
			// The real terminal record has been written, synced and closed.
			// Closing it again supplies a real late close error to the same
			// finalizer, with both filesystem invalidation operations refused.
			e.finishFile(t, nil)
		}
	})
	t.Run("observations", func(t *testing.T) {
		failures := rereadContractFailures(label)
		for _, id := range e.expected {
			e.judge(t, id, !slices.Contains(failures, id), nil)
		}
		if fault == "terminal" {
			// Every required row has persisted; the terminal summary's write then fails.
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})
}

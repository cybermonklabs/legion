//go:build heldreadsprocess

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

// These are the published control outcomes, independent of the mutation builder.
func heldContractFailures(label string) []string {
	var rows []string
	switch label {
	case "omitted-notify":
		for _, name := range []string{"approve", "deny", "judge_approve", "judge_deny"} {
			rows = append(rows, "writer/"+name+"/notifications", "writer/"+name+"/wake")
		}
	case "synchronous-listener":
		rows = []string{"secret/http-before-release"}
	case "polling-500ms":
		for _, name := range []string{"idle", "unrelated_ids", "duplicate_pending", "short_wait", "judge_lapse", "held_deadline", "already_lapsed"} {
			rows = append(rows, "timer/"+name+"/cadence", "timer/"+name+"/budget")
		}
		for _, name := range []string{"lost", "reconnected"} {
			rows = append(rows, "timer/"+name+"/cadence")
		}
		for _, name := range []string{"zero_rows", "judge_unknown", "judge_no_hold", "judge_lapsed_hold", "enrollment_dormant",
			"adoption_same_owner", "handover_same_owner", "resolved_person_pod_owner_mapped",
			"rollback_decision", "rollback_judge_handover", "rollback_adoption", "rollback_enrollment_end"} {
			rows = append(rows, "writer/"+name+"/budget")
		}
	}
	slices.Sort(rows)
	return rows
}

func TestHeldEvidenceNativeErrorsCannotCatchControls(t *testing.T) {
	t.Parallel()
	for _, label := range []string{"head", "omitted-notify", "synchronous-listener", "polling-500ms"} {
		t.Run(label, func(t *testing.T) {
			for _, fault := range []string{"none", "native", "provider", "cleanup", "missing-cleanup"} {
				t.Run(fault, func(t *testing.T) {
					capture := heldRunEvidenceContract(t, label, fault)
					raw, err := os.ReadFile(filepath.Join(capture, "evidence.jsonl"))
					if err != nil {
						t.Fatal(err)
					}
					var summary struct {
						Row, Verdict, Control     string
						Required, Failed, Unknown []string
						CleanupFinished           bool `json:"cleanup_finished"`
					}
					seen := map[string]string{}
					terminal := false
					for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
						var row struct{ Row, Verdict string }
						if err := json.Unmarshal([]byte(line), &row); err != nil {
							t.Fatal(err)
						}
						if terminal || seen[row.Row] != "" {
							t.Fatalf("duplicate row or evidence after summary: %s", row.Row)
						}
						seen[row.Row] = row.Verdict
						if row.Row == "summary" {
							if err := json.Unmarshal([]byte(line), &summary); err != nil {
								t.Fatal(err)
							}
							terminal = true
						}
					}
					wantFailed := heldContractFailures(label)
					wantUnknown := []string{}
					wantVerdict, wantControl := "PASS", "not-applicable"
					if label != "head" {
						wantVerdict, wantControl = "FAIL", "CAUGHT"
					}
					if fault != "none" {
						wantVerdict = "UNKNOWN"
						wantUnknown = []string{"driver"}
						if fault == "missing-cleanup" {
							wantUnknown = []string{"cleanup"}
						}
						if label != "head" {
							wantControl = "NOT_CAUGHT"
						}
					}
					if !terminal || summary.Verdict != wantVerdict || summary.Control != wantControl ||
						!slices.Equal(summary.Failed, wantFailed) || !slices.Equal(summary.Unknown, wantUnknown) ||
						!slices.Equal(summary.Required, heldRequiredRows()) || summary.CleanupFinished != (fault != "missing-cleanup") {
						t.Fatalf("unexpected terminal evidence: %+v; want verdict=%s control=%s failed=%v unknown=%v",
							summary, wantVerdict, wantControl, wantFailed, wantUnknown)
					}
					wantRows := 263
					if fault != "none" && fault != "missing-cleanup" {
						wantRows++ // The unrelated native failure adds a driver UNKNOWN, not a replacement FAIL.
					}
					if len(seen) != wantRows {
						t.Fatalf("got %d evidence rows, want %d", len(seen), wantRows)
					}
					for _, id := range heldRequiredRows() {
						want := "PASS"
						if slices.Contains(wantFailed, id) {
							want = "FAIL"
						} else if id == "cleanup" && fault == "missing-cleanup" {
							want = "UNKNOWN"
						}
						if seen[id] != want {
							t.Errorf("required row %s = %q, want %s", id, seen[id], want)
						}
					}
				})
			}
		})
	}
}

func TestHeldEvidenceInvalidatesUnpersistedTerminal(t *testing.T) {
	t.Parallel()
	for _, label := range []string{"head", "synchronous-listener"} {
		t.Run(label, func(t *testing.T) {
			capture := heldRunEvidenceContract(t, label, "terminal")
			path := filepath.Join(capture, "evidence.jsonl")
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unpersisted terminal evidence remains consumable: %v", err)
			}
			raw, err := os.ReadFile(path + ".incomplete")
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				var row struct{ Row string }
				if err := json.Unmarshal([]byte(line), &row); err != nil {
					t.Fatal(err)
				}
				if row.Row == "summary" {
					t.Fatal("terminal write failure retained a summary")
				}
			}
		})
	}
}

func TestHeldEvidenceRejectsUninvalidatableTerminal(t *testing.T) {
	t.Parallel()
	for _, label := range []string{"head", "synchronous-listener"} {
		t.Run(label, func(t *testing.T) {
			capture := heldRunEvidenceContract(t, label, "terminal-invalidation")
			raw, err := os.ReadFile(filepath.Join(capture, "evidence.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			var summary struct {
				Row, Verdict, Control string
				Failed                []string
			}
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &summary); err != nil {
				t.Fatal(err)
			}
			wantVerdict, wantControl := "PASS", "not-applicable"
			if label != "head" {
				wantVerdict, wantControl = "FAIL", "CAUGHT"
			}
			// The complete candidate file really remains readable. Only the raw
			// native exit 2, checked by heldRunEvidenceContract, prevents acceptance.
			if summary.Row != "summary" || summary.Verdict != wantVerdict || summary.Control != wantControl ||
				!slices.Equal(summary.Failed, heldContractFailures(label)) {
				t.Fatalf("missing complete terminal candidate after failed invalidation: %+v", summary)
			}
		})
	}
}

func heldRunEvidenceContract(t *testing.T, label, fault string) string {
	t.Helper()
	capture := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// An anchored test selection cannot run the parent again, even without TestMain.
	cmd := exec.CommandContext(testwait.Context(t), self, "-test.run=^TestHeldEvidenceContractChild$", "-test.count=1")
	cmd.Dir = capture
	cmd.Env = append(heldChildEnv(t), "HELD_EVIDENCE_CONTRACT_CAPTURE="+capture,
		"HELD_EVIDENCE_CONTRACT_LABEL="+label, "HELD_EVIDENCE_CONTRACT_FAULT="+fault)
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

// The child uses real testing failures and filesystem errors so the parent can
// inspect native exit status without making its own test fail intentionally.
func TestHeldEvidenceContractChild(t *testing.T) {
	t.Parallel()
	capture := os.Getenv("HELD_EVIDENCE_CONTRACT_CAPTURE")
	if capture == "" {
		return
	}
	label, fault := os.Getenv("HELD_EVIDENCE_CONTRACT_LABEL"), os.Getenv("HELD_EVIDENCE_CONTRACT_FAULT")
	file, err := os.OpenFile(filepath.Join(capture, "evidence.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	e := &heldEvidence{file: file, label: label, action: "run", expected: heldRequiredRows(),
		seen: map[string]string{}, mustFail: heldControl(t, label).mustFail}
	if label != "head" {
		e.head = &heldInputManifest{}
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
		failures := heldContractFailures(label)
		// Even a passing recorded cleanup row must not mask a later native error.
		// Leave cleanupFailed unset to exercise errors outside its explicit paths.
		for _, id := range e.expected {
			if id == "cleanup" && fault == "missing-cleanup" {
				continue
			}
			e.judge(t, id, !slices.Contains(failures, id), nil)
		}
		switch fault {
		case "native":
			t.Error("unrelated native failure after complete measurements")
		case "provider":
			t.Cleanup(func() {
				// A directory cannot be overwritten by the actual provider JSON writer.
				heldWriteJSON(t, capture, map[string]any{"writer": nil, "receiver": nil})
			})
		case "cleanup":
			owned, err := os.Create(filepath.Join(capture, "owned-cleanup-file"))
			if err != nil {
				t.Fatal(err)
			}
			if err := owned.Close(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := owned.Close(); err != nil {
					t.Errorf("unrelated owned-file cleanup failure: %v", err)
				}
			})
		case "terminal":
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})
}

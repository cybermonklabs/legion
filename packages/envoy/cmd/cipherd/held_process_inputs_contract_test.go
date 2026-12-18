//go:build heldreadsprocess

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestHeldInputsRejectStaleControlDeclarations(t *testing.T) {
	t.Parallel()
	for _, label := range []string{"head", "omitted-notify", "synchronous-listener", "polling-500ms"} {
		t.Run(label, func(t *testing.T) {
			faults := []string{"none", "missing-pass", "stale-pass", "duplicate-pass", "reordered-pass", "relabelled", "wrong-mutation", "other-control"}
			if len(heldContractFailures(label)) != 0 {
				faults = append(faults, "missing-fail", "stale-fail", "duplicate-fail", "reassigned-failure")
			}
			if len(heldContractFailures(label)) > 1 {
				faults = append(faults, "reordered-fail")
			}
			for _, fault := range faults {
				t.Run(fault, func(t *testing.T) {
					manifest := heldContractManifest(t, label)
					switch fault {
					case "missing-pass":
						manifest.MustPass = nil
					case "stale-pass":
						manifest.MustPass = manifest.MustPass[1:]
					case "duplicate-pass":
						manifest.MustPass = append(manifest.MustPass, manifest.MustPass[0])
					case "reordered-pass":
						manifest.MustPass[0], manifest.MustPass[1] = manifest.MustPass[1], manifest.MustPass[0]
					case "relabelled":
						manifest.Label = "synchronous-listener"
						if label == "synchronous-listener" {
							manifest.Label = "head"
						}
					case "wrong-mutation":
						other := "omitted-notify"
						if label == other {
							other = "polling-500ms"
						}
						target := heldControl(t, other).target
						manifest.Overlay = map[string]string{filepath.Join(manifest.Root, "packages/envoy", target): filepath.Join(manifest.Root, "mutation.go")}
					case "missing-fail":
						manifest.MustFail = nil
					case "stale-fail":
						manifest.MustFail = manifest.MustFail[1:]
					case "duplicate-fail":
						manifest.MustFail = append(manifest.MustFail, manifest.MustFail[0])
					case "reordered-fail":
						manifest.MustFail[0], manifest.MustFail[1] = manifest.MustFail[1], manifest.MustFail[0]
					case "reassigned-failure":
						// Keep a complete disjoint partition, but blame a previously passing row.
						manifest.MustFail[0], manifest.MustPass[0] = manifest.MustPass[0], manifest.MustFail[0]
					case "other-control":
						other := "synchronous-listener"
						if label == other {
							other = "polling-500ms"
						}
						declarations := heldContractManifest(t, other)
						manifest.MustFail, manifest.MustPass = declarations.MustFail, declarations.MustPass
					}
					heldRunInputContract(t, label, manifest, "", fault == "none")
				})
			}
		})
	}
}

func TestHeldPassingHeadRejectsStaleControlDeclarations(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"none", "missing-pass", "stale-pass", "reordered-pass", "required-failure", "relabelled", "mutated-head"} {
		t.Run(fault, func(t *testing.T) {
			head := heldContractManifest(t, "head")
			control := heldContractManifest(t, "synchronous-listener")
			head.Root = control.Root
			switch fault {
			case "missing-pass":
				head.MustPass = nil
			case "stale-pass":
				head.MustPass = head.MustPass[1:]
			case "reordered-pass":
				head.MustPass[0], head.MustPass[1] = head.MustPass[1], head.MustPass[0]
			case "required-failure":
				head.MustFail, head.MustPass = head.MustPass[:1], head.MustPass[1:]
			case "relabelled":
				head.Label = control.Label
			case "mutated-head":
				head.Overlay = control.Overlay
			}
			capture := t.TempDir()
			file, err := os.OpenFile(filepath.Join(capture, "evidence.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			// Persist a complete passing row set and zero exit status. Only the
			// retained input declaration is stale, not the surrounding head evidence.
			e := &heldEvidence{file: file, label: "head", action: "run", seen: map[string]string{}, expected: heldRequiredRows()}
			for _, id := range e.expected {
				var observed any
				if id == "inputs" {
					observed = map[string]any{"manifest": head, "driver_sha256": "contract-driver"}
				}
				e.row(t, id, "PASS", observed)
			}
			e.finish(t)
			if err := os.WriteFile(filepath.Join(capture, "test-exit-code"), []byte("0\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			heldRunInputContract(t, control.Label, control, capture, fault == "none")
		})
	}
}

func heldContractManifest(t *testing.T, label string) heldInputManifest {
	t.Helper()
	definition := heldControl(t, label)
	root := t.TempDir()
	manifest := heldInputManifest{Label: label, Root: root, Head: "candidate-head", Baseline: "baseline",
		Candidate: "candidate-source", Effective: "candidate-source", MustFail: definition.mustFail, MustPass: definition.mustPass,
		Binaries: map[string]heldBinaryIdentity{"broker": {SHA256: label + "-broker"}}}
	if label != "head" {
		manifest.Effective = label + "-source"
		manifest.Overlay = map[string]string{filepath.Join(root, "packages/envoy", definition.target): filepath.Join(root, "mutation.go")}
	}
	return manifest
}

func heldRunInputContract(t *testing.T, label string, manifest heldInputManifest, headCapture string, accept bool) {
	t.Helper()
	capture := t.TempDir()
	heldWriteJSON(t, filepath.Join(capture, "manifest.json"), manifest)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), self, "-test.run=^TestHeldInputContractChild$", "-test.count=1")
	cmd.Dir = capture
	cmd.Env = append(heldChildEnv(t), "HELD_INPUT_CONTRACT_CAPTURE="+capture,
		"HELD_INPUT_CONTRACT_LABEL="+label, "HELD_INPUT_CONTRACT_HEAD="+headCapture)
	output, err := cmd.CombinedOutput()
	wantExit := 1
	if accept {
		wantExit = 0
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantExit || err != nil && accept {
		t.Fatalf("input child exit: %v (%v), want %d\n%s", cmd.ProcessState, err, wantExit, output)
	}
	raw, readErr := os.ReadFile(filepath.Join(capture, "accepted.json"))
	if !accept {
		if !os.IsNotExist(readErr) || !strings.Contains(string(output), "retained held") && !strings.Contains(string(output), "head inputs must contain the unmodified candidate") {
			t.Fatalf("invalid declarations were accepted or failed outside validation: %v\n%s", readErr, output)
		}
		return
	}
	if readErr != nil {
		t.Fatal(readErr)
	}
	var accepted struct {
		Manifest heldInputManifest
		Failures []string
	}
	if err := json.Unmarshal(raw, &accepted); err != nil {
		t.Fatal(err)
	}
	if headCapture != "" {
		label = "head"
	}
	slices.Sort(accepted.Failures)
	if accepted.Manifest.Label != label || !slices.Equal(accepted.Failures, heldContractFailures(label)) {
		t.Fatalf("accepted different control expectations: %+v", accepted)
	}
}

func TestHeldInputContractChild(t *testing.T) {
	t.Parallel()
	capture := os.Getenv("HELD_INPUT_CONTRACT_CAPTURE")
	if capture == "" {
		return
	}
	var manifest heldInputManifest
	heldReadJSON(t, filepath.Join(capture, "manifest.json"), &manifest)
	var failures []string
	if headCapture := os.Getenv("HELD_INPUT_CONTRACT_HEAD"); headCapture != "" {
		manifest = *heldPassingHead(t, headCapture, manifest, "contract-driver")
	} else {
		failures = heldValidateControl(t, manifest, os.Getenv("HELD_INPUT_CONTRACT_LABEL"))
	}
	heldWriteJSON(t, filepath.Join(capture, "accepted.json"), map[string]any{"Manifest": manifest, "Failures": failures})
}

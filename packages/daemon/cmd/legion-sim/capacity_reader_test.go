package main

//ci:builds packages/daemon ./cmd/legion-sim-events TestTheManifestReadersAgree executes the independent binary beside the real manifest, sources and run commands
//ci:reads packages/daemon/cmd/legion-sim-events/testdata/writer/** TestTheManifestReadersAgree uses the captured committed writer output and its original inputs, not a translated manifest

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheManifestReadersAgree(t *testing.T) {
	sim := buildStampedLegionSim(t, "fixture")
	reader := filepath.Join(t.TempDir(), "legion-sim-events")
	build := exec.Command("go", "build", "-p=1", "-o", reader, "../legion-sim-events")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("reader build: %v\n%s", err, out)
	}
	fixture, err := filepath.Abs("../legion-sim-events/testdata/writer")
	if err != nil {
		t.Fatal(err)
	}
	input := func(name string) string { return filepath.Join(fixture, "inputs", name) }
	manifest := filepath.Join(t.TempDir(), "manifest.json")
	runLegionSim(t, sim, "capacity", "manifest", "--census", input("census.json"), "--seed", "7", "--target", "9440", "--out", manifest)
	actual, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := os.ReadFile(input("manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, expected) {
		t.Fatal("CLI manifest differs from original writer manifest")
	}
	invokeReader := func(path string) ([]byte, error) {
		args := []string{"validate", "--manifest", path, "--raw-dir", filepath.Join(fixture, "raw"), "--runner-policy", input("runner-policy.json"), "--cancellation-policy", input("cancellation-policy.json"), "--request-input", filepath.Join(fixture, "simulated.request.json"), "--traces", input("traces.json"), "--trace-bindings", input("trace-bindings.json"), "--trace-reference", input("trace-reference.jsonl"), "--recorded-observations", input("traces.json"), "--recorded-observation-bindings", input("trace-bindings.json"), "--recorded-reference", input("trace-reference.jsonl"), "--background", input("background.json"), "--limits", input("limits.json"), "--report", filepath.Join(fixture, "simulated.report.json"), filepath.Join(fixture, "simulated.jsonl")}
		return exec.Command(reader, args...).CombinedOutput()
	}
	invokeSources := func(path string) (string, int) {
		return runLegionSimFailing(t, sim, "capacity", "sources", "--window", input("window.json"), "--capacity-input", input("capacity-input.json.gz"), "--manifest", path, "--commit", "fixture", "--out", filepath.Join(t.TempDir(), "sources.json"))
	}
	invokeRun := func(path string) (string, int) {
		dir := t.TempDir()
		return runLegionSimFailing(t, sim, "capacity", "run", "--window", input("window.json"), "--capacity-input", input("capacity-input.json.gz"), "--manifest", path, "--sources", input("event-sources.json"), "--selection-input", input("selection-input.json"), "--runner-policy", input("runner-policy.json"), "--cancellation-policy", input("cancellation-policy.json"), "--traces", input("traces.json"), "--trace-bindings", input("trace-bindings.json"), "--trace-reference", input("trace-reference.jsonl"), "--recorded-observations", input("traces.json"), "--recorded-observation-bindings", input("trace-bindings.json"), "--recorded-reference", input("trace-reference.jsonl"), "--background", input("background.json"), "--limits", input("limits.json"), "--request-input-out", filepath.Join(dir, "request.json"), "--manifest-ref", streamTestManifestRef, "--contract-ref", streamTestContractRef, "--mode", "simulated_historical", "--multiplicity", "one", "--workload", "historical", "--seeds", "1", "--scenarios", "fitted", "--events-dir", filepath.Join(dir, "events"))
	}
	t.Run("one-repository canonical manifest", func(t *testing.T) {
		if out, code := invokeSources(manifest); code != 0 {
			t.Fatalf("sources exit %d\n%s", code, out)
		}
		out, code := invokeRun(manifest)
		if code == 0 || !strings.Contains(out, "required_check_manifest") {
			t.Fatalf("run must accept manifest then refuse uncollected course: exit %d\n%s", code, out)
		}
		b, err := invokeReader(manifest)
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 3 || !bytes.Contains(b, []byte(`"raw_requests": 5`)) {
			t.Fatalf("reader must accept manifest, reconstruct five requests, retain accounting gate: %v\n%s", err, b)
		}
	})
	for _, row := range []struct {
		name, want string
		mutate     func(map[string]any)
	}{{"n removed", "n", func(m map[string]any) { delete(m, "n") }}, {"mixed repositories", "repository", func(m map[string]any) { m["sources"].([]any)[1].(map[string]any)["repository"] = "acme/another" }}} {
		t.Run(row.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal(actual, &m); err != nil {
				t.Fatal(err)
			}
			row.mutate(m)
			b, _ := json.MarshalIndent(m, "", "  ")
			path := filepath.Join(t.TempDir(), "mutated.json")
			os.WriteFile(path, append(b, '\n'), 0o644)
			for _, call := range []struct {
				name string
				fn   func(string) (string, int)
			}{{"sources", invokeSources}, {"run", invokeRun}} {
				out, code := call.fn(path)
				if code == 0 || !strings.Contains(out, row.want) {
					t.Errorf("%s accepted or missed semantic refusal: exit %d\n%s", call.name, code, out)
				}
			}
			out, err := invokeReader(path)
			if err == nil || !bytes.Contains(out, []byte(row.want)) {
				t.Errorf("independent reader: %v\n%s", err, out)
			}
		})
	}
	t.Run("real required-check manifest", func(t *testing.T) {
		t.Fatal("cr-required-checks: collector-backed required-check manifest/course is not collected; capacity run correctly writes no stream")
	})
	t.Run("purpose-specific performance producer", func(t *testing.T) {
		t.Fatal("cr-repos/cr-heldout: performance-purpose stream producer, per-repository pool evidence and passing validation_ref inputs are not collected")
	})
}

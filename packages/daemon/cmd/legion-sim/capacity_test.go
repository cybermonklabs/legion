package main

//ci:reads packages/daemon/internal/sim/capacity/testdata/sources/** TestCapacitySourcesReadsTheManifestStrictly runs `capacity sources` over the fixture window, capacity input and arrival manifest there, and holds what it writes to the expected event-source manifest beside them

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sourcesFixtures is the capacity package's event-source fixtures, read from this package's
// directory.
const sourcesFixtures = "../../internal/sim/capacity/testdata/sources"

// `legion-sim capacity sources` reads its arrival manifest as capacity.ReadManifest does: the
// fixture's manifest gives the expected event-source manifest byte for byte, with its sha256
// printed as the event_source_manifest_digest, and the same manifest with its `n` removed or with a
// member the manifest does not declare is refused, naming the member, with no file written.
func TestCapacitySourcesReadsTheManifestStrictly(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	manifest, err := os.ReadFile(filepath.Join(sourcesFixtures, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	sources := func(t *testing.T, manifest []byte) (string, int, string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "manifest.json")
		if err := os.WriteFile(path, manifest, 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "event-sources.json")
		said, code := runLegionSimFailing(t, binary, "capacity", "sources", "--window", filepath.Join(sourcesFixtures, "window.json"),
			"--capacity-input", filepath.Join(sourcesFixtures, "capacity-input.json.gz"), "--manifest", path, "--commit", "fixture", "--out", out)
		return said, code, out
	}

	t.Run("the fixture's manifest", func(t *testing.T) {
		said, code, out := sources(t, manifest)
		if code != 0 {
			t.Fatalf("`legion-sim capacity sources` exited %d:\n%s", code, said)
		}
		want, err := os.ReadFile(filepath.Join(sourcesFixtures, "event-sources.json"))
		if err != nil {
			t.Fatal(err)
		}
		if got := []byte(readFile(t, out)); !bytes.Equal(got, want) {
			t.Fatal("`legion-sim capacity sources` wrote another manifest than testdata/sources/event-sources.json")
		}
		sum := sha256.Sum256(want)
		if !strings.Contains(said, "event_source_manifest_digest: "+hex.EncodeToString(sum[:])) {
			t.Errorf("`legion-sim capacity sources` printed no digest of what it wrote:\n%s", said)
		}
	})

	for _, row := range []struct {
		name, says string
		manifest   []byte
	}{
		{"n removed", `n is missing`, bytes.Replace(manifest, []byte("  \"n\": 4,\n"), nil, 1)},
		{"an unknown member", `"unknown"`, bytes.Replace(manifest, []byte("{\n"), []byte("{\n  \"unknown\": true,\n"), 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if bytes.Equal(row.manifest, manifest) {
				t.Fatal("the case changed nothing")
			}
			said, code, out := sources(t, row.manifest)
			if code == 0 || !strings.Contains(said, row.says) {
				t.Errorf("`legion-sim capacity sources` over a manifest with %s exited %d saying\n%s\nwant a refusal naming %s", row.name, code, said, row.says)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("`legion-sim capacity sources` wrote %s from a manifest it refuses", out)
			}
		})
	}
}

// runFixture is a capacity replay's inputs that `capacity run` plays: testdata/sources' window
// with a cap, a release part, a stretch of one issue and the heads of the three pull requests its
// hand-written census reads ready, and that source's capacity input with the window's digest; the
// capacity manifest `capacity manifest --census census.json --seed 7 --target 9440` draws from the
// census; and what `capacity sources`, `capacity selection-input` and `capacity policies` (under
// the historical workload and under the candidate head 4803fa09…) write of them with `--commit
// fixture`. Its README.md says what each file is made from and the commands that write it again.
const runFixture = "testdata/capacity-run"

// `legion-sim capacity run --report <file> --events-dir <dir>` in each mode at the recorded load:
// given the request-input fixtures and manifest/contract refs, each mode runs, writes its stream
// report `<run_identity>.report.json` and summary at <file> (with diagnostic evidence since the
// fixture bindings do not name the dedicated shared reader App), writes no `.jsonl` stream because
// no required-check course is collected yet, and exits non-zero naming `required_check_manifest`
// with result `incomplete`. Without request inputs, capacity run writes neither stream nor stream
// report, exits non-zero, and names each missing request flag with result `incomplete`. `--report`
// without `--events-dir` is a usage error that writes nothing.
func TestCapacityRunWritesEachStreamReportAndTheSummary(t *testing.T) {
	t.Parallel()
	binary := buildStampedLegionSim(t, "fixture0000000000000000000000000000000000")
	fixture := func(name string) string { return filepath.Join(runFixture, name) }
	scratch := t.TempDir()
	printed := runLegionSim(t, binary, "capacity", "policies", "--capacity-input", fixture("capacity-input.json.gz"), "--workload", "historical",
		"--background", fixture("background.json"), "--traces", fixture("traces.json"), "--trace-bindings", fixture("trace-bindings.json"),
		"--runner-out", filepath.Join(scratch, "runner.json"), "--cancellation-out", filepath.Join(scratch, "cancellation.json"))
	baseline := map[string]string{}
	for line := range strings.Lines(printed) {
		if name, digest, ok := strings.Cut(strings.TrimSpace(line), ": "); ok {
			baseline[name] = digest
		}
	}
	type policies struct {
		Cancellation string `json:"cancellation_policy_digest"`
		Mode         string `json:"mode"`
		Runner       string `json:"runner_policy_digest"`
		Workload     string `json:"workload"`
	}
	want := policies{Cancellation: baseline["cancellation_policy_digest"], Mode: "simulated_historical", Runner: baseline["runner_policy_digest"], Workload: "historical"}
	read := func(t *testing.T, path string, v any) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, v); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	const (
		head        = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"
		manifestRef = "dispatch://ACME-1/artifact/capacity-arrival-manifest-json@v1"
		contractRef = "dispatch://ACME-1/artifact/event-contract-md@v19"
	)
	baseArgs := func(mode, workload, policy, summary, events string) []string {
		out := []string{"capacity", "run", "--window", fixture("window.json"), "--capacity-input", fixture("capacity-input.json.gz"), "--manifest",
			fixture("manifest.json"), "--sources", fixture("event-sources.json"), "--selection-input", fixture("selection-input.json"), "--runner-policy",
			fixture("runner-policy-" + policy + ".json"), "--cancellation-policy", fixture("cancellation-policy-" + policy + ".json"), "--mode", mode,
			"--multiplicity", "one", "--workload", workload, "--seeds", "1", "--scenarios", "fitted",
			"--manifest-ref", manifestRef, "--contract-ref", contractRef, "--report", summary}
		if events != "" {
			out = append(out, "--events-dir", events)
		}
		return out
	}
	withRequests := func(out []string, reqOut string) []string {
		return append(out,
			"--traces", fixture("traces.json"), "--trace-bindings", fixture("trace-bindings.json"), "--trace-reference", fixture("trace-reference.jsonl"),
			"--recorded-observations", fixture("traces.json"), "--recorded-observation-bindings", fixture("trace-bindings.json"),
			"--recorded-reference", fixture("trace-reference.jsonl"),
			"--background", fixture("background.json"), "--limits", fixture("limits.json"), "--request-input-out", reqOut)
	}
	for _, row := range []struct{ mode, workload, policy string }{
		{"recorded_schedule", "historical", "historical"},
		{"simulated_historical", "historical", "historical"},
		{"candidate", head, "candidate"},
	} {
		t.Run(row.mode, func(t *testing.T) {
			dir := t.TempDir()
			summaryPath, events, reqOut := filepath.Join(dir, "summary.json"), filepath.Join(dir, "events"), filepath.Join(dir, "request-input.json")
			out, code := runLegionSimFailing(t, binary, withRequests(baseArgs(row.mode, row.workload, row.policy, summaryPath, events), reqOut)...)
			if code == 0 || !strings.Contains(out, "required_check_manifest") || !strings.Contains(out, "incomplete") {
				t.Fatalf("the %s run without a collected required-check course exited %d saying\n%s", row.mode, code, out)
			}
			if streams, _ := filepath.Glob(filepath.Join(events, "*.jsonl")); len(streams) != 0 {
				t.Errorf("the %s run without a collected required-check course wrote streams %v", row.mode, streams)
			}
			var summary struct {
				Baseline *policies `json:"baseline"`
				Evidence string    `json:"evidence"`
				Mode     string    `json:"mode"`
				Streams  []struct {
					Report      *string `json:"report"`
					RunIdentity string  `json:"run_identity"`
					Verdict     *string `json:"verdict"`
				} `json:"streams"`
				Verdict string `json:"verdict"`
			}
			read(t, summaryPath, &summary)
			if summary.Mode != row.mode || summary.Evidence != "diagnostic" || summary.Verdict == "pass" || len(summary.Streams) != 1 ||
				!strings.Contains(out, "summary verdict: "+summary.Verdict+", evidence diagnostic, 1 streams\n") {
				t.Fatalf("the %s summary is %+v, printed\n%s", row.mode, summary, out)
			}
			entry := summary.Streams[0]
			if entry.Report == nil || *entry.Report != entry.RunIdentity+".report.json" || entry.Verdict == nil {
				t.Fatalf("the %s summary's stream is %+v", row.mode, entry)
			}
			var report struct {
				APIProjection string    `json:"api_projection"`
				Baseline      *policies `json:"baseline"`
				Mode          string    `json:"mode"`
				RunIdentity   string    `json:"run_identity"`
				Verdict       string    `json:"verdict"`
			}
			read(t, filepath.Join(events, *entry.Report), &report)
			if report.RunIdentity != entry.RunIdentity || report.Verdict != *entry.Verdict || report.Mode != row.mode || report.APIProjection != "full" {
				t.Errorf("the %s stream report is %+v, and the summary names %+v", row.mode, report, entry)
			}
			switch {
			case row.mode != "candidate" && (report.Baseline != nil || summary.Baseline != nil):
				t.Errorf("the %s reports name a baseline", row.mode)
			case row.mode == "candidate" && (report.Baseline == nil || *report.Baseline != want || summary.Baseline == nil || *summary.Baseline != want):
				t.Errorf("the candidate reports name the baselines %+v and %+v, want %+v", report.Baseline, summary.Baseline, want)
			}
		})
	}
	t.Run("no request inputs", func(t *testing.T) {
		dir := t.TempDir()
		summaryPath, events := filepath.Join(dir, "summary.json"), filepath.Join(dir, "events")
		said, code := runLegionSimFailing(t, binary, baseArgs("simulated_historical", "historical", "historical", summaryPath, events)...)
		if code == 0 || !strings.Contains(said, "incomplete") {
			t.Fatalf("`capacity run` without request inputs exited %d saying\n%s", code, said)
		}
		for _, flag := range []string{"--traces", "--trace-bindings", "--trace-reference", "--background", "--limits", "--request-input-out"} {
			if !strings.Contains(said, flag) {
				t.Errorf("refusal did not name missing input %s:\n%s", flag, said)
			}
		}
		if streams, _ := filepath.Glob(filepath.Join(events, "*.jsonl")); len(streams) != 0 {
			t.Errorf("wrote streams %v without request inputs", streams)
		}
		if reports, _ := filepath.Glob(filepath.Join(events, "*.report.json")); len(reports) != 0 {
			t.Errorf("wrote stream reports %v without request inputs", reports)
		}
		if _, err := os.Stat(summaryPath); !os.IsNotExist(err) {
			t.Errorf("wrote summary %s without request inputs", summaryPath)
		}
	})
	t.Run("report without events-dir", func(t *testing.T) {
		summaryPath := filepath.Join(t.TempDir(), "summary.json")
		said, code := runLegionSimFailing(t, binary, baseArgs("recorded_schedule", "historical", "historical", summaryPath, "")...)
		if code != 2 || !strings.Contains(said, "--report and --events-dir are given together") {
			t.Errorf("`capacity run --report` without --events-dir exited %d saying\n%s", code, said)
		}
		if _, err := os.Stat(summaryPath); !os.IsNotExist(err) {
			t.Errorf("`capacity run` wrote %s on a usage error", summaryPath)
		}
	})
}

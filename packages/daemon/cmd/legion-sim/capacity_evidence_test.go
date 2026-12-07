package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/jobs"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// addRecordedProofs is controlled, hand-worked evidence, not a claim about a GitHub run. The
// workflow always selects check. A display-name-only change changes its blob, not that selection.
// Two tips sharing the first blob prove content; the two distinct blobs prove the same selection.
func addRecordedProofs(in *capacity.Inputs) map[int64]*selection.Proof {
	const workflow = ".github/workflows/proven.yaml"
	content := "on: [pull_request, pull_request_target]\njobs:\n  check:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo check\n"
	contents := []string{content, "name: The same check\n" + content}
	fingerprint := sha256.Sum256([]byte("status run\njob \"check\"\n"))
	proofs := map[int64]*selection.Proof{}
	r := in.Repositories[streamTestRepo]
	facts := in.Selection[streamTestRepo]
	for i, status := range []string{selection.ContentProven, selection.SelectionDetermined} {
		id := int64(82001 + i)
		event := "pull_request"
		kind, opensBy := selection.BoundMergeRef, selection.OpensAtHeadPush
		if i == 1 {
			event, kind, opensBy = "pull_request_target", selection.BoundDefaultBranch, selection.OpensAtEvent
		}
		created := in.From.Add(time.Duration(20+i*10) * time.Minute)
		opens := created.Add(-time.Minute)
		tips := []string{strings.Repeat("1", 40), strings.Repeat("2", 40)}
		head := strings.Repeat("3", 40)
		proof := &selection.Proof{Status: status, Controlled: true, SameSelection: true,
			Bound: selection.Bound{Kind: kind, Branch: "main", Head: head, Opens: opens, OpensBy: opensBy, Closes: created,
				Tips: []selection.Tip{{Commit: tips[0], At: opens.Add(-time.Second)}, {Commit: tips[1], At: opens.Add(30 * time.Second)}}}}
		for n, tip := range tips {
			blob := gitBlobSHA(contents[0])
			if i == 1 {
				blob = gitBlobSHA(contents[n])
			}
			sum := sha256.Sum256([]byte(workflow + " " + blob + "\n"))
			digest := hex.EncodeToString(sum[:])
			proof.Candidates = append(proof.Candidates, selection.Candidate{Tip: tip, Tree: strings.Repeat(strconv.Itoa(4+n), 40), InputSet: digest})
			if i == 0 && n == 1 {
				proof.InputSets[0].Tips = append(proof.InputSets[0].Tips, tip)
			} else {
				proof.InputSets = append(proof.InputSets, selection.InputSet{Digest: digest,
					Inputs: []selection.InputBlob{{Path: workflow, Blob: blob}}, Tips: []string{tip},
					Selection: hex.EncodeToString(fingerprint[:]), Starts: true, Jobs: []string{"check"}})
			}
		}
		r.Runs = append(r.Runs, raw.Run{ID: id, Name: "Proven", Path: workflow, Event: event, HeadSHA: head,
			HeadBranch: "feature", PullRequests: []int{101}, Attempt: 1, Status: "completed", Conclusion: "success",
			Created: created, Started: created, Updated: created.Add(time.Minute)})
		facts.Provenance = append(facts.Provenance, selection.Provenance{Repository: streamTestRepo, Run: id, Attempt: 1,
			Workflow: workflow, Event: event, PullRequest: 101, Status: status, Proof: proof})
		// This explicit model workload is a different identity from every candidate and source
		// head. The historical selection document supplies no jobs at it, so those jobs stay
		// incomplete; the created simulated run still keeps this exact commit and its source proof.
		facts.SimulatedWorkloads[selection.HistoricalKey(id)] = selection.Workload{Mode: selection.ModeSimulatedHistorical,
			Commit: streamTestCommit, RevisionStatus: selection.Exact, Provenance: selection.SourceSimulated, Status: selection.StatusRun}
		proofs[id] = proof
	}
	return proofs
}

func requireStreamJSON(t *testing.T, got, want any) {
	t.Helper()
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var expected any
	if err := dec.Decode(&expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("stream value = %#v; want %#v", got, expected)
	}
}

func testRecordedWorkflowEvidence(t *testing.T) {
	var proofs map[int64]*selection.Proof
	fix := buildStreamFixture(t, func(in *capacity.Inputs) {
		proofs = addRecordedProofs(in)
		// A merge-group head is not the workflow revision proven by the input. Reading it
		// instead would invent the exact revision this regression is meant to catch.
		in.Repositories[streamTestRepo].Runs[0].HeadSHA = strings.Repeat("9", 40)
	})
	course := fixtureRequiredCheckCourse(t)
	for _, mode := range []string{"recorded_schedule", "simulated_historical"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			var out bytes.Buffer
			if err := fix.flags(mode, "1", "fitted", dir, filepath.Join(t.TempDir(), "requests.json")).play(&out, course); err != nil {
				t.Fatalf("%s stream failed: %v\n%s", mode, err, out.String())
			}
			files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
			if err != nil || len(files) != 1 {
				t.Fatalf("streams = %v, error = %v", files, err)
			}
			_, records := readStreamLines(t, files[0])
			seen := map[string]int{}
			for _, record := range records {
				payload := record["payload"].(map[string]any)
				source, _ := payload["source_run_id"].(string)
				if source == "" {
					continue
				}
				if record["kind"] == "attempt_started" {
					requireStreamJSON(t, payload["source_run_attempt"], 1)
					requireStreamJSON(t, payload["source_attempt"], map[string]any{"run_id": source, "run_attempt": 1})
				}
				if record["kind"] == "job_started" {
					if payload["source_job_id"] == nil || payload["pool_id"] != "cybermonklabs-standard-hosted" {
						t.Errorf("job source or recorded pool missing: %+v", payload)
					}
					if payload["job_instance_id"] == payload["source_job_id"] {
						t.Errorf("source job identity replaced with instance identity: %+v", payload)
					}
				}
				if record["kind"] != "workflow_created" {
					continue
				}
				seen[source]++
				if payload["workflow_run_id"] == source {
					t.Errorf("source run identity replaced with instance identity: %+v", payload)
				}
				template := payload["source_run_template"].(map[string]any)
				requireStreamJSON(t, template["run_id"], source)
				requireStreamJSON(t, template["run_attempt"], 1)
				id, _ := strconv.ParseInt(source, 10, 64)
				if proof := proofs[id]; proof != nil {
					requireStreamJSON(t, template["revision"], proof)
					requireStreamJSON(t, template["revision_status"], proof.Status)
					if mode == "recorded_schedule" {
						requireStreamJSON(t, payload["workflow_revision"], proof)
						requireStreamJSON(t, payload["revision_status"], proof.Status)
						requireStreamJSON(t, record["provenance"], sim.ProvenanceRecorded)
					} else {
						requireStreamJSON(t, payload["workflow_revision"], streamTestCommit)
						requireStreamJSON(t, payload["revision_status"], selection.Exact)
						requireStreamJSON(t, record["provenance"], sim.ProvenanceSimulated)
					}
				} else {
					requireStreamJSON(t, payload["workflow_revision"], streamTestCommit)
					requireStreamJSON(t, payload["revision_status"], selection.Exact)
				}
			}
			for _, source := range []string{"81001", "81002", "82001", "82002"} {
				if seen[source] == 0 {
					t.Errorf("no emitted workflow for source run %s (seen %v)", source, seen)
				}
			}
		})
	}
	t.Run("mismatched proof status refuses the stream", func(t *testing.T) {
		bad := buildStreamFixture(t, func(in *capacity.Inputs) {
			proofs := addRecordedProofs(in)
			proofs[82001].Status = selection.SelectionDetermined
		})
		dir := t.TempDir()
		var out bytes.Buffer
		err := bad.flags("recorded_schedule", "1", "fitted", dir, filepath.Join(t.TempDir(), "requests.json")).play(&out, course)
		if err == nil || !strings.Contains(err.Error(), "workflow_revision") {
			t.Fatalf("mismatched revision/proof status: error = %v\n%s", err, out.String())
		}
		if files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl")); len(files) != 0 {
			t.Errorf("mismatched proof wrote streams %v", files)
		}
	})
}

func streamBackgroundFixture(t *testing.T, base streamFixturePaths, event capacity.ObservedEvent) streamFixturePaths {
	t.Helper()
	dir := t.TempDir()
	data, err := os.ReadFile(base.background)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	caller := doc["callers"].([]any)[0].(map[string]any)
	caller["observed_events"] = []capacity.ObservedEvent{event}
	base.background = filepath.Join(dir, "background.json")
	data, err = json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base.background, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	in, digest, err := capacity.ReadInputs(base.capacityInput, "")
	if err != nil {
		t.Fatal(err)
	}
	bg, bgDigest, err := capacity.ReadBackgroundManifest(base.background)
	if err != nil {
		t.Fatal(err)
	}
	traces, err := readTraceSet(in, base.traces, base.traceBindings, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := capacity.BuildRunnerPolicy(in, digest, &bgDigest, selection.WorkloadHistorical, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	cancel, err := capacity.BuildCancellationPolicy(in, digest, capacity.PolicyInputs{Background: &bg, BackgroundDigest: &bgDigest, Traces: &traces}, selection.WorkloadHistorical, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	base.runnerPolicy, base.cancelPolicy = filepath.Join(dir, "runner.json"), filepath.Join(dir, "cancel.json")
	if _, _, err := capacity.WriteRunnerPolicy(base.runnerPolicy, runner); err != nil {
		t.Fatal(err)
	}
	if _, _, err := capacity.WriteCancellationPolicy(base.cancelPolicy, cancel); err != nil {
		t.Fatal(err)
	}
	return base
}

func testBackgroundChargeEvidence(t *testing.T) {
	base := buildStreamFixture(t)
	at := time.Date(2026, 12, 6, 10, 3, 30, 0, time.UTC)
	for _, row := range []struct {
		name, class          string
		raw, free, charged   int64
		units, bound, points *int64
	}{
		{"free", capacity.ChargeFree, 3, 3, 0, nil, nil, nil},
		{"REST", capacity.ChargeChargedREST, 3, 0, 3, new(int64(3)), nil, nil},
		{"GraphQL", capacity.ChargeChargedGraphQL, 1, 0, 1, new(int64(20)), nil, new(int64(20))},
		{"bounded REST charge", capacity.ChargeChargedREST, 2, 0, 2, nil, new(int64(8)), nil},
		{"bounded GraphQL charge", capacity.ChargeChargedGraphQL, 2, 0, 2, nil, new(int64(30)), nil},
		{"unknown", capacity.ChargeUnknown, 1, 0, 0, nil, nil, nil},
		{"bounded unknown", capacity.ChargeUnknown, 2, 0, 0, nil, new(int64(8)), nil},
		{"unproven REST charge", capacity.ChargeChargedREST, 2, 0, 0, nil, nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			fix := streamBackgroundFixture(t, base, capacity.ObservedEvent{At: at, ChargeClass: row.class, RequestCount: row.raw,
				ChargedUnits: row.units, ChargeUpperBound: row.bound, ContentCreation: new(false)})
			for _, mode := range []string{"simulated_historical", "recorded_schedule"} {
				t.Run(mode, func(t *testing.T) {
					dir := t.TempDir()
					var out bytes.Buffer
					if err := fix.flags(mode, "1", "fitted", dir, filepath.Join(t.TempDir(), "requests.json")).play(&out, fixtureRequiredCheckCourse(t)); err != nil {
						t.Fatalf("background stream: %v\n%s", err, out.String())
					}
					files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
					if len(files) != 1 {
						t.Fatalf("streams = %v", files)
					}
					_, records := readStreamLines(t, files[0])
					count := 0
					for _, record := range records {
						if record["kind"] != "background_api_activity" {
							continue
						}
						count++
						p := record["payload"].(map[string]any)
						for name, want := range map[string]any{"raw_count": row.raw, "free_count": row.free, "charged_count": row.charged,
							"graphql_points": row.points, "charge_bound": row.bound, "content_creation": false} {
							requireStreamJSON(t, p[name], want)
						}
					}
					if count != 1 {
						t.Errorf("emitted %d background events; want 1", count)
					}
				})
			}
		})
	}
	t.Run("unrepresentable REST units remain incomplete", func(t *testing.T) {
		fix := streamBackgroundFixture(t, base, capacity.ObservedEvent{At: at, ChargeClass: capacity.ChargeChargedREST,
			RequestCount: 1, ChargedUnits: new(int64(20)), ContentCreation: new(false)})
		dir := t.TempDir()
		f := fix.flags("simulated_historical", "1", "fitted", dir, filepath.Join(t.TempDir(), "requests.json"))
		var out bytes.Buffer
		err := f.play(&out, fixtureRequiredCheckCourse(t))
		if err == nil || !strings.Contains(err.Error(), "charged_units") || !strings.Contains(out.String(), "incomplete") {
			t.Fatalf("unrepresentable units: error = %v\n%s", err, out.String())
		}
		if files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl")); len(files) != 0 {
			t.Errorf("unrepresentable REST units wrote streams %v", files)
		}
		inputs, err := f.read(sim.ModeSimulatedHistorical, capacity.PurposeCapacity)
		if err != nil {
			t.Fatal(err)
		}
		inputs.course = fixtureRequiredCheckCourse(t)
		log := &sim.EventLog{}
		played := jobs.NewPlayed(nil)
		if _, _, err := inputs.runOnce(1, sim.CopyScenarioFitted, played, log, played); err != nil {
			t.Fatal(err)
		}
		for _, event := range log.Events {
			if event.Kind == sim.EventBackgroundAPIActivity {
				b := event.Background
				if b.ChargedUnits == nil || *b.ChargedUnits != 20 || b.RawCount != 1 || b.ChargedCount != 1 {
					t.Errorf("internal event lost REST units or changed request counts: %+v", b)
				}
				return
			}
		}
		t.Fatalf("no background event in %d emitted records", len(log.Events))
	})
}

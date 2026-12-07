package main

//ci:reads packages/daemon/internal/sim/raw/testdata/captured/github/jobs-legion-47635913693.json captured ci.yaml hold job pages are served byte-for-byte to the real collector
//ci:reads packages/daemon/internal/sim/raw/testdata/captured/github/jobs-large-hold-47679617585.json captured large-pr-lanes hold job pages are served byte-for-byte to the real collector

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type heldSource struct {
	run, job, file, workflow, step string
	duration, wait                 int64
}

var heldSources = []heldSource{
	{"47635913693", "146055700627", "jobs-legion-47635913693.json", ".github/workflows/ci.yaml", "Hold a failing verdict until this group is the front of the queue", 311e9, 304e9},
	{"47679617585", "146177368442", "jobs-large-hold-47679617585.json", ".github/workflows/large-pr-lanes.yaml", "Wait for the approval-time run's verdict and conclude as it did", 5307e9, 5300e9},
}

func holdCollection(t *testing.T, f *fixture) (map[string][][]byte, string) {
	t.Helper()
	routes := map[string][][]byte{}
	jobs := []any{}
	for i, s := range heldSources {
		body, err := os.ReadFile(filepath.Join("../../internal/sim/raw/testdata/captured/github", s.file))
		if err != nil {
			t.Fatal(err)
		}
		pages := bytes.Split(bytes.TrimSpace(body), []byte{'\n'})
		base := "/repos/cybermonklabs/legion/actions/runs/" + s.run
		routes[base+"/jobs"] = pages
		// The run wrapper is controlled test metadata, not a captured physical revision claim.
		// Its complete jobs pages and every job/step time remain the original captured bytes.
		id, _ := strconv.ParseInt(s.run, 10, 64)
		run := object{"id": id, "name": "controlled hold inventory source", "event": "pull_request", "path": s.workflow, "head_branch": "controlled", "head_sha": strings.Repeat("a", 40), "status": "completed", "conclusion": "failure", "run_attempt": 1, "created_at": "2026-12-06T10:00:00Z", "run_started_at": "2026-12-06T10:00:00Z", "updated_at": "2026-12-06T20:00:00Z", "pull_requests": []any{}, "referenced_workflows": []any{}}
		b, _ := json.Marshal(run)
		routes[base] = [][]byte{b}
		jobs = append(jobs, object{"trace_id": "controlled-hold-source-" + strconv.Itoa(i), "repository": "cybermonklabs/legion", "workflow_path": s.workflow, "event_name": "pull_request", "job_key": "ci-ok", "matrix": object{}, "source_run_id": s.run, "source_run_attempt": 1, "source_job_instance_id": "44444444-4444-4444-8444-44444444444" + strconv.Itoa(i), "job_duration_ns": s.duration, "selection_rule": "unbounded", "requests": []any{}})
	}
	name := "hold-inventory-traces.json"
	f.put(name, object{"schema_version": 1, "producer_revision": "controlled hold collection", "source_digest": "sha256:" + strings.Repeat("a", 64), "jobs": jobs})
	return routes, f.path(name)
}

// holdFixture is a reader-only queue control over the freshly collected raw directory raw, whose
// captured hold job source names.
func holdFixture(t *testing.T, raw string) *fixture {
	f := queueOnly(t)
	os.RemoveAll(f.path("raw"))
	if err := os.CopyFS(f.path("raw"), os.DirFS(raw)); err != nil {
		t.Fatal(err)
	}
	return f
}

// heldInstance adds one instance of the hold job key on source's recorded job: it starts at 130 s,
// waits for its hold from 132 s to 142 s where wait is true, and ends at end, or stays open and
// holding its slot past the boundary, where its end falls after the collected span: no carry-out
// job_ended is invented.
func heldInstance(f *fixture, source heldSource, n int, wait bool, end int64) {
	id, slot := "controlled-hold-job-"+strconv.Itoa(n), "controlled-hold-slot-"+strconv.Itoa(n)
	reason := source.workflow + "#ci-ok#" + source.step
	identity := object{"job_instance_id": id, "workflow_attempt_id": nil, "job_key": "ci-ok", "matrix": []any{}, "dependency_ids": []any{}, "required_runner_class": "ubuntu-24.04", "source_job_id": source.job, "source_run_id": source.run, "source_run_attempt": 1}
	start := object{"job_instance_id": id, "runner_slot_id": slot, "pool_id": "cybermonklabs-standard-hosted", "repository": "cybermonklabs/legion", "ready_at_ns": "130000000000", "started_at_ns": "130000000000", "source_job_id": source.job, "source_run_id": source.run, "source_run_attempt": 1}
	f.events = append(f.events, f.newEvent("job_ready", 130e9, identity), f.newEvent("job_started", 130e9, start))
	if wait {
		f.events = append(f.events, f.newEvent("job_wait_changed", 132e9, object{"job_instance_id": id, "wait_reason": reason, "controlling_state": "behind_front", "transition_at_ns": "132000000000"}),
			f.newEvent("job_wait_changed", 142e9, object{"job_instance_id": id, "wait_reason": reason, "controlling_state": "at_front", "transition_at_ns": "142000000000"}))
	}
	if end <= 3600e9 {
		f.events = append(f.events, f.newEvent("job_ended", end, object{"job_instance_id": id, "effective_end_ns": strconv.FormatInt(end, 10), "outcome": "failure", "slot_released": true, "outcome_fit": "controlled raw intrinsic source", "cancel_class": nil, "flake_ids": []any{}, "source_job_id": source.job, "source_run_id": source.run, "source_run_attempt": 1}))
		return
	}
	f.open = append(f.open, object{"job_instance_id": id, "state": "running", "pool_id": "cybermonklabs-standard-hosted", "runner_slot_id": slot, "until_ns": strconv.FormatInt(end, 10), "remaining_ns": strconv.FormatInt(end-3600e9, 10)})
}

// heldEnd is the end of an instance that waits 10 s and runs its source job's recorded time less
// the recorded hold span: its intrinsic time.
func heldEnd(source heldSource) int64 { return 130e9 + (source.duration - source.wait) + 10e9 }

func testHoldAcceptance(t *testing.T, raw string) {
	for _, source := range heldSources {
		t.Run(source.workflow+" hold at the source time less the hold span plus its modeled wait", func(t *testing.T) {
			f := holdFixture(t, raw)
			heldInstance(f, source, 0, true, heldEnd(source))
			f.closeOpen()
			f.accepts()
		})
	}
}

func testHoldRefusals(t *testing.T, raw string) {
	for _, source := range heldSources {
		t.Run(source.workflow+" duplicated historical wait", func(t *testing.T) {
			f := holdFixture(t, raw)
			heldInstance(f, source, 0, true, 130e9+source.duration+10e9)
			f.closeOpen()
			f.refuses("duplicated historical wait")
		})
		t.Run(source.workflow+" known wait step run at the whole recorded time with no wait", func(t *testing.T) {
			f := holdFixture(t, raw)
			heldInstance(f, source, 0, true, heldEnd(source))
			heldInstance(f, source, 1, false, 130e9+source.duration)
			f.closeOpen()
			f.refuses("historical wait: instance controlled-hold-job-1")
		})
	}
}

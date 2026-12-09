package main

//ci:reads packages/daemon/cmd/legion-sim-events/testdata/writer/raw-collected/capacity/cybermonklabs__legion/traced-jobs/47635913693.jsonl holdFixture reads the committed ci.yaml hold job pages through collectedRaw and collect
//ci:reads packages/daemon/cmd/legion-sim-events/testdata/writer/raw-collected/capacity/cybermonklabs__legion/traced-jobs/47679617585.jsonl holdFixture reads the committed large-pr-lanes hold job pages through collectedRaw and collect

import (
	"os"
	"strconv"
	"testing"
)

type heldSource struct {
	run, job, workflow, step string
	duration, wait           int64
}

var heldSources = []heldSource{
	{"47635913693", "146055700627", ".github/workflows/ci.yaml", "Hold a failing verdict until this group is the front of the queue", 311e9, 304e9},
	{"47679617585", "146177368442", ".github/workflows/large-pr-lanes.yaml", "Wait for the approval-time run's verdict and conclude as it did", 5307e9, 5300e9},
}

// holdFixture is a reader-only queue control over the committed collector output raw, whose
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

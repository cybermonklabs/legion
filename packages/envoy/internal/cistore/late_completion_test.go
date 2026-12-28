package cistore

import (
	"encoding/json"
	"fmt"
	"testing"
)

// A completion of attempt 1 of a GitHub Actions suite that is folded after attempt 2 became known
// is stamped with attempt 2 (Suite.CompletedAttempt). Attempt 2's start is unknown, or in the same
// second as that completion, so no time tells the two attempts apart. Where attempt 2 has one more
// job than attempt 1, its two runs carried over from attempt 1 fill attempt 1's run count, and its
// new job is red or still running with its run missing, the head is not published settled. Where
// attempt 2 has as many jobs as attempt 1 and one of them has no run, the head is held as before.
// Each row first checks that the completion was stamped 2, then runs the summarizer's own pass.
func TestALateCompletionOfAttemptOneSettlesNoHeadOfAttemptTwo(t *testing.T) {
	t.Parallel()
	const (
		suite          = "23101"
		started, ended = "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"
		completed      = "2026-11-19T15:36:00Z"
	)
	rows := []struct {
		name    string
		count   int
		jobs    []uint64
		carried map[uint64]string
		held    heldReason
	}{
		{"one more job, two runs carried over, the new job red and its run missing", 2, []uint64{201, 203}, map[uint64]string{201: "build", 202: "lint"}, ""},
		{"one more job, two runs carried over, the new job running and its run missing", 2, []uint64{201, 203}, map[uint64]string{201: "build", 202: "lint"}, ""},
		{"as many jobs as attempt 1, one run carried over, the other job's run missing", 2, []uint64{201, 203}, map[uint64]string{201: "build"}, heldSuiteShort},
		{"no run count, one more job, two runs carried over, the new job red and its run missing", 0, []uint64{201, 203}, map[uint64]string{201: "build", 202: "lint"}, ""},
		{"no run count, as many jobs as attempt 1, one run carried over, the other job's run missing", 0, []uint64{201, 203}, map[uint64]string{201: "build"}, ""},
	}
	for i, row := range rows {
		for j, start := range []string{"unknown", "same second"} {
			t.Run(fmt.Sprintf("%s/start %s", row.name, start), func(t *testing.T) {
				t.Parallel()
				r, h := newMissedRig(t), missedHead(4000+10*i+j)
				r.record(actionsRun(h, "build", 101, suite, started, ended), actionsRun(h, "lint", 102, suite, started, ended))
				for _, job := range row.jobs {
					r.job(h, job, 2)
				}
				if start == "same second" {
					r.attempt(h, suite, 2, completed)
				}
				for _, id := range []uint64{201, 202} {
					if name, carried := row.carried[id]; carried {
						r.listing(2, actionsRun(h, name, id, suite, started, ended))
					}
				}
				if before := r.settle(h); before != 0 {
					t.Fatalf("published %d settlements before attempt 1's completion came, want none", before)
				}
				r.answer(completedSuite(h, suite, row.count, completed))
				if stamp := getState(t, r.store, h.owner, h.repo, h.number, h.sha).Suites[suite].CompletedAttempt; stamp != 2 {
					t.Fatalf("attempt 1's late completion was stamped attempt %d, want 2: the row does not reach its state", stamp)
				}
				if got := r.settle(h); got != 0 {
					var sum Summary
					if err := json.Unmarshal([]byte(r.pub.last().Payload), &sum); err != nil {
						t.Fatalf("decode the settlement: %v", err)
					}
					t.Fatalf("published %d settlements once attempt 1's completion came, want none: %d passed, %d failed", got, sum.Passed.Count, sum.Failed.Count)
				}
				r.fake.Advance(heldBound)
				runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
				for _, line := range r.heldLines() {
					if line["sha"] == h.sha {
						t.Logf("held: %v", line["held"])
					}
				}
				if row.held != "" {
					r.wantHeld(h, row.held)
				}
			})
		}
	}
}

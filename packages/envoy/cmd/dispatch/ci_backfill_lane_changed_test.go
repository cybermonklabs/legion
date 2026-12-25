package main

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A run whose lane changes under it publishes nothing more, so no answer it reads after the change
// lands under the new activation without the hold that keeps the head to a later run. After
// activation 3, S is an open head with no row. A full run begins on activation 3; as it asks GitHub
// for S's check runs, the lane is suspended (generation 4) and activated again (generation 5), and
// GitHub then answers S's check run and suite, made after activation 5, while S's status list
// answers GitHub's rate limit. The run publishes no answer of S, exits 1, records the full backfill
// of neither activation, and its last line ends `full backfill of activation 3 not recorded: the CI
// lane changed under the run`; under activation 5, S reads with no row. A full run of activation 5
// then reads S, its status list among it, covers it, records activation 5's full backfill, and S
// reads whole with its status.
//
// Mutant (fails): the hold before S's first answer written for the activation the run began on,
// whatever the lane's latest control (the run publishes S's run and suite, which read S whole under
// activation 5, so the next run skips it and records the completion with S's statuses never read).
func TestALaneChangedUnderARunStopsTheRunBeforeItsNextAnswer(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.suspend(2, "changed-suspend")
	rig.activate(3, "changed-activate")
	rig.moveLaneControl(3, 3*time.Hour)
	made := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	s := backfillSHA(1)
	rig.openPR(1, s)
	answering := func() *fakeHead {
		return &fakeHead{
			runs:     []map[string]any{fakeRunAt(301, 31, s, "build", otherCIApp, made, made.Add(time.Minute))},
			suites:   []map[string]any{fakeSuiteAt(31, s, 1, otherCIApp, made)},
			statuses: []map[string]any{fakeStatusAt(3001, "ci/s", "success", made.Add(2*time.Minute), "s-ci[bot]", 7)},
		}
	}
	limited := answering()
	limited.failList, limited.failStatus = "statuses", http.StatusForbidden
	rig.github.head(s, limited)
	completed := func(generation int) bool {
		t.Helper()
		var recorded bool
		if err := rig.db.Pool.QueryRow(t.Context(), `select backfill_completed_at is not null from ci_lane_controls where generation = $1`,
			generation).Scan(&recorded); err != nil {
			t.Fatalf("read the backfill completion of activation %d: %v", generation, err)
		}
		return recorded
	}
	args := []string{"--steady-hour", "acme=5400"}

	reached, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	rig.github.mu.Lock()
	rig.github.onRequest = func(request backfillRequest) {
		if strings.HasSuffix(request.path, "/"+s+"/check-runs") {
			once.Do(func() {
				close(reached)
				<-resume
			})
		}
	}
	rig.github.mu.Unlock()
	type ended struct {
		code int
		out  string
	}
	done := make(chan ended, 1)
	go func() {
		var buffer bytes.Buffer
		code := runCIBackfill(t.Context(), args, envGetter(rig.env), &buffer, &buffer, rig.clock, rig.network)
		done <- ended{code: code, out: buffer.String()}
	}()
	testwait.Receive(t, "the run to ask GitHub for S's check runs", reached)
	rig.suspend(4, "changed-under-suspend")
	rig.activate(5, "changed-under-activate")
	if a5 := rig.moveLaneControl(5, 2*time.Hour); !made.After(a5.Add(5 * time.Minute)) {
		t.Fatalf("S's facts, made at %s, are not more than 5 minutes after activation 5's time %s", made, a5)
	}
	close(resume)
	first := testwait.Receive(t, "the first run to end", done)
	t.Logf("the first run:\n%s", first.out)
	if first.code != 1 {
		t.Errorf("the first run exited %d, want 1: the lane changed under it", first.code)
	}
	line := lastLine(t, first.out)
	if want := "full backfill of activation 3 not recorded: the CI lane changed under the run"; line.completion != want {
		t.Errorf("the first run's last line ends %q, want %q", line.completion, want)
	}
	if line.published != 0 {
		t.Errorf("the first run's last line counts %d objects published, want 0: it read S's answers after the lane changed", line.published)
	}
	if rows := rig.deliveries(); rows["check_run:301"] != "" || rows["check_suite:31"] != "" {
		t.Errorf("after the first run the record holds S's run or suite (%v), want neither", rows)
	}
	if rig.known(s) || rig.whole(s) {
		t.Errorf("after the first run S is known %t and whole %t under activation 5 with gaps %+v, want neither",
			rig.known(s), rig.whole(s), rig.record(s).Missing)
	}
	if completed(3) || completed(5) {
		t.Errorf("after the first run activation 3 records a completed full backfill %t and activation 5 %t, want neither",
			completed(3), completed(5))
	}

	rig.exec(`delete from github_rate_limits`)
	rig.github.mu.Lock()
	rig.github.onRequest = nil
	rig.github.mu.Unlock()
	rig.github.head(s, answering())
	rig.clock.Advance(time.Hour)
	seen := len(rig.github.seen())
	code, out := rig.run(args...)
	t.Logf("the second run:\n%s", out)
	if code != 0 {
		t.Fatalf("the second run exited %d, want 0", code)
	}
	if got := statusPages(rig.github.seen()[seen:], s); fmt.Sprint(got) != "[1]" {
		t.Errorf("the second run read pages %v of S's status list, want [1]: no run had read it", got)
	}
	if want := "full backfill of activation 5 recorded"; lastLine(t, out).completion != want {
		t.Errorf("the second run's last line ends %q, want %q", lastLine(t, out).completion, want)
	}
	if !completed(5) {
		t.Errorf("after the second run activation 5 records no completed full backfill")
	}
	if got := rig.record(s); !got.Known || !got.Whole() {
		t.Errorf("after the second run S is known %t with gaps %+v, want whole", got.Known, got.Missing)
	}
	if got := rig.heldStatus(s, "ci/s"); got != (heldStatus{state: "success", held: true}) {
		t.Errorf("after the second run S's ci/s is held as %+v, want success", got)
	}
}

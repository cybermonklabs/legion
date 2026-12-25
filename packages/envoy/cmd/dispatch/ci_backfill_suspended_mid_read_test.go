package main

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A suspension applied while a run reads a head, after the head's first answer, fences the rest
// of the read: no further answer of the head and no cover of it reaches the record. After
// activation 3, S is an open head with no row; GitHub holds one check run of S, its suite and one
// status, each made after the activation. A full run publishes S's check run; as it then asks for
// S's check suites, the lane is suspended (generation 4). The CI intake applies the check run, but
// neither S's suite nor its cover; the run records no completion, exits 1 with `not recorded: the
// CI lane changed under the run`, and S reads not whole.
//
// Mutants (each fails): the lane read only before a head's first answer (the run publishes S's
// suite, status and cover after the suspension); a cover recorded while its activation is the
// latest activation but not the latest control (S's cover is recorded under the suspension); a
// cold-start answer applied whatever the lane's latest control (S's suite is applied).
func TestASuspensionDuringAHeadsReadFencesTheRestOfIt(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.suspend(2, "mid-read-suspend")
	rig.activate(3, "mid-read-activate")
	activation := rig.moveLaneControl(3, time.Hour)
	after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
	s := backfillSHA(1)
	rig.openPR(1, s)
	rig.github.head(s, &fakeHead{
		runs:     []map[string]any{fakeRunAt(301, 31, s, "build", otherCIApp, after(10*time.Minute), after(11*time.Minute))},
		suites:   []map[string]any{fakeSuiteAt(31, s, 1, otherCIApp, after(10*time.Minute))},
		statuses: []map[string]any{fakeStatusAt(3001, "ci/s", "success", after(12*time.Minute), "s-ci[bot]", 7)},
	})
	reached, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	rig.github.mu.Lock()
	rig.github.onRequest = func(request backfillRequest) {
		if strings.HasSuffix(request.path, "/"+s+"/check-suites") {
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
		code := runCIBackfill(t.Context(), []string{"--steady-hour", "acme=5400"}, envGetter(rig.env), &buffer, &buffer, rig.clock, rig.network)
		done <- ended{code: code, out: buffer.String()}
	}()
	testwait.Receive(t, "the run to ask GitHub for S's check suites", reached)
	testwait.Until(t, "the CI intake to apply S's check run, the run's first answer", func() (string, bool) {
		rows := rig.deliveries()
		return rows["check_run:301"], rows["check_run:301"] != ""
	})
	rig.suspend(4, "mid-read-suspended")
	close(resume)
	run := testwait.Receive(t, "the run to end", done)
	t.Logf("the run:\n%s", run.out)
	if run.code != 1 {
		t.Errorf("the run exited %d, want 1: the lane was suspended during its read", run.code)
	}
	if want := "full backfill of activation 3 not recorded: the CI lane changed under the run"; lastLine(t, run.out).completion != want {
		t.Errorf("the run's last line ends %q, want %q", lastLine(t, run.out).completion, want)
	}
	if rows := rig.deliveries(); rows["check_suite:31"] != "" || rows["status:"+s+":ci/s"] != "" {
		t.Errorf("after the suspension the record holds S's suite or status (%v), want neither", rows)
	}
	var covers int
	if err := rig.db.Pool.QueryRow(t.Context(), `select count(*) from ci_lane_covers where head_sha = $1`, s).Scan(&covers); err != nil {
		t.Fatalf("read S's covers: %v", err)
	}
	if covers != 0 {
		t.Errorf("the CI intake recorded %d covers of S, want none: the lane was suspended before the cover", covers)
	}
	var completed bool
	if err := rig.db.Pool.QueryRow(t.Context(), `select backfill_completed_at is not null from ci_lane_controls where generation = 3`).
		Scan(&completed); err != nil {
		t.Fatalf("read the backfill completion of activation 3: %v", err)
	}
	if completed {
		t.Errorf("activation 3 records a completed full backfill, though the lane was suspended during the run")
	}
	if rig.whole(s) {
		t.Errorf("after the run S reads whole, want not whole")
	}
}

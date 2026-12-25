package main

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A run whose last answer the CI intake drops, because the lane changed after the run's last
// check and before the intake reached the answer, reports the lane change. After activation 3, C is
// an open head whose record holds ci/x, last stored before a recorded lane gap, so it reads
// incomplete; GitHub holds C's newer ci/x. A --statuses-only run checks the lane and publishes
// C's ci/x, which the CI intake takes up while another transaction holds C's ci/x row; then a
// suspension is recorded (generation 4), and the row is let go. The intake acknowledges the answer
// and applies nothing of it, so ci/x stays as it was; the run waits for the intake, reads the lane
// again, exits 1, and its last line ends `full backfill of activation 3 not recorded: the CI lane
// changed under the run`.
//
// Mutants (each fails): no read of the lane after the wait for the intake (the run exits 0 and its
// last line says a --statuses-only run records none); a cold-start answer applied whatever the
// lane's latest control (ci/x takes the answer's success).
func TestARunWhoseLastAnswerTheLaneChangeDroppedReportsTheChange(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.suspend(2, "after-publish-suspend")
	rig.activate(3, "after-publish-activate")
	activation := rig.moveLaneControl(3, time.Hour)
	after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
	c := backfillSHA(1)
	rig.openPR(1, c)
	now := time.Now().UTC()
	rig.exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at,
			first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, 'ci/x', 4001, 'pending', $3, $4, $4, $4, 1, 1, 'seeded-ci/x')`,
		backfillRepo, c, after(20*time.Minute), now.Add(-2*time.Hour))
	rig.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
		select stream_epoch, last_applied_seq + 1, last_applied_seq + 5, $1, $2 from ci_event_positions where durable = $3 and worker = 0`,
		now.Add(-90*time.Minute), now.Add(-time.Hour), bus.DispatchCICopiesPosition)
	rig.github.head(c, &fakeHead{statuses: []map[string]any{fakeStatusAt(4002, "ci/x", "success", after(30*time.Minute), "x-ci[bot]", 7)}})
	if rig.whole(c) {
		t.Fatalf("before the run C reads whole, want ci/x incomplete")
	}
	held := func() string {
		t.Helper()
		var state string
		if err := rig.db.Pool.QueryRow(t.Context(), `select coalesce(state, '') || ' ' || delivery from ci_commit_statuses
			where head_sha = $1 and context = 'ci/x'`, c).Scan(&state); err != nil {
			t.Fatalf("read C's ci/x: %v", err)
		}
		return state
	}

	holder, err := rig.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `select 1 from ci_commit_statuses where head_sha = $1 and context = 'ci/x' for update`, c); err != nil {
		t.Fatal(err)
	}
	type ended struct {
		code int
		out  string
	}
	done := make(chan ended, 1)
	go func() {
		var buffer bytes.Buffer
		code := runCIBackfill(t.Context(), []string{"--statuses-only", "--steady-hour", "acme=5400"}, envGetter(rig.env), &buffer, &buffer,
			rig.clock, rig.network)
		done <- ended{code: code, out: buffer.String()}
	}()
	testwait.Until(t, "the CI intake to take up C's ci/x answer and wait for its row", func() (string, bool) {
		var waiting int
		err := rig.db.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and pid <> pg_backend_pid()`).Scan(&waiting)
		return fmt.Sprintf("waiting=%d, err=%v", waiting, err), err == nil && waiting > 0
	})
	rig.exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		select 4, 'suspend', 'after-publish-suspended', 'd4', clock_timestamp(), stream_epoch, stream_seq + 1000,
			'lane-control:4:after-publish-suspended', '{}'
		from ci_lane_controls where generation = 3`)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	run := testwait.Receive(t, "the run to end", done)
	t.Logf("the run:\n%s", run.out)
	if run.code != 1 {
		t.Errorf("the run exited %d, want 1: the lane changed before the intake reached its answer", run.code)
	}
	if want := "full backfill of activation 3 not recorded: the CI lane changed under the run"; lastLine(t, run.out).completion != want {
		t.Errorf("the run's last line ends %q, want %q", lastLine(t, run.out).completion, want)
	}
	if got := held(); got != "pending seeded-ci/x" {
		t.Errorf("after the run C's ci/x is %q, want %q: the intake applies no answer of an activation the lane left", got, "pending seeded-ci/x")
	}
}

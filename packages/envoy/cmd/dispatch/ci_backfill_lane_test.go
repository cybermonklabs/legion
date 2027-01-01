package main

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A run, full or --statuses-only, starts only more than 10 minutes after the CI lane's latest
// activation by the database's clock: before any activation, while the lane
// is suspended, and within 10 minutes of an activation it exits 2, names why and reads nothing; 11
// minutes after the activation it runs.
func TestTheBackfillStartsOnlyMoreThanTenMinutesAfterTheActivation(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	rig.openPR(1, backfillSHA(1))
	refused := func(when, want string) {
		t.Helper()
		for _, args := range [][]string{nil, {"--statuses-only"}} {
			code, out := rig.run(args...)
			if code != 2 || !strings.Contains(out, want) {
				t.Errorf("%s, `ci-backfill %s` exited %d, want 2 naming %q:\n%s", when, strings.Join(args, " "), code, want, out)
			}
		}
		if requests := rig.github.seen(); len(requests) != 0 {
			t.Errorf("%s, the refused runs sent %d requests to GitHub, want none", when, len(requests))
		}
	}
	rig.exec(`delete from ci_lane_controls`)
	refused("before any activation", "no activation of the CI lane is recorded")
	rig.exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (1, 'activate', 'a1', 'd1', clock_timestamp() - interval '1 hour', 0, 1, 'lane-control:1:a1', '{}'),
			(2, 'suspend', 's2', 'd2', clock_timestamp() - interval '30 minutes', 0, 2, 'lane-control:2:s2', '{}')`)
	refused("while the lane is suspended", "the CI lane is suspended")
	rig.exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (3, 'activate', 'a3', 'd3', clock_timestamp() - interval '9 minutes', 0, 3, 'lane-control:3:a3', '{}')`)
	refused("9 minutes after the activation", "a run starts more than 10m0s after the activation")
	rig.exec(`update ci_lane_controls set recorded_at = clock_timestamp() - interval '11 minutes' where generation = 3`)
	if code, out := rig.run(); code == 2 {
		t.Errorf("11 minutes after the activation the run exited 2:\n%s", out)
	}
}

func TestOnlyAFullBackfillOfTheCurrentActivationPermitsCIServing(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.suspend(2, "cutover-prepare")
	rig.activate(3, "cutover-tested")
	activation := rig.moveLaneControl(3, time.Hour)
	serve := func(generation int, want int) {
		t.Helper()
		var out bytes.Buffer
		code := runCILane(t.Context(), []string{"serve", "--generation", strconv.Itoa(generation)}, envGetter(rig.env), nil, &out, &out, ciLaneHooks{}, rig.natsLog)
		if code != want || (code != 0 && !strings.Contains(out.String(), "backfill") && !strings.Contains(out.String(), "activation")) {
			t.Errorf("ci-lane serve generation %d exited %d, want %d with a reason for refusal:\n%s", generation, code, want, out.String())
		}
	}
	run := func(args ...string) {
		t.Helper()
		if code, out := rig.run(args...); code != 0 {
			t.Fatalf("ci-backfill %v exited %d: %s", args, code, out)
		}
	}
	run()
	serve(3, 2)

	rig.github.installation("acme", 7, 15000)
	head := backfillSHA(1)
	rig.openPR(1, head)
	rig.storeRunAt(head, 101, 11, "build", activation.Add(10*time.Minute))
	if !rig.whole(head) {
		t.Fatal("fixture must contain one whole open head, not empty backfill scope")
	}
	run("--statuses-only")
	serve(3, 2)
	run()
	serve(3, 0)

	rig.suspend(4, "cutover-suspended")
	rig.activate(5, "cutover-new-generation")
	serve(3, 2)
	serve(5, 2)
}

func TestTheFullRunPermitsServingOnceTheOpenHeadsAreRead(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	open, owed, newer, older, former, gone := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4), backfillSHA(5), backfillSHA(6)
	missing, refused, misnamed, contradicted := backfillSHA(7), backfillSHA(8), backfillSHA(9), backfillSHA(10)
	rig.exec(`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`)
	rig.exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('ACME-1', 'ACME', 1, 'Not done', '{"kind":"user","id":"alice"}', 'U')`)
	rig.openPR(1, open)
	rig.formerHead(1, former)
	rig.mergedPR(2, older, backfillStart.Add(-48*time.Hour))
	rig.mergedPR(3, newer, backfillStart.Add(-24*time.Hour))
	rig.mergedPR(4, owed, backfillStart.Add(-72*time.Hour))
	rig.exec(`update pull_request_heads set issue_key = 'ACME-1' where number = 4`)
	rig.mergedPR(5, gone, backfillStart.Add(-72*time.Hour))
	rig.exec(`update pull_request_heads set repo = 'gone/tools' where number = 5`)
	rig.openPR(6, missing)
	rig.github.head(missing, &fakeHead{refusal: "No commit found for SHA: " + missing})
	rig.github.head(open, &fakeHead{runs: []map[string]any{fakeCheckRun(101, 11, open, "build", "completed", "success")}})
	rig.github.onRequest = func(request backfillRequest) {
		if !strings.Contains(request.path, owed) {
			return
		}
		var recorded, applied bool
		if err := testwait.InHelper(t.Name(), "the full backfill to be recorded before the first merged commit is answered", func() bool {
			if err := rig.db.Pool.QueryRow(context.Background(), `select backfill_completed_at is not null,
					exists (select 1 from ci_check_runs where head_sha = $1) from ci_lane_controls`, open).Scan(&recorded, &applied); err != nil {
				t.Errorf("read whether the full backfill is recorded: %v", err)
				return true
			}
			return recorded
		}); err != nil {
			t.Error(err)
		}
		if recorded && !applied {
			t.Error("the full backfill was recorded before the open head's answer was applied")
		}
	}

	code, out := rig.run()

	if code != 0 {
		t.Errorf("the backfill exited %d, want 0", code)
	}
	var order []string
	for _, request := range tokenCalls(rig.github.seen(), "acme") {
		for _, sha := range []string{open, owed, newer, older, former} {
			if strings.Contains(request.path+request.query, sha) && !slices.Contains(order, sha) {
				order = append(order, sha)
			}
		}
	}
	if want := []string{open, owed, newer, older, former}; !slices.Equal(order, want) {
		t.Errorf("the run asked GitHub in the order %v, want %v", order, want)
	}
	for _, commit := range []string{"gone/tools " + gone, "acme/widgets " + missing} {
		if want := "ci-backfill: GitHub answers not found: " + commit; !strings.Contains(out, want) {
			t.Errorf("the run did not write %q", want)
		}
	}
	if line := lastLine(t, out); line.noCI != 4 || line.notFound != 2 {
		t.Errorf("the last line counts %d heads with no CI and %d not found, want the 4 that GitHub holds without CI and the 2 that it does not find", line.noCI, line.notFound)
	}
	serve := func(run string, want int) {
		t.Helper()
		var said bytes.Buffer
		if code := runCILane(t.Context(), []string{"serve", "--generation", "1"}, envGetter(rig.env), nil, &said, &said, ciLaneHooks{}, nil); code != want {
			t.Errorf("ci-lane serve exited %d after the %s run, want %d:\n%s", code, run, want, said.String())
		}
	}
	serve("first", 0)

	rig.exec(`update ci_lane_controls set backfill_completed_at = null`)
	rig.github.onRequest = nil
	rig.openPR(7, refused)
	rig.github.head(refused, &fakeHead{refusal: "Validation Failed"})
	rig.openPR(8, misnamed)
	rig.github.head(misnamed, &fakeHead{refusal: "No commit found for SHA: " + missing})
	rig.openPR(9, contradicted)
	rig.github.head(contradicted, &fakeHead{refusal: "No commit found for SHA: " + contradicted, refusedList: "check-suites"})
	code, again := rig.run()
	if code != 1 || !strings.Contains(again, "ci-backfill: not complete: 3 heads of open pull requests were not read") {
		t.Errorf("with three heads that GitHub refuses the run exited %d, want 1 and each of the three not read:\n%s", code, again)
	}
	for _, sha := range []string{refused, misnamed, contradicted} {
		if strings.Contains(again, "ci-backfill: GitHub answers not found: acme/widgets "+sha) {
			t.Errorf("the run took the refusal of %s for the answer that GitHub holds no such commit", sha)
		}
	}
	serve("second", 2)
	if t.Failed() {
		t.Logf("the backfill wrote:\n%s", out)
	}
}

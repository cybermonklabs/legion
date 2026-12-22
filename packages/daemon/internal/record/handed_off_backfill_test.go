package record_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The start read lists a running task whose implementer handed off with no pull request
// (HandedOffWithoutOpenOrMergedPullRequest, handedOffSQL), taking a completion at the zero time, or
// at or after its run's start. The boot opens a run already working at the implementer row's
// entry_raised_at, to the microsecond (upgradedStart, OpenUncountedRuns). These tests seed exactly
// that: a task running at its implementer's step, its run started at the row's raise, and the
// implementer's row holding a commit at the zero time, and ask whether the read still lists the task
// after the backfill, as on the zero time.

// handedOffTask is one task of the plan, its steps [implementer, reviewer].
type handedOffTask struct {
	id        string
	running   bool      // running at its implementer's step, with a run started at raised
	raised    time.Time // the run's start and the implementer row's entry_raised_at; zero for none
	completed time.Time // the implementer row's completed_at; zero for a completion with no time
}

// handedOffAfter seeds tasks on one issue, runs the backfill's statements where backfill is true,
// and answers the commits HandedOffWithoutOpenOrMergedPullRequest lists, with each implementer row's
// completed_at by task.
func handedOffAfter(t *testing.T, tasks []handedOffTask, backfill bool) ([]string, map[string]time.Time) {
	t.Helper()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-431")
	inTx(t, st, func(tx pgx.Tx) {
		var planned []PlanTask
		var steps []PlanStep
		for _, task := range tasks {
			planned = append(planned, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task.id, PlanVersion: 1,
				BlockText: "Build " + task.id + ".", State: TaskWaiting})
			steps = append(steps,
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 1, Role: "implementer", Type: "implementation"},
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 2, Role: "reviewer", Type: "review"})
		}
		putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
			Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, planned, steps)
		for _, task := range tasks {
			id := taskOf(t, tx, issue.Key, issue.Generation, task.id).ID
			if !task.running {
				continue
			}
			attempt, err := records.StartTask(ctx, tx, id, atFirstStep, task.raised)
			must(t, err)
			if attempt > 0 {
				must(t, records.EndJoin(ctx, tx, issue.Key, issue.Generation, task.id, JoinEnd{}))
			}
		}
		issue = seedAt(t, tx, issue, phase.Implementing)
		token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
		must(t, err)
		for i, task := range tasks {
			worker := token
			if i > 0 {
				worker = claim.Token(string(token) + "-" + task.id)
			}
			if task.running {
				startEntryRun(t, tx, issue, stepOf(task.id, 1), worker, 1, task.raised)
			}
			must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: worker,
				StepTask: task.id, StepPlace: 1, HandoffCommit: task.id + "-head", CompletedAt: task.completed}))
			if !task.raised.IsZero() {
				_, err := tx.Exec(ctx, `update phases set entry_raised_at = $3 where issue = $1 and role = 'implementer'
					and step_task = $2 and step_place = 1`, issue.Key, task.id, task.raised)
				must(t, err)
			}
		}
	})
	if backfill {
		all, err := migrations.All()
		must(t, err)
		at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == migrations.PhaseCompletedAtBackfill })
		if at < 0 {
			t.Fatalf("no embedded migration has the version %d", migrations.PhaseCompletedAtBackfill)
		}
		_, err = st.Pool().Exec(ctx, all[at].SQL)
		must(t, err)
	}
	var listed []string
	completed := map[string]time.Time{}
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := tx.Query(ctx, `select step_task, completed_at from phases where issue = $1 and role = 'implementer'`, issue.Key)
		must(t, err)
		for rows.Next() {
			var task string
			var at time.Time
			must(t, rows.Scan(&task, &at))
			completed[task] = at.UTC()
		}
		rows.Close()
		must(t, rows.Err())
		handedOff, err := records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, issue.Project)
		must(t, err)
		for _, one := range handedOff {
			listed = append(listed, one.Commit)
		}
	})
	return listed, completed
}

// raisedWithMicroseconds is an entry raise as the daemon writes one (e.now(), a microsecond in the
// store), the raise and run start the plan's acceptance names.
var raisedWithMicroseconds = time.Date(2026, 12, 2, 6, 0, 0, 123456000, time.UTC)

// A row raised within a millisecond, its run started at that raise, takes its raise rounded up,
// 06:00:00.124, at or after its run's start, and the read lists the task as on the zero time; a
// time truncated to .123 would put it before the start. The controls: the zero time, and a raise on
// a whole millisecond, which the backfill keeps.
func TestABackfilledHandoffRaisedWithinAMillisecondStaysListed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		raised   time.Time
		backfill bool
		want     time.Time
	}{
		{"the zero time, before the backfill", raisedWithMicroseconds, false, time.Time{}},
		{"backfilled, a raise on a whole millisecond", raisedWithMicroseconds.Truncate(time.Millisecond), true,
			raisedWithMicroseconds.Truncate(time.Millisecond)},
		{"backfilled, a raise with microseconds", raisedWithMicroseconds, true, time.Date(2026, 12, 2, 6, 0, 0, 124000000, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listed, completed := handedOffAfter(t, []handedOffTask{{id: "a", running: true, raised: tc.raised}}, tc.backfill)
			if !completed["a"].Equal(tc.want) {
				t.Errorf("task a's implementer row is completed at %s, want %s", completed["a"].Format(time.RFC3339Nano), tc.want.Format(time.RFC3339Nano))
			}
			if !slices.Equal(listed, []string{"a-head"}) {
				t.Errorf("the handed-off read lists %q, want [a-head] as on the zero time: its run started at %s",
					listed, tc.raised.Format(time.RFC3339Nano))
			}
		})
	}
}

// Another task's implementer completed for real an hour before task b's raise. No reader orders b's
// row against another task's, so b's row keeps its raise, at its run's start, and the read lists b as
// on the zero time; a bound by another task's completion would put b's row below its run's start. The
// controls: the zero time, and the other task's completion an hour after b's raise.
func TestABackfilledHandoffStaysListedPastAnotherTasksEarlierCompletion(t *testing.T) {
	t.Parallel()
	raised := raisedWithMicroseconds.Truncate(time.Millisecond)
	for _, tc := range []struct {
		name     string
		other    time.Time
		backfill bool
	}{
		{"the zero time, before the backfill", raised.Add(-time.Hour), false},
		{"backfilled, the other task's completion after b's raise", raised.Add(time.Hour), true},
		{"backfilled, the other task's completion before b's raise", raised.Add(-time.Hour), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listed, completed := handedOffAfter(t, []handedOffTask{{id: "c", completed: tc.other}, {id: "b", running: true, raised: raised}}, tc.backfill)
			if want := map[bool]time.Time{false: {}, true: raised}[tc.backfill]; !completed["b"].Equal(want) {
				t.Errorf("task b's implementer row is completed at %s, want %s", completed["b"].Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
			}
			if !slices.Equal(listed, []string{"b-head"}) {
				t.Errorf("the handed-off read lists %q, want [b-head] as on the zero time", listed)
			}
		})
	}
}

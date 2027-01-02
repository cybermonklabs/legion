package store

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestAClaimProcessEndGivesDispatchTheEndOfItsLaunchWithoutASession(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	worker := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	sessionless := reserveEndTestLaunch(t, st, worker, "work")
	registered := reserveEndTestLaunch(t, st, worker, "review")
	otherProcess := reserveEndTestLaunch(t, st, worker, "inspect")
	earlier := reserveEndTestLaunch(t, st, worker, "plan")
	for _, saved := range []SavedTaskLaunch{sessionless, registered, otherProcess, earlier} {
		if err := st.BindTaskProcess(ctx, saved, worker.Generation); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.RecordTaskSession(ctx, registered, worker.Session); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `update task_agent_launches set process_locator = jsonb_set(process_locator, '{incarnation}', '"31001:900002"')
		where binding_id = $1::uuid`, otherProcess.BindingID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `update task_agent_launches set process_generation = $2 where binding_id = $1::uuid`,
		earlier.BindingID, worker.Generation-1); err != nil {
		t.Fatal(err)
	}
	worker.ProcessEnded = supervise.EndedProcess{At: at(5), ObservedAt: at(5), Generation: worker.Generation, Incarnation: worker.Locator.Incarnation}
	for range 2 {
		if _, err := st.PutClaim(ctx, worker); err != nil {
			t.Fatal(err)
		}
	}
	ends := queuedLaunchExecutions(t, st)
	for _, saved := range []SavedTaskLaunch{sessionless, registered} {
		end, count := lastEndOf(ends, saved.BindingID)
		if count != 1 || end.SourceIssue != saved.Issue || end.Attempt != saved.Attempt || end.Launch != saved.Launch ||
			end.Execution.TeamRun != saved.TeamRun || end.Execution.EndedAt == nil || !end.Execution.EndedAt.Equal(at(5)) ||
			end.Execution.ScopeEnd != nil {
			t.Errorf("task %s has %d queued ends, the last %+v, want one exact end at %s", saved.Task, count, end, at(5))
		}
	}
	for _, saved := range []SavedTaskLaunch{otherProcess, earlier} {
		if _, count := lastEndOf(ends, saved.BindingID); count != 0 {
			t.Errorf("task %s, bound to another process, has %d queued ends, want none", saved.Task, count)
		}
	}
}

func TestAMissingCheckoutGivesDispatchTheEndOfTheProcessItTookBack(t *testing.T) {
	t.Parallel()
	t.Run("observed exit", func(t *testing.T) {
		t.Parallel()
		st, worker, saved, loc := boundSandboxTaskLaunch(t, supervise.StateLaunching, false)
		exited := runtime.Observation{Kind: runtime.Gone, Locator: loc, At: at(6), Cause: runtime.DeathCause{Kind: runtime.DeathMissingCheckout}}
		if err := st.RecordObservedTaskExit(t.Context(), saved, exited); err != nil {
			t.Fatal(err)
		}
		requireOneBoundEnd(t, st, worker, saved, at(6))
	})
	t.Run("prepared pod exit", func(t *testing.T) {
		t.Parallel()
		st, worker, saved, loc := boundSandboxTaskLaunch(t, supervise.StateQueued, true)
		exited := runtime.Observation{Kind: runtime.Gone, Locator: loc, At: at(7), Cause: runtime.DeathCause{Kind: runtime.DeathMissingCheckout}}
		if err := st.RecordPreparedTaskExit(t.Context(), saved, exited); err != nil {
			t.Fatal(err)
		}
		requireOneBoundEnd(t, st, worker, saved, at(7))
	})
	t.Run("checkout mismatch without an observation", func(t *testing.T) {
		t.Parallel()
		st, worker, saved := mismatchedSandboxTaskLaunch(t, at(8), time.Time{})
		if err := st.RecordTaskCheckoutMismatch(t.Context(), saved, worker.Generation); err != nil {
			t.Fatal(err)
		}
		after, err := st.ReadTaskLaunch(t.Context(), saved.TaskLaunch, saved.TeamRun)
		if err != nil || after.EndedAt == nil || after.ProcessGeneration != 0 {
			t.Fatalf("the launch reads %+v, %v, want it ended with its process generation taken back", after, err)
		}
		if ends := queuedLaunchExecutions(t, st); len(ends) != 0 {
			t.Fatalf("a checkout mismatch that the runtime did not observe queued %+v, want no end: the daemon's clock is no observed end", ends)
		}
	})
	t.Run("checkout mismatch after an observed exit", func(t *testing.T) {
		t.Parallel()
		st, worker, saved := mismatchedSandboxTaskLaunch(t, at(9), at(8))
		if err := st.RecordTaskCheckoutMismatch(t.Context(), saved, worker.Generation); err != nil {
			t.Fatal(err)
		}
		requireOneBoundEnd(t, st, worker, saved, at(8))
	})
}

func TestAConfirmedLaunchThatNoProcessRanEndsWithOneNoStart(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	worker := tmuxClaim("legion-LEGION-209-implementer")
	worker.State, worker.Locator = supervise.StateQueued, nil
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	unstarted := reserveEndTestLaunch(t, st, worker, "planner")
	withSession := reserveEndTestLaunch(t, st, worker, "review")
	if err := st.RecordTaskSession(ctx, withSession, "ses-resumed"); err != nil {
		t.Fatal(err)
	}
	if err := st.EndConfirmedUnstartedTaskLaunch(ctx, withSession); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Errorf("a no-start for a launch with a session = %v, want ErrTaskCustodyChanged", err)
	}
	if err := st.EndConfirmedUnstartedTaskLaunch(ctx, unstarted); err != nil {
		t.Fatal(err)
	}
	if err := st.EndConfirmedUnstartedTaskLaunch(ctx, unstarted); !errors.Is(err, ErrTaskCustodyChanged) {
		t.Errorf("a second no-start for the same launch = %v, want ErrTaskCustodyChanged", err)
	}
	ends := queuedLaunchExecutions(t, st)
	end, count := lastEndOf(ends, unstarted.BindingID)
	proof := end.Execution.ScopeEnd
	if count != 1 || len(ends) != 1 || end.SourceIssue != unstarted.Issue || end.Attempt != unstarted.Attempt ||
		end.Launch != unstarted.Launch || end.Execution.TeamRun != unstarted.TeamRun || end.Execution.EndedAt != nil ||
		proof == nil || proof.Kind != "not_started" || proof.Generation != 0 || proof.Session != "" || proof.At.IsZero() {
		t.Fatalf("queued %d ends for the unstarted launch (%d in all), the last %+v, want one no-start", count, len(ends), end)
	}
	ended, err := st.ReadTaskLaunch(ctx, unstarted.TaskLaunch, unstarted.TeamRun)
	if err != nil || ended.EndedAt == nil || ended.ScopeEnd == nil || !ended.ScopeEnd.At.Equal(proof.At) {
		t.Fatalf("the unstarted launch reads %+v, %v, want it ended with the no-start it queued", ended, err)
	}
}

func reserveEndTestLaunch(t *testing.T, st *Store, worker supervise.Claim, task string) SavedTaskLaunch {
	t.Helper()
	ctx := t.Context()
	take, err := st.ReserveTaskTake(ctx, worker.Issue, task, 1)
	if err != nil {
		t.Fatal(err)
	}
	attempt := uuid.NewString()
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	saved, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: worker.Issue, Task: task, Attempt: attempt, Launch: 1}, take.TeamRun, worker.Token)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func boundSandboxTaskLaunch(t *testing.T, state supervise.ClaimState, prepared bool) (*Store, supervise.Claim, SavedTaskLaunch, runtime.Locator) {
	t.Helper()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	worker := tmuxClaim("legion-legion-legion-209-implementer")
	worker.State, worker.Locator, worker.Session = state, nil, ""
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	saved := reserveEndTestLaunch(t, st, worker, "work")
	loc := runtime.Locator{Claim: worker.Token, Runtime: runtime.RuntimeSandbox,
		Incarnation: runtime.SandboxIncarnation("pod", worker.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "issue-sandbox", PodUID: "pod",
			Container: runtime.IssuePodContainer, Generation: worker.Generation}}
	bind := st.BindTaskProcessAt
	if prepared {
		bind = st.BindPreparedTaskPod
	}
	if err := bind(ctx, saved, loc); err != nil {
		t.Fatal(err)
	}
	bound, err := st.ReadTaskLaunch(ctx, saved.TaskLaunch, saved.TeamRun)
	if err != nil || bound.Session != "" || bound.ProcessGeneration != worker.Generation || (bound.PreparedPod != nil) != prepared {
		t.Fatalf("the bound launch reads %+v, %v", bound, err)
	}
	return st, worker, bound, loc
}

func mismatchedSandboxTaskLaunch(t *testing.T, marked, observed time.Time) (*Store, supervise.Claim, SavedTaskLaunch) {
	t.Helper()
	st, worker, saved, loc := boundSandboxTaskLaunch(t, supervise.StateLaunching, false)
	worker.State, worker.Locator = supervise.StateIdle, &loc
	worker.ProcessEnded = supervise.EndedProcess{At: marked, ObservedAt: observed, Generation: worker.Generation, Incarnation: loc.Incarnation}
	worker.EndedWork = supervise.EndedWork{At: marked, Cause: "the task checkout was missing",
		Death: runtime.DeathMissingCheckout, Generation: worker.Generation}
	if _, err := st.PutClaim(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	ends := queuedLaunchExecutions(t, st)
	end, count := lastEndOf(ends, saved.BindingID)
	if observed.IsZero() && len(ends) != 0 ||
		!observed.IsZero() && (count != 1 || len(ends) != 1 || end.Execution.EndedAt == nil || !end.Execution.EndedAt.Equal(observed)) {
		t.Fatalf("the claim write with the runtime's observation %v queued %+v", observed, ends)
	}
	return st, worker, saved
}

func requireOneBoundEnd(t *testing.T, st *Store, worker supervise.Claim, saved SavedTaskLaunch, ended time.Time) {
	t.Helper()
	after, err := st.ReadTaskLaunch(t.Context(), saved.TaskLaunch, saved.TeamRun)
	if err != nil || after.EndedAt == nil || after.ProcessGeneration != 0 {
		t.Fatalf("the launch reads %+v, %v, want it ended with its process generation taken back", after, err)
	}
	ends := queuedLaunchExecutions(t, st)
	end, count := lastEndOf(ends, saved.BindingID)
	if count != 1 || len(ends) != 1 || end.SourceIssue != saved.Issue || end.Attempt != saved.Attempt ||
		end.Launch != saved.Launch || end.Execution.TeamRun != saved.TeamRun || end.Execution.ScopeEnd != nil ||
		end.Execution.EndedAt == nil || !end.Execution.EndedAt.Equal(ended) {
		t.Fatalf("claim %s queued %d ends for its launch (%d in all), the last %+v, want one end at %v", worker.Token, count, len(ends), end, ended)
	}
}

func queuedLaunchExecutions(t *testing.T, st *Store) []workerevent.TaskLaunchExecution {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), `select payload from outbox where kind = $1 order by id`, workerevent.TaskLaunchExecutionKind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ends []workerevent.TaskLaunchExecution
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		var end workerevent.TaskLaunchExecution
		if err := json.Unmarshal(body, &end); err != nil {
			t.Fatal(err)
		}
		ends = append(ends, end)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ends
}

func lastEndOf(ends []workerevent.TaskLaunchExecution, binding string) (last workerevent.TaskLaunchExecution, count int) {
	for _, end := range ends {
		if end.Execution.BindingID == binding {
			last, count = end, count+1
		}
	}
	return last, count
}

package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestALaterVersionChangesTheTextOfAHeldParentTestingTask runs check c-text-parent through the whole
// daemon. The implementer of a parent with a done child completes but keeps its turn open. The
// tester's start is queued with "Text one", and the daemon holds it until the tester's agent comes
// up: a task waits for its claim's agent to say it is ready. The owner changes only the text to "Text
// two" while it waits. The tester's agent then comes up with the implementer's turn still open, and
// its ready sends the task at once, with "Text two": no claim's turn holds another claim's task,
// since a send changes no working copy, and the task's text is read again at its send
// (supervise.Deps.TaskText). The stored task's line after the closing fence is the daemon's
// base-merge sentence, which workflow's TestAHeldStartTakesTheNewTaskTextAndKeepsTheDaemonsLastLine
// checks word for word; the sent task keeps that line unchanged.
func TestALaterVersionChangesTheTextOfAHeldParentTestingTask(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	proof := newLiveProofOn(t, natsURL)
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	r := newOwnerStepsRig(t, proof, dispatch, 1, config.Project{})
	addDoneChildForParentTesting(r)

	const one, two = "Text one", "Text two"
	plan := r.document("plan.md", textPlan("a", "implementer tester", one))
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's version 1 = %d %s, want 200", r.key, status, body)
	}
	r.openGate(phase.Implementing)
	implementer := r.worker(claim.RoleImplementer)
	holdsText(t, "implementer", takeText(implementer), one, two)

	r.github.open("legion/"+r.key, r.number)
	if status, body := r.complete(implementer, api.HandoffCompleteRequest{
		Summary: "implemented", Commit: stepRecordsHead, Report: r.report(implementer.session, "implement"),
	}); status != http.StatusOK {
		t.Fatalf("the implementer's completion = %d %s, want 200", status, body)
	}
	r.waitPhase(phase.Testing)
	// The daemon launches the tester with its start task queued, and no agent of that launch has
	// registered yet, so nothing can take the task.
	tester := r.tokenOf(r.key, claim.RoleTester)
	r.awaitLaunch(tester)
	var queued *api.DeliveryView
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the tester's start task to queue", func() bool {
		queued = r.d.claim(tester).Pending
		return queued != nil && queued.Phase == phase.Testing
	})
	stored := r.entryTask(claim.RoleTester)
	holdsText(t, "stored tester", stored, one, two)
	storedLine := lineAfterFence(t, "stored tester", stored, one)
	if storedLine == "" || strings.ContainsAny(storedLine, "\r\n") {
		t.Fatalf("the stored tester's start task has %q after the closing fence, want one non-empty line with no line ending", storedLine)
	}

	r.editPlan(plan, map[string]any{"op": "replace", "find": one, "with": two}, 2)
	running := r.registeredRunning(plan, 2)
	if got, want := running["a"], []runningAct{{Kind: "step", Place: 2, Role: string(claim.RoleTester)}}; !slices.Equal(got, want) {
		t.Fatalf("register_plan of version 2 names task a running at %+v, want %+v: step 2, the tester", got, want)
	}
	if pending := r.d.claim(tester).Pending; pending == nil || pending.ID != queued.ID || pending.DeliveredAt != nil {
		t.Fatalf("after version 2 the tester holds %+v, want delivery %s still queued and unsent", pending, queued.ID)
	}

	// The tester's agent comes up while the implementer's turn is still open.
	agent := r.worker(claim.RoleTester)
	var prompt shimwire.Prompt
	select {
	case prompt = <-agent.prompts:
	case <-time.After(stepRecordsWait):
		t.Fatalf("the tester was sent nothing within %s of its ready while the implementer's turn was open, want its start task at once", stepRecordsWait)
	}
	// The operator's view serves the claim's word and, beside it, whether its agent is in a turn.
	if held := r.d.claim(implementer.token); held.State != string(api.ClaimRunning) || !held.InTurn {
		t.Fatalf("the implementer is %s (inTurn %t) once the tester's start task went, want it running with its turn still open", held.State, held.InTurn)
	}
	holdsText(t, "tester", prompt.Message, two, one)
	if sentLine := lineAfterFence(t, "sent tester", prompt.Message, two); sentLine != storedLine {
		t.Fatalf("the sent tester's start task line after the closing fence = %q, want the stored line %q", sentLine, storedLine)
	}
}

// lineAfterFence is what task holds after the closing fence of text. The task text in this test
// has no backticks, so the fence has three.
func lineAfterFence(t *testing.T, who, task, text string) string {
	t.Helper()
	_, after, found := strings.Cut(task, "\n"+text+"\n```\n")
	if !found {
		t.Fatalf("the %s's start task %q has no closing fence after %q", who, task, text)
	}
	return after
}

// addDoneChildForParentTesting creates and closes a child as a person in scratch Dispatch. It
// waits for the daemon's mirror to see the child as done before the parent's first step starts.
func addDoneChildForParentTesting(r *ownerStepsRig) {
	t := r.t
	t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": "Finished prerequisite", "parent": r.key,
	}, http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{"status": "done"}, http.StatusOK, nil)

	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the Dispatch mirror to hold "+child.Key+" as a done child of "+r.key, func() bool {
		var done bool
		if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			children, err := r.records.DispatchChildren(ctx, tx, []string{r.key})
			if err != nil {
				return err
			}
			rows := children[r.key]
			done = len(rows) == 1 && rows[0].Key == child.Key && rows[0].Status == "done"
			return nil
		}); err != nil {
			t.Fatalf("read the Dispatch mirror of %s's children: %v", r.key, err)
		}
		return done
	})
}

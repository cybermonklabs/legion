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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// parentTestingBaseMergeRun is workflow.baseMergeRun from internal/workflow/effects.go.
const parentTestingBaseMergeRun = "Test the head merged with the tip of the pull request's base branch, read at the round's start once that tip carries each needed child's merge, in a checkout of your own outside the issue's workspace that you never push; record each result at the head with an `--observed` line naming that base commit, a carried pass too; size the round over the whole tested tree's difference."

// TestALaterVersionChangesTheTextOfAHeldParentTestingTask runs check c-text-parent through the whole daemon.
// The implementer of a parent with a done child completes but keeps its turn open. The tester's
// start waits with "Text one". The owner changes only the text to "Text two", then the implementer's
// turn ends and the daemon sends the tester's task. The base-merge sentence follows the closing
// fence. The read on main at 7ee66be15a9b finds no owner's part there, so it sends "Text one".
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
	handoff, version := r.writeHandoff(implementer.session, "implement")
	if status, body := r.complete(implementer, api.HandoffCompleteRequest{
		Summary: "implemented", Commit: stepRecordsHead, HandoffID: handoff, HandoffVersion: version,
	}); status != http.StatusOK {
		t.Fatalf("the implementer's completion = %d %s, want 200", status, body)
	}
	r.waitPhase(phase.Testing)
	tester := r.worker(claim.RoleTester)
	var queued *api.DeliveryView
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the tester's start task to queue", func() bool {
		queued = r.d.claim(tester.token).Pending
		return queued != nil && queued.Phase == phase.Testing
	})
	select {
	case prompt := <-tester.prompts:
		t.Fatalf("the tester was sent %q while the implementer's turn was open, want no prompt", prompt.Message)
	case <-time.After(liveSettle):
	}
	stored := r.entryTask(claim.RoleTester)
	holdsText(t, "stored tester", stored, one, two)
	holdsParentTestingBaseMerge(t, "stored", stored)

	r.editPlan(plan, map[string]any{"op": "replace", "find": one, "with": two}, 2)
	running := r.registeredRunning(plan, 2)
	if got, want := running["a"], []runningAct{{Kind: "step", Place: 2, Role: string(claim.RoleTester)}}; !slices.Equal(got, want) {
		t.Fatalf("register_plan of version 2 names task a running at %+v, want %+v: step 2, the tester", got, want)
	}
	if pending := r.d.claim(tester.token).Pending; pending == nil || pending.ID != queued.ID || pending.DeliveredAt != nil {
		t.Fatalf("after version 2 the tester holds %+v, want delivery %s still queued and unsent", pending, queued.ID)
	}

	implementer.endTurn()
	sent := takeText(tester)
	holdsText(t, "tester", sent, two, one)
	holdsParentTestingBaseMerge(t, "sent", sent)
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
			has, err := r.records.HasDispatchChildren(ctx, tx, r.cfg.Project, r.key)
			if err != nil || !has {
				return err
			}
			children, err := r.records.DispatchChildren(ctx, tx, r.cfg.Project, []string{r.key})
			rows := children[r.key]
			done = len(rows) == 1 && rows[0].Key == child.Key && rows[0].Status == "done"
			return err
		}); err != nil {
			t.Fatalf("read the Dispatch mirror of %s's children: %v", r.key, err)
		}
		return done
	})
}

// holdsParentTestingBaseMerge checks that the base-merge sentence is the last line, immediately
// after the closing fence. The task text in this test has no backticks, so the fence has three.
func holdsParentTestingBaseMerge(t *testing.T, where, task string) {
	t.Helper()
	last := strings.LastIndexByte(task, '\n')
	if last < 0 || task[last+1:] != " "+parentTestingBaseMergeRun || !strings.HasSuffix(task[:last], "\n```") {
		t.Fatalf("the %s tester's start task = %q, want it to end with the closing fence and %q", where, task, " "+parentTestingBaseMergeRun)
	}
}

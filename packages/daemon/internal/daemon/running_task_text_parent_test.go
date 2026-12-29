package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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

	agent := r.worker(claim.RoleTester)
	var prompt shimwire.Prompt
	select {
	case prompt = <-agent.prompts:
	case <-time.After(stepRecordsWait):
		t.Fatalf("the tester was sent nothing within %s of its ready while the implementer's turn was open, want its start task at once", stepRecordsWait)
	}
	if held := r.d.claim(implementer.token); held.State != string(api.ClaimRunning) || !held.InTurn {
		t.Fatalf("the implementer is %s (inTurn %t) once the tester's start task went, want it running with its turn still open", held.State, held.InTurn)
	}
	guidance := stepGuidanceAfterMarker(t, claim.RoleTester, phase.Testing, 7)
	holdsTextThen(t, "sent tester", prompt.Message, two, storedLine+guidance, one)
}

func lineAfterFence(t *testing.T, who, task, text string) string {
	t.Helper()
	_, after, found := strings.Cut(task, "\n```\n"+text+"\n```\n")
	if !found {
		t.Fatalf("the %s's start task %q has no fenced task text %q", who, task, text)
	}
	return after
}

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

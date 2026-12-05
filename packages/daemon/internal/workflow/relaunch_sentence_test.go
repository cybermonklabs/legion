package workflow

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The catch-up a relaunched root architect's ready writes carries what the last let-go of its
// process ended, which the ready carries while the claim's record of it is untold
// (intake.ClaimReady.Relaunch, the daemon's applyTerminal): the first turn of such an architect
// can be its catch-up's, and it reads that its subagent died with its tree
// (dispatch://INFRA-3276 R3). The rest of the catch-up is what it always was. A ready that carries
// none — the record told, or nothing recorded — writes a catch-up with no relaunch.
func TestARelaunchsFactsRideTheRootArchitectsCatchUp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAdmittedTree(t, pool, 1)
	engine := testEngine(config.DesignGateRootIssues, nil)
	facts := supervise.EndedWork{Cause: "its pod was replaced", Turn: true,
		Background: true, Kinds: []string{"subagent"}, Reported: true}.Facts(false)
	catchUps := func() []record.Notice {
		t.Helper()
		var got []record.Notice
		for _, payload := range noticeRows(t, pool) {
			if notice, ok := payload.(record.Notice); ok && notice.Kind == "catch-up" {
				got = append(got, notice)
			}
		}
		return got
	}
	ready := func(launch int, relaunch *texts.RelaunchFacts) {
		t.Helper()
		token, err := claim.NewToken("legion", "LEGION-1", claim.RoleArchitect)
		if err != nil {
			t.Fatalf("claim token: %v", err)
		}
		if _, err := intake.ApplyFact(context.Background(), pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", token, launch),
			intake.ClaimReady{Issue: "LEGION-1", Role: claim.RoleArchitect, Launch: uint64(launch), Relaunch: relaunch}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the ready of launch %d: %v", launch, err)
		}
	}

	ready(2, &facts)
	got := catchUps()
	if len(got) != 1 || got[0].Relaunch == nil || !reflect.DeepEqual(*got[0].Relaunch, facts) || got[0].Reason != "" ||
		got[0].CatchUp == nil || got[0].CatchUp.Generation != 1 || got[0].CatchUp.Launch != 2 {
		t.Fatalf("the relaunched architect's catch-ups %+v, want the one of launch 2 carrying %+v and no reason", got, facts)
	}

	ready(3, nil)
	if got := catchUps(); len(got) != 1 || got[0].Relaunch != nil || got[0].CatchUp == nil || got[0].CatchUp.Launch != 3 {
		t.Fatalf("a ready that carries no relaunch wrote catch-ups %+v, want the one of launch 3 with none", got)
	}
}

// A root architect that holds only the daemon's own delivery of a relaunch's note, not yet
// taken, owes no work: that delivery carries no run, phase or entry and names no person's
// decision, and the architect stays live through the wait to read it. So it holds neither the
// root's wait on a person nor the telling of a person's act after the hand-back, where a task the
// architect has not taken holds both (owed).
func TestARelaunchSentenceDeliveryHoldsNoRootsWaitOnAPerson(t *testing.T) {
	t.Parallel()
	relaunch := &supervise.Delivery{ID: "relaunch:WORD", Task: "Your previous process ended because its pod was replaced."}
	if !relaunch.Relaunch() {
		t.Fatalf("%s reads as no relaunch delivery", relaunch.ID)
	}
	for _, tc := range []struct {
		name    string
		pending *supervise.Delivery
		person  bool
		want    act
		why     string
	}{
		{"the relaunch's sentence alone", relaunch, false, actEnter, "awaiting an answer"},
		{"the relaunch's sentence and a person's act after the hand-back", relaunch, true, actTellInPlace, "already acted"},
		{"a task not yet taken, the control", &supervise.Delivery{ID: "outbox:7", Task: "Decide it."}, false, actStay, "not taken its task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := awaitRootView()
			view.Run = record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateReady, Pending: tc.pending}}
			if tc.person {
				view.Asks[0].PersonSeq = 7
			}
			if got := decideAwait(view); got.Act != tc.want || !strings.Contains(got.Why, tc.why) {
				t.Fatalf("decideAwait = %+v, want act %v because %q", got, tc.want, tc.why)
			}
		})
	}
}

// The same rule over the store, as the awaiting pass reads the root's role run (the record
// store's RoleRuns): the claim's pending delivery comes back with its id, which is all that says a
// delivery is the daemon's own delivery of a relaunch's record (supervise.Delivery.Relaunch). A
// read that left the id behind would hand owed every pending delivery as a task the architect had
// not taken, so a root holding only the relaunch's note would never enter its wait.
func TestARelaunchDeliveryHoldsNoRootsWaitOnAPersonOverTheStore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		id   string
		want act
		why  string
	}{
		{"the relaunch's sentence alone", "relaunch:WORD", actEnter, "awaiting an answer"},
		{"a task not yet taken, the control", "outbox:7", actStay, "not taken its task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			token := seedPhaseWorker(t, pool, "LEGION-208", claim.RoleArchitect, "")
			if _, err := pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
				values ($1, $2, 'Decide it.', now())`, string(token), tc.id); err != nil {
				t.Fatalf("seed the architect's delivery %s: %v", tc.id, err)
			}
			var run record.RoleRun
			seedRecord(t, pool, func(tx pgx.Tx) error {
				var err error
				run, err = record.NewStore().RoleRun(t.Context(), tx, token, record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Generation: 1}, claim.RoleArchitect)
				return err
			})
			if run.Claim == nil || run.Claim.Pending == nil {
				t.Fatalf("the store read the role run's claim as %+v, want it holding the delivery %s", run.Claim, tc.id)
			}
			if got := run.Claim.Pending.ID; got != tc.id {
				t.Errorf("the store read the claim's pending delivery as %q, want its id %s", got, tc.id)
			}

			view := awaitRootView()
			view.Run = run
			if got := decideAwait(view); got.Act != tc.want || !strings.Contains(got.Why, tc.why) {
				t.Fatalf("decideAwait = %+v, want act %v because %q", got, tc.want, tc.why)
			}
		})
	}
}

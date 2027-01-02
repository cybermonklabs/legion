package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestARelaunchSentenceOpensTheRootArchitectsCatchUp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAdmittedTree(t, pool, 1)
	engine := testEngine(config.DesignGateRootIssues, nil)
	sentence := supervise.RelaunchSentence(supervise.EndedWork{Cause: "its pod was replaced", Turn: true,
		Background: true, Kinds: []string{"subagent"}, Reported: true})
	const tree = "the tree of LEGION-1 at generation 1 as the daemon records it now; start or resume it as your role says" + wantGatedCatchUp
	reasons := func() []string {
		t.Helper()
		got := []string{}
		for _, payload := range noticeRows(t, pool) {
			if notice, ok := payload.(record.Notice); ok && notice.Kind == "catch-up" {
				got = append(got, notice.Reason)
			}
		}
		return got
	}
	ready := func(launch int, relaunch string) {
		t.Helper()
		token, err := claim.NewToken("legion", "LEGION-1", claim.RoleArchitect)
		if err != nil {
			t.Fatalf("claim token: %v", err)
		}
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", fmt.Sprintf("supervise:%s:%d:ready", token, launch),
			intake.ClaimReady{Issue: "LEGION-1", Role: claim.RoleArchitect, Launch: uint64(launch), Relaunch: relaunch}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the ready of launch %d: %v", launch, err)
		}
	}

	ready(2, sentence)
	if got, want := reasons(), sentence+"\n\n"+tree; len(got) != 1 || got[0] != want {
		t.Fatalf("the relaunched architect's catch-up reasons %q, want the one %q: the sentence, then the tree as before", got, want)
	}

	ready(3, "")
	if got := reasons(); len(got) != 1 || got[0] != tree {
		t.Fatalf("a ready that carries no sentence wrote catch-up reasons %q, want the tree alone", got)
	}
}

func TestARelaunchSentenceDeliveryHoldsNoRootsWaitOnAPerson(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		person bool
		want   act
		why    string
	}{
		{"the relaunch's sentence alone", false, actEnter, "awaiting an answer"},
		{"the relaunch's sentence and a person's act after the hand-back", true, actTellInPlace, "already acted"},
		{"a task not yet taken, the control", false, actStay, "not taken its task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := awaitRootView()
			view.Run = record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateReady}}
			if tc.person {
				view.Asks[0].PersonSeq = 7
			}
			if got := decideAwait(view); got.Act != tc.want || !strings.Contains(got.Why, tc.why) {
				t.Fatalf("decideAwait = %+v, want act %v because %q", got, tc.want, tc.why)
			}
		})
	}
}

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
			if run.Claim == nil {
				t.Fatalf("the store read the role run's claim as %+v, want it holding the delivery %s", run.Claim, tc.id)
			}

			view := awaitRootView()
			view.Run = run
			if got := decideAwait(view); got.Act != tc.want || !strings.Contains(got.Why, tc.why) {
				t.Fatalf("decideAwait = %+v, want act %v because %q", got, tc.want, tc.why)
			}
		})
	}
}

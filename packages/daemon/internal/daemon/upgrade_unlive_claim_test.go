package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnUpgradeResumesTheWorkerWhoseClaimWasNotLive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		left   leftIssue
		paused bool
	}{
		{"control: live", leftInReviewing, false},
		{"under a controller's pause", leftInReviewing, true},
		{"held after its launches failed", leftIssue{source: record.PlanSourceOwner, task: "a",
			steps: []string{"implementer", "reviewer"}, place: 2, held: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), tc.left)
			if tc.paused {
				if _, err := r.st.Pool().Exec(context.Background(), `insert into project_pauses (project, began_at, by_kind, by_session, reason)
					values ($1, now() - interval '1 hour', 'controller', 'ses_controller', 'the controller paused the project before the upgrade')`, r.cfg.Project); err != nil {
					t.Fatalf("pause %s as the controller of the release before: %v", r.cfg.Project, err)
				}
			}
			r.boot()
			if tc.paused {
				testwait.Eventually(t, "the import of "+r.key+" to hold Dispatch's receipt", func() bool {
					stage, err := store.ReadTaskWorkflowImport(context.Background(), r.st.Pool(), r.key)
					if err != nil {
						t.Fatalf("read the import of %s: %v", r.key, err)
					}
					return stage.Imported
				})
				if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool { return len(r.launchedClaims()) > 0 }) {
					t.Fatalf("the paused copy of %s launched %v, want nothing while the controller's pause stands", r.key, r.launchedClaims())
				}
				if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK {
					t.Fatalf("resume %s = %d %s, want 200", r.cfg.Project, status, body)
				}
			}
			r.meet(claim.RoleArchitect)
			r.resumedInItsSession(claim.RoleArchitect)
			r.meet(tc.left.role())
			r.resumedInItsSession(tc.left.role())
			r.nextStep("the first resumed step of " + r.key)
			r.wentOnFromItsStep()
			for _, token := range r.launchedClaims() {
				if token != r.token(claim.RoleArchitect) && token != r.token(tc.left.role()) {
					t.Fatalf("the upgrade of %s launched %s beside its architect and its %s: want the recorded worker to go on, no new one",
						r.key, token, tc.left.role())
				}
			}
		})
	}
}

func (r *leftIssueRig) launchedClaims() []claim.Token {
	r.t.Helper()
	var launched []claim.Token
	for _, call := range r.rt.Calls() {
		if call.Method == "Spawn" || call.Method == "Resume" {
			launched = append(launched, call.Spec.Claim)
		}
	}
	return launched
}

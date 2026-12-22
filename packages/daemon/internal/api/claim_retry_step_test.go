package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// A role alone cannot select between two active reviewer claims. The operator and controller
// each retry the claim they name, on its saved task and entry, without changing the other run.
func TestARetryOfAClaimNamesTheClaimOfItsStep(t *testing.T) {
	for _, operator := range []bool{true, false} {
		name := "controller named claim"
		if operator {
			name = "operator token"
		}
		t.Run(name, func(t *testing.T) {
			h, facts, a, b := runningRetryTasks(t, true)
			grant := controllerGrant(t, h).GrantID
			const controllerRetry = "/legion/v1/agents/retry"
			refused(t, h.request(http.MethodPost, controllerRetry, ClaimRequest{GrantID: grant, Issue: retryIssue, Role: string(claim.RoleReviewer)}, nil),
				http.StatusConflict, "TASK_REQUIRED")
			if applied, starts := facts.recorded(), retryStarts(t, h); len(applied) != 0 || len(starts) != 0 {
				t.Fatalf("ambiguous retry applied %#v and queued %+v, want neither", applied, starts)
			}

			target, sibling := b, a
			if operator {
				target, sibling = a, b
			}
			beforeTasks, beforeRun := planTasksOf(t, h, retryIssue), retryRun(t, h, sibling)
			if operator {
				if got := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(target.token)+"/retry", nil); got.Code != http.StatusAccepted {
					t.Fatalf("retry = %d: %s, want 202", got.Code, got.Body)
				}
			} else if got := h.request(http.MethodPost, controllerRetry, ClaimRequest{
				GrantID: grant, Issue: retryIssue, Role: string(target.role), Claim: string(target.token),
			}, nil); got.Code != http.StatusAccepted {
				t.Fatalf("retry = %d: %s, want 202", got.Code, got.Body)
			}
			wantOnlyRestartFact(t, facts, intake.RestartPhase{Issue: retryIssue, Role: target.role, Claim: target.token})
			wantRetryStart(t, h, target, false)
			retryRun(t, h, target)
			if !reflect.DeepEqual(planTasksOf(t, h, retryIssue), beforeTasks) || !reflect.DeepEqual(retryRun(t, h, sibling), beforeRun) {
				t.Fatal("retry changed task standings or the sibling reviewer's run")
			}
		})
	}
}

func TestRetryOfAnUnassignedClaimCannotRestartEitherReviewersStep(t *testing.T) {
	h, _, a, b := runningRetryTasks(t, true)
	stale, err := claim.AgentToken(testProject, retryIssue, "reviewer-3")
	if err != nil {
		t.Fatal(err)
	}
	h.launchAs("LEGION-208", retryIssue, claim.RoleReviewer, stale)
	h.ready(stale, "ses_unassigned_reviewer", 1)
	path := "/legion/v1/operator/claims/" + string(stale)
	if got := h.operator(http.MethodPost, path+"/stop", nil); got.Code != http.StatusOK {
		t.Fatalf("retire the unassigned reviewer = %d: %s", got.Code, got.Body)
	}
	calls := len(h.runtime.Calls())
	before := planTasksOf(t, h, retryIssue)
	beforeA, beforeB := retryRun(t, h, a), retryRun(t, h, b)
	beforeClaim := h.stored(stale)
	got := h.operator(http.MethodPost, path+"/retry", nil)
	if got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), string(stale)) {
		t.Fatalf("retry of the unassigned reviewer = %d: %s; want a conflict naming %s", got.Code, got.Body, stale)
	}
	if starts := retryStarts(t, h); len(starts) != 0 || len(h.runtime.Calls()) != calls {
		t.Errorf("the refused retry queued %+v or changed runtime calls", starts)
	}
	if after := planTasksOf(t, h, retryIssue); !reflect.DeepEqual(after, before) {
		t.Error("the refused retry changed task standings")
	}
	if !reflect.DeepEqual(retryRun(t, h, a), beforeA) || !reflect.DeepEqual(retryRun(t, h, b), beforeB) {
		t.Error("the refused retry changed a reviewer's run")
	}
	if after := h.stored(stale); after.State != beforeClaim.State || after.Session != beforeClaim.Session {
		t.Errorf("the refused retry left %s %s in %q, want %s in %q", stale, after.State, after.Session, beforeClaim.State, beforeClaim.Session)
	}
}

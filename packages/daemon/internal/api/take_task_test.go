package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestTakeTaskAuthenticatesTheCurrentArchitect(t *testing.T) {
	t.Parallel()
	h, facts, _ := newArchitectHarness(t, nil, nil)
	seedTree(t, h, "LEGION-208", "LEGION-209")
	worker := newLiveClaim(t, h, "LEGION-209", claim.RoleImplementer)
	architect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	const route = "/legion/v1/tasks/take"
	refused(t, h.request(http.MethodPost, route, map[string]string{
		"grantId": worker.grant(t), "issue": "SOURCE-12", "task": "build",
	}, nil), http.StatusForbidden, "ARCHITECT_REQUIRED")

	old := architect.grant(t)
	architect.replaceRegistration(t)
	refused(t, h.request(http.MethodPost, route, map[string]string{
		"grantId": old, "issue": "SOURCE-12", "task": "build",
	}, nil), http.StatusForbidden, "GRANT_REVOKED")
	refused(t, h.request(http.MethodPost, route, map[string]string{
		"grantId": architect.grant(t), "issue": "SOURCE-12", "task": " ",
	}, nil), http.StatusBadRequest, "MISSING_FIELD")
	refused(t, h.request(http.MethodPost, route, map[string]string{
		"grantId": architect.grant(t), "issue": "SOURCE-12", "task": "@plan",
	}, nil), http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("take attempts submitted %d intake facts, want zero: %+v", len(got), got)
	}
}

func TestTakeTaskUsesTheCurrentSessionOfTheActingIssue(t *testing.T) {
	t.Parallel()
	var architect liveClaim
	calls := 0
	replace := false
	const attempt = "24ba7cc0-9418-4c22-9ce0-52148a4bd885"
	h, _, _ := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
		opts.TakeTask = func(_ context.Context, held supervise.Claim, issue, task string, current func() error) (TaskTakeResponse, error) {
			if held.Issue != "LEGION-209" || held.Tree != "LEGION-208" || held.Session != architect.session ||
				issue != "SOURCE-12" || task != "build" {
				t.Fatalf("take actor %s of %s in %s, target %s/%s", held.Session, held.Issue, held.Tree, issue, task)
			}
			if replace {
				architect.replaceRegistration(t)
			}
			if err := current(); err != nil {
				return TaskTakeResponse{}, err
			}
			calls++
			return TaskTakeResponse{Issue: issue, Task: "build-block-key", Attempt: attempt}, nil
		}
	})
	seedTree(t, h, "LEGION-208", "LEGION-209")
	architect = newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	const route = "/legion/v1/tasks/take"
	answer := h.request(http.MethodPost, route, map[string]string{
		"grantId": architect.grant(t), "issue": "SOURCE-12", "task": "build",
	}, nil)
	if answer.Code != http.StatusOK {
		t.Fatalf("take = %d %s, want 200", answer.Code, answer.Body)
	}
	var got TaskTakeResponse
	decodeInto(t, answer, &got)
	if got != (TaskTakeResponse{Issue: "SOURCE-12", Task: "build-block-key", Attempt: attempt}) {
		t.Fatalf("take answer = %+v, want the original issue, canonical task key and attempt", got)
	}
	replace = true
	refused(t, h.request(http.MethodPost, route, map[string]string{
		"grantId": architect.grant(t), "issue": "SOURCE-12", "task": "build",
	}, nil), http.StatusForbidden, "GRANT_REVOKED")
	if calls != 1 {
		t.Fatalf("take writes after grant replacement = %d, want only the first take", calls)
	}
}

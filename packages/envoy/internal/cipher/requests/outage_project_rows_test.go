package requests

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// TestAnApproverLosesProjectRowsTenMinutesIntoAnOutage: an approver sees and decides a request that names a
// project on what Dispatch last said of the project, until ten minutes after the broker asked. A request that
// names no project stays, and Dispatch's next answer brings the others back.
func TestAnApproverLosesProjectRowsTenMinutesIntoAnOutage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	dispatch := projectaccesstest.NewServer(t, dispatchRows(publicTeam), map[string]string{
		insider: projectaccess.MemberFull, fixtureOperator: projectaccess.MemberFull,
	})
	ask := func(name, reason string) string {
		t.Helper()
		pod, key := everyonesPod(t, m, name, "")
		req, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequest(t, m, key, reason, "SHARED_KEY"), "")
		if err != nil || req.RecordID == nil {
			t.Fatalf("Create(SHARED_KEY, %q) = %+v, %v; want pending", reason, req, err)
		}
		return *req.RecordID
	}
	plain := ask("pod-o-plain", "no issue named")
	projects := []string{
		ask("pod-o-team", "TEAM-1: rotate the team key"),
		ask("pod-o-priv", "PRIV-2: rotate the deploy key"),
		ask("pod-o-hash", "check the SHA-256 of the bundle"),
	}
	requireListed := func(when string, held bool) {
		t.Helper()
		pending, err := m.PendingForApprover(ctx, insider, PendingStates{})
		if err != nil {
			t.Fatalf("PendingForApprover(%s) %s: %v", insider, when, err)
		}
		var got []string
		for _, p := range pending {
			got = append(got, p.RecordID)
		}
		if !slices.Contains(got, plain) {
			t.Errorf("%s's list %s = %v; want %s, which names no project", insider, when, got, plain)
		}
		for _, id := range projects {
			if slices.Contains(got, id) != held {
				t.Errorf("%s's list %s = %v; want %s in it: %t", insider, when, got, id, held)
			}
		}
	}

	m.Projects = newKeptProcess(dispatch, m.Store).client
	requireListed("while Dispatch answers", true)
	awaitKept(t, m)
	dispatch.SetDown(true)
	answered := time.Now()
	into := func(outage time.Duration) {
		p := newKeptProcess(dispatch, m.Store)
		p.client.UseClock(func() time.Time { return answered.Add(outage) })
		m.Projects = p.client
	}

	into(5 * time.Minute)
	requireListed("five minutes into an outage", true)
	into(11 * time.Minute)
	requireListed("eleven minutes into an outage", false)
	for _, id := range projects {
		if decision, err := m.ApplyDecision(ctx, id, true, insider); !errors.Is(err, ErrProjectAccessUnavailable) {
			t.Errorf("an approval of %s eleven minutes into an outage = %+v, %v; want ErrProjectAccessUnavailable", id, decision, err)
		}
	}

	dispatch.SetDown(false)
	requireListed("once Dispatch answers again", true)
	if decision, err := m.ApplyDecision(ctx, projects[0], true, insider); err != nil || decision.GrantID == "" {
		t.Errorf("an approval once Dispatch answers again = %+v, %v; want a grant", decision, err)
	}
}

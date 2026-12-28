package requests

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// TestAHangingDispatchLeavesTheDryRunItsTime: while Dispatch takes a call and does not answer it,
// RequesterOf gives up with the reserve of its request's time still left, in which the dry run
// reports the case and the proposal is written. A request with less than the reserve left is answered
// at once, and says of each session that there was no time for it. The same call answers while
// Dispatch does and there is time. The rest of RequesterOf is tested where the dry run uses it
// (policywrite's drycases_test.go).
//
// Its control is the source mutant requests-requester-of-waits, which reads until the request's own
// deadline: it waits for an answer that comes after the reserve has begun, and it spends the last of
// a request's time on reading.
func TestAHangingDispatchLeavesTheDryRunItsTime(t *testing.T) {
	t.Parallel()
	m, enrollment, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	nameProjects(t, m, enrollment, privProject)
	sessions := map[string][]policyrev.CredentialAttributes{enrollment: {{Project: privProject}}}
	requesters, unread := m.RequesterOf(t.Context(), sessions)
	if projects := requesters[enrollment].Projects; len(unread) != 0 || !slices.Equal(projects, []string{privProject}) {
		t.Fatalf("while Dispatch answers, the session is asked with the projects %v (%v); want %s", projects, unread, privProject)
	}

	short, cancel := context.WithTimeout(t.Context(), dryRunReserve/2)
	defer cancel()
	if requesters, unread := m.RequesterOf(short, sessions); len(requesters) != 0 || !errors.Is(unread[enrollment], errDryRunTime) {
		t.Fatalf("with less than the reserve left, RequesterOf answers %v and %v; want no requester, for want of time", requesters, unread)
	}

	// A new client holds none of those answers, and each new one comes after the second its reads have.
	m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
	dispatch.SetStall(3 * time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), dryRunReserve+time.Second)
	defer cancel()
	if requesters, unread := m.RequesterOf(ctx, sessions); len(requesters) != 0 || unread[enrollment] == nil || ctx.Err() != nil {
		t.Fatalf("while Dispatch hangs, RequesterOf answers %v and %v with its request at %v; want why it was not read while the request still has time",
			requesters, unread, ctx.Err())
	}
}

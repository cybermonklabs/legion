package requests

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

// TestAnUntaggedSecretFollowsItsPersonsKindThroughAnOutage: while Dispatch does not answer, a session gets a
// secret of no project only on its person's kept full, and only for an hour. A person made a restricted
// member in that time keeps the secret for the rest of the hour, since the broker cannot learn of the change,
// and loses it at Dispatch's next answer.
func TestAnUntaggedSecretFollowsItsPersonsKindThroughAnOutage(t *testing.T) {
	t.Parallel()
	const (
		restricted = "outsider@outside.example"
		unread     = "uma@example.com"
	)
	ctx := context.Background()
	m, _, _, _ := newFixture(t)
	retag(t, m,
		policytest.Secret("SHARED_TOKEN", policy.OwnerShared, policy.TierAgent, "shared-token-v1"),
		policytest.Secret("SHARED_OTHER", policy.OwnerShared, policy.TierAgent, "shared-other-v1"))
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{
		fixtureOperator: projectaccess.MemberFull, restricted: projectaccess.MemberRestricted, unread: projectaccess.MemberFull,
	})
	type held struct {
		id, grant string
		ask       func(what string) (Request, error)
	}
	sessions := map[string]held{}
	for _, person := range []string{fixtureOperator, restricted, unread} {
		id, key := newEnrollment(t, m.Store, "session", person+"-box-"+t.Name(), new(person), nil)
		ask := func(what string) (Request, error) {
			return m.Create(ctx, fixturePrincipal(t, m, id), signRequest(t, m, key, "needs it "+what, "SHARED_OTHER"), "")
		}
		req, err := m.Create(ctx, fixturePrincipal(t, m, id), signRequest(t, m, key, "needs it", "SHARED_TOKEN"), "")
		if err != nil || req.State != "granted" || req.GrantID == nil {
			t.Fatalf("Create(SHARED_TOKEN) under %s before the broker asks Dispatch = %+v, %v; want it granted at once", person, req, err)
		}
		sessions[person] = held{id, *req.GrantID, ask}
	}
	served := func(when string) {
		t.Helper()
		s := sessions[fixtureOperator]
		if release, err := m.Values(ctx, s.grant, s.id, ReleaseCall{}); err != nil || release.Values["SHARED_TOKEN"] != "shared-token-v1" {
			t.Fatalf("Values(SHARED_TOKEN) under %s %s = %v, %v; want its value", fixtureOperator, when, release.Values, err)
		}
	}
	refused := func(person, when string) {
		t.Helper()
		s := sessions[person]
		release, err := m.Values(ctx, s.grant, s.id, ReleaseCall{})
		requireUncheckable(t, "Values(SHARED_TOKEN) under "+person+" "+when, err, person)
		if len(release.Values) != 0 {
			t.Fatalf("the refused release under %s %s held %v; want nothing", person, when, release.Values)
		}
		_, err = s.ask(when)
		requireUncheckable(t, "Create(SHARED_OTHER) under "+person+" "+when, err, person)
	}

	m.Projects = newKeptProcess(dispatch, m.Store).client
	served("while Dispatch answers")
	if req, err := sessions[restricted].ask("while Dispatch answers"); err != nil || req.State != "denied" {
		t.Fatalf("Create(SHARED_OTHER) under %s while Dispatch answers = %+v, %v; want it denied, a restricted member's", restricted, req, err)
	}
	awaitKept(t, m)
	dispatch.SetDown(true)
	dispatch.SetMemberKind(fixtureOperator, projectaccess.MemberRestricted)
	answered := time.Now()
	into := func(outage time.Duration) {
		p := newKeptProcess(dispatch, m.Store)
		p.client.UseClock(func() time.Time { return answered.Add(outage) })
		m.Projects = p.client
	}

	for _, outage := range []time.Duration{time.Minute, 11 * time.Minute, 58 * time.Minute} {
		into(outage)
		when := outage.String() + " into an outage"
		served(when)
		refused(restricted, when)
		refused(unread, when)
	}
	into(61 * time.Minute)
	refused(fixtureOperator, "61 minutes into an outage")

	dispatch.SetDown(false)
	m.Projects = newKeptProcess(dispatch, m.Store).client
	s := sessions[fixtureOperator]
	if release, err := m.Values(ctx, s.grant, s.id, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || !errors.Is(err, errRestrictedMember) || len(release.Values) != 0 {
		t.Fatalf("Values(SHARED_TOKEN) under %s once Dispatch answers restricted = %v, %v; want it refused on that answer", fixtureOperator, release.Values, err)
	}
	requireGrantEnded(t, m, s.grant)
	awaitKept(t, m)
	dispatch.SetDown(true)
	m.Projects = newKeptProcess(dispatch, m.Store).client
	// The grant is over, so only a new request shows what the broker kept of that answer.
	_, err := s.ask("in the next outage")
	requireUncheckable(t, "Create(SHARED_OTHER) under "+fixtureOperator+" in the next outage", err, fixtureOperator)
}

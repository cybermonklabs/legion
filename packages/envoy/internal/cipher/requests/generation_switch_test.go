package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdNext has m's process hold the next profile generation prepared: file over store, under the
// configuration m's policy has with change made to it. It answers what activates that generation,
// as another process does.
func holdNext(t *testing.T, m *Machine, store secretstore.Store, file string, change func(*policy.Configuration)) (activate func()) {
	t.Helper()
	loader := policytest.Loader(store)
	loader.Configuration = *m.Policy.Get().Configuration()
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, file), loader.Configuration.RegisteredServices...)
	if change != nil {
		change(&loader.Configuration)
	}
	candidate, err := policy.NewCandidateOn(t.Context(), policytest.Bind(loader, m.Store), m.Clock)
	if err != nil {
		t.Fatalf("load the next generation: %v", err)
	}
	m.Policy.HoldCandidate(t.Context(), candidate, nil)
	return func() {
		t.Helper()
		if err := policytest.ActivateGeneration(t.Context(), loader, m.Store, m.Clock); err != nil {
			t.Fatalf("activate the next generation: %v", err)
		}
	}
}

// heldStore is a secret store whose List, while hold is set, says it was entered and answers only
// once its context ends. listing runs once, during the next List.
type heldStore struct {
	secretstore.Store
	hold    atomic.Bool
	entered chan struct{}
	listing atomic.Pointer[func()]
}

func (s *heldStore) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	if listing := s.listing.Swap(nil); listing != nil {
		(*listing)()
	}
	if s.hold.Load() {
		select {
		case s.entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.Store.List(ctx, prefix, opts)
}

// TestNoOperationAfterAnActivationWaitsForALoadOfTheOldPolicy: a reload of the served policy holds
// the policy's writer lock for a List that does not answer when the next generation activates. A
// request, a release and the proxy's read of a connection each go on under the new generation
// without that List answering.
//
// Control: take endPassed out of policy.Current.SelectPrepared, and each waits until the test gives up.
func TestNoOperationAfterAnActivationWaitsForALoadOfTheOldPolicy(t *testing.T) {
	t.Parallel()
	type scene struct {
		m             *Machine
		enr           string
		key           *ecdsa.PrivateKey
		grantID, held string
	}
	for _, row := range []struct {
		name string
		act  func(ctx context.Context, t *testing.T, s scene) error
	}{
		{"create", func(ctx context.Context, t *testing.T, s scene) error {
			request, err := s.m.Create(ctx, fixturePrincipal(t, s.m, s.enr), signRequest(t, s.m, s.key, "rotating the key", "DEEL_API_KEY"), "")
			if err == nil && request.State != "pending" {
				err = fmt.Errorf("the request is %s, not pending", request.State)
			}
			return err
		}},
		{"release", func(ctx context.Context, _ *testing.T, s scene) error {
			_, err := s.m.Values(ctx, s.grantID, s.enr, ReleaseCall{})
			return err
		}},
		{"airlock connection", func(ctx context.Context, _ *testing.T, s scene) error {
			conn, err := s.m.AirlockConnection(ctx, s.held)
			if err == nil && conn.Policy.Head.ProfileGeneration != s.m.Policy.Get().Head.ProfileGeneration {
				err = fmt.Errorf("the connection was decided under generation %d", conn.Policy.Head.ProfileGeneration)
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key, file := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
			if err != nil || release.Airlock == nil {
				t.Fatalf("Values before the activation = %+v, %v; want AUTO_TOKEN behind the airlock", release, err)
			}
			store := &heldStore{Store: fixtureStore(m), entered: make(chan struct{}, 1)}
			rebind(t, m, fenceLoader(t, store, file))
			served := m.Policy.Get().Head.ProfileGeneration
			activate := holdNext(t, m, fixtureStore(m), file, nil)

			ctx := testwait.Context(t)
			store.hold.Store(true)
			reloaded := make(chan error, 1)
			go func() { reloaded <- m.Policy.Refresh(ctx) }()
			testwait.Receive(t, "the served policy's reload to list its store", store.entered)
			activate()
			if err := row.act(ctx, t, scene{m, enr, key, grantID, release.Airlock.ProxyPassword}); err != nil {
				t.Fatalf("the %s after the activation = %v; want it to go on under the new generation", row.name, err)
			}
			if got := m.Policy.Get().Head.ProfileGeneration; got != served+1 {
				t.Fatalf("the process publishes generation %d; want %d", got, served+1)
			}
			if err := testwait.Receive(t, "the ended reload to answer", reloaded); !errors.Is(err, policy.ErrPolicyStale) {
				t.Errorf("the ended reload answered %v; want policy.ErrPolicyStale", err)
			}
		})
	}
}

// TestAnOperationOvertakenInItsCatchUpLoadGoesOn: a create and a release are each behind a peer's
// revision and take their catch-up load, and while it lists, the next generation activates and an
// owner's change follows as its next revision. That load can commit nothing, and nothing else in
// the process has met the new head. Each operation goes on under the new policy, the release with a
// load of its own there, since it needs the later revision validated.
//
// Control: have CatchUp answer the error of a load an activation overtook, and both are refused.
// Keep one budget for the whole operation, and the release is.
func TestAnOperationOvertakenInItsCatchUpLoadGoesOn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		act  func(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, grantID string) error
	}{
		{"create", func(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, _ string) error {
			request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "rotating the key", "DEEL_API_KEY"), "")
			if err == nil && request.State != "pending" {
				err = fmt.Errorf("the request is %s, not pending", request.State)
			}
			return err
		}},
		{"release", func(t *testing.T, m *Machine, enr string, _ *ecdsa.PrivateKey, grantID string) error {
			_, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key, file := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			peer := m.Policy
			store := &heldStore{Store: fixtureStore(m)}
			rebind(t, m, fenceLoader(t, store, file))
			served := m.Policy.Get().Head.ProfileGeneration
			next := fenceLoader(t, fixtureStore(m), policytest.NextGeneration(t, m.Policy, file))
			activate := holdNext(t, m, fixtureStore(m), file, nil)
			moveHead(t, m, peer, func() { unrelated(fixtureStore(m), "PEERS_KEY") })
			overtake := func() {
				activate()
				owner := policytest.Bound(t, next, m.Store, m.Clock)
				unrelated(fixtureStore(m), "OWNERS_KEY")
				if _, err := owner.RefreshOne(t.Context(), "OWNERS_KEY"); err != nil {
					t.Fatalf("commit the owner's change: %v", err)
				}
			}
			store.listing.Store(&overtake)

			if err := row.act(t, m, enr, key, grantID); err != nil {
				t.Fatalf("the overtaken %s = %v; want it to go on under the new policy", row.name, err)
			}
			if store.listing.Load() != nil {
				t.Fatalf("the %s took no catch-up load, so nothing overtook it", row.name)
			}
			set, head := m.Policy.Get(), headOf(t, m)
			if _, serves := set.Secrets["OWNERS_KEY"]; !serves || set.Head.ProfileGeneration != served+1 || set.Head.Revision != head.Revision {
				t.Errorf("the process publishes generation %d at revision %d, serving the owner's key=%t; want generation %d at the head's %d with it", set.Head.ProfileGeneration, set.Head.Revision, serves, served+1, head.Revision)
			}
		})
	}
}

// faultyHead is a headInMemory whose identity cannot be read while fails is set.
type faultyHead struct {
	*headInMemory
	fails atomic.Bool
}

func (h *faultyHead) PolicyIdentity(ctx context.Context) (policyrev.Head, error) {
	if h.fails.Load() {
		return policyrev.Head{}, errors.New("the database is unavailable")
	}
	return h.headInMemory.PolicyIdentity(ctx)
}

// newMintedRig is a Machine that serves the test minted kind, whose process serves profile
// generation 1, which binds the kind's name to old.example.com, and has loaded generation 2, which
// binds it to new.example.com, held prepared where holds is true. Everything is in memory.
func newMintedRig(t *testing.T, holds bool) (m *Machine, head *faultyHead, candidate policyrev.Candidate) {
	t.Helper()
	head = &faultyHead{headInMemory: &headInMemory{}}
	secrets := memory.New(policytest.Secret("DEEL_API_KEY", policy.OwnerShared, policy.TierAgent, "v"))
	loader := func(generation int, host string) policy.Loader {
		loader := policytest.Loader(secrets)
		loader.Revisions = head
		loader.Configuration.StoreProvider, loader.Configuration.SourcePrefix = memory.Name, "memory:"+policytest.Prefix
		loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[{"name":%q,"proxy":{"hosts":[%q],"headers":["Authorization"],"kind":"dpop","allow":[{"method":"POST","pathPrefix":"/api/v1/"}]}}]}`,
			generation, testMintedName, host))
		return loader
	}
	serving, err := policy.NewCurrentOn(t.Context(), loader(1, "old.example.com"), 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	next, err := policy.NewCandidateOn(t.Context(), loader(2, "new.example.com"), nil)
	if err != nil {
		t.Fatalf("load the candidate policy: %v", err)
	}
	candidate, _, _ = next.PreparedCandidate()
	if holds {
		serving.HoldCandidate(t.Context(), next, nil)
	}
	return &Machine{Policy: serving}, head, candidate
}

// mintedHost is the one host decided's rules bind the test minted kind's name to.
func mintedHost(decided AirlockPolicy) string {
	binding := decided.Rules.Lookup(testMintedName)
	if binding == nil || binding.Inline == nil {
		return ""
	}
	return strings.Join(binding.Inline.Hosts, ",")
}

// TestAnAirlockReadIsDecidedAtTheCommittedHead: the first read of a connection after an activation
// carries the new generation's rules, so the proxy refuses a host only the old ones bound; a policy
// a request was decided under before it no longer holds, and says it passed. The read needs no beat
// and no other operation to have switched the process first.
//
// Control: read the live set in airlockSet and not the set at the head, and the connection after the
// activation still binds old.example.com.
func TestAnAirlockReadIsDecidedAtTheCommittedHead(t *testing.T) {
	t.Parallel()
	m, head, candidate := newMintedRig(t, true)
	grants := &memoryGrants{}
	withMintedKind(m, grants, &mintedTokens{})
	held, _ := grants.grant(t, testEntryDigest, time.Now().Add(15*time.Minute))
	before, err := m.AirlockConnection(t.Context(), held)
	if err != nil || mintedHost(before.Policy) != "old.example.com" {
		t.Fatalf("AirlockConnection before the activation = host %q, %v; want old.example.com", mintedHost(before.Policy), err)
	}
	if holds, err := m.HoldsPolicy(t.Context(), before.Policy); err != nil || !holds {
		t.Fatalf("HoldsPolicy before the activation = %t, %v; want true", holds, err)
	}

	head.activate(candidate, time.Now())
	if holds, err := m.HoldsPolicy(t.Context(), before.Policy); err != nil || holds {
		t.Fatalf("HoldsPolicy of the old policy after the activation = %t, %v; want false", holds, err)
	}
	after, err := m.AirlockConnection(t.Context(), held)
	if err != nil || mintedHost(after.Policy) != "new.example.com" || after.Policy.Head.ProfileGeneration != 2 {
		t.Fatalf("AirlockConnection after the activation = host %q of generation %d, %v; want new.example.com of 2", mintedHost(after.Policy), after.Policy.Head.ProfileGeneration, err)
	}
	select {
	case <-before.Policy.Passed:
	default:
		t.Error("the policy of the connection read before the switch does not say it passed")
	}
	if live, err := m.HeadPolicy(t.Context()); err != nil || mintedHost(live) != "new.example.com" {
		t.Errorf("HeadPolicy = host %q, %v; want new.example.com", mintedHost(live), err)
	}
}

// TestAnAirlockReadThatCannotReachTheHeadIsRefused: where the head is of a generation the process
// does not hold, and where it cannot be read, no connection, no value and no policy is answered.
func TestAnAirlockReadThatCannotReachTheHeadIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		moves func(head *faultyHead, candidate policyrev.Candidate)
	}{
		{"a generation the process does not hold", func(head *faultyHead, candidate policyrev.Candidate) { head.activate(candidate, time.Now()) }},
		{"a head that cannot be read", func(head *faultyHead, _ policyrev.Candidate) { head.fails.Store(true) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, head, candidate := newMintedRig(t, false)
			grants, tokens := &memoryGrants{}, &mintedTokens{}
			withMintedKind(m, grants, tokens)
			held, grant := grants.grant(t, testEntryDigest, time.Now().Add(15*time.Minute))
			decided := m.airlockPolicyOf(m.live())
			row.moves(head, candidate)
			if conn, err := m.AirlockConnection(t.Context(), held); !errors.Is(err, policy.ErrPolicyStale) || conn.GrantID != "" {
				t.Errorf("AirlockConnection = %+v, %v; want policy.ErrPolicyStale and no grant", conn, err)
			}
			if _, _, err := m.AirlockValues(t.Context(), testMintedWord+":"+grant.ID); !errors.Is(err, policy.ErrPolicyStale) || tokens.count() != 0 {
				t.Errorf("AirlockValues = %v after %d mints; want policy.ErrPolicyStale and none", err, tokens.count())
			}
			if _, err := m.HeadPolicy(t.Context()); !errors.Is(err, policy.ErrPolicyStale) {
				t.Errorf("HeadPolicy = %v; want policy.ErrPolicyStale", err)
			}
			if holds, _ := m.HoldsPolicy(t.Context(), decided); holds {
				t.Error("HoldsPolicy = true; want no pass")
			}
		})
	}
}

// TestAMintedGrantOfAnEntryTheSwitchChangedIsRefused: a grant made before the switch, of an entry
// the new generation changes, is refused as it is on a broker started into that generation, by the
// first read after the activation, and nothing is minted for it.
func TestAMintedGrantOfAnEntryTheSwitchChangedIsRefused(t *testing.T) {
	t.Parallel()
	m, head, candidate := newMintedRig(t, true)
	grants, tokens := &memoryGrants{}, &mintedTokens{}
	withMintedKind(m, grants, tokens)
	m.Minted[0].Entry = func(set *policy.Set) (string, bool) {
		if set.Head.ProfileGeneration == 1 {
			return testEntryDigest, true
		}
		return otherEntryDigest, true
	}
	held, grant := grants.grant(t, testEntryDigest, time.Now().Add(15*time.Minute))
	if _, err := m.AirlockConnection(t.Context(), held); err != nil {
		t.Fatalf("AirlockConnection before the activation = %v", err)
	}
	head.activate(candidate, time.Now())
	if _, err := m.AirlockConnection(t.Context(), held); !errors.Is(err, ErrGrantNotLive) || !errors.As(err, new(grantOfAnotherEntry)) {
		t.Errorf("AirlockConnection after the activation = %v; want the refusal of a grant of another entry", err)
	}
	if _, _, err := m.AirlockValues(t.Context(), testMintedWord+":"+grant.ID); !errors.Is(err, ErrGrantNotLive) || tokens.count() != 0 {
		t.Errorf("AirlockValues after the activation = %v after %d mints; want ErrGrantNotLive and none", err, tokens.count())
	}
}

// TestAReleaseReadsTheStoreOfTheGenerationItIsDecidedUnder: the next generation's secret store is
// another one that holds the same names, so once it activates a grant's release reads its value
// there, and the store before it is read no more.
//
// Control: read the value from a store fixed at the process's start.
func TestAReleaseReadsTheStoreOfTheGenerationItIsDecidedUnder(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	old := fixtureStore(m)
	m.Secrets = nil
	next := memory.New(fixtureSecrets()...)
	next.Put(policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, "auto-next"))
	_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	if release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil || release.Values["AUTO_TOKEN"] != "auto-v1" {
		t.Fatalf("Values before the activation = %v, %v; want auto-v1", release.Values, err)
	}
	activate := holdNext(t, m, next, policytest.ProfilesFile(), nil)
	reads := old.Calls("read")
	activate()
	if release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil || release.Values["AUTO_TOKEN"] != "auto-next" {
		t.Fatalf("Values after the activation = %v, %v; want the new store's auto-next", release.Values, err)
	}
	if again := old.Calls("read") - reads; again != 0 {
		t.Errorf("the release after the activation read the old store %d times; want none", again)
	}
}

// TestAReasonIsHeldToThePolicyItsRequestIsDecidedUnder: the policy that checks projects activates
// after the process last switched, so the rule on a reason's projects, asked first of the policy the
// process still publishes, passes there. The request is then decided under the new one, and refused.
//
// Control: ask the rule in create alone, and the request is granted under a policy that forbids it.
func TestAReasonIsHeldToThePolicyItsRequestIsDecidedUnder(t *testing.T) {
	t.Parallel()
	for _, activated := range []bool{false, true} {
		t.Run(fmt.Sprintf("activated=%t", activated), func(t *testing.T) {
			t.Parallel()
			m, enr, key, _ := newFixture(t)
			dispatch := projectaccesstest.NewServer(t, nil, map[string]string{fixtureOperator: projectaccess.MemberFull})
			m.Projects, m.ProjectsUnder = projectaccess.New(dispatch.URL, dispatch.Account, nil), ProjectsByPolicy
			activate := holdNext(t, m, fixtureStore(m), policytest.ProfilesFile(), func(c *policy.Configuration) { c.ProjectChecks = true })
			if activated {
				activate()
			}
			request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, reasonNaming(record.MaxReasonProjects+1), "AUTO_TOKEN"), "")
			if !activated {
				if err != nil || request.State != "granted" || dispatch.Calls() != 0 {
					t.Fatalf("Create before the activation = %+v, %v after %d questions to Dispatch; want it granted with none", request, err, dispatch.Calls())
				}
				return
			}
			if !errors.Is(err, record.ErrRequestInvalid) {
				t.Fatalf("Create after the activation = %+v, %v; want record.ErrRequestInvalid", request, err)
			}
			if rows := committedOf(t, m); rows.requests != 0 {
				t.Errorf("the refused request wrote %+v; want no request", rows)
			}
		})
	}
}

// TestDispatchIsAskedAsTheCapturedPolicySays: under a policy that checks no project a Machine that
// holds a client asks Dispatch nothing, and the policy refuses a secret with a project tag as
// unchecked. Under one that checks projects the same Machine asks; with no client it refuses rather
// than leave the check out.
func TestDispatchIsAskedAsTheCapturedPolicySays(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	m.ProjectsUnder = ProjectsByPolicy
	dispatch := answerFrom(t, m, dispatchRows(publicTeam))
	retag(t, m, taggedSecret("PRIV_KEY", fixtureOperator, policy.TierAgent, privProject, "priv-v1"))
	ask := func(name string) (Request, error) {
		return m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read "+name, name), "")
	}

	if request, err := ask("AUTO_TOKEN"); err != nil || request.State != "granted" {
		t.Fatalf("Create(AUTO_TOKEN) with the checks off = %+v, %v; want it granted", request, err)
	}
	if request, err := ask("PRIV_KEY"); err == nil && request.State != "denied" {
		t.Fatalf("Create(PRIV_KEY) with the checks off = %+v; want no grant of a secret whose project nobody checks", request)
	}
	unchecked := false
	for _, refusal := range m.Policy.Get().Refused {
		unchecked = unchecked || refusal.Reason == policy.ReasonProjectUnchecked
	}
	if !unchecked || dispatch.Calls() != 0 {
		t.Fatalf("with the checks off the policy refuses %+v and Dispatch was asked %d times; want PRIV_KEY refused %s and no question", m.Policy.Get().Refused, dispatch.Calls(), policy.ReasonProjectUnchecked)
	}

	configure(t, m, policytest.ProfilesFile(), func(c *policy.Configuration) { c.ProjectChecks = true })
	request, err := ask("PRIV_KEY")
	deniedFor(t, "Create(PRIV_KEY) with the checks on, from a session naming no project", request, err, "PRIV_KEY", policy.ReasonProjectNotNamed)
	if dispatch.Calls() == 0 {
		t.Fatal("with the checks on Dispatch was asked nothing")
	}

	m.Projects = nil
	if request, err := ask("AUTO_TOKEN"); !errors.As(err, new(*projectaccess.MemberKindUncheckable)) {
		t.Fatalf("Create(AUTO_TOKEN) with the checks on and no client = %+v, %v; want a *projectaccess.MemberKindUncheckable", request, err)
	}
}

// overtakingAccess is a client of Dispatch that runs during once, before it answers the next
// question of a person's member kind, which a create asks once it has captured its policy.
type overtakingAccess struct {
	inner  projectaccess.Access
	during func()
}

func (a *overtakingAccess) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	return a.inner.Access(ctx, project, person)
}

func (a *overtakingAccess) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return a.inner.States(ctx, projects)
}

func (a *overtakingAccess) MemberKind(ctx context.Context, person string) (string, error) {
	if during := a.during; during != nil {
		a.during = nil
		during()
	}
	return a.inner.MemberKind(ctx, person)
}

// TestACreateOnlyTheOldPolicyRefusesIsGranted: the served policy refuses a request before it reads
// the head, for a max-grant the next policy does not set or a cap on the reason's projects the next
// policy does not ask. The next policy activates before the create's try, or while that try runs, in
// which case another operation has switched the process by the time the refusal is made. The request
// is granted under the new policy: the refusal is the old one's, and answers for nobody.
//
// Control: answer the refusal without asking for the head, and both max-grant rows are refused. Ask
// for the head with the policy published when the try ended, and the row it overtakes is. Hold the
// reason to the policy the process publishes, and the reason's row is.
func TestACreateOnlyTheOldPolicyRefusesIsGranted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, reason string
		during       bool
		change       func(*policy.Configuration)
		refusal      error
	}{
		{name: "a max-grant, before the try", reason: "read it", refusal: ErrGrantRequiresLifetime},
		{name: "a max-grant, during the try", reason: "read it", during: true, refusal: ErrGrantRequiresLifetime},
		{name: "a cap on the reason, before the try", reason: reasonNaming(record.MaxReasonProjects + 1),
			change: func(c *policy.Configuration) { c.ProjectChecks = false }, refusal: record.ErrRequestInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			m.ProjectsUnder = ProjectsByPolicy
			retag(t, m, retagged(t, fixtureStore(m), "AUTO_TOKEN", policy.TagMaxGrant, "1h"))
			next := memory.New(append(fixtureSecrets(), projectSecrets()...)...)
			activate := holdNext(t, m, next, policytest.ProfilesFile(), row.change)
			ask := func() (Request, error) {
				return m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, row.reason, "AUTO_TOKEN"), "")
			}
			if request, err := ask(); !errors.Is(err, row.refusal) {
				t.Fatalf("Create before the activation = %+v, %v; want %v", request, err, row.refusal)
			}
			overtaking := &overtakingAccess{inner: m.Projects}
			if row.during {
				m.Projects = overtaking
				overtaking.during = func() {
					activate()
					if err := m.Policy.FollowHead(t.Context()); err != nil {
						t.Fatalf("another operation's switch: %v", err)
					}
				}
			} else {
				activate()
			}
			request, err := ask()
			if overtaking.during != nil {
				t.Fatal("the create asked for no member kind, so nothing overtook it")
			}
			if err != nil || request.State != "granted" {
				t.Fatalf("Create across the activation = %+v, %v; want it granted under the new policy", request, err)
			}
		})
	}
}

// TestADecisionIsMadeWhereTheNewPolicySignsIn: a request waits for its person on a broker whose
// policy signs nobody in, and that policy finds no record to decide. Once the next policy, which
// turns sign-in on, has activated, the person's approval is made, though this process has not
// switched yet.
//
// Control: answer the old policy's refusal without asking for the head, and the approval finds no
// record.
func TestADecisionIsMadeWhereTheNewPolicySignsIn(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "rotating the key", "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want it pending", req, err)
	}
	setSignIn(t, m, false)
	session, err := m.signInToThePage(t.Context(), approver)
	if err != nil {
		t.Fatalf("sign %s in to the page: %v", approver, err)
	}
	// The scope is read here, since reading it after the activation would switch the process.
	scope := m.scopeForDecision(t.Context(), *req.RecordID)
	approve := func() (Decision, error) {
		return m.ApplyPageDecision(t.Context(), *req.RecordID, true, session, scope)
	}
	activate := holdNext(t, m, fixtureStore(m), policytest.ProfilesFile(), func(c *policy.Configuration) { c.SignInOff = false })
	if decision, err := approve(); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the approval before the activation = %+v, %v; want pgx.ErrNoRows", decision, err)
	}
	requireUndecided(t, m, req.ID)
	activate()
	if decision, err := approve(); err != nil || decision.GrantID == "" {
		t.Fatalf("the approval after the activation = %+v, %v; want a grant", decision, err)
	}
}

// TestARevokeWithholdsByTheNewProfiles: the served profiles file knows AUTO_TOKEN alone, and the next
// one adds a profile of the same source, which another process has already granted the session. The
// person who operates the session revokes its AUTO_TOKEN grant here, on the process that has not
// switched yet. That withholds the source, so the profile's grant ends too, whether the new file
// activates before the revoke or between its person rule and its transaction.
//
// Control: write the revoke in a transaction that does not hold the head, and the overtaken revoke
// leaves the profile's grant live.
func TestARevokeWithholdsByTheNewProfiles(t *testing.T) {
	t.Parallel()
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("during=%t", during), func(t *testing.T) {
			t.Parallel()
			m, enr, key := newAirlockFixture(t, policytest.KindsFile(`{"name": "AUTO_TOKEN", "proxy": "example"}`))
			_, source := grantOf(t, m, enr, key, "read the source", "AUTO_TOKEN")
			next := fenceLoader(t, fixtureStore(m), policytest.NextGeneration(t, m.Policy, proxiedProfileFile))
			activate := holdNext(t, m, fixtureStore(m), proxiedProfileFile, nil)
			var profile string
			overtake := func() {
				activate()
				peer := replicaOf(m, policytest.Bound(t, next, m.Store, m.Clock))
				_, profile = grantOf(t, peer, enr, key, "read its profile", "AUTO_TOKEN_PROXY")
			}
			if during {
				m.testRevokeHook = func() {
					m.testRevokeHook = nil
					overtake()
				}
			} else {
				overtake()
			}
			if err := m.RevokeByApprover(t.Context(), source, fixtureOperator, record.HumanActor(fixtureOperator)); err != nil {
				t.Fatalf("RevokeByApprover = %v; want the revoke made", err)
			}
			requireRevokedBy(t, m, source, fixtureOperator)
			requireRevokedBy(t, m, profile, fixtureOperator)
		})
	}
}

// TestAGrantEndsWhileTheSecretStoreIsDown: another process recorded a changed secret under the new
// generation, the secret store is down, and this process has not switched yet. A person's revoke of a
// grant still ends it, under the policy at the head.
//
// Control: have the switch describe the secrets that changed since the candidate was prepared
// (policy-switch-asks-the-store), and the process stays at the activated revision, below the head.
func TestAGrantEndsWhileTheSecretStoreIsDown(t *testing.T) {
	t.Parallel()
	file := policytest.KindsFile(`{"name": "AUTO_TOKEN", "proxy": "example"}`)
	m, enr, key := newAirlockFixture(t, file)
	_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	secrets := fixtureStore(m)
	next := fenceLoader(t, secrets, policytest.NextGeneration(t, m.Policy, file))
	activate := holdNext(t, m, secrets, file, nil)
	activate()
	peer := policytest.Bound(t, next, m.Store, m.Clock)
	head, err := policytest.CommitThrough(t.Context(), m.Store, peer, func() {
		secrets.Put(policytest.Secret("NEW_KEY", policy.OwnerShared, policy.TierHuman, "v"))
	})
	if err != nil {
		t.Fatalf("another process's load of the new secret: %v", err)
	}
	storeDown(m)

	if err := m.RevokeByApprover(t.Context(), grantID, fixtureOperator, record.HumanActor(fixtureOperator)); err != nil {
		t.Fatalf("RevokeByApprover with the store down = %v; want the revoke made", err)
	}
	requireRevokedBy(t, m, grantID, fixtureOperator)
	if got := m.Policy.Get().Head; got.Revision != head.Revision {
		t.Fatalf("the process publishes revision %d; want the head's, %d", got.Revision, head.Revision)
	}
}

// switchBelowTheHead has another process activate the next generation of file and then commit a revision
// of it, made by change, whose record does not make its digest here, as one another image wrote. m's
// process holds that generation prepared over secretStore and has not switched: its next operation
// publishes the activated revision. It answers that revision, and the other process's policy, which is at
// the head.
func switchBelowTheHead(t *testing.T, m *Machine, secretStore secretstore.Store, file string, change func(secrets *memory.Store)) (activated policyrev.Head, switched *policy.Current) {
	t.Helper()
	secrets := fixtureStore(m)
	loader := policytest.Loader(secrets)
	loader.Configuration = *m.Policy.Get().Configuration()
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, file), loader.Configuration.RegisteredServices...)
	holdNext(t, m, secretStore, file, nil)()
	activated = headOf(t, m)
	switched = policytest.Bound(t, loader, m.Store, m.Clock)
	head, err := policytest.CommitThrough(t.Context(), m.Store, switched, func() { change(secrets) })
	if err != nil {
		t.Fatalf("another process's load of the change: %v", err)
	}
	if _, err := m.Store.Pool.Exec(t.Context(), `update policy_revisions set snapshot_digest='sha256:counted-by-another-image' where revision=$1`, head.Revision); err != nil {
		t.Fatalf("record the head as another image counts it: %v", err)
	}
	return activated, switched
}

// storeDown has m's secret store fail every call from now on.
func storeDown(m *Machine) {
	for _, call := range []string{"list", "describe", "read"} {
		fixtureStore(m).Fail(call, errors.New("the secret store is down"))
	}
}

// TestACreateBelowTheHeadIsDecidedByTheHead: the activated revision holds AUTO_TOKEN to grants of an hour
// and the head to grants of a day, and the process's first operation asks for the default, twelve hours. It
// is granted under the head. With the secret store down nobody can decide it, so it is told to try again
// and not that the older revision refuses it.
//
// Control: testdata/mutants/requests-create-below-the-head-is-decided-there.patch.
func TestACreateBelowTheHeadIsDecidedByTheHead(t *testing.T) {
	t.Parallel()
	for _, down := range []bool{false, true} {
		t.Run(fmt.Sprintf("the secret store is down=%t", down), func(t *testing.T) {
			t.Parallel()
			file := policytest.ProfilesFile()
			m, enr, key, _ := newProfiledProjectFixture(t, file, publicTeam)
			retag(t, m, retagged(t, fixtureStore(m), "AUTO_TOKEN", policy.TagMaxGrant, "1h"))
			activated, _ := switchBelowTheHead(t, m, fixtureStore(m), file, func(secrets *memory.Store) {
				secrets.Put(retagged(t, secrets, "AUTO_TOKEN", policy.TagMaxGrant, "24h"))
			})
			if down {
				storeDown(m)
			}
			request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read it", "AUTO_TOKEN"), "")
			at := m.Policy.Get().Head.Revision
			if down {
				if !errors.Is(err, policy.ErrPolicyStale) || at != activated.Revision {
					t.Fatalf("Create with the store down = %+v, %v at revision %d; want policy.ErrPolicyStale at the activated %d", request, err, at, activated.Revision)
				}
				return
			}
			if head := headOf(t, m); err != nil || request.State != "granted" || at != head.Revision || at <= activated.Revision {
				t.Fatalf("Create = %+v, %v at revision %d; want it granted at the head's %d, after the activated %d", request, err, at, head.Revision, activated.Revision)
			}
		})
	}
}

// heldAnswers is a secret store whose Describe, while describes is set, and whose Read, while reads is, say
// that they were entered and answer once release closes or their context ends.
type heldAnswers struct {
	secretstore.Store
	describes, reads atomic.Bool
	entered, release chan struct{}
}

func newHeldAnswers(store secretstore.Store) *heldAnswers {
	return &heldAnswers{Store: store, entered: make(chan struct{}, 1), release: make(chan struct{})}
}

func (s *heldAnswers) wait(ctx context.Context, held *atomic.Bool) error {
	if !held.Load() {
		return nil
	}
	select {
	case s.entered <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *heldAnswers) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	if err := s.wait(ctx, &s.describes); err != nil {
		return secretstore.Listing{}, err
	}
	return s.Store.Describe(ctx, id, opts)
}

func (s *heldAnswers) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	if err := s.wait(ctx, &s.reads); err != nil {
		return "", err
	}
	return s.Store.Read(ctx, source, opts)
}

// TestAReleaseBelowTheHeadWaitsForTheReload: a process switches below the head while its reload still waits
// for a value that it reads, so nothing looks for the head yet. A release there waits, and lists nothing: a
// load of its own could be overtaken by another process's commit. Once the value answers, the reload reaches
// the head, which another process has moved again meanwhile, and the release goes on there.
//
// Control: testdata/mutants/requests-release-below-the-head-loads-for-itself.patch.
func TestAReleaseBelowTheHeadWaitsForTheReload(t *testing.T) {
	t.Parallel()
	const every = 10 * time.Minute
	file := policytest.ProfilesFile()
	m, enr, key, _ := newProfiledProjectFixture(t, file, publicTeam)
	_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	local := fixtureStore(m)
	login := policytest.TypeSecret("APP_KEY", policy.OwnerShared, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin))
	local.Put(login)
	store := newHeldAnswers(local)
	loader := policytest.Loader(store)
	loader.Configuration = *m.Policy.Get().Configuration()
	loader.Profiles = policytest.Profiles(t, file, loader.Configuration.RegisteredServices...)
	// The clock starts a period back, so the reload is dated now and no validation lies ahead of the database.
	clk := clocktest.New(time.Now().Add(-every))
	current, err := policy.NewCurrentOn(t.Context(), policytest.Bind(loader, m.Store), every, clk)
	if err != nil {
		t.Fatalf("load the policy whose reload is held: %v", err)
	}
	m = replicaOf(m, current)
	login.Value += "\n"
	local.Put(login)
	store.reads.Store(true)
	clk.AwaitArmedAt(t, "the next reload", clk.Now().Add(every))
	clk.Advance(every)
	testwait.Receive(t, "the reload to read the changed value", store.entered)

	activated, other := switchBelowTheHead(t, m, local, file, func(secrets *memory.Store) { unrelated(secrets, "PEERS_KEY") })
	if set, err := m.Policy.AtHeadGeneration(testwait.Context(t)); err != nil || set.Head.Revision != activated.Revision {
		t.Fatalf("the switch = %+v, %v; want the activated revision %d", set, err, activated.Revision)
	}
	lists := local.Calls("list")
	brief, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if release, err := m.Values(brief, grantID, enr, ReleaseCall{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a release before the reload has looked for the head = %+v, %v; want it to wait until its deadline", release, err)
	}
	if listed := local.Calls("list") - lists; listed != 0 {
		t.Fatalf("the release listed the store %d times; want it to leave that to the reload", listed)
	}

	head := moveHead(t, m, other, func() { unrelated(local, "OTHERS_KEY") })
	close(store.release)
	if release, err := m.Values(testwait.Context(t), grantID, enr, ReleaseCall{}); err != nil || m.Policy.Get().Head.Revision != head.Revision {
		t.Fatalf("the release once the reload goes on = %+v, %v at revision %d; want it made at the head's %d", release, err, m.Policy.Get().Head.Revision, head.Revision)
	}
}

// TestACallerWhoLeftBelowTheHeadLeavesNothing: a create, an approval and a release each wait for the head
// on a process that switched below it, and the caller leaves while the secret store is still being asked.
// The store then answers and the process reaches the head. The call wrote nothing that a decision or a
// release commits, and the same call made there does.
//
// Control: testdata/mutants/requests-caller-who-left-still-acts.patch.
func TestACallerWhoLeftBelowTheHeadLeavesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// ready makes what the call needs, and answers the call.
		ready func(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) (call func(context.Context) error)
	}{
		{"create", func(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) func(context.Context) error {
			principal, signed := fixturePrincipal(t, m, enr), signRequest(t, m, key, "read it", "DEEL_API_KEY")
			return func(ctx context.Context) error {
				_, err := m.Create(ctx, principal, signed, "")
				return err
			}
		}},
		{"approval", func(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) func(context.Context) error {
			pending, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read it", "DEEL_API_KEY"), "")
			if err != nil || pending.RecordID == nil {
				t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want it pending", pending, err)
			}
			session, err := m.signInToThePage(t.Context(), fixtureOperator)
			if err != nil {
				t.Fatalf("sign %s in to the page: %v", fixtureOperator, err)
			}
			shown := m.scopeForDecision(t.Context(), *pending.RecordID)
			return func(ctx context.Context) error {
				_, err := m.ApplyPageDecision(ctx, *pending.RecordID, true, session, shown)
				return err
			}
		}},
		{"release", func(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) func(context.Context) error {
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			return func(ctx context.Context) error {
				_, err := m.Values(ctx, grantID, enr, ReleaseCall{})
				return err
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			file := policytest.ProfilesFile()
			m, enr, key, _ := newProfiledProjectFixture(t, file, publicTeam)
			call := row.ready(t, m, enr, key)
			store := newHeldAnswers(fixtureStore(m))
			switchBelowTheHead(t, m, store, file, func(secrets *memory.Store) { unrelated(secrets, "PEERS_KEY") })
			before := committedOf(t, m)
			store.describes.Store(true)
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			answered := onItsOwn(func() (struct{}, error) { return struct{}{}, call(ctx) })
			testwait.Receive(t, "the reload to ask the secret store", store.entered)
			leave()
			close(store.release)
			if got := testwait.Receive(t, "the call whose caller left", answered); !errors.Is(got.err, context.Canceled) {
				t.Errorf("the %s whose caller left = %v; want context.Canceled", row.name, got.err)
			}
			_, err := m.Policy.Reached(testwait.Context(t))
			if at, head := m.Policy.Get().Head.Revision, headOf(t, m).Revision; err != nil || at != head {
				t.Fatalf("the process after the store answered = revision %d, %v; want the head's %d", at, err, head)
			}
			if after := committedOf(t, m); after != before {
				t.Errorf("the %s whose caller left leaves %+v; want the %+v from before it", row.name, after, before)
			}

			call = row.ready(t, m, enr, key)
			before = committedOf(t, m)
			if err := call(t.Context()); err != nil {
				t.Fatalf("the same %s at the head = %v; want it made", row.name, err)
			}
			if after := committedOf(t, m); after == before {
				t.Errorf("the same %s at the head leaves %+v, as before it; want it to write", row.name, after)
			}
		})
	}
}

// sharedFile serves SHARED_KEY, which anyone approves, by its own name and through the profile
// SHARED_READ, both behind the proxy.
var sharedFile = policytest.KindsFile(
	`{"name": "SHARED_KEY", "proxy": "example"}`,
	`{"name": "SHARED_READ", "source": "SHARED_KEY", "proxy": "example"}`,
)

// anyonesGrant is a live grant of name that every signed-in person who may see it may end, as the model
// judge's approval in anyone's stead leaves one.
func anyonesGrant(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, name string) string {
	t.Helper()
	_, grantID := approvedGrant(t, m, testAudience, enr, key, insider, name)
	if _, err := m.Store.Pool.Exec(t.Context(), `update grants set approver=$2 where id=$1`, grantID, record.AnyoneApprover); err != nil {
		t.Fatalf("leave the grant to anyone: %v", err)
	}
	return grantID
}

// TestAnEndBelowTheHeadIsHeldToTheHeadsProjects: the head gives SHARED_KEY to PRIV, this process publishes
// the revision before, which gives it to no project, and the secret store is down. A person outside PRIV is
// answered as for an unknown id, by the name and by a profile of it, whether they revoke, deny or dismiss; a
// person on PRIV's list does each, and denies on a page that another process served, of another scope. The
// process stays at the activated revision, approves and releases nothing and answers the proxy no policy.
//
// Control: testdata/mutants/requests-end-shows-its-own-projects.patch,
// testdata/mutants/requests-denial-below-the-head-waits-for-the-store.patch and
// testdata/mutants/requests-denial-below-the-head-keeps-its-scope.patch.
func TestAnEndBelowTheHeadIsHeldToTheHeadsProjects(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"SHARED_KEY", "SHARED_READ"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, enr, key, _ := newProfiledProjectFixture(t, sharedFile, publicTeam)
			grantID := anyonesGrant(t, m, enr, key, name)
			ask := func(box string) Request {
				t.Helper()
				session, sessionKey := newEnrollment(t, m.Store, "session", box+"-"+t.Name(), new(fixtureOperator), nil)
				req, err := m.Create(t.Context(), fixturePrincipal(t, m, session), signRequest(t, m, sessionKey, "read it", name), "")
				if err != nil || req.State != "pending" || req.RecordID == nil {
					t.Fatalf("Create(%s) = %+v, %v; want it pending", name, req, err)
				}
				return req
			}
			pending, expired := ask("box-pending"), ask("box-expired")
			if _, err := m.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at=now() - interval '1 minute' where id=$1`, expired.ID); err != nil {
				t.Fatalf("let the request expire: %v", err)
			}
			activated, _ := switchBelowTheHead(t, m, fixtureStore(m), sharedFile, func(secrets *memory.Store) {
				secrets.Put(taggedSecret("SHARED_KEY", policy.OwnerShared, policy.TierHuman, privProject, "shared-v1"))
			})
			storeDown(m)

			requireRevokedAsUnknown(t, m, grantID, outsider, "a grant of "+name)
			if dec, err := m.ApplyDecision(t.Context(), *pending.RecordID, false, outsider); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("the denial of a person outside PRIV = %+v, %v; want pgx.ErrNoRows", dec, err)
			}
			if d, err := m.Dismiss(t.Context(), *expired.RecordID, outsider); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("the dismissal of a person outside PRIV = %+v, %v; want pgx.ErrNoRows", d, err)
			}
			if dec, err := m.ApplyDecision(t.Context(), *pending.RecordID, true, insider); !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("an approval below the head = %+v, %v; want policy.ErrPolicyStale", dec, err)
			}
			requireUndecided(t, m, pending.ID)
			if release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("a release below the head = %+v, %v; want policy.ErrPolicyStale", release, err)
			}
			if _, err := m.HeadPolicy(t.Context()); !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("the proxy's policy below the head = %v; want policy.ErrPolicyStale", err)
			}

			if err := m.RevokeByApprover(t.Context(), grantID, insider, record.HumanActor(insider)); err != nil {
				t.Fatalf("the revoke of a person on PRIV's list = %v; want it made", err)
			}
			requireRevokedBy(t, m, grantID, insider)
			session, err := m.signInToThePage(t.Context(), insider)
			if err != nil {
				t.Fatalf("sign %s in to the page: %v", insider, err)
			}
			const shown = "the scope that a process at the head showed"
			if dec, err := m.ApplyPageDecision(t.Context(), *pending.RecordID, false, session, shown); err != nil || dec.State != "denied" {
				t.Fatalf("the denial of a person on PRIV's list = %+v, %v; want it denied", dec, err)
			}
			var recorded string
			if err := m.Store.Pool.QueryRow(t.Context(), `select detail->>'scope_digest' from audit where request_id=$1 and kind='request.denied'`, pending.ID).Scan(&recorded); err != nil || recorded != shown {
				t.Fatalf("the denial's row names the scope %q, %v; want the one the person saw", recorded, err)
			}
			if d, err := m.Dismiss(t.Context(), *expired.RecordID, insider); err != nil || !d.Wrote {
				t.Fatalf("the dismissal of a person on PRIV's list = %+v, %v; want it written", d, err)
			}
			if got := m.Policy.Get().Head; got.Revision != activated.Revision {
				t.Fatalf("the process publishes revision %d; want the activated %d, or this proves nothing of a process below the head", got.Revision, activated.Revision)
			}
		})
	}
}

// TestAnOutageEndsAsASwitchedProcessDoes: the secret store goes down while one process is at the head and
// one switched below it. The head puts SHARED_KEY in PRIV, and its profiles file no longer has SHARED_OLD,
// a profile of that key. Each process is asked for the same ends, of grants and requests made alike: a live
// grant, one that has ended, and a grant and a request of the profile that left. Both answer alike and
// leave the same, to a person outside PRIV and to one on its list.
//
// Control: testdata/mutants/requests-end-shows-its-own-projects.patch.
func TestAnOutageEndsAsASwitchedProcessDoes(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProfiledProjectFixture(t, policytest.KindsFile(
		`{"name": "SHARED_KEY", "proxy": "example"}`,
		`{"name": "SHARED_READ", "source": "SHARED_KEY", "proxy": "example"}`,
		`{"name": "SHARED_OLD", "source": "SHARED_KEY", "proxy": "example"}`,
	), publicTeam)
	type subjects struct {
		live, ended, left string
		pending, expired  []Request
	}
	prepare := func(process string) (s subjects) {
		t.Helper()
		session := func(use string) (string, *ecdsa.PrivateKey) {
			return newEnrollment(t, m.Store, "session", process+"-"+use+"-"+t.Name(), new(fixtureOperator), nil)
		}
		grant := func(use, name string) string {
			enr, key := session(use)
			return anyonesGrant(t, m, enr, key, name)
		}
		s.live, s.ended, s.left = grant("live", "SHARED_KEY"), grant("ended", "SHARED_KEY"), grant("left", "SHARED_OLD")
		if err := m.RevokeByApprover(t.Context(), s.ended, insider, record.HumanActor(insider)); err != nil {
			t.Fatalf("end a grant before the switch: %v", err)
		}
		for _, name := range []string{"SHARED_KEY", "SHARED_OLD"} {
			for _, asked := range []*[]Request{&s.pending, &s.expired} {
				enr, key := session(fmt.Sprintf("asks-%s-%t", name, asked == &s.expired))
				req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read it", name), "")
				if err != nil || req.State != "pending" || req.RecordID == nil {
					t.Fatalf("Create(%s) = %+v, %v; want it pending", name, req, err)
				}
				*asked = append(*asked, req)
			}
		}
		for _, req := range s.expired {
			if _, err := m.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at=now() - interval '1 minute' where id=$1`, req.ID); err != nil {
				t.Fatalf("let the request expire: %v", err)
			}
		}
		return s
	}
	ofSwitched, ofBelow := prepare("switched"), prepare("below")
	activated, switched := switchBelowTheHead(t, m, fixtureStore(m), sharedFile, func(secrets *memory.Store) {
		secrets.Put(taggedSecret("SHARED_KEY", policy.OwnerShared, policy.TierHuman, privProject, "shared-v1"))
	})
	storeDown(m)

	// said is what p answers to each end of s and what that end leaves, with no id in it.
	said := func(p *Machine, s subjects) string {
		t.Helper()
		var lines []string
		for _, login := range []string{outsider, insider} {
			for _, grant := range []struct{ what, id string }{{"a live grant", s.live}, {"a grant that has ended", s.ended}, {"a grant of the profile that left", s.left}} {
				answer := fmt.Sprint(p.RevokeByApprover(t.Context(), grant.id, login, record.HumanActor(login)))
				var by string
				if err := m.Store.Pool.QueryRow(t.Context(), `select coalesce(revoked_by, 'nobody') from grants where id=$1`, grant.id).Scan(&by); err != nil {
					t.Fatalf("read grant %s: %v", grant.id, err)
				}
				lines = append(lines, fmt.Sprintf("%s revokes %s: %s, ended by %s", login, grant.what, strings.ReplaceAll(answer, grant.id, "ID"), by))
			}
			session, err := p.signInToThePage(t.Context(), login)
			if err != nil {
				t.Fatalf("sign %s in to the page: %v", login, err)
			}
			for i, name := range []string{"SHARED_KEY", "SHARED_OLD"} {
				denied, dismissed := s.pending[i], s.expired[i]
				_, shown, err := p.RecordScope(t.Context(), *denied.RecordID)
				if err != nil {
					t.Fatalf("read the scope of the request for %s: %v", name, err)
				}
				noID := strings.NewReplacer(*denied.RecordID, "ID", denied.ID, "ID", *dismissed.RecordID, "ID", dismissed.ID, "ID")
				dec, err := p.ApplyPageDecision(t.Context(), *denied.RecordID, false, session, shown)
				var state string
				if err := m.Store.Pool.QueryRow(t.Context(), `select state from requests where id=$1`, denied.ID).Scan(&state); err != nil {
					t.Fatalf("read request %s: %v", denied.ID, err)
				}
				lines = append(lines, noID.Replace(fmt.Sprintf("%s denies a request for %s: %q, %v, left %s", login, name, dec.State, err, state)))
				d, err := p.Dismiss(t.Context(), *dismissed.RecordID, login)
				lines = append(lines, noID.Replace(fmt.Sprintf("%s dismisses an expired request for %s: wrote=%t, %v", login, name, d.Wrote, err)))
			}
			if login == outsider {
				requireGrantLive(t, m, s.live)
			}
		}
		requireRevokedBy(t, m, s.live, insider)
		return strings.Join(lines, "\n")
	}
	want := said(replicaOf(m, switched), ofSwitched)
	if got := said(m, ofBelow); got != want {
		t.Errorf("the process below the head answers:\n%s\n\nwant what the process at the head answers:\n%s", got, want)
	}
	if below, at, head := m.Policy.Get().Head.Revision, switched.Get().Head.Revision, headOf(t, m).Revision; below != activated.Revision || at != head {
		t.Fatalf("the processes publish revisions %d and %d; want the activated %d and the head's %d, or they were not compared", below, at, activated.Revision, head)
	}
}

// TestAnEndRunsAgainWhereItsProjectsMove: another process gives SHARED_KEY to PRIV after the person rule let
// a person outside PRIV see its grant, and before their revoke's transaction. The revoke runs again under
// the head's projects and ends nothing.
//
// Control: testdata/mutants/requests-end-ignores-moved-projects.patch.
func TestAnEndRunsAgainWhereItsProjectsMove(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newProfiledProjectFixture(t, sharedFile, publicTeam)
	grantID := anyonesGrant(t, m, enr, key, "SHARED_KEY")
	loader := policytest.Loader(fixtureStore(m))
	loader.Configuration = *m.Policy.Get().Configuration()
	loader.Profiles = policytest.Profiles(t, sharedFile, loader.Configuration.RegisteredServices...)
	peer := policytest.Bound(t, loader, m.Store, m.Clock)
	m.testRevokeHook = func() {
		m.testRevokeHook = nil
		if _, err := policytest.CommitThrough(t.Context(), m.Store, peer, func() {
			fixtureStore(m).Put(taggedSecret("SHARED_KEY", policy.OwnerShared, policy.TierHuman, privProject, "shared-v1"))
		}); err != nil {
			t.Fatalf("another process's load of the change: %v", err)
		}
	}
	if err := m.RevokeByApprover(t.Context(), grantID, outsider, record.HumanActor(outsider)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the overtaken revoke of a person outside PRIV = %v; want pgx.ErrNoRows", err)
	}
	if m.testRevokeHook != nil {
		t.Fatal("nothing overtook the revoke, so this proves nothing")
	}
	requireGrantLive(t, m, grantID)
}

// takingPod is an AirlockPod that holds no value and takes every hand-off, so a test reads the
// handed value as the proxy's next call would.
type takingPod struct{ handed *HandedValues }

func (p *takingPod) HoldsValues(string) bool { return false }

func (p *takingPod) HandOff(_ string, _ *time.Time, handed *HandedValues) bool {
	p.handed = handed
	return true
}

// TestAHeldValueIsNotHandedOutPastItsBinding: a release mints GCP_FLEET's token under the account the
// configuration binds it to, and the pod's proxy holds that token. The next policy serves the same
// secrets, so their version (policy.Set.Version) does not move, and only its bindings differ. After
// the switch the held token goes to nobody: a policy that keeps the binding has a new one minted,
// and one that removes it answers none. With no switch the held token is what the proxy gets.
//
// Control: hold a value to the version of the served secrets alone, and the token minted under the
// removed binding is handed out.
func TestAHeldValueIsNotHandedOutPastItsBinding(t *testing.T) {
	t.Parallel()
	binding := map[string]string{"GCP_FLEET": "robot-1@acme-deployment.iam.gserviceaccount.com"}
	for _, row := range []struct {
		name     string
		switches bool
		next     map[string]string
		want     string
	}{
		{"no switch", false, nil, "minted-1"},
		{"the next policy keeps the binding", true, binding, "minted-2"},
		{"the next policy removes the binding", true, nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			file := policytest.KindsFile()
			m, enr, key := newAirlockFixture(t, file)
			m.AirlockProxyURL, m.ProxyRoots = testProxyURL, func() string { return testCACertificate }
			pod, mints := &takingPod{}, 0
			m.AirlockPod = pod
			m.Minters = map[string]TypeMinter{policy.TypeGoogleServiceAccount: {
				Metadata: func(context.Context, secrets.MintRequest) (secrets.Metadata, error) {
					return secrets.Metadata{CheckMints: true}, nil
				},
				Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
					if req.BoundAccount == "" {
						return secrets.Minted{}, errors.New("the configuration binds the secret to no account")
					}
					mints++
					return secrets.Minted{Value: fmt.Sprintf("minted-%d", mints)}, nil
				},
			}}
			fixtureStore(m).Put(policytest.Proxied(policytest.TypeSecret("GCP_FLEET", fixtureOperator, policy.TierAgent,
				policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount)), "example"))
			configure(t, m, file, func(c *policy.Configuration) { c.ServiceAccounts = binding })
			request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequestFor(t, m, key, 3600, "GCP_FLEET"), "")
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create(GCP_FLEET) = %+v, %v; want a grant at once", request, err)
			}
			if _, err := m.Values(t.Context(), *request.GrantID, enr, ReleaseCall{}); err != nil || pod.handed == nil || mints != 1 {
				t.Fatalf("Values = %v after %d mints, a hand-off taken=%t; want one minted value handed to the proxy", err, mints, pod.handed != nil)
			}
			activate := holdNext(t, m, fixtureStore(m), file, func(c *policy.Configuration) { c.ServiceAccounts = row.next })
			served := m.Policy.Get().Version
			if row.switches {
				activate()
			}

			values, _, err := pod.handed.Read(t.Context())
			if got := values["GCP_FLEET"].Slots[SlotValue]; got != row.want || (err == nil) != (row.want != "") {
				t.Fatalf("the read of the held value = %q, %v; want %q", got, err, row.want)
			}
			if row.want == "" && !errors.Is(err, ErrMintFailed) {
				t.Fatalf("the read after the binding went = %v; want the mint refused, ErrMintFailed", err)
			}
			if now := m.Policy.Get().Version; now != served {
				t.Fatalf("the served secrets moved from version %s to %s; want them equal, or this proves nothing of the bindings", served, now)
			}
			if held := m.PolicyVersion() == pod.handed.Version(); held == row.switches {
				t.Errorf("the proxy may spend the held value = %t after a switch=%t; want it spent under its own policy alone", held, row.switches)
			}
		})
	}
}

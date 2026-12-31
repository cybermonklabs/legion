package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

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

type embeddedProjectAccess = projectaccess.Access

// overtakingAccess is a client of Dispatch that runs during once, before it answers the next
// question of a person's member kind, which a create asks once it has captured its policy.
type overtakingAccess struct {
	embeddedProjectAccess
	during func()
}

func (a *overtakingAccess) MemberKind(ctx context.Context, person string) (string, error) {
	if during := a.during; during != nil {
		a.during = nil
		during()
	}
	return a.embeddedProjectAccess.MemberKind(ctx, person)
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
			overtaking := &overtakingAccess{embeddedProjectAccess: m.Projects}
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
// (policy-switch-asks-the-store), and the revoke fails and the grant stays live.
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
	for _, call := range []string{"list", "describe", "read"} {
		secrets.Fail(call, errors.New("the secret store is down"))
	}

	if err := m.RevokeByApprover(t.Context(), grantID, fixtureOperator, record.HumanActor(fixtureOperator)); err != nil {
		t.Fatalf("RevokeByApprover with the store down = %v; want the revoke made", err)
	}
	requireRevokedBy(t, m, grantID, fixtureOperator)
	if got := m.Policy.Get().Head; got.Revision != head.Revision {
		t.Fatalf("the process publishes revision %d; want the head's, %d", got.Revision, head.Revision)
	}
}

// TestAHeldValueIsNotHandedOutPastItsBinding: the session receives a placeholder and the proxy's
// first value read mints the token. A policy switch leaves the secret version unchanged but makes
// that token ineligible for the proxy's cache. A new read mints if the binding remains and refuses
// without a mint or a grant use if the binding was removed.
//
// Control: return policy.Set.Version from AirlockValues and PolicyVersion. The old value then
// still matches the version the proxy compares it with after the switch.
func TestAHeldValueIsNotHandedOutPastItsBinding(t *testing.T) {
	t.Parallel()
	const (
		name    = "GCP_FLEET"
		account = "robot-1@acme-deployment.iam.gserviceaccount.com"
	)
	binding := map[string]string{name: account}
	for _, row := range []struct {
		name     string
		switches bool
		next     map[string]string
		want     string
		mints    int32
	}{
		{"no switch", false, nil, "minted-1", 1},
		{"the next policy keeps the binding", true, binding, "minted-2", 2},
		{"the next policy removes the binding", true, nil, "", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			file := policytest.KindsFile()
			m, enr, key := newAirlockFixture(t, file)
			m.AirlockProxyURL, m.ProxyRoots = testProxyURL, func() string { return testCACertificate }
			var mints atomic.Int32
			iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/-/serviceAccounts/"+account+":generateAccessToken" {
					t.Errorf("IAM received %s %s; want a token request for %s", r.Method, r.URL.Path, account)
					http.Error(w, "invalid token request", http.StatusBadRequest)
					return
				}
				_, _ = fmt.Fprintf(w, `{"accessToken":"minted-%d"}`, mints.Add(1))
			}))
			t.Cleanup(iam.Close)
			minter := &secrets.GoogleServiceAccount{
				BaseURL: iam.URL, HTTP: iam.Client(), Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "broker-own-not-a-secret"}),
			}
			m.Minters[policy.TypeGoogleServiceAccount] = TypeMinter{Metadata: minter.Metadata, Mint: minter.Mint}
			fixtureStore(m).Put(policytest.Proxied(policytest.TypeSecret(name, fixtureOperator, policy.TierAgent,
				policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount)), "example"))
			configure(t, m, file, func(c *policy.Configuration) { c.ServiceAccounts = binding })
			request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequestFor(t, m, key, 3600, name), "")
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create(GCP_FLEET) = %+v, %v; want a grant at once", request, err)
			}
			grantID := *request.GrantID
			release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
			if err != nil || release.Airlock == nil || len(release.Values) != 0 || mints.Load() != 0 {
				t.Fatalf("Values = %+v, %v with %d mints; want only an Airlock placeholder", release, err, mints.Load())
			}
			wellFormed(t, name, release.Airlock.Names[name].Slots[SlotValue])
			conn, err := m.AirlockConnection(t.Context(), release.Airlock.ProxyPassword)
			if err != nil || conn.GrantID != grantID {
				t.Fatalf("AirlockConnection = grant %q, %v; want %s", conn.GrantID, err, grantID)
			}
			held, heldVersion, err := m.AirlockValues(t.Context(), conn.GrantID)
			if got := held[name].Slots[SlotValue]; got != "minted-1" || err != nil || mints.Load() != 1 || heldVersion == "" || heldVersion != m.PolicyVersion() {
				t.Fatalf("first AirlockValues = %q, %q, %v with %d mints; want minted-1 at the current value version", got, heldVersion, err, mints.Load())
			}
			served := m.Policy.Get().Version
			if row.switches {
				holdNext(t, m, fixtureStore(m), file, func(c *policy.Configuration) { c.ServiceAccounts = row.next })()
			}
			if _, err := m.HeadPolicy(t.Context()); err != nil {
				t.Fatalf("HeadPolicy = %v", err)
			}
			if now := m.Policy.Get().Version; now != served {
				t.Fatalf("the served secrets moved from version %s to %s; want them equal", served, now)
			}
			if reusable := heldVersion == m.PolicyVersion(); reusable == row.switches {
				t.Fatalf("the first value is eligible for reuse = %t after a switch=%t", reusable, row.switches)
			}

			values, version := held, heldVersion
			before := committedOf(t, m)
			if row.switches {
				values, version, err = m.AirlockValues(t.Context(), grantID)
			}
			if row.want == "" {
				if !errors.Is(err, ErrMintFailed) || !errors.Is(err, secrets.ErrMintNotBound) || len(values) != 0 || version != "" || mints.Load() != row.mints {
					t.Fatalf("AirlockValues without a binding = %v, %q, %v with %d mints; want ErrMintFailed wrapping ErrMintNotBound and no value or new mint", values, version, err, mints.Load())
				}
				refused, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
				if !errors.Is(err, ErrMintFailed) || !errors.Is(err, secrets.ErrMintNotBound) || refused.Airlock != nil || len(refused.Values) != 0 || mints.Load() != row.mints {
					t.Fatalf("Values without a binding = %+v, %v with %d mints; want the metadata refusal and no placeholder or new mint", refused, err, mints.Load())
				}
				if after := committedOf(t, m); after != before {
					t.Fatalf("the refused releases committed rows: %+v before, %+v after", before, after)
				}
				return
			}
			if got := values[name].Slots[SlotValue]; got != row.want || err != nil || version != m.PolicyVersion() || mints.Load() != row.mints {
				t.Fatalf("the proxy's eligible value = %q, %q, %v with %d mints; want %q at the current value version with %d mints", got, version, err, mints.Load(), row.want, row.mints)
			}
		})
	}
}

package requests

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fenceLoader is the loader of a fixture's policy over secrets: fixtureService registered, as
// every fixture of this package registers it, and file as its profiles file, none for "". A
// replica's loader must be its fixture's own, or the two commit different configurations.
func fenceLoader(t *testing.T, secrets secretstore.Store, file string) policy.Loader {
	t.Helper()
	loader := policytest.Loader(secrets, fixtureService)
	if file != "" {
		loader.Profiles = policytest.Profiles(t, file, fixtureService)
	}
	return loader
}

// replicaOf is another broker process beside m: a Machine of its own over m's database and store,
// deciding under cur, its own policy, which holds its settings, through a chain verifier of its own
// that reads cur's judge tags (NewChainVerifier), as each cipherd process holds one.
func replicaOf(m *Machine, cur *policy.Current) *Machine {
	r := &Machine{
		Store: m.Store, Policy: cur, Secrets: m.Secrets, PendingTTL: m.PendingTTL,
		Audience: m.Audience, EdgeAudience: m.EdgeAudience, Skew: m.Skew, Replay: m.Replay,
		Clock: m.Clock, Log: m.Log, ServicesByAccount: m.ServicesByAccount,
		Persons: m.Persons, Subjects: m.Subjects, Assignees: m.Assignees,
		Minters: m.Minters, GiveBacks: m.GiveBacks, AirlockProxyURL: m.AirlockProxyURL, ProxyRoots: m.ProxyRoots,
		Judge: m.Judge, Projects: m.Projects, ProjectsUnder: m.ProjectsUnder, Exchange: m.Exchange, Groups: m.Groups,
	}
	r.Chain = NewChainVerifier(m.Store, m.Audience, m.Skew, cur)
	if m.Chain != nil {
		r.Chain.Groups = m.Chain.Groups
	}
	return r
}

// behind makes m the replica that falls behind: m goes on deciding, under a policy of its own
// that reads the store through view, a policytest.StaleStore that lists live and counts each
// listing (ListCount) and can hold one (FirstList), with a chain verifier on that policy; the
// policy m held goes on as the other replica's, ahead, whose loads commit each change a row makes
// to the store. loader is m's fixture's own loader (fenceLoader). Both start at the head.
func behind(t *testing.T, m *Machine, loader policy.Loader) (ahead *policy.Current, view *policytest.StaleStore) {
	t.Helper()
	view = &policytest.StaleStore{Store: loader.Store}
	loader.Store = view
	ahead = m.Policy
	rebind(t, m, loader)
	if m.Policy.Get().Head.Revision != ahead.Get().Head.Revision {
		t.Fatalf("the replicas start at revisions %d and %d; want one head", m.Policy.Get().Head.Revision, ahead.Get().Head.Revision)
	}
	return ahead, view
}

// rebind gives m a policy of its own, loader's first load on m's database and m's clock, and a
// chain verifier that reads that policy's judge tags, keeping the group reader m's verifier had.
func rebind(t *testing.T, m *Machine, loader policy.Loader) {
	t.Helper()
	m.Policy = policytest.Bound(t, loader, m.Store, m.Clock)
	var groups record.Groups
	if m.Chain != nil {
		groups = m.Chain.Groups
	}
	m.Chain = NewChainVerifier(m.Store, m.Audience, m.Skew, m.Policy)
	m.Chain.Groups = groups
}

// headOf is the committed head as m's database holds it.
func headOf(t *testing.T, m *Machine) policyrev.Head {
	t.Helper()
	head, err := store.ReadPolicyIdentity(t.Context(), m.Store.Pool)
	if err != nil {
		t.Fatalf("read the policy head: %v", err)
	}
	return head
}

// moveHead is policytest.CommitThrough on the test's goroutine, over m's store, failing t when no
// revision commits.
func moveHead(t *testing.T, m *Machine, ahead *policy.Current, change func()) policyrev.Head {
	t.Helper()
	head, err := policytest.CommitThrough(t.Context(), m.Store, ahead, change)
	if err != nil {
		t.Fatalf("move the head: %v", err)
	}
	return head
}

// retagged is the secret local holds as name with tag set to value, ready to Put back.
func retagged(t *testing.T, local *memory.Store, name, tag, value string) memory.Secret {
	t.Helper()
	s, ok := local.Get(policytest.ID(name))
	if !ok {
		t.Fatalf("the store holds no %s", name)
	}
	s.Tags = maps.Clone(s.Tags)
	s.Tags[tag] = value
	return s
}

// unrelated adds a secret no row asks for under name, so the revision it makes allows whatever
// the one before it allowed.
func unrelated(local *memory.Store, name string) {
	local.Put(policytest.Secret(name, otherPerson, policy.TierAgent, strings.ToLower(name)+"-v1"))
}

// committedRows is everything a decision, a reuse or a release commits: requests and those decided,
// credential-request records and their events, grants and those revoked, and audit rows other
// than policy.changed, which a moving head writes. storetest gives each test a database of its
// own, so they are the test's alone.
type committedRows struct{ requests, decided, records, events, grants, revoked, audits int }

func committedOf(t *testing.T, m *Machine) committedRows {
	t.Helper()
	var c committedRows
	if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from requests), (select count(*) from requests where state <> 'pending'),
		(select count(*) from credential_requests), (select count(*) from credential_request_events),
		(select count(*) from grants), (select count(*) from grants where revoked_at is not null),
		(select count(*) from audit where kind <> 'policy.changed')`).
		Scan(&c.requests, &c.decided, &c.records, &c.events, &c.grants, &c.revoked, &c.audits); err != nil {
		t.Fatalf("count the committed rows: %v", err)
	}
	return c
}

// requireRevision holds requestID's request to revision, the revision its decision recorded.
func requireRevision(t *testing.T, m *Machine, requestID string, revision int64) {
	t.Helper()
	var got *int64
	if err := m.Store.Pool.QueryRow(t.Context(), `select policy_revision from requests where id=$1`, requestID).Scan(&got); err != nil {
		t.Fatalf("read request %s's revision: %v", requestID, err)
	}
	if got == nil {
		t.Fatalf("request %s records no policy revision; want %d", requestID, revision)
	}
	if *got != revision {
		t.Fatalf("request %s records policy revision %d; want %d", requestID, *got, revision)
	}
}

// requireUndecided holds requestID's request pending, with no grant.
func requireUndecided(t *testing.T, m *Machine, requestID string) {
	t.Helper()
	var state string
	var grants int
	if err := m.Store.Pool.QueryRow(t.Context(), `select state, (select count(*) from grants where request_id=$1) from requests where id=$1`, requestID).Scan(&state, &grants); err != nil {
		t.Fatalf("read request %s: %v", requestID, err)
	}
	if state != "pending" || grants != 0 {
		t.Fatalf("request %s is %s with %d grants; want it pending with none", requestID, state, grants)
	}
}

// requireReleasedUnder holds grantID to one grant.used row, recording revision.
func requireReleasedUnder(t *testing.T, m *Machine, grantID string, revision policyrev.Head) {
	t.Helper()
	used := grantUsedDetails(t, m, grantID)
	if len(used) != 1 || used[0]["policy_revision"] != revision.RevisionString() {
		t.Fatalf("grant %s's grant.used rows = %+v; want one recording policy revision %s", grantID, used, revision.RevisionString())
	}
}

// requireEndedByTheHead holds grantID ended for good by the release re-check, once, which is the
// new revision's own end of it, written under that revision's fence, and released nowhere.
func requireEndedByTheHead(t *testing.T, m *Machine, grantID string) {
	t.Helper()
	if by, audits := endedForGood(t, m, grantID); by != GrantEndedActor || audits != 1 {
		t.Fatalf("grant %s revoked by %q with %d grant.revoked rows; want the new revision's one end, by %s", grantID, by, audits, GrantEndedActor)
	}
	if used := grantUsedDetails(t, m, grantID); len(used) != 0 {
		t.Fatalf("grant %s has grant.used rows %+v; want none", grantID, used)
	}
}

// behindScene is one fenced path on a replica behind the head: m is the replica, on its own
// policy, which reads the store through view (behind); ahead is the other replica's policy; local
// is the store both read. narrow is the change of the store whose revision refuses act, and
// narrowsRows says that it changes the policy store's rows alone, which a replica behind takes from
// the database with no listing; act drives the path through m; allowed holds what act did under a
// revision that still allows it, head, and refused what act answered under one that refuses it.
type behindScene struct {
	m       *Machine
	ahead   *policy.Current
	view    *policytest.StaleStore
	local   *memory.Store
	narrow  func(t *testing.T)
	act     func(t *testing.T) error
	allowed func(t *testing.T, head policyrev.Head, err error)
	refused func(t *testing.T, head policyrev.Head, err error)
	// narrowsRows is set beside a narrow of the policy store's rows alone.
	narrowsRows bool
}

// newBehindScene is a behindScene of m, whose fixture loads file (fenceLoader), before its path.
func newBehindScene(t *testing.T, m *Machine, file string) *behindScene {
	t.Helper()
	return newBehindSceneOf(t, m, fenceLoader(t, fixtureStore(m), file))
}

// newBehindSceneOf is newBehindScene for a fixture whose loader is not fenceLoader's: configure's,
// which carries the settings of its configuration, and the conversion's (appKeyConverted), which
// carries the raised profiles file and the policy store's rows. The replica that falls behind must
// load the fixture's own loader, or it binds a candidate of the generation before, and settings or
// rows the head does not hold, against the head it starts at.
func newBehindSceneOf(t *testing.T, m *Machine, loader policy.Loader) *behindScene {
	t.Helper()
	s := &behindScene{m: m, local: fixtureStore(m)}
	s.ahead, s.view = behind(t, m, loader)
	return s
}

// behindRow is one path that decides or releases: scene makes its fixture, both replicas at one
// revision, and what its act needs.
type behindRow struct {
	name  string
	scene func(t *testing.T) *behindScene
}

// notListed is the narrowing most rows take: name's requesters tag lists another person, so the
// policy denies the fixture's session it, and a release or a reuse of a grant of it ends the grant
// (errRequesterNotListed).
func (s *behindScene) notListed(name string) func(t *testing.T) {
	return func(t *testing.T) { s.local.Put(retagged(t, s.local, name, policy.TagRequesters, "bob@example.com")) }
}

// narrowedFixture is newAppFixture serving APP_KEY, the operator's agent-tier github-app secret,
// through its own profile, with an app-field permit of the operator, so a request of theirs
// carrying a github_app field is granted it at once; its GitHub stand-in mints each token a
// narrowed release asks for. Its narrowing is the one a converted credential takes, a change of
// the policy store's rows (convertedAppKey.notListed), since the requesters tag every other row
// here retags decides nothing once that credential's rows are written. It answers the scene,
// whose narrow is set, and the session.
func narrowedFixture(t *testing.T) (*behindScene, string, *GitHubAppNarrowing, func() string) {
	t.Helper()
	m, enr, key, _ := newAppFixture(t, "APP_KEY")
	retag(t, m, requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	converted := appKeyConverted(t, m, fieldOwnerPermit)
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 41, "ada": 42}}).Answer)
	app := secrets.GitHubApp{Base: service.URL()}
	m.Minters = map[string]TypeMinter{policy.TypeGitHubApp: {Mint: app.Mint, Metadata: app.Metadata}}
	s := newBehindSceneOf(t, m, converted.loader)
	s.narrow, s.narrowsRows = converted.notListed(), true
	return s, enr, &GitHubAppNarrowing{Owner: "ada", ReadOnly: true}, func() string { return signAsk(t, m, key, new(oneDay), nil, "APP_KEY") }
}

// unconvertedNarrowedFixture is narrowedFixture on the store before the conversion: newAppFixture
// serving APP_KEY, the operator's agent-tier github-app secret, through its own profile, with
// BROKER_GITHUB_APP_FIELD_SECRETS naming it, so a request carrying a github_app field is granted it
// at once by the owner rule; its GitHub stand-in mints each token a narrowed release asks for. Both
// replicas load the loader of that setting's generation (allowField), which reads no policy store,
// so the store converts nothing and a retag of the requesters tag is what narrows the field
// (notListed). It says which side it stands on and fails if the set says otherwise, and each of its
// rows says so again after its catch-up. It answers the scene and the session.
func unconvertedNarrowedFixture(t *testing.T) (*behindScene, string, *GitHubAppNarrowing, func() string) {
	t.Helper()
	m, enr, key, _ := newAppFixture(t, "APP_KEY")
	retag(t, m, requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	loader := allowField(t, m, policytest.ProfilesFile(policytest.AppProfile("APP_KEY")), "APP_KEY")
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 41, "ada": 42}}).Answer)
	app := secrets.GitHubApp{Base: service.URL()}
	m.Minters = map[string]TypeMinter{policy.TypeGitHubApp: {Mint: app.Mint, Metadata: app.Metadata}}
	s := newBehindSceneOf(t, m, loader)
	requireUnconverted(t, m)
	return s, enr, &GitHubAppNarrowing{Owner: "ada", ReadOnly: true}, func() string { return signAsk(t, m, key, new(oneDay), nil, "APP_KEY") }
}

// behindRows are the paths that decide or release, each written as a replica behind the head
// drives it: a person's approval and denial on the approval page (ApplyPageDecision), the model
// judge's (ApplyJudgeDecision, DenyJudged), Create's automatic grant and its reuse of a live grant,
// Values and AirlockValues of a secret grant, and the github_app-narrowed request, its reuse and
// its release (CreateNarrowed, ValuesNarrowed), each on a converted store (narrowedFixture) and on
// one that has converted nothing (unconvertedNarrowedFixture), where the two settings of the field
// answer it. AirlockValues' branch of the minted kinds hands
// over a capability of oauthstore's tokens and no policy grant, which is no part of the fence, and
// no row drives it. Beside the model judge's approval and denial, two rows hold the judge to the
// checks under the set its decision is fenced under: a refusal that a final check of the judge's
// run made under the old requesters list (judge_check_denial), and an approval the judge read
// before the other replica committed (judge_read_before_the_revision).
// TestAJudgeCheckDenialOfAWithheldNameLeavesTheRequestToItsPerson holds a final check's refusal of
// a name the head's set withholds from the session, and gives its owner to approve, to writing
// nothing; TestAJudgeCheckDenialCommitsAsEveryDenyOfTheFencedSet holds one the set denies, at the
// revision the check read, to committing as the set's denial.
func behindRows() []behindRow {
	return []behindRow{
		{"person_approval", func(t *testing.T) *behindScene {
			m, enr, key, approver := newFixture(t)
			s := newBehindScene(t, m, "")
			req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "close the books", "DEEL_API_KEY"), "")
			if err != nil || req.RecordID == nil {
				t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want it pending", req, err)
			}
			s.narrow = func(t *testing.T) { s.local.Put(retagged(t, s.local, "DEEL_API_KEY", policy.TagOwner, otherPerson)) }
			var dec Decision
			s.act = func(t *testing.T) (err error) {
				dec, err = m.ApplyDecision(t.Context(), *req.RecordID, true, approver)
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || dec.State != "granted" || dec.GrantID == "" {
					t.Fatalf("the approval = %+v, %v; want it granted", dec, err)
				}
				requireRevision(t, m, req.ID, head.Revision)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.Is(err, record.ErrNotApprover) {
					t.Fatalf("the approval = %+v, %v; want the new owner's refusal, record.ErrNotApprover", dec, err)
				}
				requireUndecided(t, m, req.ID)
			}
			return s
		}},
		{"person_denial", func(t *testing.T) *behindScene {
			m, enr, key, approver := newFixture(t)
			s := newBehindScene(t, m, "")
			req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "close the books", "DEEL_API_KEY"), "")
			if err != nil || req.RecordID == nil {
				t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want it pending", req, err)
			}
			s.narrow = func(t *testing.T) { s.local.Delete(policytest.ID("DEEL_API_KEY")) }
			var dec Decision
			s.act = func(t *testing.T) (err error) {
				dec, err = m.ApplyDecision(t.Context(), *req.RecordID, false, approver)
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || dec.State != "denied" {
					t.Fatalf("the denial = %+v, %v; want it denied", dec, err)
				}
				requireRevision(t, m, req.ID, head.Revision)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.Is(err, ErrScopeChanged) {
					t.Fatalf("the denial = %+v, %v; want ErrScopeChanged under the new revision", dec, err)
				}
				requireUndecided(t, m, req.ID)
			}
			return s
		}},
		{"judge_approval", func(t *testing.T) *behindScene {
			m, enr, key := newJudgeFixture(t)
			s := newBehindScene(t, m, "")
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			s.narrow = func(t *testing.T) { s.local.Put(retagged(t, s.local, "DEEL_API_KEY", policy.TagJudge, "300")) }
			var dec Decision
			s.act = func(t *testing.T) (err error) {
				dec, err = m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "grant"}, m.scopeForDecision(t.Context(), *req.RecordID))
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || dec.State != "granted" || dec.GrantID == "" {
					t.Fatalf("the judge's approval = %+v, %v; want it granted", dec, err)
				}
				requireRevision(t, m, req.ID, head.Revision)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.As(err, new(record.JudgeTagRefusal)) {
					t.Fatalf("the judge's approval = %+v, %v; want the new judge tag's refusal, record.JudgeTagRefusal", dec, err)
				}
				requireUndecided(t, m, req.ID)
			}
			return s
		}},
		{"judge_denial", func(t *testing.T) *behindScene {
			m, enr, key := newJudgeFixture(t)
			s := newBehindScene(t, m, "")
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			s.narrow = func(t *testing.T) { s.local.Delete(policytest.ID("DEEL_API_KEY")) }
			var dec Decision
			s.act = func(t *testing.T) (err error) {
				dec, err = m.DenyJudged(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "deny"}, "the reason names no approved post", m.scopeForDecision(t.Context(), *req.RecordID), DeniedByVerdict)
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || dec.State != "denied" {
					t.Fatalf("the judge's denial = %+v, %v; want it denied", dec, err)
				}
				requireRevision(t, m, req.ID, head.Revision)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.Is(err, ErrScopeChanged) {
					t.Fatalf("the judge's denial = %+v, %v; want ErrScopeChanged under the new revision", dec, err)
				}
				requireUndecided(t, m, req.ID)
			}
			return s
		}},
		{"judge_check_denial", func(t *testing.T) *behindScene {
			m, enr, key := newJudgeFixture(t)
			local := fixtureStore(m)
			retag(t, m, retagged(t, local, "DEEL_API_KEY", policy.TagRequesters, fixtureOperator))
			s := newBehindScene(t, m, "")
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			retag(t, m, retagged(t, local, "DEEL_API_KEY", policy.TagRequesters, "bob@example.com"))
			if decision, _, _, err := m.JudgePolicy(t.Context(), enr, "DEEL_API_KEY", record.Target{}); err != nil || decision.Outcome != policy.Deny {
				t.Fatalf("the judge's policy check under the list naming another person = %+v, %v; want a denial", decision, err)
			}
			shown := m.scopeForDecision(t.Context(), *req.RecordID)
			s.narrow = func(t *testing.T) {
				s.local.Put(retagged(t, s.local, "DEEL_API_KEY", policy.TagRequesters, fixtureOperator))
			}
			var dec Decision
			s.act = func(t *testing.T) (err error) {
				dec, err = m.DenyJudged(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "deny"}, "the policy denies DEEL_API_KEY to this session now", shown, DeniedByCheck)
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if want := "DEEL_API_KEY: " + policy.ReasonRequesterNotListed; err != nil || dec.State != "denied" || dec.Detail != want {
					t.Fatalf("the judge's refusal under a head that still denies the key = %+v, %v; want it denied with the detail %q", dec, err, want)
				}
				requireRevision(t, m, req.ID, head.Revision)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.Is(err, ErrJudgeCheckNoLongerDenies) || dec.State != "" {
					t.Fatalf("the judge's refusal under a head that lists the operator = %+v, %v; want ErrJudgeCheckNoLongerDenies and nothing written", dec, err)
				}
				requireUndecided(t, m, req.ID)
				if got := readDecided(t, m, *req.RecordID); got.events != 0 {
					t.Fatalf("the refusal the head does not make wrote %+v; want no decision event", got)
				}
			}
			return s
		}},
		{"judge_read_before_the_revision", func(t *testing.T) *behindScene {
			m, enr, key := newJudgeFixture(t)
			s := newBehindScene(t, m, "")
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			shown := m.scopeForDecision(t.Context(), *req.RecordID)
			s.narrow = func(t *testing.T) { s.local.Put(retagged(t, s.local, "DEEL_API_KEY", policy.TagJudge, "300")) }
			var dec Decision
			s.act = func(t *testing.T) (err error) {
				dec, err = m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "grant"}, shown)
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || dec.State != "granted" || dec.GrantID == "" {
					t.Fatalf("the judge's approval read before a revision that changes none of its checks = %+v, %v; want it granted", dec, err)
				}
				requireRevision(t, m, req.ID, head.Revision)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.As(err, new(record.JudgeTagRefusal)) {
					t.Fatalf("the judge's approval = %+v, %v; want the new judge tag's refusal, record.JudgeTagRefusal", dec, err)
				}
				requireUndecided(t, m, req.ID)
			}
			return s
		}},
		{"create_grant", func(t *testing.T) *behindScene {
			m, enr, key, _ := newFixture(t)
			s := newBehindScene(t, m, "")
			compact := signRequest(t, m, key, "read it", "AUTO_TOKEN")
			s.narrow = s.notListed("AUTO_TOKEN")
			var req Request
			s.act = func(t *testing.T) (err error) {
				req, err = m.Create(t.Context(), fixturePrincipal(t, m, enr), compact, "")
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || req.State != "granted" || req.GrantID == nil {
					t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want a grant at once", req, err)
				}
				requireRevision(t, m, req.ID, head.Revision)
			}
			s.refused = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || req.State != "denied" || req.GrantID != nil {
					t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want the new requesters list's denial", req, err)
				}
				requireRevision(t, m, req.ID, head.Revision)
			}
			return s
		}},
		{"create_reuse", func(t *testing.T) *behindScene {
			m, enr, key, _ := newFixture(t)
			s := newBehindScene(t, m, "")
			granted, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			original := m.Policy.Get().Head.Revision
			compact := signRequest(t, m, key, "read it again", "AUTO_TOKEN")
			s.narrow = s.notListed("AUTO_TOKEN")
			var req Request
			s.act = func(t *testing.T) (err error) {
				req, err = m.Create(t.Context(), fixturePrincipal(t, m, enr), compact, "")
				return err
			}
			s.allowed = func(t *testing.T, _ policyrev.Head, err error) {
				if err != nil || req.ID != granted || req.GrantID == nil || *req.GrantID != grantID {
					t.Fatalf("Create(AUTO_TOKEN) again = %+v, %v; want request %s's live grant %s back", req, err, granted, grantID)
				}
				requireGrantLive(t, m, grantID)
				requireRevision(t, m, granted, original)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if err != nil || req.ID == granted || req.State != "denied" {
					t.Fatalf("Create(AUTO_TOKEN) again = %+v, %v; want a new request the new requesters list denies, not the live grant", req, err)
				}
				requireEndedByTheHead(t, m, grantID)
			}
			return s
		}},
		{"values", func(t *testing.T) *behindScene {
			m, enr, key, _ := newFixture(t)
			s := newBehindScene(t, m, "")
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			s.narrow = s.notListed("AUTO_TOKEN")
			var release Release
			s.act = func(t *testing.T) (err error) {
				release, err = m.Values(t.Context(), grantID, enr, ReleaseCall{})
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || release.Values["AUTO_TOKEN"] != "auto-v1" {
					t.Fatalf("Values = %+v, %v; want AUTO_TOKEN released", release, err)
				}
				requireReleasedUnder(t, m, grantID, head)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.Is(err, ErrGrantNotLive) || !errors.Is(err, errRequesterNotListed) || release.Values != nil {
					t.Fatalf("Values = %+v, %v; want the new requesters list's end of the grant, ErrGrantNotLive", release, err)
				}
				requireEndedByTheHead(t, m, grantID)
			}
			return s
		}},
		{"airlock_values", func(t *testing.T) *behindScene {
			m, enr, key, file := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
			s := newBehindScene(t, m, file)
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			s.narrow = s.notListed("AUTO_TOKEN")
			var values map[string]AirlockSecret
			s.act = func(t *testing.T) (err error) {
				values, _, err = m.AirlockValues(t.Context(), grantID)
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || len(values["AUTO_TOKEN"].Slots) == 0 {
					t.Fatalf("AirlockValues = %+v, %v; want AUTO_TOKEN's slots", values, err)
				}
				requireReleasedUnder(t, m, grantID, head)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.Is(err, ErrGrantNotLive) || values != nil {
					t.Fatalf("AirlockValues = %+v, %v; want the new requesters list's end of the grant, ErrGrantNotLive", values, err)
				}
				requireEndedByTheHead(t, m, grantID)
			}
			return s
		}},
		{"create_narrowed", func(t *testing.T) *behindScene {
			s, enr, narrowing, ask := narrowedFixture(t)
			m, compact := s.m, ask()
			var req Request
			s.act = func(t *testing.T) (err error) {
				req, err = m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enr), compact, "", *narrowing, "")
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || req.State != "granted" || req.GrantID == nil {
					t.Fatalf("CreateNarrowed(APP_KEY) = %+v, %v; want a grant at once", req, err)
				}
				requireRevision(t, m, req.ID, head.Revision)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.Is(err, ErrGitHubAppFieldRefused) || req.ID != "" {
					t.Fatalf("CreateNarrowed(APP_KEY) = %+v, %v; want the new requesters list's refusal of the field", req, err)
				}
			}
			return s
		}},
		{"narrowed_reuse", func(t *testing.T) *behindScene {
			s, enr, narrowing, ask := narrowedFixture(t)
			m := s.m
			first, err := m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enr), ask(), "", *narrowing, "")
			if err != nil || first.GrantID == nil {
				t.Fatalf("CreateNarrowed(APP_KEY) = %+v, %v; want a grant at once", first, err)
			}
			original, compact := m.Policy.Get().Head.Revision, ask()
			var req Request
			s.act = func(t *testing.T) (err error) {
				req, err = m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enr), compact, "", *narrowing, "")
				return err
			}
			s.allowed = func(t *testing.T, _ policyrev.Head, err error) {
				if err != nil || req.ID != first.ID || req.GrantID == nil || *req.GrantID != *first.GrantID {
					t.Fatalf("CreateNarrowed(APP_KEY) again = %+v, %v; want request %s's live grant back", req, err, first.ID)
				}
				requireRevision(t, m, first.ID, original)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.Is(err, ErrGitHubAppFieldRefused) || req.ID != "" {
					t.Fatalf("CreateNarrowed(APP_KEY) again = %+v, %v; want the new requesters list's refusal of the field", req, err)
				}
				requireGrantLive(t, m, *first.GrantID)
			}
			return s
		}},
		{"narrowed_values", func(t *testing.T) *behindScene {
			s, enr, narrowing, ask := narrowedFixture(t)
			m := s.m
			granted, err := m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enr), ask(), "", *narrowing, "")
			if err != nil || granted.GrantID == nil {
				t.Fatalf("CreateNarrowed(APP_KEY) = %+v, %v; want a grant at once", granted, err)
			}
			grantID := *granted.GrantID
			var release Release
			s.act = func(t *testing.T) (err error) {
				release, err = m.ValuesNarrowed(t.Context(), grantID, enr, ReleaseCall{}, *narrowing)
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				if err != nil || release.Values["APP_KEY"] == "" {
					t.Fatalf("ValuesNarrowed = %+v, %v; want APP_KEY's token", release, err)
				}
				requireReleasedUnder(t, m, grantID, head)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				if !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
					t.Fatalf("ValuesNarrowed = %+v, %v; want the new requesters list's end of the grant, ErrGrantNotLive", release, err)
				}
				requireEndedByTheHead(t, m, grantID)
			}
			return s
		}},
		// Three rows of the github_app field on the store before the conversion
		// (unconvertedNarrowedFixture), where BROKER_GITHUB_APP_FIELD_SECRETS and the tags answer the
		// field and a retag narrows it. Each holds its answer to that side after the catch-up.
		{"create_narrowed_unconverted", func(t *testing.T) *behindScene {
			s, enr, narrowing, ask := unconvertedNarrowedFixture(t)
			m, compact := s.m, ask()
			s.narrow = s.notListed("APP_KEY")
			var req Request
			s.act = func(t *testing.T) (err error) {
				req, err = m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enr), compact, "", *narrowing, "")
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				requireUnconverted(t, m)
				if err != nil || req.State != "granted" || req.GrantID == nil {
					t.Fatalf("CreateNarrowed(APP_KEY) = %+v, %v; want a grant at once", req, err)
				}
				requireRevision(t, m, req.ID, head.Revision)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				requireUnconverted(t, m)
				if !errors.Is(err, ErrGitHubAppFieldRefused) || req.ID != "" {
					t.Fatalf("CreateNarrowed(APP_KEY) = %+v, %v; want the new requesters list's refusal of the field", req, err)
				}
			}
			return s
		}},
		{"narrowed_reuse_unconverted", func(t *testing.T) *behindScene {
			s, enr, narrowing, ask := unconvertedNarrowedFixture(t)
			m := s.m
			first, err := m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enr), ask(), "", *narrowing, "")
			if err != nil || first.GrantID == nil {
				t.Fatalf("CreateNarrowed(APP_KEY) = %+v, %v; want a grant at once", first, err)
			}
			original, compact := m.Policy.Get().Head.Revision, ask()
			s.narrow = s.notListed("APP_KEY")
			var req Request
			s.act = func(t *testing.T) (err error) {
				req, err = m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enr), compact, "", *narrowing, "")
				return err
			}
			s.allowed = func(t *testing.T, _ policyrev.Head, err error) {
				requireUnconverted(t, m)
				if err != nil || req.ID != first.ID || req.GrantID == nil || *req.GrantID != *first.GrantID {
					t.Fatalf("CreateNarrowed(APP_KEY) again = %+v, %v; want request %s's live grant back", req, err, first.ID)
				}
				requireRevision(t, m, first.ID, original)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				requireUnconverted(t, m)
				if !errors.Is(err, ErrGitHubAppFieldRefused) || req.ID != "" {
					t.Fatalf("CreateNarrowed(APP_KEY) again = %+v, %v; want the new requesters list's refusal of the field", req, err)
				}
				requireGrantLive(t, m, *first.GrantID)
			}
			return s
		}},
		{"narrowed_values_unconverted", func(t *testing.T) *behindScene {
			s, enr, narrowing, ask := unconvertedNarrowedFixture(t)
			m := s.m
			granted, err := m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, enr), ask(), "", *narrowing, "")
			if err != nil || granted.GrantID == nil {
				t.Fatalf("CreateNarrowed(APP_KEY) = %+v, %v; want a grant at once", granted, err)
			}
			grantID := *granted.GrantID
			s.narrow = s.notListed("APP_KEY")
			var release Release
			s.act = func(t *testing.T) (err error) {
				release, err = m.ValuesNarrowed(t.Context(), grantID, enr, ReleaseCall{}, *narrowing)
				return err
			}
			s.allowed = func(t *testing.T, head policyrev.Head, err error) {
				requireUnconverted(t, m)
				if err != nil || release.Values["APP_KEY"] == "" {
					t.Fatalf("ValuesNarrowed = %+v, %v; want APP_KEY's token", release, err)
				}
				requireReleasedUnder(t, m, grantID, head)
			}
			s.refused = func(t *testing.T, _ policyrev.Head, err error) {
				requireUnconverted(t, m)
				if !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
					t.Fatalf("ValuesNarrowed = %+v, %v; want the new requesters list's end of the grant, ErrGrantNotLive", release, err)
				}
				requireEndedByTheHead(t, m, grantID)
			}
			return s
		}},
	}
}

// TestAReplicaBehindTheLatestRevisionGrantsNothingUnderTheWiderPolicy drives each path that decides
// or releases (behindRows) through the replica behind the head, after the other replica committed
// a revision the first has not loaded: one that narrows the policy so that the path is refused
// (narrowed), and one that only adds a secret no row asks for (unchanged). With nothing committing
// beside it, the replica behind finds the head ahead of the set it captured in its fenced
// transaction, rolls back, catches up once in the same call and completes under the new revision.
// That catch-up lists the store once through the replica's own view, and not at all where the
// revision changed the policy store's rows alone (narrowsRows). The narrowed path gets the new
// policy's own refusal, never POLICY_STALE and never a grant or a release under the old, wider
// policy, and the unchanged one succeeds and records the new revision. A refusal the model judge's
// run made under the old policy commits only where the new policy denies too (judge_check_denial).
// The replica's published set is the head's afterwards.
func TestAReplicaBehindTheLatestRevisionGrantsNothingUnderTheWiderPolicy(t *testing.T) {
	t.Parallel()
	for _, row := range behindRows() {
		for _, narrowed := range []bool{false, true} {
			name := row.name + "/unchanged"
			if narrowed {
				name = row.name + "/narrowed"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				s := row.scene(t)
				head := moveHead(t, s.m, s.ahead, func() {
					if narrowed {
						s.narrow(t)
					} else {
						unrelated(s.local, "ANOTHER_KEY")
					}
				})
				if s.m.Policy.Get().Head.Revision == head.Revision {
					t.Fatalf("the replica already publishes revision %d; want it behind", head.Revision)
				}
				lists := s.view.ListCount.Load()
				err := s.act(t)
				if errors.Is(err, policy.ErrPolicyStale) {
					t.Fatalf("the replica behind answered %v; want one catch-up and then the new revision's answer", err)
				}
				if narrowed {
					s.refused(t, head, err)
				} else {
					s.allowed(t, head, err)
				}
				want := int64(1)
				if narrowed && s.narrowsRows {
					want = 0
				}
				if got := s.view.ListCount.Load() - lists; got != want {
					t.Fatalf("the replica behind listed the store %d times in its catch-up; want %d", got, want)
				}
				if got := s.m.Policy.Get().Head.Revision; got != head.Revision {
					t.Fatalf("the replica publishes revision %d after its catch-up; want the head's %d", got, head.Revision)
				}
			})
		}
	}
}

// TestAJudgeCheckDenialOfAWithheldNameLeavesTheRequestToItsPerson: the session's operator
// withholds DEEL_API_KEY while the model judge holds the session's request for it, so the run's
// withheld check refuses the request finally (DeniedByCheck), and the other replica then commits a
// revision that only adds a secret no row asks for. On the replica behind, the refusal takes its
// one catch-up load and is decided under the head's set, which withholds the name from the
// session too and gives it to its owner, the operator, to approve, and the judge settles no
// withheld name a person may approve (currentPolicyAdmits): the refusal writes
// nothing, no denial, no decision event and no audit row, answers no POLICY_STALE, and the request
// stays pending for its person, who may approve it once the run hands it over.
//
// Control: let the withheld branch of currentPolicyAdmits answer the check's refusal as a denial
// of the name, and the refusal commits and the test fails.
func TestAJudgeCheckDenialOfAWithheldNameLeavesTheRequestToItsPerson(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	s := newBehindScene(t, m, "")
	req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
	if _, err := m.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1,'DEEL_API_KEY')`, enr); err != nil {
		t.Fatalf("withhold the name: %v", err)
	}
	if _, withheld, _, err := m.JudgePolicy(t.Context(), enr, "DEEL_API_KEY", record.Target{}); err != nil || !withheld {
		t.Fatalf("the judge's withheld check = %t, %v; want DEEL_API_KEY withheld from the session", withheld, err)
	}
	shown := m.scopeForDecision(t.Context(), *req.RecordID)
	head := moveHead(t, m, s.ahead, func() { unrelated(s.local, "ANOTHER_KEY") })
	before := committedOf(t, m)
	lists := s.view.ListCount.Load()
	dec, err := m.DenyJudged(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "deny"}, "DEEL_API_KEY is withheld from this session", shown, DeniedByCheck)
	if errors.Is(err, policy.ErrPolicyStale) || !errors.Is(err, record.ErrNotApprover) || dec.State != "" {
		t.Fatalf("the judge's refusal of a withheld name = %+v, %v; want record.ErrNotApprover, no POLICY_STALE and nothing written", dec, err)
	}
	if after := committedOf(t, m); after != before {
		t.Fatalf("the refusal of a withheld name committed rows: %+v before, %+v after; want no denial, no decision event and no audit row", before, after)
	}
	requireUndecided(t, m, req.ID)
	if got := s.view.ListCount.Load() - lists; got != 1 {
		t.Fatalf("the replica behind listed the store %d times; want exactly one catch-up load", got)
	}
	if got := m.Policy.Get().Head.Revision; got != head.Revision {
		t.Fatalf("the replica publishes revision %d after its catch-up; want the head's %d", got, head.Revision)
	}
	if _, err := m.LogJudged(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "deny", "not_applied": "withheld"}); err != nil {
		t.Fatalf("the run's hand-over to the request's person: %v", err)
	}
	if person, err := m.ApplyDecision(t.Context(), *req.RecordID, true, fixtureOperator); err != nil || person.State != "granted" || person.GrantID == "" {
		t.Fatalf("the owner's approval of the withheld name = %+v, %v; want it granted", person, err)
	}
}

// TestAJudgeCheckDenialCommitsAsEveryDenyOfTheFencedSet: a request the model judge holds, whose
// run's check then denied it for good (DeniedByCheck), is decided at the revision that check read.
// The fenced set denies the request whatever reason policy.Set.Evaluate gives the Deny, so the
// refusal commits as that set's own denial, recorded by PolicyDeniedActor with the Deny's reason
// in the words a session is told: a service's own secret asked for by another service's pod,
// whose Deny names no reason and is told as a release of a grant of it is; the same secret
// withheld from that pod, which no person may approve either; and a project-channels secret
// outside the airlock asked for by a session naming a private project
// (policy.ReasonProjectChannelsNeedAirlock). A denied name also answers a request whose other
// name a person approves every release of, whose other name is withheld but approvable, whose
// earlier name's requesters group is unread, or whose other name lost its judge tag before the
// write, which the scope digest the run read does not cover (record.MayJudge would refuse the
// judge that request). A requesters group not read in the last two hours is the one Deny a fresh
// read could prove wrong: alone, it writes nothing and leaves the request pending for its person.
//
// Controls: let currentPolicyAdmits take only the requesters list's, a restricted member's and a
// project's denies as set's own, and the first three rows write nothing; answer every withheld
// name for the judge with record.ErrNotApprover before Evaluate is read, and the withheld row
// writes nothing. Read the judge's guards and the first matching Deny before every name's Deny,
// and each two-name row writes nothing. Run record.MayJudge before the fenced set's denial
// commits, and the judge-tag row writes nothing (record.JudgeTagRefusal).
// If this test fails because it is brittle, delete it.
func TestAJudgeCheckDenialCommitsAsEveryDenyOfTheFencedSet(t *testing.T) {
	t.Parallel()
	const askingService, askingSubject = "asking-service", "system:serviceaccount:example:asking-sa"
	servicePodAsking := func(t *testing.T) (*Machine, string, Request) {
		t.Helper()
		m, _, _ := newJudgeFixture(t)
		m.ServicesByAccount[askingSubject] = askingService
		pod, key := newServiceEnrollment(t, m.Store, askingService, askingSubject, "pod-asking-"+t.Name())
		return m, pod, pendingJudgeable(t, m, pod, key, "post the release notes", 600, "DEEL_API_KEY")
	}
	servicesOwn := func(t *testing.T, m *Machine) {
		t.Helper()
		s := retagged(t, fixtureStore(m), "DEEL_API_KEY", policy.TagOwner, fixtureService)
		s.Tags[policy.TagTier] = policy.TierAgent
		retag(t, m, s)
	}
	for _, row := range []struct {
		name, secret string
		// scene makes the request and changes the policy as the run's check then read it, and
		// answers the machine, the enrollment that asked and the request.
		scene func(t *testing.T) (*Machine, string, Request)
		// want is the detail the fenced set's denial records, and "" for a refusal that leaves
		// the request to its person.
		want string
	}{
		{"service_owned_secret", "DEEL_API_KEY", func(t *testing.T) (*Machine, string, Request) {
			m, pod, req := servicePodAsking(t)
			servicesOwn(t, m)
			return m, pod, req
		}, "the current policy no longer allows DEEL_API_KEY"},
		{"withheld_service_secret", "DEEL_API_KEY", func(t *testing.T) (*Machine, string, Request) {
			m, pod, req := servicePodAsking(t)
			if _, err := m.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1,'DEEL_API_KEY')`, pod); err != nil {
				t.Fatalf("withhold the name: %v", err)
			}
			servicesOwn(t, m)
			if _, withheld, _, err := m.JudgePolicy(t.Context(), pod, "DEEL_API_KEY", record.Target{}); err != nil || !withheld {
				t.Fatalf("the judge's withheld check = %t, %v; want DEEL_API_KEY withheld from the pod", withheld, err)
			}
			return m, pod, req
		}, "the current policy no longer allows DEEL_API_KEY"},
		{"project_channels_need_airlock", "DEEL_API_KEY", func(t *testing.T) (*Machine, string, Request) {
			m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 900, "")
			m.Judge = func(PendingRequest) {}
			nameProjects(t, m, enr, privProject)
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			retag(t, m, retagged(t, fixtureStore(m), "DEEL_API_KEY", policy.TagProjectChannels, policy.ProjectChannelsSlack))
			return m, enr, req
		}, "DEEL_API_KEY: " + policy.ReasonProjectChannelsNeedAirlock},
		{"requesters_group_unread", "OWNER_KEY", func(t *testing.T) (*Machine, string, Request) {
			f := newGroupFixture(t)
			policytest.JudgeTags(t, f.local, f.m.Policy, "OWNER_KEY", 900, "")
			f.m.Judge = func(PendingRequest) {}
			req := pendingJudgeable(t, f.m, f.member, f.memberKey, "post the release notes", 600, "OWNER_KEY")
			f.staleUnderTheSamePolicy(t)
			return f.m, f.member, req
		}, ""},
		{"person_approves_every_release_beside_denied_name", "Z_DENIED_KEY", func(t *testing.T) (*Machine, string, Request) {
			m, enr, key := newJudgeFixture(t)
			retag(t, m, policytest.Judged(policytest.Secret("Z_DENIED_KEY", fixtureOperator, policy.TierHuman, "denied-v1"), 900, ""))
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY", "Z_DENIED_KEY")
			retag(t, m, deelAsAdmin(), retagged(t, fixtureStore(m), "Z_DENIED_KEY", policy.TagRequesters, otherPerson))
			if d, _, person, err := m.JudgePolicy(t.Context(), enr, "DEEL_API_KEY", record.Target{}); err != nil || d.Outcome != policy.Approval || !person {
				t.Fatalf("the judge's check of DEEL_API_KEY = %+v, person approves every release %t, %v; want an approval only a person makes", d, person, err)
			}
			return m, enr, req
		}, "Z_DENIED_KEY: " + policy.ReasonRequesterNotListed},
		{"withheld_approvable_name_beside_denied_name", "Z_DENIED_KEY", func(t *testing.T) (*Machine, string, Request) {
			m, enr, key := newJudgeFixture(t)
			retag(t, m, policytest.Judged(policytest.Secret("Z_DENIED_KEY", fixtureOperator, policy.TierHuman, "denied-v1"), 900, ""))
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY", "Z_DENIED_KEY")
			if _, err := m.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1,'DEEL_API_KEY')`, enr); err != nil {
				t.Fatalf("withhold the name: %v", err)
			}
			retag(t, m, retagged(t, fixtureStore(m), "Z_DENIED_KEY", policy.TagRequesters, otherPerson))
			if d, withheld, _, err := m.JudgePolicy(t.Context(), enr, "DEEL_API_KEY", record.Target{}); err != nil || d.Outcome != policy.Approval || d.Approver != fixtureOperator || !withheld {
				t.Fatalf("the judge's check of DEEL_API_KEY = %+v, withheld %t, %v; want a withheld name its owner may approve", d, withheld, err)
			}
			return m, enr, req
		}, "Z_DENIED_KEY: " + policy.ReasonRequesterNotListed},
		{"requesters_group_unread_before_denied_name", "Z_DENIED_KEY", func(t *testing.T) (*Machine, string, Request) {
			f := newGroupFixture(t)
			retag(t, f.m, policytest.Judged(policytest.Secret("Z_DENIED_KEY", groupOwner, policy.TierHuman, "denied-v1"), 900, ""))
			policytest.JudgeTags(t, f.local, f.m.Policy, "OWNER_KEY", 900, "")
			f.m.Judge = func(PendingRequest) {}
			req := pendingJudgeable(t, f.m, f.member, f.memberKey, "post the release notes", 600, "OWNER_KEY", "Z_DENIED_KEY")
			retag(t, f.m, retagged(t, f.local, "Z_DENIED_KEY", policy.TagRequesters, secondMember))
			f.staleUnderTheSamePolicy(t)
			if d, _, _, err := f.m.JudgePolicy(t.Context(), f.member, "OWNER_KEY", record.Target{}); err != nil || d.Outcome != policy.Deny || d.Reason != policy.ReasonRequesterGroupUnread {
				t.Fatalf("the judge's check of OWNER_KEY = %+v, %v; want an unread requesters group before the denied name", d, err)
			}
			return f.m, f.member, req
		}, "Z_DENIED_KEY: " + policy.ReasonRequesterNotListed},
		{"judge_tag_removed_beside_denied_name", "Z_DENIED_KEY", func(t *testing.T) (*Machine, string, Request) {
			m, enr, key := newJudgeFixture(t)
			retag(t, m, policytest.Judged(policytest.Secret("Z_DENIED_KEY", fixtureOperator, policy.TierHuman, "denied-v1"), 900, ""))
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY", "Z_DENIED_KEY")
			shown := m.scopeForDecision(t.Context(), *req.RecordID)
			retag(t, m, withoutTag(t, fixtureStore(m), "DEEL_API_KEY", policy.TagJudge))
			if _, judged := m.Policy.Get().JudgeSeconds("DEEL_API_KEY"); judged {
				t.Fatalf("DEEL_API_KEY still carries a judge tag; want it taken off")
			}
			if got := m.scopeForDecision(t.Context(), *req.RecordID); got != shown {
				t.Fatalf("the scope digest moved from %s to %s with the judge tag; want it unchanged", shown, got)
			}
			retag(t, m, retagged(t, fixtureStore(m), "Z_DENIED_KEY", policy.TagRequesters, otherPerson))
			return m, enr, req
		}, "Z_DENIED_KEY: " + policy.ReasonRequesterNotListed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, enr, req := row.scene(t)
			if decision, _, _, err := m.JudgePolicy(t.Context(), enr, row.secret, record.Target{}); err != nil || decision.Outcome != policy.Deny {
				t.Fatalf("the judge's policy check of %s = %+v, %v; want a denial, which ends the run with its refusal", row.secret, decision, err)
			}
			shown := m.scopeForDecision(t.Context(), *req.RecordID)
			head := headOf(t, m)
			if got := m.Policy.Get().Head.Revision; got != head.Revision {
				t.Fatalf("the broker publishes revision %d; want the head's %d, the one its run's check read", got, head.Revision)
			}
			before := committedOf(t, m)
			dec, err := m.DenyJudged(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "deny"}, "the policy denies "+row.secret+" to this session now", shown, DeniedByCheck)
			if row.want == "" {
				if !errors.Is(err, record.ErrNotApprover) || !errors.Is(err, ErrRequestersGroupUnread) || dec.State != "" {
					t.Fatalf("the judge's refusal while the requesters group is unread = %+v, %v; want ErrRequestersGroupUnread beside record.ErrNotApprover, and nothing written", dec, err)
				}
				if after := committedOf(t, m); after != before {
					t.Fatalf("the refusal committed rows: %+v before, %+v after; want no denial, no decision event and no audit row", before, after)
				}
				requireUndecided(t, m, req.ID)
				return
			}
			if err != nil || dec.State != "denied" || dec.GrantID != "" || dec.Detail != row.want {
				t.Fatalf("the judge's refusal under the set its run's check read = %+v, %v; want it denied with no grant and the detail %q", dec, err, row.want)
			}
			requireRevision(t, m, req.ID, head.Revision)
			var state, decidedBy, detail string
			var grants int
			if err := m.Store.Pool.QueryRow(t.Context(), `select r.state, coalesce(r.decided_by,''), coalesce(r.decision_detail,''),
				(select count(*) from grants g where g.request_id=r.id) from requests r where r.id=$1`, req.ID).
				Scan(&state, &decidedBy, &detail, &grants); err != nil {
				t.Fatalf("read the request row: %v", err)
			}
			if state != "denied" || decidedBy != PolicyDeniedActor || detail != row.want || grants != 0 {
				t.Fatalf("the request row = state %q decided_by %q detail %q with %d grants; want it denied by %s, %q, and no grant",
					state, decidedBy, detail, grants, PolicyDeniedActor, row.want)
			}
			var event, actor, eventDetail string
			var login *string
			if err := m.Store.Pool.QueryRow(t.Context(), `select event, login, actor, coalesce(detail,'')
				from credential_request_events where record_id=$1`, *req.RecordID).Scan(&event, &login, &actor, &eventDetail); err != nil {
				t.Fatalf("read the record's event: %v", err)
			}
			if event != "denied" || login != nil || actor != PolicyDeniedActor || eventDetail != row.want {
				t.Fatalf("the record's event = %s by login %v, actor %q, detail %q; want denied, no login, actor %s, detail %q",
					event, login, actor, eventDetail, PolicyDeniedActor, row.want)
			}
		})
	}
}

// TestAReplicaThatIsStillBehindAfterOneLoadRefusesPolicyStale drives each path of behindRows
// through the replica behind the head, as above, while the other replica commits once more during
// the replica's one catch-up listing (view.FirstList): the catch-up's own commit finds its start
// head moved, so the replica is still behind after its one load, and the path answers
// policy.ErrPolicyStale having committed nothing (no request, decision, record, event, grant, grant
// end or audit row), with no second listing, and the replica publishes the head that load began from.
// That head holds a new secret beside the row's change, since a replica takes a change of the policy
// store's rows alone with no listing, and is then not behind. The minted_given_back row is a release on a
// replica at the head, whose head moves during the mint (so the transaction that would write its
// grant.used row finds it ahead) and again during its catch-up listing: it answers POLICY_STALE, writes no
// grant.used row and gives back the one value it minted.
func TestAReplicaThatIsStillBehindAfterOneLoadRefusesPolicyStale(t *testing.T) {
	t.Parallel()
	for _, row := range behindRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := row.scene(t)
			moved := moveHead(t, s.m, s.ahead, func() {
				s.narrow(t)
				unrelated(s.local, "MOVED_BESIDE")
			})
			var again error
			s.view.FirstList = func() {
				_, again = policytest.CommitThrough(t.Context(), s.m.Store, s.ahead, func() { unrelated(s.local, "MOVED_AGAIN") })
			}
			before := committedOf(t, s.m)
			lists := s.view.ListCount.Load()
			err := s.act(t)
			if again != nil {
				t.Fatalf("the second commit during the catch-up listing: %v", again)
			}
			if !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("the replica still behind after its one load answered %v; want policy.ErrPolicyStale", err)
			}
			if got := s.view.ListCount.Load() - lists; got != 1 {
				t.Fatalf("the replica listed the store %d times; want its one catch-up load alone", got)
			}
			if after := committedOf(t, s.m); after != before {
				t.Fatalf("the refused path committed rows: %+v before, %+v after; want none", before, after)
			}
			if live := s.m.Policy.Get().Head.Revision; live != moved.Revision {
				t.Fatalf("the replica publishes revision %d; want %d, the head its one load began from", live, moved.Revision)
			}
			if row.name == "values" || row.name == "airlock_values" {
				// The store answers all along, so the next release is decided, by the last commit's policy.
				s.refused(t, headOf(t, s.m), s.act(t))
			}
		})
	}
	t.Run("minted_given_back", func(t *testing.T) {
		t.Parallel()
		m, enr, key, file := newPlaceholderFixture(t, bound())
		retag(t, m, policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
		s := newBehindScene(t, m, file)
		_, grantID := grantOf(t, m, enr, key, "read the value", "LOGIN_KEY")
		var moved error
		var once sync.Once
		m.Minters = map[string]TypeMinter{policy.TypeGoogleLogin: {Mint: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
			once.Do(func() {
				_, moved = policytest.CommitThrough(ctx, m.Store, s.ahead, func() { unrelated(s.local, "MOVED_DURING_THE_MINT") })
			})
			return secrets.Minted{Value: "minted-access-token"}, nil
		}}}
		gaveBack := make(chan string, 4)
		m.GiveBacks = map[string]GiveBack{policy.TypeGoogleLogin: func(_ context.Context, _, value, _ string) { gaveBack <- value }}
		var again error
		s.view.FirstList = func() {
			_, again = policytest.CommitThrough(t.Context(), m.Store, s.ahead, func() { unrelated(s.local, "MOVED_AGAIN") })
		}
		before := committedOf(t, m)
		lists := s.view.ListCount.Load()
		release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
		if moved != nil || again != nil {
			t.Fatalf("the commits during the mint and the catch-up: %v, %v", moved, again)
		}
		if !errors.Is(err, policy.ErrPolicyStale) || release.Values != nil {
			t.Fatalf("Values = %+v, %v; want policy.ErrPolicyStale and nothing released", release, err)
		}
		if got := testwait.Receive(t, "the give-back of the value the release minted", gaveBack); got != "minted-access-token" {
			t.Fatalf("gave back %q; want the value the release minted", got)
		}
		if got := s.view.ListCount.Load() - lists; got != 1 {
			t.Fatalf("the replica listed the store %d times; want its one catch-up load alone", got)
		}
		if after := committedOf(t, m); after != before {
			t.Fatalf("the refused release committed rows: %+v before, %+v after; want none", before, after)
		}
		requireGrantLive(t, m, grantID)
	})
}

// armedFetch has m's chain check run during, once arm is called, on the next record it reads:
// the record is read, and then during runs, before the chain verifies it, so whatever during
// commits lands after the operation's chain check read its set and before its fenced transaction.
func armedFetch(m *Machine, during func(ctx context.Context)) (arm func()) {
	fetch := m.Chain.FetchRecord
	var armed atomic.Bool
	m.Chain.FetchRecord = func(ctx context.Context, recordID string) (string, time.Time, bool, error) {
		body, at, found, err := fetch(ctx, recordID)
		if armed.CompareAndSwap(true, false) {
			during(ctx)
		}
		return body, at, found, err
	}
	return func() { armed.Store(true) }
}

// TestThePolicyMovesBetweenTheChainCheckAndTheFence: the model judge granted DEEL_API_KEY for 600
// seconds under a judge tag of 900 on a replica at the head. A reuse of that grant (Create) and a
// release of it (Values) each check its chain first, on the pool, under the set they captured; the
// other replica commits a judge tag of 300 after that chain check has read the record and before
// the operation's fenced transaction (armedFetch). The fence finds the head ahead of the set the
// chain check read, so the operation runs once more under the new set: the reuse's ask, for 600
// seconds, is then more than the new judge tag lets the judge grant, which Create refuses before it
// looks for a live grant, and the release's chain check refuses the grant and ends it
// (endJudgedGrant, under the new revision's fence). Neither decides under the set its first chain
// check read: the reuse hands the grant back to nobody, and the release reads no value.
func TestThePolicyMovesBetweenTheChainCheckAndTheFence(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"reuse", "values"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newJudgeFixture(t)
			s := newBehindScene(t, m, "")
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			dec, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "grant"}, m.scopeForDecision(t.Context(), *req.RecordID))
			if err != nil || dec.GrantID == "" {
				t.Fatalf("the judge's approval = %+v, %v; want a grant", dec, err)
			}
			var reads atomic.Int64
			m.Secrets = countedReads{Reader: m.Secrets, source: memory.Source(policytest.ID("DEEL_API_KEY")), reads: &reads}
			var moved error
			arm := armedFetch(m, func(ctx context.Context) {
				_, moved = policytest.CommitThrough(ctx, m.Store, s.ahead, func() { s.local.Put(retagged(t, s.local, "DEEL_API_KEY", policy.TagJudge, "300")) })
			})
			compact := signJudgeable(t, m, key, "post the release notes", 600, "DEEL_API_KEY")
			arm()
			if path == "reuse" {
				got, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), compact, "")
				if moved != nil {
					t.Fatalf("the commit after the chain check: %v", moved)
				}
				if !errors.Is(err, ErrGrantRequiresLifetime) || got.ID != "" {
					t.Fatalf("the reuse = %+v, %v; want no grant handed back and the new judge tag's refusal, ErrGrantRequiresLifetime", got, err)
				}
				requireGrantLive(t, m, dec.GrantID)
			} else {
				release, err := m.Values(t.Context(), dec.GrantID, enr, ReleaseCall{})
				if moved != nil {
					t.Fatalf("the commit after the chain check: %v", moved)
				}
				if !errors.Is(err, ErrGrantChainInvalid) || !errors.As(err, new(record.JudgeTagRefusal)) || release.Values != nil {
					t.Fatalf("Values = %+v, %v; want the new judge tag's refusal of the chain", release, err)
				}
				if got := reads.Load(); got != 0 {
					t.Fatalf("the release read DEEL_API_KEY's value %d times; want none, since no set but the new one decided it", got)
				}
				requireEndedByTheHead(t, m, dec.GrantID)
			}
			if got, head := m.Policy.Get().Head.Revision, headOf(t, m).Revision; got != head {
				t.Fatalf("the replica publishes revision %d; want the head's %d", got, head)
			}
		})
	}
}

// TestAStaleJudgeTagTakesItsCatchUpBeforeItRefusesTheJudge: the replica that falls behind loads a
// judge tag of 300 seconds for DEEL_API_KEY, short of the 600 the request asks, and the other
// replica then commits 900. The judge's approval on the replica behind meets its own set's judge
// tag refusing it (record.MayJudge), and fences before it answers that refusal: it takes its one
// catch-up load, and under the head's set the judge decides, granting under the head's revision,
// rather than handing the request to its person on a tag the head no longer holds. The scope
// digest holds no judge tag, so the one the replica reads is the head's too.
func TestAStaleJudgeTagTakesItsCatchUpBeforeItRefusesTheJudge(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	s := newBehindScene(t, m, "")
	req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
	retag(t, m, retagged(t, s.local, "DEEL_API_KEY", policy.TagJudge, "300"))
	head := moveHead(t, m, s.ahead, func() { s.local.Put(retagged(t, s.local, "DEEL_API_KEY", policy.TagJudge, "900")) })
	if seconds, _ := m.Policy.Get().JudgeSeconds("DEEL_API_KEY"); seconds != 300 || m.Policy.Get().Head.Revision == head.Revision {
		t.Fatalf("the replica behind publishes judge %d at revision %d; want 300, behind the head's %d", seconds, m.Policy.Get().Head.Revision, head.Revision)
	}
	shown := m.scopeForDecision(t.Context(), *req.RecordID)
	lists := s.view.ListCount.Load()
	dec, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "grant"}, shown)
	if err != nil || dec.State != "granted" || dec.GrantID == "" {
		t.Fatalf("the judge's approval on the replica behind = %+v, %v; want one catch-up load and then the head's grant", dec, err)
	}
	if got := s.view.ListCount.Load() - lists; got != 1 {
		t.Fatalf("the replica behind listed the store %d times; want its one catch-up load", got)
	}
	requireRevision(t, m, req.ID, head.Revision)
}

// TestReuseHoldsTheRevisionFenceWithoutChangingTheOriginalDecision: a reuse of a live grant
// (Create's reuseLiveGrant) answers only under the committed head, and writes nothing.
//
// paused_race: the operator approved DEEL_API_KEY for their session on a replica at the head. The
// session asks again, and while its reuse checks the grant's chain (armedFetch), the other replica
// commits a requesters tag that lists another person. The reuse's fenced transaction finds the
// head ahead, the ask runs once more under the new set, which ends the grant (the new requesters
// list's end, under its fence), and the ask is the new request that list denies: the old-policy
// grant is handed back to nobody.
//
// original_decision: the same grant, on the replica behind a head that only added a secret
// nobody asks for. The ask runs one catch-up load and gets the grant back, writing no request,
// record, event, grant or audit row, and the grant's request keeps what its approval recorded: its
// revision, its decider and the request.granted row's revision.
// If this test fails because it is brittle, delete it.
func TestReuseHoldsTheRevisionFenceWithoutChangingTheOriginalDecision(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"paused_race", "original_decision"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			m, enr, key, approver := newFixture(t)
			s := newBehindScene(t, m, "")
			asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "close the books", "DEEL_API_KEY"), "")
			if err != nil || asked.RecordID == nil {
				t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want it pending", asked, err)
			}
			dec, err := m.ApplyDecision(t.Context(), *asked.RecordID, true, approver)
			if err != nil || dec.GrantID == "" {
				t.Fatalf("the approval = %+v, %v; want a grant", dec, err)
			}
			original := m.Policy.Get().Head
			compact := signRequest(t, m, key, "close the books again", "DEEL_API_KEY")
			if row == "paused_race" {
				var moved error
				arm := armedFetch(m, func(ctx context.Context) {
					_, moved = policytest.CommitThrough(ctx, m.Store, s.ahead, func() { s.local.Put(retagged(t, s.local, "DEEL_API_KEY", policy.TagRequesters, "bob@example.com")) })
				})
				arm()
				got, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), compact, "")
				if moved != nil {
					t.Fatalf("the commit during the reuse's chain check: %v", moved)
				}
				if err != nil || got.ID == asked.ID || got.State != "denied" || (got.GrantID != nil && *got.GrantID == dec.GrantID) {
					t.Fatalf("the ask = %+v, %v; want the new requesters list's denial, not the old policy's grant %s", got, err, dec.GrantID)
				}
				requireEndedByTheHead(t, m, dec.GrantID)
				return
			}
			moveHead(t, m, s.ahead, func() { unrelated(s.local, "ANOTHER_KEY") })
			var decidedBy string
			var decidedAt time.Time
			if err := m.Store.Pool.QueryRow(t.Context(), `select decided_by, decided_at from requests where id=$1`, asked.ID).Scan(&decidedBy, &decidedAt); err != nil {
				t.Fatal(err)
			}
			before := committedOf(t, m)
			lists := s.view.ListCount.Load()
			got, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), compact, "")
			if err != nil || got.ID != asked.ID || got.GrantID == nil || *got.GrantID != dec.GrantID {
				t.Fatalf("the ask = %+v, %v; want request %s's live grant %s back", got, err, asked.ID, dec.GrantID)
			}
			if listed := s.view.ListCount.Load() - lists; listed != 1 {
				t.Fatalf("the reuse listed the store %d times; want one catch-up load", listed)
			}
			if after := committedOf(t, m); after != before {
				t.Fatalf("the reuse committed rows: %+v before, %+v after; want none", before, after)
			}
			requireRevision(t, m, asked.ID, original.Revision)
			var nowBy string
			var nowAt time.Time
			var granted *string
			if err := m.Store.Pool.QueryRow(t.Context(), `select decided_by, decided_at, (select detail->>'policy_revision' from audit where kind='request.granted' and request_id=$1) from requests where id=$1`, asked.ID).Scan(&nowBy, &nowAt, &granted); err != nil {
				t.Fatal(err)
			}
			if nowBy != decidedBy || !nowAt.Equal(decidedAt) || granted == nil || *granted != original.RevisionString() {
				t.Fatalf("the reused grant's request now reads decided by %s at %s, its request.granted row under revision %v; want its approval's own, %s at %s under revision %s", nowBy, nowAt, granted, decidedBy, decidedAt, original.RevisionString())
			}
		})
	}
}

// heldHead is a transaction of the test's that holds the policy head for update, as a revision's
// commit takes it (store.CommitPolicyRevision), so every fenced transaction waits at its first read
// (fence) until the test lets it go, with the head unchanged.
func heldHead(t *testing.T, m *Machine) (holder pgx.Tx, waiting func() uint32) {
	t.Helper()
	tx, err := m.Store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the head's holder: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), `select 1 from policy_head where singleton for update`); err != nil {
		t.Fatalf("hold the policy head: %v", err)
	}
	return tx, func() uint32 { return storetest.AwaitLockWaiters(t, m.Store.Pool, tx, 1)[0] }
}

// TestDispatchFactsThatAgeBeforeTheFenceDecideNothing: a session that names no project holds a
// grant of TEAM_TOKEN, tagged TEAM, made while TEAM was public. Its release reads what Dispatch
// holds of TEAM (releaseFacts) through a client on a fake clock, and is then held at its fenced
// transaction's head read by a transaction of the test's that holds the head (heldHead), until
// TEAM's answer is projectaccess.CacheTTL old on that clock; the head is let go unchanged. The
// release decides on nothing Dispatch answered that long ago: it answers
// ErrProjectAccessUnavailable, releases nothing and commits no grant end. In public, the answer
// would have released the value; in private, TEAM turned private with a list that does not name
// the session before the release read it, and the answer would have ended the grant for good.
// If this test fails because it is brittle, delete it.
func TestDispatchFactsThatAgeBeforeTheFenceDecideNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"public", "private"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			m, enr, key, dispatch := newProjectFixture(t, bound(), publicTeam)
			_, grantID := grantOf(t, m, enr, key, "read it", "TEAM_TOKEN")
			if row == "private" {
				dispatch.SetRow(teamProject, privateTeam(otherPerson))
			}
			fake := clocktest.New(time.Now())
			client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
			client.UseClock(fake.Now)
			m.Projects = client
			holder, waiting := heldHead(t, m)
			answered := onItsOwn(func() (Release, error) { return m.Values(t.Context(), grantID, enr, ReleaseCall{}) })
			waiting()
			fake.Advance(projectaccess.CacheTTL)
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatalf("let the head go: %v", err)
			}
			got := testwait.Receive(t, "the release the head held", answered)
			if !errors.Is(got.err, ErrProjectAccessUnavailable) || got.value.Values != nil {
				t.Fatalf("Values on TEAM's %s answer aged %s = %+v, %v; want ErrProjectAccessUnavailable and nothing released", row, projectaccess.CacheTTL, got.value, got.err)
			}
			requireGrantLive(t, m, grantID)
			if by, audits := endedForGood(t, m, grantID); by != "" || audits != 0 {
				t.Fatalf("grant %s revoked by %q with %d grant.revoked rows; want no end", grantID, by, audits)
			}
			if used := grantUsedDetails(t, m, grantID); len(used) != 0 {
				t.Fatalf("grant.used rows %+v; want none", used)
			}
		})
	}
}

// TestARefusedValueDuringAWaitingLoadDeadlocksNothing: a pod's own full load holds its policy's
// writer lock, held inside its listing, with a change of the store to commit. A release on that
// pod passes its fenced preflight and mints, and the minter refuses the stored value
// (secrets.ErrMintStoredValue), so the release refuses the value through the policy
// (Current.RefuseValue), which waits on that writer lock. Then the load goes on to its commit,
// which takes the head for update. The release reads and mints with no transaction open, so no
// share lock of its stands in the commit's way while it waits: the load commits, the refusal then
// lands, and the release answers ErrMintFailed, all within the test's deadline. A release that held
// the head's share lock across the refusal would wait on the writer lock behind a load waiting on
// it, and neither would end.
func TestARefusedValueDuringAWaitingLoadDeadlocksNothing(t *testing.T) {
	t.Parallel()
	m, enr, key, file := newPlaceholderFixture(t, bound())
	retag(t, m, policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
	s := newBehindScene(t, m, file)
	_, grantID := grantOf(t, m, enr, key, "read the value", "LOGIN_KEY")
	before := headOf(t, m)
	listing, letGo := make(chan struct{}), make(chan struct{})
	s.view.FirstList = func() { close(listing); <-letGo }
	unrelated(s.local, "ANOTHER_KEY")
	loaded := make(chan error, 1)
	go func() { loaded <- m.Policy.Refresh(context.WithoutCancel(t.Context())) }()
	testwait.Receive(t, "the load holding the writer lock in its listing", listing)
	refusing := make(chan struct{})
	var once sync.Once
	m.Minters = map[string]TypeMinter{policy.TypeGoogleLogin: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
		once.Do(func() { close(refusing) })
		return secrets.Minted{}, fmt.Errorf("%w: the fixture's minter refuses it", secrets.ErrMintStoredValue)
	}}}
	released := onItsOwn(func() (Release, error) { return m.Values(t.Context(), grantID, enr, ReleaseCall{}) })
	testwait.Receive(t, "the minter's refusal of the stored value", refusing)
	close(letGo)
	if err := testwait.Receive(t, "the load, past the release's refusal", loaded); err != nil {
		t.Fatalf("the load: %v", err)
	}
	got := testwait.Receive(t, "the release whose value the minter refused", released)
	if !errors.Is(got.err, ErrMintFailed) || !errors.Is(got.err, secrets.ErrMintStoredValue) || got.value.Values != nil {
		t.Fatalf("the release = %+v, %v; want ErrMintFailed for the refused value and nothing released", got.value, got.err)
	}
	if head := headOf(t, m); head.Revision <= before.Revision || m.Policy.Get().Head.Revision != head.Revision {
		t.Fatalf("the load left the head at %d, published %d; want a revision past %d, published", head.Revision, m.Policy.Get().Head.Revision, before.Revision)
	}
	if _, refused := m.Policy.Get().Refused[policytest.ID("LOGIN_KEY")]; !refused {
		t.Fatal("the policy serves LOGIN_KEY after its minter refused the stored value; want it refused")
	}
}

// TestAMissPathRereadThatFindsThePolicyStaleRefusesCreate: the other replica commits NEW_KEY, a
// secret created a moment ago, beside a change to ALICE_KEY. The replica behind it, asked for
// NEW_KEY, which its set does not serve, rereads it before Create's transaction (rereadMissing).
// Its candidate differs from the head on ALICE_KEY, so the reread runs the request's one catch-up
// load, during whose listing the other replica commits once more: the catch-up's commit finds its
// start head moved. Create answers policy.ErrPolicyStale, not UNKNOWN_SECRET, writes no request,
// runs no second catch-up and logs no LoadFailedMessage, since no store read failed.
func TestAMissPathRereadThatFindsThePolicyStaleRefusesCreate(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	s := newBehindScene(t, m, "")
	capture := &logtest.Buffer{}
	m.Log = slog.New(slog.NewTextHandler(capture, nil))
	moveHead(t, m, s.ahead, func() {
		s.local.Put(policytest.Secret("NEW_KEY", fixtureOperator, policy.TierAgent, "new-v1"))
		s.local.Put(retagged(t, s.local, "ALICE_KEY", policy.TagGuidance, "read the ledger"))
	})
	if _, served := m.Policy.Get().Secrets["NEW_KEY"]; served {
		t.Fatal("the replica behind already serves NEW_KEY")
	}
	var again error
	s.view.FirstList = func() {
		_, again = policytest.CommitThrough(t.Context(), m.Store, s.ahead, func() { unrelated(s.local, "MOVED_AGAIN") })
	}
	compact := signRequest(t, m, key, "use the new key", "NEW_KEY")
	before, lists := committedOf(t, m), s.view.ListCount.Load()
	req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), compact, "")
	if again != nil {
		t.Fatalf("the commit during the catch-up listing: %v", again)
	}
	if !errors.Is(err, policy.ErrPolicyStale) || errors.Is(err, policy.ErrUnknownSecret) {
		t.Fatalf("Create(NEW_KEY) = %+v, %v; want policy.ErrPolicyStale rather than UNKNOWN_SECRET", req, err)
	}
	if got := s.view.ListCount.Load() - lists; got != 1 {
		t.Fatalf("the Create listed the store %d times; want its one catch-up load", got)
	}
	if after := committedOf(t, m); after != before {
		t.Fatalf("the refused Create committed rows: %+v before, %+v after; want none", before, after)
	}
	if lines := capture.Lines(policy.LoadFailedMessage); len(lines) != 0 {
		t.Fatalf("the stale reread was logged as a failed store read: %v", lines)
	}
}

// TestOperationsBehindOneRevisionTakeOneCatchUpLoad: three releases of one grant on the replica
// behind the head each capture the set the replica publishes and then wait at their fenced
// transaction's head read, behind a transaction of the test's that holds the head for update,
// until all three wait there; the head is then let go unchanged. Each fence finds the head ahead of
// the set its release captured, and each release takes its catch-up (policy.Current.CatchUp), the
// three queued on the policy's writer lock: the first loads and publishes the head, validated at
// its revision, and the two after it find that head published and load nothing. The replica lists
// the store once, and each release answers the value under the head.
func TestOperationsBehindOneRevisionTakeOneCatchUpLoad(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	s := newBehindScene(t, m, "")
	_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	head := moveHead(t, m, s.ahead, func() { unrelated(s.local, "ANOTHER_KEY") })
	if m.Policy.Get().Head.Revision == head.Revision {
		t.Fatalf("the replica already publishes revision %d; want it behind", head.Revision)
	}
	connect := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.ConnectConfig(t.Context(), m.Store.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(func() { conn.Close(context.Background()) })
		return conn
	}
	watch := connect()
	holder, err := connect().Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the head's holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select 1 from policy_head where singleton for update`); err != nil {
		t.Fatalf("hold the policy head: %v", err)
	}
	const releases = 3
	lists := s.view.ListCount.Load()
	answers := make([]<-chan callAnswer[Release], releases)
	for i := range answers {
		answers[i] = onItsOwn(func() (Release, error) { return m.Values(t.Context(), grantID, enr, ReleaseCall{}) })
	}
	storetest.AwaitLockWaiters(t, watch, holder, releases)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("let the head go: %v", err)
	}
	for i, answered := range answers {
		got := testwait.Receive(t, fmt.Sprintf("release %d of %d", i+1, releases), answered)
		if got.err != nil || got.value.Values["AUTO_TOKEN"] != "auto-v1" {
			t.Fatalf("release %d of %d = %+v, %v; want AUTO_TOKEN released", i+1, releases, got.value, got.err)
		}
	}
	if got := s.view.ListCount.Load() - lists; got != 1 {
		t.Fatalf("the replica listed the store %d times for %d releases behind one revision; want one catch-up load", got, releases)
	}
	if got := m.Policy.Get().Head.Revision; got != head.Revision {
		t.Fatalf("the replica publishes revision %d after its catch-up; want the head's %d", got, head.Revision)
	}
}

// TestAnOperationBehindARevisionThisProcessPublishesListsNothingUnlessItIsAged: the other replica
// rereads a secret the store has just added, which commits a revision of the head that holds no
// full validation, as a reread's commit does not; the replica still publishes the revision before
// it. Each row's operation on the replica captures that older set and then waits at its fenced
// transaction's head read, behind a transaction of the test's that holds the head for update.
// While it waits, the replica rereads the same secret, as a peer's fan-out makes it do, and adopts
// the head's revision without a load. The head is then let go.
//
// create: Create's automatic grant needs only the head's revision (fence's aged false). Its fence
// finds the revision ahead of the set it captured, and the request runs again under the set the
// replica now publishes: it is granted under the head's revision, and the replica lists nothing.
//
// release: a release needs the head's full validation too (aged), which this head does not hold,
// so the same wait still takes its one catch-up load: the replica lists the store once and the
// release answers the value.
func TestAnOperationBehindARevisionThisProcessPublishesListsNothingUnlessItIsAged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		lists int64
	}{{"create", 0}, {"release", 1}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key, _ := newFixture(t)
			s := newBehindScene(t, m, "")
			var grantID, compact string
			var principal SessionPrincipal
			if row.name == "release" {
				_, grantID = grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			} else {
				compact = signRequest(t, m, key, "read it", "AUTO_TOKEN")
				principal = fixturePrincipal(t, m, enr)
			}
			unrelated(s.local, "ANOTHER_KEY")
			if _, err := s.ahead.RefreshOne(t.Context(), "ANOTHER_KEY"); err != nil {
				t.Fatalf("the other replica's reread of ANOTHER_KEY: %v", err)
			}
			head := headOf(t, m)
			if published := m.Policy.Get().Head.Revision; published == head.Revision || head.ValidatedRevision == head.Revision {
				t.Fatalf("the replica publishes revision %d and the head is revision %d, validated at %d; want the replica behind a head that holds no full validation",
					published, head.Revision, head.ValidatedRevision)
			}
			connect := func() *pgx.Conn {
				t.Helper()
				conn, err := pgx.ConnectConfig(t.Context(), m.Store.Pool.Config().ConnConfig)
				if err != nil {
					t.Fatalf("connect: %v", err)
				}
				t.Cleanup(func() { conn.Close(context.Background()) })
				return conn
			}
			watch := connect()
			holder, err := connect().Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the head's holder: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(t.Context(), `select 1 from policy_head where singleton for update`); err != nil {
				t.Fatalf("hold the policy head: %v", err)
			}
			lists := s.view.ListCount.Load()
			var created <-chan callAnswer[Request]
			var released <-chan callAnswer[Release]
			if row.name == "create" {
				created = onItsOwn(func() (Request, error) { return m.Create(t.Context(), principal, compact, "") })
			} else {
				released = onItsOwn(func() (Release, error) { return m.Values(t.Context(), grantID, enr, ReleaseCall{}) })
			}
			storetest.AwaitLockWaiters(t, watch, holder, 1)
			if _, err := m.Policy.RefreshOne(t.Context(), "ANOTHER_KEY"); err != nil {
				t.Fatalf("the replica's reread of ANOTHER_KEY: %v", err)
			}
			if got := m.Policy.Get().Head.Revision; got != head.Revision {
				t.Fatalf("the replica publishes revision %d after its reread; want the head's %d", got, head.Revision)
			}
			if got := s.view.ListCount.Load() - lists; got != 0 {
				t.Fatalf("the replica's reread listed the store %d times; want it to adopt the head's revision with no load", got)
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatalf("let the head go: %v", err)
			}
			if row.name == "create" {
				got := testwait.Receive(t, "Create(AUTO_TOKEN)", created)
				if got.err != nil || got.value.State != "granted" || got.value.GrantID == nil {
					t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want a grant at once", got.value, got.err)
				}
				requireRevision(t, m, got.value.ID, head.Revision)
			} else {
				got := testwait.Receive(t, "Values(AUTO_TOKEN)", released)
				if got.err != nil || got.value.Values["AUTO_TOKEN"] != "auto-v1" {
					t.Fatalf("Values = %+v, %v; want AUTO_TOKEN released", got.value, got.err)
				}
			}
			if got := s.view.ListCount.Load() - lists; got != row.lists {
				t.Fatalf("the replica listed the store %d times for the %s; want %d", got, row.name, row.lists)
			}
		})
	}
}

// TestAFenceBehindACommitReadsTheHeadItLeft: every fenced transaction reads the head as READ
// COMMITTED reads it, whatever the pool's default, so a fence that waits behind another pod's
// commit reads the head that commit left. Each row's machine runs on a pool whose transactions
// begin at REPEATABLE READ unless they name a level (storetest.RepeatableReadByDefault). A
// transaction of the test's holds the head for update and stamps a later validation of the head's
// revision, as another pod's full load that finds no change commits one
// (store.CommitPolicyRevision), and commits once the row's fenced transaction waits on it. A
// person's approval (the decision's transaction), Create's automatic grant and a release (each
// through beginFenced) then answer as they would with nothing in their way. A transaction at the
// pool's default would fail its head read with SQLSTATE 40001 once that commit landed.
func TestAFenceBehindACommitReadsTheHeadItLeft(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, want string }{{"person_approval", "granted"}, {"create_grant", "granted"}, {"values", "auto-v1"}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key, approver := newFixture(t)
			var act func() (string, error)
			switch row.name {
			case "person_approval":
				req := askDeel(t, m, enr, key)
				act = func() (string, error) {
					dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver)
					return dec.State, err
				}
			case "create_grant":
				compact := signRequest(t, m, key, "read it", "AUTO_TOKEN")
				act = func() (string, error) {
					req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), compact, "")
					return req.State, err
				}
			case "values":
				_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
				act = func() (string, error) {
					release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
					return release.Values["AUTO_TOKEN"], err
				}
			}
			serverDefault := m.Store.Pool
			m.Store.Pool = storetest.RepeatableReadByDefault(t, m.Store)
			t.Cleanup(func() { m.Store.Pool = serverDefault })
			holder, err := serverDefault.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the other pod's commit: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(t.Context(), `select 1 from policy_head where singleton for update`); err != nil {
				t.Fatalf("hold the policy head: %v", err)
			}
			if _, err := holder.Exec(t.Context(), `update policy_head set validated_at = validated_at + interval '1 second' where singleton`); err != nil {
				t.Fatalf("stamp the head's validation: %v", err)
			}
			answered := onItsOwn(act)
			storetest.AwaitLockWaiters(t, serverDefault, holder, 1)
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatalf("commit the other pod's validation: %v", err)
			}
			got := testwait.Receive(t, "the "+row.name+" behind the other pod's commit", answered)
			if got.err != nil || got.value != row.want {
				t.Fatalf("the %s behind the other pod's commit answered %q, %v; want %q", row.name, got.value, got.err, row.want)
			}
		})
	}
}

// TestAReleaseAndAPolicyCommitTakeTurns: another process commits a policy that refuses what a release
// gives, and each of the two arrives while the other is inside its transaction. Where the commit was there
// first, the release waits for it and is refused by the new policy. Where the release was, the commit waits
// until the value is given under the policy before it, and the next release is refused.
//
// Control: testdata/mutants/requests-release-shares-no-head.patch.
func TestAReleaseAndAPolicyCommitTakeTurns(t *testing.T) {
	t.Parallel()
	rows := behindRows()
	for _, name := range []string{"values", "airlock_values"} {
		at := slices.IndexFunc(rows, func(row behindRow) bool { return row.name == name })
		if at < 0 {
			t.Fatalf("behindRows has no %s", name)
		}
		// Each statement stops the first of the two after it has taken the head: the release at its grant, and
		// the commit at the revision it writes.
		for first, stop := range map[string]string{
			"release": `select 1 from grants for no key update`,
			"commit":  `lock table policy_revisions in share mode`,
		} {
			t.Run(name+"/"+first+" first", func(t *testing.T) {
				t.Parallel()
				s := rows[at].scene(t)
				before := headOf(t, s.m)
				holder, err := s.m.Store.Pool.Begin(t.Context())
				if err != nil {
					t.Fatalf("begin what stops the %s: %v", first, err)
				}
				t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
				if _, err := holder.Exec(t.Context(), stop); err != nil {
					t.Fatalf("stop the %s: %v", first, err)
				}
				var released <-chan callAnswer[struct{}]
				var committed <-chan callAnswer[policyrev.Head]
				release := func() {
					released = onItsOwn(func() (struct{}, error) { return struct{}{}, s.act(t) })
				}
				commit := func() {
					s.narrow(t)
					committed = onItsOwn(func() (policyrev.Head, error) {
						return policytest.CommitThrough(t.Context(), s.m.Store, s.ahead, func() {})
					})
				}
				begin, follow := release, commit
				if first == "commit" {
					begin, follow = commit, release
				}
				begin()
				storetest.AwaitLockWaiters(t, s.m.Store.Pool, holder, 1)
				follow()
				waits := testwait.Until(t, "the second to wait behind the "+first+", or to answer", func() (bool, bool) {
					if len(released)+len(committed) > 0 {
						return false, true
					}
					return true, len(storetest.LockWaitersBehind(t, s.m.Store.Pool, holder.Conn().PgConn().PID())) > 1
				})
				if !waits {
					t.Fatalf("the second answered while the %s was inside its transaction; want it to wait", first)
				}
				if err := holder.Commit(t.Context()); err != nil {
					t.Fatalf("let the %s go on: %v", first, err)
				}
				given := testwait.Receive(t, "the release", released)
				head := testwait.Receive(t, "the other process's commit", committed)
				if head.err != nil {
					t.Fatalf("the other process's commit: %v", head.err)
				}
				if first == "commit" {
					s.refused(t, head.value, given.err)
					return
				}
				s.allowed(t, before, given.err)
				if err := s.act(t); !errors.Is(err, ErrGrantNotLive) {
					t.Fatalf("the release after the commit = %v; want the new policy's end of the grant, ErrGrantNotLive", err)
				}
			})
		}
	}
}

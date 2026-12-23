package requests

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOnlyCreateLifetimeErrorsCarryTheStructuredBound(t *testing.T) {
	t.Parallel()
	m, enrollment, key, approver := newFixture(t)
	retag(t, m,
		requestTypeSecret("AGENT_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, ""),
		requestTypeSecret("HUMAN_LOGIN", policy.TypeGoogleLogin, policy.TierHuman, ""),
	)
	granted, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 7200, "AGENT_LOGIN"), "")
	if err != nil || granted.GrantID == nil {
		t.Fatalf("initial grant: %v", err)
	}
	pending, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 7200, "HUMAN_LOGIN"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("pending request: %v", err)
	}
	retag(t, m,
		requestTypeSecret("AGENT_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, "1h"),
		requestTypeSecret("HUMAN_LOGIN", policy.TypeGoogleLogin, policy.TierHuman, "1h"),
	)
	_, createErr := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 7200, "AGENT_LOGIN"), "")
	var bound *LifetimeBoundError
	if !errors.Is(createErr, ErrGrantRequiresLifetime) || !errors.As(createErr, &bound) || bound.MaxSeconds != 3600 {
		t.Fatalf("create error = %v, want typed 3600-second refusal", createErr)
	}
	want := "a requested secret requires a shorter grant lifetime: AGENT_LOGIN allows at most 1h; ask with agent-secrets --ttl 1h"
	if createErr.Error() != want {
		t.Fatalf("refusal = %q, want unchanged text %q", createErr.Error(), want)
	}
	_, releaseErr := m.Values(t.Context(), *granted.GrantID, enrollment, ReleaseCall{})
	_, approveErr := m.ApplyDecision(t.Context(), *pending.RecordID, true, approver)
	for _, err := range []error{releaseErr, approveErr} {
		if !errors.Is(err, ErrGrantRequiresLifetime) || errors.As(err, &bound) {
			t.Fatalf("non-create error = %v, want old sentinel without structured bound", err)
		}
	}
}

func TestSuccessorPreservesTheJudgesEffectiveLifetime(t *testing.T) {
	t.Parallel()
	m, enrollment, key := newJudgeFixture(t)
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 600, "")
	first := judgedGrant(t, m, enrollment, key, 600, "DEEL_API_KEY")
	for _, row := range []struct {
		name    string
		bound   int
		message string
	}{
		{"same judge bound", 600, "a requested secret requires a shorter grant lifetime: DEEL_API_KEY's judge grants at most 10m; ask with agent-secrets --ttl 10m"},
		{"lower judge bound", 300, "a requested secret requires a shorter grant lifetime: DEEL_API_KEY's judge grants at most 5m; ask with agent-secrets --ttl 5m"},
	} {
		t.Run(row.name, func(t *testing.T) {
			policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", row.bound, "")
			for _, mismatch := range []struct {
				name    string
				seconds int
			}{
				{"shorter lifetime", 450},
				{"longer lifetime", 1200},
			} {
				t.Run(mismatch.name, func(t *testing.T) {
					_, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), signJudgeable(t, m, key, "INFRA-1353 wants it", mismatch.seconds, "DEEL_API_KEY"), "", first)
					var bound *LifetimeBoundError
					if !errors.Is(err, record.ErrRequestInvalid) || errors.Is(err, ErrGrantRequiresLifetime) || errors.As(err, &bound) {
						t.Fatalf("mismatched successor = %v; want RequestInvalid without a lifetime bound", err)
					}
				})
			}
			t.Run("ordinary over bound", func(t *testing.T) {
				_, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signJudgeable(t, m, key, "INFRA-1353 wants it", 1200, "DEEL_API_KEY"), "")
				var bound *LifetimeBoundError
				if !errors.Is(err, ErrGrantRequiresLifetime) || !errors.As(err, &bound) || bound.MaxSeconds != row.bound {
					t.Fatalf("ordinary request = %v; want a typed %d-second lifetime refusal", err, row.bound)
				}
				if err.Error() != row.message {
					t.Fatalf("ordinary refusal = %q; want unchanged text %q", err.Error(), row.message)
				}
			})
		})
	}
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 600, "")
	signDefault := func() string { return signRequest(t, m, key, "INFRA-1353 wants it", "DEEL_API_KEY") }
	ordinary, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signDefault(), "")
	if err != nil || ordinary.GrantID == nil || *ordinary.GrantID != first || ordinary.LifetimeSeconds == nil || *ordinary.LifetimeSeconds != 600 {
		t.Fatalf("ordinary request with no ttl = %+v, %v; want grant %s for 600 seconds", ordinary, err, first)
	}
	age(t, m, first, time.Minute)
	next, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), signDefault(), "", first)
	if err != nil || next.State != "pending" || next.RecordID == nil || !next.JudgeDeciding || next.LifetimeSeconds == nil || *next.LifetimeSeconds != 600 {
		t.Fatalf("successor with no ttl = %+v, %v; want a judge-held request for 600 seconds", next, err)
	}
	decision, err := m.ApplyJudgeDecision(t.Context(), *next.RecordID, judgeModel, map[string]any{"verdict": "grant", "issue": "ACME-1353"}, m.scopeForDecision(t.Context(), *next.RecordID))
	if err != nil || decision.GrantID == "" || decision.GrantID == first {
		t.Fatalf("approve the default-lifetime successor = %+v, %v; want a new grant", decision, err)
	}
	var advances bool
	if err := m.Store.Pool.QueryRow(t.Context(), `select c.expires_at > p.expires_at and p.expires_at > clock_timestamp()
		and c.revoked_at is null and p.revoked_at is null from grants c cross join grants p where c.id=$1 and p.id=$2`, decision.GrantID, first).Scan(&advances); err != nil {
		t.Fatal(err)
	}
	if !advances {
		t.Fatal("the default-lifetime successor did not outlast its live predecessor")
	}
	again, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), signDefault(), "", first)
	if err != nil || again.GrantID == nil || *again.GrantID != decision.GrantID || again.LifetimeSeconds == nil || *again.LifetimeSeconds != 600 {
		t.Fatalf("successor retry with no ttl = %+v, %v; want grant %s for 600 seconds", again, err, decision.GrantID)
	}
}

// collateNamesUnlikeGo serves DB_PASS and DBT_TOKEN at tier and gives request_secrets.name m's
// database an ICU collation, under which DB_PASS sorts before DBT_TOKEN, where Go's byte order
// puts it after.
func collateNamesUnlikeGo(t *testing.T, m *Machine, tier string) {
	t.Helper()
	retag(t, m,
		requestTypeSecret("DB_PASS", policy.TypeGoogleLogin, tier, ""),
		requestTypeSecret("DBT_TOKEN", policy.TypeGoogleLogin, tier, ""),
	)
	if _, err := m.Store.Pool.Exec(t.Context(), `alter table request_secrets alter column name type text collate "en-x-icu"`); err != nil {
		t.Fatal(err)
	}
}

// requireNamesUnlikeGo fails t unless the database orders requestID's names otherwise than Go
// does, since a test of the comparison proves nothing where the two orders agree.
func requireNamesUnlikeGo(t *testing.T, m *Machine, requestID string) {
	t.Helper()
	var stored []string
	if err := m.Store.Pool.QueryRow(t.Context(), `select array_agg(name order by name) from request_secrets where request_id=$1`, requestID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if slices.IsSorted(stored) {
		t.Fatalf("the database orders the names %v as Go does, so this test proves nothing", stored)
	}
}

func TestASuccessorMatchesItsGrantsNamesWhateverTheDatabaseOrder(t *testing.T) {
	t.Parallel()
	m, enrollment, key, _ := newFixture(t)
	collateNamesUnlikeGo(t, m, policy.TierAgent)
	first, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "DB_PASS", "DBT_TOKEN"), "")
	if err != nil || first.GrantID == nil {
		t.Fatalf("initial grant = %+v, %v", first, err)
	}
	requireNamesUnlikeGo(t, m, first.ID)
	age(t, m, *first.GrantID, time.Minute)
	next, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "DB_PASS", "DBT_TOKEN"), "", *first.GrantID)
	if err != nil || next.GrantID == nil || *next.GrantID == *first.GrantID {
		t.Fatalf("successor of the same names = %+v, %v; want a new grant", next, err)
	}
}

func TestAnIdenticalRequestJoinsThePendingOneWhateverTheDatabaseOrder(t *testing.T) {
	t.Parallel()
	m, enrollment, key, _ := newFixture(t)
	collateNamesUnlikeGo(t, m, policy.TierHuman)
	first, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "DB_PASS", "DBT_TOKEN"), "")
	if err != nil || first.State != "pending" || first.RecordID == nil {
		t.Fatalf("first request = %+v, %v; want it pending", first, err)
	}
	requireNamesUnlikeGo(t, m, first.ID)
	again, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "DB_PASS", "DBT_TOKEN"), "")
	if err != nil || !again.Coalesced || again.ID != first.ID {
		t.Fatalf("the identical request = %+v, %v; want it joined to %s", again, err, first.ID)
	}
}

// Successors of grants for other targets queue on one names lock, since it is keyed on the
// enrollment and the name alone; a grant one of them writes is no grant another could reuse.
func TestConcurrentSuccessorsOfOtherTargetsEachGetAGrant(t *testing.T) {
	t.Parallel()
	m, enrollment, key := targetFixture(t, policy.TierAgent, "")
	const callers = 5
	// Each caller holds a connection while it waits on the lock, beside the one holding it.
	config := m.Store.Pool.Config()
	config.MaxConns = 2 * callers
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	m.Store.Pool.Close()
	m.Store.Pool = pool
	target := func(i int) string { return fmt.Sprintf("https://github.com/ada/r%d", i) }
	principal := fixturePrincipal(t, m, enrollment)
	predecessors := make([]string, callers)
	for i := range callers {
		first, err := m.Create(t.Context(), principal, signTargetRequest(t, m, key, "APP_KEY", target(i)), "")
		if err != nil || first.GrantID == nil {
			t.Fatalf("grant for %s = %+v, %v", target(i), first, err)
		}
		predecessors[i] = *first.GrantID
	}
	ctx := testwait.Context(t)
	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx)
	lock, err := json.Marshal([]string{enrollment, "APP_KEY"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, string(lock)); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		request Request
		err     error
	}
	answers := make(chan answer, callers)
	for i := range callers {
		compact := signTargetRequest(t, m, key, "APP_KEY", target(i))
		go func() {
			request, err := m.CreateReplacing(ctx, principal, compact, "", predecessors[i])
			answers <- answer{request, err}
		}()
	}
	testwait.Until(t, "successors waiting on the names lock", func() (string, bool) {
		var waiting int
		err := hold.QueryRow(ctx, `select count(*) from pg_locks where locktype='advisory' and not granted and database=(select oid from pg_database where datname=current_database())`).Scan(&waiting)
		return fmt.Sprintf("waiting=%d, read failed=%t", waiting, err != nil), err == nil && waiting == callers
	})
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	granted := map[string]bool{}
	for range callers {
		a := <-answers
		if a.err != nil || a.request.GrantID == nil || slices.Contains(predecessors, *a.request.GrantID) || granted[*a.request.GrantID] {
			t.Errorf("successor = %+v, %v; want a grant of its own", a.request, a.err)
			continue
		}
		granted[*a.request.GrantID] = true
	}
}

func TestSuccessorPreservesTargetAndRechecksProfileCandidates(t *testing.T) {
	t.Parallel()
	const target = "https://github.com/ada"
	profiles := policytest.ProfilesFile(policytest.AppProfile("APP_KEY"))
	changedProfiles := policytest.ProfilesFile(`{"name":"APP_KEY","github":{"accounts":["ada","acme"],"permissions":{"metadata":"read","contents":"read"}}}`)
	const proxiedProfile = `{"name":"APP_KEY","github":{"accounts":["ada","acme"],"permissions":{"metadata":"read"}},"proxy":"example"}`
	narrowKind := policytest.KindsFileOf(lostHostKind, proxiedProfile)
	wideKind := policytest.KindsFileOf(baseKind, proxiedProfile)

	t.Run("same target and changed target", func(t *testing.T) {
		t.Parallel()
		m, enrollment, key := targetFixture(t, policy.TierAgent, profiles)
		first, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signTargetRequest(t, m, key, "APP_KEY", target), "")
		if err != nil || first.GrantID == nil || first.LifetimeSeconds == nil || *first.LifetimeSeconds != 43200 {
			t.Fatalf("initial target grant with no ttl = %+v, %v; want the 43200-second default", first, err)
		}
		ordinary, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signTargetRequest(t, m, key, "APP_KEY", target), "")
		if err != nil || ordinary.GrantID == nil || *ordinary.GrantID != *first.GrantID || ordinary.LifetimeSeconds == nil || *ordinary.LifetimeSeconds != 43200 {
			t.Fatalf("ordinary target request with no ttl = %+v, %v; want grant %s for 43200 seconds", ordinary, err, *first.GrantID)
		}
		if _, err := m.Store.Pool.Exec(t.Context(), `update grants set expires_at=clock_timestamp() + interval '10 minutes' where id=$1`, *first.GrantID); err != nil {
			t.Fatal(err)
		}
		next, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), signTargetRequest(t, m, key, "APP_KEY", target), "", *first.GrantID)
		if err != nil || next.GrantID == nil || *next.GrantID == *first.GrantID || next.LifetimeSeconds == nil || *next.LifetimeSeconds != 43200 {
			t.Fatalf("same-target successor with no ttl = %+v, %v; want a new grant for 43200 seconds", next, err)
		}
		again, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), signTargetRequest(t, m, key, "APP_KEY", target), "", *first.GrantID)
		if err != nil || again.GrantID == nil || *again.GrantID != *next.GrantID {
			t.Fatalf("same-target successor again = %+v, %v; want grant %s", again, err, *next.GrantID)
		}
		if _, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), signTargetRequest(t, m, key, "APP_KEY", "https://github.com/acme"), "", *first.GrantID); !errors.Is(err, record.ErrRequestInvalid) {
			t.Fatalf("changed target = %v, want RequestInvalid", err)
		}
	})

	for _, row := range []struct {
		name              string
		tier              string
		file              string
		beforeCandidate   func(*testing.T, *Machine)
		fault             func(*testing.T, *Machine, Request)
		wantChainErr      error
		wantState         string
		wantDigestChanged bool
		wantEnded         bool
	}{
		{
			name: "profile digest",
			tier: policy.TierAgent,
			beforeCandidate: func(t *testing.T, m *Machine) {
				rollProfiles(t, m, changedProfiles)
			},
			fault: func(t *testing.T, m *Machine, _ Request) {
				rollProfiles(t, m, profiles)
			},
			wantState:         "granted",
			wantDigestChanged: true,
			wantEnded:         true,
		},
		{
			name: "approval chain",
			tier: policy.TierHuman,
			fault: func(t *testing.T, m *Machine, candidate Request) {
				if candidate.RecordID == nil {
					t.Fatal("the approval-chain candidate has no approval record")
				}
				tag, err := m.Store.Pool.Exec(t.Context(), `update credential_request_events set login='mallory@example.com' where record_id=$1 and event='approved'`, *candidate.RecordID)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("alter the candidate's approval: %d rows, %v", tag.RowsAffected(), err)
				}
			},
			wantChainErr: ErrGrantChainInvalid,
			wantState:    "pending",
		},
		{
			name: "policy",
			tier: policy.TierHuman,
			beforeCandidate: func(t *testing.T, m *Machine) {
				retag(t, m, requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
			},
			fault: func(t *testing.T, m *Machine, candidate Request) {
				if candidate.RecordID != nil {
					t.Fatal("the automatic policy candidate unexpectedly has an approval record")
				}
				retag(t, m, requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierHuman, ""))
				var version string
				if err := m.Store.Pool.QueryRow(t.Context(), `select rules_version from requests where id=$1`, candidate.ID).Scan(&version); err != nil {
					t.Fatal(err)
				}
				if version == m.Policy.Get().Version {
					t.Fatal("the policy candidate was not decided under another policy")
				}
			},
			wantState: "pending",
		},
		{
			name: "proxy kind",
			tier: policy.TierAgent,
			file: narrowKind,
			beforeCandidate: func(t *testing.T, m *Machine) {
				rollProfiles(t, m, wideKind)
			},
			fault: func(t *testing.T, m *Machine, _ Request) {
				rollProfiles(t, m, narrowKind)
			},
			wantState: "granted",
			wantEnded: true,
		},
		{
			name: "other-target candidate",
			tier: policy.TierAgent,
			fault: func(t *testing.T, m *Machine, candidate Request) {
				tag, err := m.Store.Pool.Exec(t.Context(), `update request_secrets set target_account='acme' where request_id=$1 and name='APP_KEY'`, candidate.ID)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the candidate's target: %d rows, %v", tag.RowsAffected(), err)
				}
			},
			wantState: "granted",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, enrollment, key := targetFixture(t, row.tier, row.file)
			sign := func(location string) string {
				t.Helper()
				compact, err := record.Sign(key, m.Audience, []record.AuthorizationDetail{
					{Type: record.KindAgentSecret, Identifier: "APP_KEY", Actions: []string{"inject"}, Locations: []string{location}},
				}, "read the repository", "", new(3600), time.Now())
				if err != nil {
					t.Fatalf("sign the target request: %v", err)
				}
				return compact
			}
			grant := func(location, replaces string) Request {
				t.Helper()
				request, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), sign(location), "", replaces)
				if err != nil {
					t.Fatalf("create the target grant: %v", err)
				}
				if request.State == "pending" && request.RecordID != nil {
					if decided, err := m.ApplyDecision(t.Context(), *request.RecordID, true, fixtureOperator); err != nil || decided.GrantID == "" {
						t.Fatalf("approve the target grant = %+v, %v", decided, err)
					}
					request, err = m.Get(t.Context(), request.ID)
					if err != nil {
						t.Fatal(err)
					}
				}
				if request.State != "granted" || request.GrantID == nil {
					t.Fatalf("target request = %+v; want a grant", request)
				}
				return request
			}

			first := grant(target, "")
			if _, err := m.Store.Pool.Exec(t.Context(), `update grants set expires_at=clock_timestamp() + interval '10 minutes' where id=$1`, *first.GrantID); err != nil {
				t.Fatal(err)
			}
			if row.beforeCandidate != nil {
				row.beforeCandidate(t, m)
			}
			candidate := grant(target, *first.GrantID)
			if candidate.ID == first.ID || *candidate.GrantID == *first.GrantID {
				t.Fatal("the later candidate reused the predecessor")
			}
			if row.fault != nil {
				row.fault(t, m, candidate)
			}
			var later bool
			if err := m.Store.Pool.QueryRow(t.Context(), `select c.revoked_at is null and p.revoked_at is null and c.expires_at > p.expires_at and p.expires_at > clock_timestamp()
				from grants c cross join grants p where c.id=$1 and p.id=$2`, *candidate.GrantID, *first.GrantID).Scan(&later); err != nil {
				t.Fatal(err)
			}
			if !later {
				t.Fatal("the candidate is not live and later than the live predecessor")
			}
			digest := m.Policy.Get().Secrets["APP_KEY"].ProfileDigest
			if got := recordedDigests(t, m, first.ID)["APP_KEY"]; got != digest {
				t.Fatalf("the predecessor's profile changed: %q, want %q", got, digest)
			}
			if got := recordedDigests(t, m, candidate.ID)["APP_KEY"]; (got != digest) != row.wantDigestChanged {
				t.Fatalf("candidate profile digest = %q, current %q; want changed=%v", got, digest, row.wantDigestChanged)
			}
			if err := m.VerifyChain(t.Context(), *candidate.GrantID); !errors.Is(err, row.wantChainErr) {
				t.Fatalf("candidate approval chain = %v; want %v", err, row.wantChainErr)
			}
			if err := m.VerifyChain(t.Context(), *first.GrantID); err != nil {
				t.Fatalf("the predecessor's approval chain no longer verifies: %v", err)
			}

			fresh, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), sign(target), "", *first.GrantID)
			if err != nil || fresh.ID == first.ID || fresh.ID == candidate.ID || fresh.State != row.wantState {
				t.Fatalf("successor = %+v, %v; want a fresh %s request, not predecessor %s or candidate %s", fresh, err, row.wantState, first.ID, candidate.ID)
			}
			if row.wantState == "granted" {
				if fresh.GrantID == nil || *fresh.GrantID == *first.GrantID || *fresh.GrantID == *candidate.GrantID {
					t.Fatalf("successor = %+v; want a fresh grant", fresh)
				}
			} else if fresh.GrantID != nil || fresh.RecordID == nil || fresh.Coalesced {
				t.Fatalf("successor = %+v; want a fresh pending approval with no grant", fresh)
			}
			var ended bool
			var actor string
			if err := m.Store.Pool.QueryRow(t.Context(), `select revoked_at is not null, coalesce(revoked_by, '') from grants where id=$1`, *candidate.GrantID).Scan(&ended, &actor); err != nil {
				t.Fatal(err)
			}
			if ended != row.wantEnded || row.wantEnded && actor != GrantEndedActor {
				t.Fatalf("candidate ended=%v by %q; want ended=%v by the ordinary grant-ending logic", ended, actor, row.wantEnded)
			}
		})
	}
}

func TestASuccessorDoesNotReuseAnotherSessionsGrant(t *testing.T) {
	t.Parallel()
	m, enrollment, key, _ := newFixture(t)
	ask := func(session string) string {
		t.Helper()
		r, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "AUTO_TOKEN"), session)
		if err != nil || r.GrantID == nil {
			t.Fatalf("%s: create = %+v, %v; want an automatic grant", session, r, err)
		}
		return *r.GrantID
	}
	b := ask("session-b")
	age(t, m, b, time.Minute)
	a := ask("session-a")
	// On the base a normal ask reuses B's grant. Stage A's later grant through the existing
	// successor path in that case, so this test still exercises B's successor rather than Create.
	if a == b {
		r, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "AUTO_TOKEN"), "session-a", b)
		if err != nil || r.GrantID == nil || *r.GrantID == b {
			t.Fatalf("stage session A's later grant: %+v, %v", r, err)
		}
		a = *r.GrantID
	}
	next, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "AUTO_TOKEN"), "session-b", b)
	if err != nil || next.GrantID == nil || *next.GrantID == a || *next.GrantID == b {
		t.Fatalf("session B's successor = %+v, %v; want a new grant, not session A's %s or B's original %s", next, err, a, b)
	}
	again, err := m.CreateReplacing(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "AUTO_TOKEN"), "session-b", b)
	if err != nil || again.GrantID == nil || *again.GrantID != *next.GrantID {
		t.Fatalf("session B's second successor = %+v, %v; want its own successor %s", again, err, *next.GrantID)
	}
}

func TestTheLockedOrdinaryLookupDoesNotReuseAnotherSessionsGrant(t *testing.T) {
	t.Parallel()
	m, enrollment, key, _ := newFixture(t)
	first, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "AUTO_TOKEN"), "session-a")
	if err != nil || first.GrantID == nil {
		t.Fatalf("session A's request = %+v, %v; want a live grant", first, err)
	}
	for _, row := range []struct {
		session  string
		mayWrite bool
	}{
		{"session-a", false},
		{"session-b", true},
	} {
		tx, err := m.Store.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		scope := requestScope{enrollmentID: enrollment, session: Session{Request: row.session}}
		mayWrite, err := lockedForInsert(t.Context(), tx, scope, []string{"AUTO_TOKEN"}, first.LifetimeSeconds, true, record.Target{}, nil, "", nil)
		_ = tx.Rollback(t.Context())
		if err != nil || mayWrite != row.mayWrite {
			t.Fatalf("locked recheck for %s = %t, %v; want may-write %t", row.session, mayWrite, err, row.mayWrite)
		}
	}
}

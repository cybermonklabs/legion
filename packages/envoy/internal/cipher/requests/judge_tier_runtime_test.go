package requests

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func TestJudgeTierRoutesAndMixedApprovers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                            string
		names                           []string
		noJudge, mixed, held, automatic bool
		reason                          string
	}{
		{name: "agent", names: []string{"AUTO_TOKEN"}, automatic: true},
		{name: "judge", names: []string{"DEEL_API_KEY"}, held: true},
		{name: "automatic-companion", names: []string{"DEEL_API_KEY", "AUTO_TOKEN"}, held: true},
		{name: "two-judge-same-owner", names: []string{"DEEL_API_KEY", "SAME_OWNER"}, held: true},
		{name: "two-judge-different-owners", names: []string{"DEEL_API_KEY", secondJudgeKey}, held: true},
		{name: "judge-human-same-owner", names: []string{"DEEL_API_KEY", "HUMAN_KEY"}},
		{name: "judge-human-different-owners", names: []string{secondJudgeKey, "HUMAN_KEY"}, mixed: true},
		{name: "no-judge", names: []string{"DEEL_API_KEY"}, noJudge: true},
		{name: "no-judge-mixed-owners", names: []string{"DEEL_API_KEY", secondJudgeKey}, noJudge: true, mixed: true},
		{name: "reason", names: []string{"HUMAN_KEY"}, reason: "the guidance says ask the model"},
		{name: "citation", names: []string{"HUMAN_KEY"}, reason: "TEAM-7 has an approved spec"},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			retag(t, m, policytest.Judged(policytest.Secret("SAME_OWNER", fixtureOperator, policy.TierJudge, "same"), 900, "ordinary"), policytest.Secret("HUMAN_KEY", fixtureOperator, policy.TierHuman, "human"))
			called := false
			m.Judge = func(PendingRequest) { called = true }
			if row.noJudge {
				m.Judge = nil
			}
			reason := row.reason
			if reason == "" {
				reason = "do ordinary work"
			}
			r, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, reason, 600, row.names...), "")
			if row.mixed {
				if !errors.Is(err, ErrMixedApprovers) || called {
					t.Fatalf("mixed route = %+v,%v, called=%v", r, err, called)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if row.automatic {
				if r.State != "granted" || r.RecordID != nil || called {
					t.Fatalf("automatic = %+v, called=%v", r, called)
				}
				return
			}
			var mode string
			if err := m.Store.Pool.QueryRow(t.Context(), `select decision_mode from requests where id=$1`, r.ID).Scan(&mode); err != nil {
				t.Fatal(err)
			}
			if r.JudgeDeciding != row.held || called != row.held || (mode == "per-key") != row.held {
				t.Fatalf("route = %+v, mode=%s, called=%v", r, mode, called)
			}
			if row.held {
				s := keyState(t, m, r)
				for _, k := range s.Keys {
					if k.Decision == policy.Automatic && (k.Controller != "" || k.Result != "" || k.Approver != "" || k.LifetimeSeconds != nil) {
						t.Fatal("automatic companion acquired approval metadata")
					}
				}
			}
		})
	}
	t.Run("policy-first", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		s := policytest.Judged(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierJudge, "deel-v1"), 900, "ordinary")
		s.Tags[policy.TagRequesters] = otherPerson
		retag(t, m, s)
		called := false
		m.Judge = func(PendingRequest) { called = true }
		r, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "TEAM-7 asks the judge", 600, "DEEL_API_KEY", secondJudgeKey), "")
		if err != nil || r.State != "denied" || called {
			t.Fatalf("deterministic veto = %+v,%v,called=%v", r, err, called)
		}
	})
}

func TestNumericJudgeTagChoosesNothing(t *testing.T) {
	t.Parallel()
	for _, tier := range []string{policy.TierAgent, policy.TierHuman} {
		for _, old := range []string{"900", "not-a-number", ""} {
			t.Run(tier+"/"+old, func(t *testing.T) {
				m, enr, key, _ := newFixture(t)
				s := policytest.Secret("DEEL_API_KEY", fixtureOperator, tier, "deel-v1")
				s.Tags["judge"] = old
				s.Tags[policy.TagGuidance] = "an instruction without judge tier"
				retag(t, m, s)
				called := false
				m.Judge = func(PendingRequest) { called = true }
				r, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "work", 600, "DEEL_API_KEY"), "")
				if err != nil || called || r.JudgeDeciding {
					t.Fatalf("numeric tag selected something: %+v,%v", r, err)
				}
				if tier == policy.TierAgent && r.State != "granted" || tier == policy.TierHuman && r.State != "pending" {
					t.Fatal(r)
				}
			})
		}
	}
}

func TestJudgeTierLifetimeRoutesMatchOrdinarySelection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, tier, cap                             string
		signed                                      *int
		noJudge, human, session, automatic, profile bool
		want                                        int
		unbounded, refused                          bool
	}{
		{name: "signed-1s", tier: policy.TierJudge, cap: "15m", signed: new(1), want: 1},
		{name: "signed-10m", tier: policy.TierJudge, cap: "15m", signed: new(600), want: 600},
		{name: "signed-15m", tier: policy.TierJudge, cap: "15m", signed: new(900), want: 900},
		{name: "signed-above-source", tier: policy.TierJudge, cap: "10m", signed: new(601), refused: true},
		{name: "signed-above-profile", tier: policy.TierJudge, cap: "15m", profile: true, signed: new(601), refused: true},
		{name: "source-default-cap", tier: policy.TierJudge, cap: "10m", want: 600},
		{name: "profile-default-cap", tier: policy.TierJudge, cap: "15m", profile: true, want: 600},
		{name: "fractional-cap", tier: policy.TierJudge, cap: "1.5s", want: 1},
		{name: "smallest-cap", tier: policy.TierJudge, cap: "15m", human: false, automatic: true, want: 600},
		{name: "judge-all-session", tier: policy.TierJudge, cap: "10m", session: true, want: 600},
		{name: "agent-all-session", tier: policy.TierAgent, session: true, unbounded: true},
		{name: "agent-default", tier: policy.TierAgent, want: 43200},
		{name: "human-default", tier: policy.TierHuman, want: 900},
		{name: "judge-ordinary-default", tier: policy.TierJudge, cap: "15m", noJudge: true, want: 900},
		{name: "no-judge-no-shortening", tier: policy.TierJudge, cap: "10m", noJudge: true, refused: true},
		{name: "human-companion-no-shortening", tier: policy.TierJudge, cap: "10m", human: true, refused: true},
		{name: "no-judge-session-finite-cap", tier: policy.TierJudge, cap: "10m", noJudge: true, session: true, refused: true},
		{name: "human-companion-session-finite-cap", tier: policy.TierJudge, cap: "10m", human: true, session: true, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			s := policytest.Secret("DEEL_API_KEY", fixtureOperator, row.tier, "deel-v1")
			if row.tier == policy.TierJudge {
				s = policytest.Judged(s, 900, "ordinary")
			}
			if row.cap != "" {
				s.Tags[policy.TagMaxGrant] = row.cap
			}
			if row.session {
				s.Tags[policy.TagDefaultGrant] = "session"
			}
			retag(t, m, s)
			names := []string{"DEEL_API_KEY"}
			m.Judge = func(PendingRequest) {}
			if row.noJudge {
				m.Judge = nil
			}
			if row.profile {
				// A stored-value source's profile is scoped only by Cipher's proxy,
				// so the profile names a kind of the profiles file.
				m.Policy = policytest.ProfiledCurrent(t, fixtureStore(m), policytest.KindsFile(`{"name":"CAPPED_PROFILE","source":"DEEL_API_KEY","proxy":"example","maxGrant":"10m"}`), fixtureService)
				names = []string{"CAPPED_PROFILE"}
			}
			if row.human {
				h := policytest.Secret("HUMAN_KEY", fixtureOperator, policy.TierHuman, "human")
				if row.session {
					h.Tags[policy.TagDefaultGrant] = "session"
				}
				retag(t, m, h)
				names = append(names, "HUMAN_KEY")
			}
			if row.automatic {
				retag(t, m, policytest.Judged(policytest.Secret("SMALLER", fixtureOperator, policy.TierJudge, "small"), 600, "ordinary"))
				names = append(names, "SMALLER")
			}
			details := record.SecretDetails(names, nil)
			compact, err := record.Sign(key, m.Audience, details, "work", "", row.signed, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			r, err := m.Create(t.Context(), enr, compact, "")
			if row.refused {
				if !errors.Is(err, ErrGrantRequiresLifetime) || !strings.Contains(err.Error(), "--ttl") {
					t.Fatalf("above bound = %+v,%v", r, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if row.unbounded {
				if r.LifetimeSeconds != nil {
					t.Fatal(r)
				}
				return
			}
			if r.LifetimeSeconds == nil || *r.LifetimeSeconds != row.want {
				t.Fatalf("lifetime = %+v, want %d", r, row.want)
			}
			if row.cap == "1.5s" && m.Policy.Get().Secrets["DEEL_API_KEY"].MaxGrant != 1500*time.Millisecond {
				t.Fatal("fractional metadata was rounded")
			}
		})
	}
	t.Run("automatic-companion-max-is-not-shortened", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		s := policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, "auto-v1")
		s.Tags[policy.TagMaxGrant] = "1s"
		retag(t, m, s)
		r, err := m.Create(t.Context(), enr, signRequest(t, m, key, "work", "DEEL_API_KEY", "AUTO_TOKEN"), "")
		if !errors.Is(err, ErrGrantRequiresLifetime) {
			t.Fatalf("automatic cap = %+v,%v", r, err)
		}
	})
	t.Run("handover-cap", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 600, "")
		r, err := m.Create(t.Context(), enr, signRequest(t, m, key, "work", "DEEL_API_KEY"), "")
		if err != nil {
			t.Fatal(err)
		}
		before := keyState(t, m, r)
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
			t.Fatal(err)
		}
		policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 300, "")
		session, err := m.signInToThePage(t.Context(), fixtureOperator)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(m, "DEEL_API_KEY"), true, session); !errors.Is(err, ErrGrantRequiresLifetime) {
			t.Fatalf("person cap = %v", err)
		}
		after := keyState(t, m, r)
		if after.Parent.LifetimeSeconds != 600 || !after.ExpiresAt.Equal(before.ExpiresAt) || !after.JudgeUntil.Equal(*before.JudgeUntil) {
			t.Fatal("handover restarted selection or deadlines")
		}
	})
}

func TestJudgeHoldSurvivesRestart(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
	before := keyState(t, m, r)
	fresh := restartedScoped(m)
	if got := keyState(t, fresh, r); !reflect.DeepEqual(before, got) {
		t.Fatal("restart changed the route or deadlines")
	}
	if holds, err := fresh.JudgeHolds(t.Context(), *r.RecordID); err != nil || !holds {
		t.Fatalf("hold = %v,%v", holds, err)
	}
	if got, err := fresh.Get(t.Context(), r.ID); err != nil || !got.JudgeDeciding {
		t.Fatalf("held requester view = %+v,%v", got, err)
	}
	for _, owner := range []string{fixtureOperator, otherPerson} {
		if ids := listedFor(t, fresh, owner); len(ids) != 0 {
			t.Fatalf("held list of %s = %v", owner, ids)
		}
		session, err := fresh.signInToThePage(t.Context(), owner)
		if err != nil {
			t.Fatal(err)
		}
		name := "DEEL_API_KEY"
		if owner == otherPerson {
			name = secondJudgeKey
		}
		for _, approve := range []bool{true, false} {
			if _, err := fresh.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(fresh, name), approve, session); !errors.Is(err, ErrJudgeHolds) {
				t.Fatalf("held person decision = %v", err)
			}
		}
	}
	if _, err := fresh.ApplyJudgeDecision(t.Context(), *r.RecordID, judgeModel, nil); !errors.Is(err, record.ErrNotApprover) {
		t.Fatalf("whole-record v2 write = %v", err)
	}
	if _, err := fresh.LogJudged(t.Context(), *r.RecordID, judgeModel, nil); !errors.Is(err, record.ErrNotApprover) {
		t.Fatalf("whole-record v2 handover = %v", err)
	}
	if g, e, a := terminalCounts(t, m, r); g != 0 || e != 0 || a != 0 {
		t.Fatalf("held writes = %d/%d/%d", g, e, a)
	}
	endHold(t, m, r.ID)
	if got := keyState(t, fresh, r); !got.PersonControls("DEEL_API_KEY") || !got.PersonControls(secondJudgeKey) {
		t.Fatal("unswept expired hold is not logically person-controlled")
	}
}

func TestJudgeTierAuthorityChangesEndOnlyAffectedGrants(t *testing.T) {
	t.Parallel()
	file := func(cap string) string {
		return policytest.KindsFile(fmt.Sprintf(`{"name":"DEEL_API_KEY","proxy":"example","maxGrant":%q}`, cap), `{"name":"SHARED_KEY","proxy":"example"}`)
	}
	m, enr, key := newAirlockFixture(t, file("15m"))
	m.Judge = func(PendingRequest) {}
	for _, name := range []string{"DEEL_API_KEY", "SHARED_KEY"} {
		policytest.JudgeTags(t, fixtureStore(m), m.Policy, name, 900, "ordinary")
		proxyTag(t, m, name, "example")
	}
	first, one := scopedGrant(t, m, enr, key, "DEEL_API_KEY")
	_, two := scopedGrant(t, m, enr, key, "SHARED_KEY")
	before := m.Policy.Get().Version
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 900, "new valid guidance")
	if m.Policy.Get().Version != before {
		t.Fatal("guidance became authority")
	}
	for _, id := range []string{one, two} {
		if _, err := m.Values(t.Context(), id, enr, ReleaseCall{}); err != nil {
			t.Fatal(err)
		}
	}
	repeat, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "again", 600, "DEEL_API_KEY"), "")
	if err != nil || repeat.GrantID == nil || *repeat.GrantID != one {
		t.Fatalf("guidance reuse = %+v,%v", repeat, err)
	}
	rollProfiles(t, m, file("12m"))
	fresh := restartedScoped(m)
	if _, err := fresh.Values(t.Context(), one, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("changed profile = %v", err)
	}
	if _, err := fresh.Values(t.Context(), two, enr, ReleaseCall{}); err != nil {
		t.Fatalf("unaffected grant = %v", err)
	}
	rollProfiles(t, m, file("15m"))
	if _, err := m.Values(t.Context(), one, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("restored profile revived %s: %v", first.ID, err)
	}
}

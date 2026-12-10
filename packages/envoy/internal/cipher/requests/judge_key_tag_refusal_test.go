package requests

import (
	"crypto/ecdsa"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// judgedDeel is DEEL_API_KEY as newJudgeFixture serves it: judge tier, with a cap of 900 seconds.
func judgedDeel() memory.Secret {
	return policytest.Judged(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1"), 900, "")
}

// judgeAdminDeel is judgedDeel tagged admin: "true", which the policy load refuses at judge tier
// (policy.ReasonAdminTier), since a person approves every release of an administrator's key: a
// refusal of the key's tags (policy.Set.TagRefusal).
func judgeAdminDeel() memory.Secret {
	s := judgedDeel()
	s.Tags[policy.TagAdmin] = policy.AdminTrue
	return s
}

// unknownProxyDeel is judgedDeel tagged with a proxy kind no profiles file declares, which the
// policy load refuses with a reason and a detail (policy.ReasonProxyKindUnknown).
func unknownProxyDeel() memory.Secret {
	return policytest.Proxied(judgedDeel(), "other")
}

// waitingDeel is judgedDeel made again by `agent-secrets secret create` and waiting for its value
// (policy.ReasonPendingValue): the policy holds it in Set.Pending and refuses it for nothing.
func waitingDeel() memory.Secret {
	s := judgedDeel()
	s.Value = ""
	s.Tags[secretstore.CreateLabel] = "0123456789abcdef0123456789abcdef"
	created := time.Now()
	s.CreatedAt = &created
	return s
}

// personApprovesDeel hands DEEL_API_KEY of r to its person, the fixture's operator, who approves
// it, and answers that decision.
func personApprovesDeel(t *testing.T, m *Machine, r Request) KeyDecision {
	t.Helper()
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{"DEEL_API_KEY"}, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	session, err := m.signInToThePage(t.Context(), fixtureOperator)
	if err != nil {
		t.Fatal(err)
	}
	d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "DEEL_API_KEY"), true, session)
	if err != nil || d.Key.Result != "granted" {
		t.Fatalf("the person's approval of DEEL_API_KEY = %+v, %v; want the key granted", d, err)
	}
	return d
}

// TestAJudgedKeyTheLoadRefusesForATagEndsTheFinalGrant: the judge grants DEEL_API_KEY of a two-key
// request; its owner then tags it so the policy load refuses its tags (admin: "true" at judge
// tier, policy.ReasonAdminTier; or proxy: "other", policy.ReasonProxyKindUnknown with a detail);
// the judge then grants SECOND_JUDGED_KEY. The final grant denies the request naming the load's
// reason and detail: the refusal is one of the key's tags, which only another change of them
// lifts, and the judge decides a key only while its tags let it (perKeyRefusalEnds). Taking the
// tag off again grants nothing: the sweeper's final grant (FinalizeKeyRequest) finds the request
// denied. Two unserved keys still leave the request pending, as every unserved name did before: a
// key the judge granted that is waiting for its value, and a key its person granted that has the
// same admin tag; once the value lands, or the tag comes off, the next final grant grants the
// request.
func TestAJudgedKeyTheLoadRefusesForATagEndsTheFinalGrant(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// person is whether DEEL_API_KEY's person decides it rather than the judge; change is
		// what DEEL_API_KEY becomes before the last key's grant; wantDetail is the exact denial
		// detail when the refusal ends the request, empty when it pauses.
		person     bool
		change     memory.Secret
		wantDetail string
	}{
		{
			name:       "judged-admin-tag",
			change:     judgeAdminDeel(),
			wantDetail: "the decision on DEEL_API_KEY no longer stands: the policy load refuses DEEL_API_KEY's tags (admin-tier)",
		},
		{
			name:       "judged-unknown-proxy-kind",
			change:     unknownProxyDeel(),
			wantDetail: `the decision on DEEL_API_KEY no longer stands: the policy load refuses DEEL_API_KEY's tags (proxy-kind-unknown: the proxy tag names "other", which is no kind of the profiles file)`,
		},
		{name: "judged-waiting-for-its-value", change: waitingDeel()},
		{name: "person-decided-admin-tag", person: true, change: judgeAdminDeel()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
			if c.person {
				personApprovesDeel(t, m, r)
			} else {
				keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "grant")
			}
			retag(t, m, c.change)
			if _, served := m.Policy.Get().Secrets["DEEL_API_KEY"]; served {
				t.Fatalf("DEEL_API_KEY is still served after %s; this row needs it unserved", c.name)
			}
			d, err := m.ApplyJudgeKeyResult(t.Context(), keyClaim(t, m, r, secondJudgeKey), JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant", Reason: "the guidance admits this work"})
			if c.wantDetail != "" {
				if err != nil || d.Key.Result != "granted" || d.State != "denied" || d.FinalizeError != nil || d.GrantID != "" || d.Detail != c.wantDetail {
					t.Fatalf("the last key's grant after %s = %+v, %v; want the key granted and the request denied with %q", c.name, d, err, c.wantDetail)
				}
				retag(t, m, judgedDeel())
				if again, err := m.FinalizeKeyRequest(t.Context(), *r.RecordID); !errors.Is(err, ErrTerminal) || again.GrantID != "" {
					t.Fatalf("the final grant once the tag is off = %+v, %v; want ErrTerminal and no grant", again, err)
				}
				if s := keyState(t, m, r); s.State != "denied" || s.DecidedBy != PolicyDeniedActor || s.Detail != c.wantDetail {
					t.Fatalf("request after the tag came off = %s by %q (%q); want denied by %s with %q", s.State, s.DecidedBy, s.Detail, PolicyDeniedActor, c.wantDetail)
				}
				if g, events, audits := terminalCounts(t, m, r); g != 0 || events != 1 || audits != 1 {
					t.Fatalf("terminal rows = %d grants, %d events, %d audits; want one denial and no grant", g, events, audits)
				}
				return
			}
			if err != nil || d.Key.Result != "granted" || d.State != "pending" || d.GrantID != "" || !errors.Is(d.FinalizeError, ErrGrantNotLive) || !strings.Contains(d.FinalizeError.Error(), "DEEL_API_KEY is no longer an agent secret") {
				t.Fatalf("the last key's grant after %s = %+v, %v; want the key granted and the request pending on DEEL_API_KEY no longer served", c.name, d, err)
			}
			if g, events, audits := terminalCounts(t, m, r); g != 0 || events != 0 || audits != 0 {
				t.Fatalf("terminal rows = %d grants, %d events, %d audits; want none while the request waits", g, events, audits)
			}
			retag(t, m, judgedDeel())
			if again, err := m.FinalizeKeyRequest(t.Context(), *r.RecordID); err != nil || again.State != "granted" || again.GrantID == "" {
				t.Fatalf("the final grant once DEEL_API_KEY is served again = %+v, %v; want the request granted", again, err)
			}
		})
	}
}

// TestAJudgedGrantWhoseKeyTheLoadRefusesForATagEndsForGood: a per-key grant of DEEL_API_KEY the
// judge decided, released once, meets the key tagged so the policy load refuses its tags (admin:
// "true" at judge tier, policy.ReasonAdminTier; or proxy: "other", policy.ReasonProxyKindUnknown
// with a detail). The next release, or a request that would reuse the grant, ends it for good
// (GrantEndedActor) with the load's reason and detail, and taking the tag off releases nothing.
// The key waiting for its value instead, or the same tag on a key its person decided, pauses the
// grant as an unserved key did before: it releases nothing while the key is unserved, ends
// nothing, and releases again once the key is served.
func TestAJudgedGrantWhoseKeyTheLoadRefusesForATagEndsForGood(t *testing.T) {
	t.Parallel()
	const (
		adminErr        = "grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (admin-tier)"
		unknownProxyErr = `grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (proxy-kind-unknown: the proxy tag names "other", which is no kind of the profiles file)`
	)
	for _, c := range []struct {
		name string
		// person is whether DEEL_API_KEY's person decided it rather than the judge; change is what
		// DEEL_API_KEY becomes once the grant has released; reuse is whether a request that would
		// reuse the grant meets the change rather than a release; wantErr is the exact ending
		// refusal error and grant.revoked audit reason, empty when the grant pauses.
		person, reuse bool
		change        memory.Secret
		wantErr       string
	}{
		{name: "judged-admin-tag/values", change: judgeAdminDeel(), wantErr: adminErr},
		{name: "judged-admin-tag/reuse", reuse: true, change: judgeAdminDeel(), wantErr: adminErr},
		{name: "judged-unknown-proxy-kind/values", change: unknownProxyDeel(), wantErr: unknownProxyErr},
		{name: "judged-waiting-for-its-value", change: waitingDeel()},
		{name: "person-decided-admin-tag", person: true, change: judgeAdminDeel()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newScopedFixture(t)
			grant := scopedDeelGrant(t, m, enr, key, c.person)
			if release, err := m.Values(t.Context(), grant, enr, ReleaseCall{}); err != nil || releasedValue(release, "DEEL_API_KEY") == "" {
				t.Fatalf("Values before %s = %+v, %v; want DEEL_API_KEY released", c.name, release, err)
			}
			retag(t, m, c.change)
			ends := c.wantErr != ""
			if c.reuse {
				e, err := m.enrollment(t.Context(), enr)
				if err != nil {
					t.Fatal(err)
				}
				if _, ok, err := m.reuseLiveGrant(t.Context(), e, []string{"DEEL_API_KEY"}, new(600), true, m.Policy.Get(), record.Target{}, projectFacts{}, nil); err != nil || ok {
					t.Fatalf("reuse after %s = %v, %v; want no grant reused", c.name, ok, err)
				}
			} else {
				release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
				if ends {
					if !errors.Is(err, ErrGrantNotLive) || err.Error() != c.wantErr || release.Values != nil {
						t.Fatalf("Values after %s = %+v, %v; want ErrGrantNotLive with exact text %q", c.name, release, err, c.wantErr)
					}
				} else if !errors.Is(err, ErrGrantNotLive) || !strings.Contains(err.Error(), "DEEL_API_KEY is no longer an agent secret") || release.Values != nil {
					t.Fatalf("Values after %s = %+v, %v; want the grant refused as DEEL_API_KEY no longer served", c.name, release, err)
				}
			}
			wantBy, wantAudits := "", 0
			if ends {
				wantBy, wantAudits = GrantEndedActor, 1
			}
			if by, audits := endedForGood(t, m, grant); by != wantBy || audits != wantAudits {
				t.Fatalf("after %s the grant is revoked by %q with %d grant.revoked rows; want %q and %d", c.name, by, audits, wantBy, wantAudits)
			}
			if ends {
				var audited string
				if err := m.Store.Pool.QueryRow(t.Context(), `select detail->>'reason' from audit where kind='grant.revoked' and grant_id=$1 and actor=$2`, grant, GrantEndedActor).Scan(&audited); err != nil {
					t.Fatal(err)
				}
				if audited != c.wantErr {
					t.Fatalf("grant.revoked audit reason after %s = %q; want %q", c.name, audited, c.wantErr)
				}
			}
			retag(t, m, judgedDeel())
			release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
			if !ends {
				if err != nil || releasedValue(release, "DEEL_API_KEY") == "" {
					t.Fatalf("Values once DEEL_API_KEY is served again = %+v, %v; want the paused grant released", release, err)
				}
				return
			}
			if !errors.Is(err, ErrGrantNotLive) || releasedValue(release, "DEEL_API_KEY") != "" {
				t.Fatalf("Values once the tag is off = %+v, %v; want the grant to stay ended", release, err)
			}
			if by, audits := endedForGood(t, m, grant); by != GrantEndedActor || audits != 1 {
				t.Fatalf("after the tag came off the grant is revoked by %q with %d grant.revoked rows; want %s and 1", by, audits, GrantEndedActor)
			}
		})
	}
}

// scopedDeelGrant is a per-key grant of DEEL_API_KEY alone for the session enr: the judge's, or,
// with person, its person's.
func scopedDeelGrant(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, person bool) string {
	t.Helper()
	if !person {
		_, grant := scopedGrant(t, m, enr, key, "DEEL_API_KEY")
		return grant
	}
	d := personApprovesDeel(t, m, scopedPending(t, m, enr, key, "DEEL_API_KEY"))
	if d.State != "granted" || d.GrantID == "" {
		t.Fatalf("the person's approval of the request's one key = %+v; want it granted", d)
	}
	return d.GrantID
}

// legacyAutoToken is AUTO_TOKEN as fixtureSecrets serves it: automatic (agent tier).
func legacyAutoToken() memory.Secret {
	return policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, "auto-v1")
}

// adminAutoToken is legacyAutoToken tagged admin: "true" at agent tier, which the policy load
// refuses for its tags (policy.ReasonAdminTier).
func adminAutoToken() memory.Secret {
	s := legacyAutoToken()
	s.Tags[policy.TagAdmin] = policy.AdminTrue
	return s
}

// legacyTestGrant is a whole-request (legacy) grant of names for enr: judged, or, with person,
// handed over and approved by DEEL_API_KEY's owner.
func legacyTestGrant(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, person bool, names ...string) string {
	t.Helper()
	if !person {
		return judgedGrant(t, m, enr, key, 600, names...)
	}
	req := pendingJudgeable(t, m, enr, key, "INFRA-1353 wants it", 600, names...)
	handOver(t, m, *req.RecordID)
	dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, fixtureOperator)
	if err != nil || dec.State != "granted" || dec.GrantID == "" {
		t.Fatalf("the person's legacy approval = %+v, %v; want granted", dec, err)
	}
	return dec.GrantID
}

// TestALegacyJudgedGrantWhoseKeyTheLoadRefusesForATagEndsForGood: a whole-request (legacy) judged
// grant whose judge-approved key the policy load refuses for its tags (admin-tier, or
// proxy-kind-unknown with detail) ends for good on release or reuse with the load's reason and
// detail, and restoring the tags revives nothing. A waiting value, a person-approved legacy grant
// of the same key, and an automatic companion (AUTO_TOKEN) of a legacy judged grant — even though
// grantAuthority stamps the request's judge actor on every key — still pause on a tag refusal and
// release again once the key is served.
func TestALegacyJudgedGrantWhoseKeyTheLoadRefusesForATagEndsForGood(t *testing.T) {
	t.Parallel()
	const (
		adminErr        = "grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (admin-tier)"
		unknownProxyErr = `grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (proxy-kind-unknown: the proxy tag names "other", which is no kind of the profiles file)`
	)
	for _, c := range []struct {
		name          string
		names         []string
		person, reuse bool
		change        memory.Secret
		restore       memory.Secret
		wantErr       string
		wantPaused    string
	}{
		{
			name:    "judged-admin-tag/values",
			names:   []string{"DEEL_API_KEY"},
			change:  judgeAdminDeel(),
			restore: judgedDeel(),
			wantErr: adminErr,
		},
		{
			name:    "judged-admin-tag/reuse",
			names:   []string{"DEEL_API_KEY"},
			reuse:   true,
			change:  judgeAdminDeel(),
			restore: judgedDeel(),
			wantErr: adminErr,
		},
		{
			name:    "judged-unknown-proxy-kind/values",
			names:   []string{"DEEL_API_KEY"},
			change:  unknownProxyDeel(),
			restore: judgedDeel(),
			wantErr: unknownProxyErr,
		},
		{
			name:       "judged-waiting-for-its-value",
			names:      []string{"DEEL_API_KEY"},
			change:     waitingDeel(),
			restore:    judgedDeel(),
			wantPaused: "DEEL_API_KEY is no longer an agent secret",
		},
		{
			name:       "person-decided-admin-tag",
			names:      []string{"DEEL_API_KEY"},
			person:     true,
			change:     judgeAdminDeel(),
			restore:    judgedDeel(),
			wantPaused: "DEEL_API_KEY is no longer an agent secret",
		},
		{
			name:       "automatic-companion-admin-tag/values",
			names:      []string{"AUTO_TOKEN", "DEEL_API_KEY"},
			change:     adminAutoToken(),
			restore:    legacyAutoToken(),
			wantPaused: "AUTO_TOKEN is no longer an agent secret",
		},
		{
			name:    "automatic-companion-admin-tag/reuse",
			names:   []string{"AUTO_TOKEN", "DEEL_API_KEY"},
			reuse:   true,
			change:  adminAutoToken(),
			restore: legacyAutoToken(),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newScopedFixture(t)
			grant := legacyTestGrant(t, m, enr, key, c.person, c.names...)
			release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
			if err != nil {
				t.Fatalf("Values before %s = %+v, %v; want released", c.name, release, err)
			}
			for _, n := range c.names {
				if releasedValue(release, n) == "" {
					t.Fatalf("Values before %s left %s empty: %+v", c.name, n, release)
				}
			}
			retag(t, m, c.change)
			ends := c.wantErr != ""
			if c.reuse {
				e, err := m.enrollment(t.Context(), enr)
				if err != nil {
					t.Fatal(err)
				}
				if _, ok, err := m.reuseLiveGrant(t.Context(), e, c.names, new(600), true, m.Policy.Get(), record.Target{}, projectFacts{}, nil); err != nil || ok {
					t.Fatalf("reuse after %s = %v, %v; want no grant reused", c.name, ok, err)
				}
			} else {
				release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
				if ends {
					if !errors.Is(err, ErrGrantNotLive) || err.Error() != c.wantErr || release.Values != nil {
						t.Fatalf("Values after %s = %+v, %v; want ErrGrantNotLive with exact text %q", c.name, release, err, c.wantErr)
					}
				} else if !errors.Is(err, ErrGrantNotLive) || !strings.Contains(err.Error(), c.wantPaused) || release.Values != nil {
					t.Fatalf("Values after %s = %+v, %v; want the grant paused with %q", c.name, release, err, c.wantPaused)
				}
			}
			wantBy, wantAudits := "", 0
			if ends {
				wantBy, wantAudits = GrantEndedActor, 1
			}
			if by, audits := endedForGood(t, m, grant); by != wantBy || audits != wantAudits {
				t.Fatalf("after %s the grant is revoked by %q with %d grant.revoked rows; want %q and %d", c.name, by, audits, wantBy, wantAudits)
			}
			if ends {
				var audited string
				if err := m.Store.Pool.QueryRow(t.Context(), `select detail->>'reason' from audit where kind='grant.revoked' and grant_id=$1 and actor=$2`, grant, GrantEndedActor).Scan(&audited); err != nil {
					t.Fatal(err)
				}
				if audited != c.wantErr {
					t.Fatalf("grant.revoked audit reason after %s = %q; want %q", c.name, audited, c.wantErr)
				}
			}
			retag(t, m, c.restore)
			release, err = m.Values(t.Context(), grant, enr, ReleaseCall{})
			if !ends {
				if err != nil {
					t.Fatalf("Values once served again = %+v, %v; want the paused grant released", release, err)
				}
				for _, n := range c.names {
					if releasedValue(release, n) == "" {
						t.Fatalf("Values once served again left %s empty: %+v", n, release)
					}
				}
				return
			}
			if !errors.Is(err, ErrGrantNotLive) || releasedValue(release, "DEEL_API_KEY") != "" {
				t.Fatalf("Values once the tag is off = %+v, %v; want the grant to stay ended", release, err)
			}
			if by, audits := endedForGood(t, m, grant); by != GrantEndedActor || audits != 1 {
				t.Fatalf("after the tag came off the grant is revoked by %q with %d grant.revoked rows; want %s and 1", by, audits, GrantEndedActor)
			}
		})
	}
}

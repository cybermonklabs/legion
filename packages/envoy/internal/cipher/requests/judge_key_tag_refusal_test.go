package requests

import (
	"crypto/ecdsa"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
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
// grantAuthority stamps the request's judge actor on every key — pause on a tag refusal instead
// and release again once the key is served.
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
			releasesEach(t, m, enr, grant, c.names)
			retag(t, m, c.change)
			ends := c.wantErr != ""
			if c.reuse {
				if _, ok := reuseOf(t, m, enr, c.names); ok {
					t.Fatalf("reuse after %s reused the grant; want no grant reused", c.name)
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
				if audited := endedReason(t, m, grant); audited != c.wantErr {
					t.Fatalf("grant.revoked audit reason after %s = %q; want %q", c.name, audited, c.wantErr)
				}
			}
			retag(t, m, c.restore)
			if !ends {
				releasesEach(t, m, enr, grant, c.names)
				return
			}
			release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
			if !errors.Is(err, ErrGrantNotLive) || releasedValue(release, "DEEL_API_KEY") != "" {
				t.Fatalf("Values once the tag is off = %+v, %v; want the grant to stay ended", release, err)
			}
			if by, audits := endedForGood(t, m, grant); by != GrantEndedActor || audits != 1 {
				t.Fatalf("after the tag came off the grant is revoked by %q with %d grant.revoked rows; want %s and 1", by, audits, GrantEndedActor)
			}
		})
	}
}

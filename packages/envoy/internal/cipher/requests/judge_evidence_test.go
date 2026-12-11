package requests

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// rotateBeforeRead changes the stored value after the policy's listing, but before the read
// answers it. The release must record the version from that read, not the listing's version.
type rotateBeforeRead struct {
	secretstore.Store
	source string
	rotate func()
}

func (r *rotateBeforeRead) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (secretstore.Value, error) {
	if r.rotate != nil && source == r.source {
		r.rotate()
		r.rotate = nil
	}
	return r.Store.Read(ctx, source, opts)
}

func TestGrantUsedNamesTheIncarnation(t *testing.T) {
	t.Parallel()
	t.Run("an airlock release names the releasing process", func(t *testing.T) {
		m, enr, key, _ := newPlaceholderFixture(t, bound(rule("DEEL_API_KEY", "example")))
		rollProfiles(t, m, policytest.KindsFile(`{"name":"DEEL_API_KEY","proxy":"example","target":"github-repository"}`))
		policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 900, "")
		m.JudgeRemote = true
		m.Incarnation = "12345678-1234-4234-8234-123456789abc"
		capture := captureRecords(m)
		req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "ACME-1353 wants it", "DEEL_API_KEY"), "")
		if err != nil || req.RecordID == nil {
			t.Fatalf("Create = %+v, %v; want a judged request", req, err)
		}
		dec, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, audit.Judged{Verdict: "grant"}, m.scopeForDecision(t.Context(), *req.RecordID))
		if err != nil || dec.GrantID == "" {
			t.Fatalf("ApplyJudgeDecision = %+v, %v; want a grant", dec, err)
		}
		if _, _, err := m.AirlockValues(t.Context(), dec.GrantID); err != nil {
			t.Fatal(err)
		}
		details := grantUsedDetails(t, m, dec.GrantID)
		if len(details) != 1 || details[0]["incarnation"] != m.Incarnation {
			t.Fatalf("grant.used = %v; want one release naming incarnation %s", details, m.Incarnation)
		}
		if lines := releasedRecords(t, capture); len(lines) != 1 || lines[0]["incarnation"] != m.Incarnation {
			t.Fatalf("release lines = %v; want the releasing process's incarnation", lines)
		}
		if _, held := details[0]["values"]; held {
			t.Fatalf("an airlock release records a value delivered to the session: %v", details[0])
		}
	})
	for _, rotating := range []bool{false, true} {
		name := "a session release records the read version"
		if rotating {
			name = "a rotation after listing records version 2"
		}
		t.Run(name, func(t *testing.T) {
			m, enr, key, _ := newPlaceholderFixture(t, bound())
			m.Incarnation = "12345678-1234-4234-8234-123456789abc"
			capture := captureRecords(m)
			stored := fixtureStore(m)
			secret := policytest.Secret("ROTATING_TOKEN", fixtureOperator, policy.TierAgent, "first-value")
			retag(t, m, secret, policytest.Secret("ALPHA_TOKEN", fixtureOperator, policy.TierAgent, "alpha-value"))
			alphaVersion := listedValueVersion(t, m, "ALPHA_TOKEN")
			_, grantID := grantOf(t, m, enr, key, "read the values", "ROTATING_TOKEN", "ALPHA_TOKEN")
			first, err := stored.Describe(t.Context(), secret.Name, secretstore.ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			want := secret.Value
			if rotating {
				secret.Value = "second-value"
				want = secret.Value
				m.Secrets = &rotateBeforeRead{Store: stored, source: first.Source, rotate: func() { stored.Put(secret) }}
			}
			release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
			if err != nil || release.Values["ROTATING_TOKEN"] != want {
				t.Fatalf("Values = %+v, %v; want the current value", release, err)
			}
			current, err := stored.Read(t.Context(), first.Source, secretstore.ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if rotating && current.Version == first.Version {
				t.Fatal("the fixture did not rotate its value version")
			}
			details := grantUsedDetails(t, m, grantID)
			wantValues := []any{
				map[string]any{"name": "ALPHA_TOKEN", "value_version": alphaVersion},
				map[string]any{"name": "ROTATING_TOKEN", "value_version": current.Version},
			}
			if len(details) != 1 || !reflect.DeepEqual(details[0]["values"], wantValues) {
				t.Fatalf("grant.used values = %v; want %v (listing version %s)", details, wantValues, first.Version)
			}
			if _, held := details[0]["incarnation"]; held {
				t.Fatalf("a session release names an airlock incarnation: %v", details[0])
			}
			wantLogged := []audit.ReleasedValue{
				{Name: "ALPHA_TOKEN", ValueVersion: alphaVersion},
				{Name: "ROTATING_TOKEN", ValueVersion: current.Version},
			}
			lines := releasedRecords(t, capture)
			if len(lines) != 1 || !reflect.DeepEqual(lines[0]["values"], wantLogged) {
				t.Fatalf("release lines = %v; want sorted versions %v", lines, wantLogged)
			}
			if _, held := lines[0]["incarnation"]; held {
				t.Fatalf("a session's release line names an airlock incarnation: %v", lines[0])
			}
		})
	}
}

package requests

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// retagDuringRead is a secretstore.Reader that runs during once, after Values has checked its policy
// and before the store read it wraps answers, then reads the store as it stands after during.
type retagDuringRead struct {
	secretstore.Reader
	once   *sync.Once
	during func(ctx context.Context) error
	err    *error
}

func (r retagDuringRead) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	r.once.Do(func() { *r.err = r.during(ctx) })
	return r.Reader.Read(ctx, source, secretstore.ReadOptions{})
}

// TestAPlainGrantRacingATypeRetagNeverReleasesWhatTheTypeStores: a grant made while its secret was
// plain releases the secret's stored value. When a retag to a type is reread while a release is
// reading the store, and the type's long-lived credential is stored once the broker serves the
// type, that release returns nothing the store holds: its values are discarded and the grant ends
// for good, as a type change found before the read ends it. Each route to a grant is held to it: a
// grant made at once, the same grant a later request reuses, and one a person approved. The
// reread commits a revision, so the release's fence finds the head moved and takes its catch-up
// load, which reads the credential stored after the reread: a value the type's decoder reads,
// carrying the canary, so the type stays served throughout and the race is the type change's.
func TestAPlainGrantRacingATypeRetagNeverReleasesWhatTheTypeStores(t *testing.T) {
	t.Parallel()
	const canary = "refresh-token-canary-9f3c"
	for _, route := range []string{"automatic", "reused", "approved"} {
		t.Run(route, func(t *testing.T) {
			machine, enrollmentID, key, approver := newFixture(t)
			tier := policy.TierAgent
			if route == "approved" {
				tier = policy.TierHuman
			}
			// The stored value is one the google-login decoder reads, so the retag below is
			// served as that type at once: the policy refuses a type secret whose value it cannot
			// decode (policy.ReasonValueMalformed), and the race needs it served.
			ordinary := policytest.TypeValue(policy.TypeGoogleLogin)
			retag(t, machine, policytest.Secret("RACED_LOGIN", fixtureOperator, tier, ordinary))
			var login map[string]string
			if err := json.Unmarshal([]byte(ordinary), &login); err != nil {
				t.Fatalf("decode the google-login fixture value: %v", err)
			}
			login["refresh_token"] = canary
			stored, err := json.Marshal(login)
			if err != nil {
				t.Fatal(err)
			}
			minted := 0
			machine.Minters = map[string]TypeMinter{
				policy.TypeGoogleLogin: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
					minted++
					return secrets.Minted{Value: "access-token"}, nil
				}},
			}
			request, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), signRequest(t, machine, key, "read", "RACED_LOGIN"), "")
			if err != nil {
				t.Fatalf("Create = %v", err)
			}
			var grantID string
			switch route {
			case "automatic":
				if request.GrantID == nil {
					t.Fatalf("Create = %+v; want an automatic grant", request)
				}
				grantID = *request.GrantID
			case "reused":
				reused, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), signRequest(t, machine, key, "read again", "RACED_LOGIN"), "")
				if err != nil || reused.GrantID == nil || request.GrantID == nil || *reused.GrantID != *request.GrantID {
					t.Fatalf("second Create = %+v, %v; want the first request's grant reused", reused, err)
				}
				grantID = *reused.GrantID
			case "approved":
				if request.RecordID == nil {
					t.Fatalf("Create = %+v; want a pending request", request)
				}
				decision, err := machine.ApplyDecision(t.Context(), *request.RecordID, true, approver)
				if err != nil || decision.GrantID == "" {
					t.Fatalf("ApplyDecision = %+v, %v", decision, err)
				}
				grantID = decision.GrantID
			}
			store := fixtureStore(machine)
			var duringErr error
			machine.Secrets = retagDuringRead{Reader: machine.Secrets, once: &sync.Once{}, err: &duringErr, during: func(ctx context.Context) error {
				store.Put(policytest.TypeSecret("RACED_LOGIN", fixtureOperator, tier, policy.TypeGoogleLogin, ordinary))
				if err := machine.Policy.Refresh(ctx); err != nil {
					return err
				}
				store.Put(policytest.TypeSecret("RACED_LOGIN", fixtureOperator, tier, policy.TypeGoogleLogin, string(stored)))
				return nil
			}}
			release, err := machine.Values(t.Context(), grantID, enrollmentID, ReleaseCall{})
			if duringErr != nil {
				t.Fatalf("the retag during the read: %v", duringErr)
			}
			if _, served := machine.Policy.Get().Secrets["RACED_LOGIN"]; !served {
				t.Fatal("the retag during the read left RACED_LOGIN unserved; the race never ran")
			}
			for _, value := range release.Values {
				if strings.Contains(value, canary) {
					t.Fatal("Values released the credential the secret stores once it has a type")
				}
			}
			if err != nil && strings.Contains(err.Error(), canary) {
				t.Fatal("Values' error holds the credential the secret stores once it has a type")
			}
			if !errors.Is(err, ErrGrantNotLive) || release.Values != nil || minted != 0 {
				t.Fatalf("Values across a retag to a type = %d values, %v after %d mints; want ErrGrantNotLive and none", len(release.Values), err, minted)
			}
			if by, audits := endedForGood(t, machine, grantID); by != GrantEndedActor || audits != 1 {
				t.Fatalf("grant revoked_by %q with %d grant.revoked rows by it; want %s and 1", by, audits, GrantEndedActor)
			}
		})
	}
}

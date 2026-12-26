package requests

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// Controls: use the request's session label, accept a VM with no signed actor,
// or treat a person's sign-in as the fleet for all other secret types.
func TestGoogleSessionCreateAndRelease(t *testing.T) {
	for _, row := range []struct{ kind, runtime, subject string }{
		{"session", "dev-box-acme-dev", "ada:Enrolled-42"},
		{"pod", "legion-acme-dev-worker", "example-service:Enrolled-42"},
	} {
		t.Run(row.kind, func(t *testing.T) {
			m, _, _, _ := newFixture(t)
			const (
				plainName  = "PLAIN_SERVICE_ONLY"
				name       = "GOOGLE_TEST_SESSION"
				version    = "projects/acme/locations/global/keyRings/sessions/cryptoKeys/oidc/cryptoKeyVersions/1"
				account    = "fleet@acme-dev.iam.gserviceaccount.com"
				podAccount = "system:serviceaccount:legion:legion-acme-dev-worker"
			)
			registry := registryOf(t, nil, []google.GoogleEntry{{Account: account, Service: fixtureService, CloudProject: "acme-dev", Instance: "example-box"}})
			m.Subjects, m.Exchange = registry, registry.Policy()
			m.ServicesByAccount[podAccount] = fixtureService
			var enrollmentID string
			var requester *ecdsa.PrivateKey
			if row.kind == "session" {
				enrollmentID, requester = insertEnrollment(t, m.Store, "session", "caller-runtime", new("ADA@Example.com"), new(fixtureService), nil)
				if _, err := m.Store.Pool.Exec(t.Context(), `update launcher_credentials set subject=$2, host=$3
					where id = (select launcher_credential_id from enrollments where id=$1)`, enrollmentID,
					google.PersonSubject("ada@example.com", account, "key"), "acme-dev/us-central1-a/example-box"); err != nil {
					t.Fatal(err)
				}
			} else {
				enrollmentID, requester = newServiceEnrollment(t, m.Store, fixtureService, podAccount, "verified-pod-uid")
			}
			if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set session_id='Enrolled-42' where id=$1`, enrollmentID); err != nil {
				t.Fatal(err)
			}
			value := strings.Replace(policytest.TypeValue("google-session"), `"fleet":["dev-box-acme-dev"]`, `"example-service":["dev-box-acme-dev","legion-acme-dev-worker"]`, 1)
			secret := policytest.TypeSecret(name, policy.OwnerShared, policy.TierAgent, "google-session", value)
			secret.Tags[policy.TagRequesters] = fixtureService
			plain := policytest.Secret(plainName, policy.OwnerShared, policy.TierAgent, "fixture-plain")
			plain.Tags[policy.TagRequesters] = fixtureService
			retag(t, m, secret, plain)
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			kms := kmssigntest.Start(t)
			kms.AddVersion(version, key)
			applied := []secrets.GoogleSessionAppliedKey{{Kid: "sessions-1", KeyVersion: version}}
			minter := secrets.GoogleSession{Signers: kms.Client(), PersonDomain: "example.com", KeyVersions: map[string]string{name: version},
				Issue: map[string]secrets.GoogleSessionIssue{
					// Pinned, so both the check before the grant and the release must ask as this enrolment.
					name:              {Enrollment: enrollmentID, Keys: applied},
					"GOOGLE_APPROVAL": {Keys: applied},
				}}
			checks := 0
			m.Minters = map[string]TypeMinter{"google-session": {
				Mint: func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
					if req.Check {
						checks++
					}
					return minter.Mint(ctx, req)
				},
				Metadata: minter.Metadata,
			}}
			principal := fixturePrincipal(t, m, enrollmentID)
			if row.kind == "session" {
				legacy, err := m.Create(t.Context(), principal, signRequestFor(t, m, requester, 300, plainName), "Caller-Supplied")
				if err != nil || legacy.State != "denied" {
					t.Fatalf("existing secret gives state %s and error %v, want denied for the person's session", legacy.State, err)
				}
				unprovedID, unprovedKey := insertEnrollment(t, m.Store, "session", "unproved-vm", new("ada@example.com"), new(fixtureService), nil)
				if _, err := m.Store.Pool.Exec(t.Context(), `update launcher_credentials set host='acme-dev/us-central1-a/example-box'
					where id = (select launcher_credential_id from enrollments where id=$1)`, unprovedID); err != nil {
					t.Fatal(err)
				}
				unproved, err := m.Create(t.Context(), fixturePrincipal(t, m, unprovedID), signRequestFor(t, m, unprovedKey, 300, name), "Caller-Supplied")
				if err != nil || unproved.State != "denied" || unproved.GrantID != nil || checks != 0 || len(kms.Asked()) != 0 {
					t.Fatalf("Create without verified VM actor returned state %s and error %v, with %d checks and %d signatures", unproved.State, err, checks, len(kms.Asked()))
				}
				otherID, otherKey := insertEnrollment(t, m.Store, "session", "other-service-vm", new("ada@example.com"), new("other-service"), nil)
				if _, err := m.Store.Pool.Exec(t.Context(), `update launcher_credentials set subject=$2, host=$3
					where id = (select launcher_credential_id from enrollments where id=$1)`, otherID,
					google.PersonSubject("ada@example.com", account, "other-key"), "acme-dev/us-central1-a/example-box"); err != nil {
					t.Fatal(err)
				}
				other, err := m.Create(t.Context(), fixturePrincipal(t, m, otherID), signRequestFor(t, m, otherKey, 300, name), "Caller-Supplied")
				if err != nil || other.State != "denied" || other.GrantID != nil || checks != 0 || len(kms.Asked()) != 0 {
					t.Fatalf("Create under a service the VM's account is not listed for returned state %s and error %v, with %d checks and %d signatures", other.State, err, checks, len(kms.Asked()))
				}
			}
			minter.KeyVersions[name] = strings.TrimSuffix(version, "1") + "2"
			mismatched, err := m.Create(t.Context(), principal, signRequestFor(t, m, requester, 300, name), "Caller-Supplied")
			if class := secrets.MintErrorClass(err); class != "binding" || mismatched.GrantID != nil || checks != 1 || len(kms.Asked()) != 0 {
				t.Fatalf("Create with wrong key version returned class %s and grant %t, with %d checks and %d signatures", class, mismatched.GrantID != nil, checks, len(kms.Asked()))
			}
			minter.KeyVersions[name] = version
			request, err := m.Create(t.Context(), principal, signRequestFor(t, m, requester, 300, name), "Caller-Supplied")
			if err != nil || request.GrantID == nil || request.State != "granted" {
				t.Fatalf("Create returned state %s and error %v, want granted", request.State, err)
			}
			if calls := len(kms.Asked()); checks != 2 || calls != 0 {
				t.Fatalf("the two Create calls made %d checks and %d signatures, want two checks and zero signatures", checks, calls)
			}
			release, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
			if err != nil {
				t.Fatal(err)
			}
			parts := strings.Split(release.Values[name], ".")
			if len(parts) != 3 || len(kms.Asked()) != 1 {
				t.Fatal("release did not return one signed assertion")
			}
			payload, err := base64.RawURLEncoding.DecodeString(parts[1])
			var claims struct {
				Subject string `json:"sub"`
				Account string `json:"account"`
				Expiry  int64  `json:"exp"`
			}
			if err != nil || json.Unmarshal(payload, &claims) != nil {
				t.Fatal("invalid assertion claims")
			}
			if release.Expires == nil || claims.Subject != row.subject || claims.Account != row.runtime || claims.Expiry != release.Expires.Unix() {
				t.Fatalf("claims = %+v, grant ends %v, want subject %s, account %s and grant expiry", claims, release.Expires, row.subject, row.runtime)
			}
			// A grant made while the secret was named releases nothing once it is not.
			named := minter.Issue[name]
			delete(minter.Issue, name)
			withdrawn, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
			if class := secrets.MintErrorClass(err); class != "issuance" || withdrawn.Values != nil || len(kms.Asked()) != 1 {
				t.Fatalf("release after the deployment stops naming the secret returned class %s and values %t, with %d total signatures", class, withdrawn.Values != nil, len(kms.Asked()))
			}
			minter.Issue[name] = named
			secret.Value = strings.Replace(value, `["dev-box-acme-dev","legion-acme-dev-worker"]`, `["dev-box-other-dev"]`, 1)
			retag(t, m, secret)
			refused, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
			if class := secrets.MintErrorClass(err); class != "refused" || refused.Values != nil || len(kms.Asked()) != 1 {
				t.Fatalf("release after the policy changes projects returned class %s and values %t, with %d total signatures", class, refused.Values != nil, len(kms.Asked()))
			}
			if row.kind == "session" {
				const approvalName = "GOOGLE_APPROVAL"
				waiting := policytest.TypeSecret(approvalName, otherPerson, policy.TierAgent, policy.TypeGoogleSession, value)
				waiting.Tags[policy.TagRequesters] = fixtureService
				retag(t, m, waiting)
				minter.KeyVersions[approvalName] = version
				pending, err := m.Create(t.Context(), principal, signRequestFor(t, m, requester, 300, approvalName), "Caller-Supplied")
				if err != nil || pending.RecordID == nil || pending.State != "pending" {
					t.Fatalf("Create with another owner returned state %s and error %v, want pending", pending.State, err)
				}
				approved, err := m.ApplyDecision(t.Context(), *pending.RecordID, true, otherPerson)
				if err != nil || approved.GrantID == "" {
					t.Fatalf("the owner's approval returned grant %q with error %v, want the verified VM's grant", approved.GrantID, err)
				}
			}
		})
	}
}

// The session row above proves a grant is denied; this names what denied it, and the positive row
// proves the same call answers the service and account of its own valid listing. Controls: drop
// `listing.Service == *e.Service`, and the negative row answers the listing's service; drop it and
// answer `*e.Service` instead, and the row answers the enrollment's. Either way it stops being the
// empty pair that leaves the policy serving this session nothing.
func TestGoogleSessionRuntimeAnswersOnlyForTheServiceItsPrincipalIsListedFor(t *testing.T) {
	t.Parallel()
	const account = "fleet@acme-dev.iam.gserviceaccount.com"
	registry := registryOf(t, nil, []google.GoogleEntry{{Account: account, Service: fixtureService, CloudProject: "acme-dev", Instance: "example-box"}})
	m := &Machine{Subjects: registry, Exchange: registry.Policy()}
	subject := google.PersonSubject("ada@example.com", account, "key")
	host := "acme-dev/us-central1-a/example-box"
	for _, row := range []struct{ name, service, wantService, wantAccount string }{
		{"the service its account is listed for", fixtureService, fixtureService, "dev-box-acme-dev"},
		{"a service its account is not listed for", "other-service", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := row.service
			e := enrollmentRow{Kind: "session", Subject: &subject, Service: &service, Host: &host}
			gotService, gotAccount := m.googleSessionRuntime(e)
			if gotService != row.wantService || gotAccount != row.wantAccount {
				t.Fatalf("googleSessionRuntime under %s = %q, %q; want %q, %q", row.service, gotService, gotAccount, row.wantService, row.wantAccount)
			}
		})
	}
}

package secrets_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

func TestGoogleSessionSelectsOneAccountForASharedService(t *testing.T) {
	minter, req, kms, _ := googleSessionFixture(t)
	req.Value = strings.Replace(req.Value, `"fleet":["dev-box-acme-dev"]`, `"fleet":["dev-box-acme-dev","dev-box-other-dev"]`, 1)
	for _, account := range []string{"dev-box-acme-dev", "dev-box-other-dev"} {
		req.Runtime = account
		got, err := minter.Mint(t.Context(), req)
		if err != nil {
			t.Fatalf("Mint for %s: %v", account, err)
		}
		_, claims, _, _ := googleSessionParts(t, got)
		if claims["account"] != account {
			t.Errorf("account = %v, want %s", claims["account"], account)
		}
	}
	req.Runtime = "dev-box-unlisted-dev"
	assertGoogleSessionRefusal(t, minter, req, kms, "refused")
}

const (
	googleSessionKey   = "projects/acme/locations/us-central1/keyRings/sessions/cryptoKeys/federation/cryptoKeyVersions/1"
	googleSessionValue = `{"kms_key_version":"` + googleSessionKey + `","issuer":"https://broker.example.com","audience":"https://iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/sessions/providers/broker","kid":"sessions-1","accounts":{"fleet":["dev-box-acme-dev"],"other-fleet":["dev-box-other-dev"],"legion-worker":["legion-acme-dev-worker"]}}`
)

func googleSessionFixture(t *testing.T) (secrets.GoogleSession, secrets.MintRequest, *kmssigntest.Server, *rsa.PublicKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	server := kmssigntest.Start(t)
	server.AddVersion(googleSessionKey, key)
	now := time.Unix(1_800_000_000, 500_000_000)
	minter := secrets.GoogleSession{
		Signers: server.Client(), Now: func() time.Time { return now },
		KeyVersions: map[string]string{"SESSION": googleSessionKey}, PersonDomain: "example.com",
		Issue: map[string]secrets.GoogleSessionIssue{"SESSION": {
			Keys: []secrets.GoogleSessionAppliedKey{{Kid: "sessions-1", KeyVersion: googleSessionKey}},
		}},
	}
	request := secrets.MintRequest{
		Name: "SESSION", Source: "SESSION", Type: "google-session", Value: googleSessionValue,
		Person: "ada@example.com", Session: "Work-1", Service: "fleet", Runtime: "dev-box-acme-dev", GrantEnd: now.Add(30 * time.Minute),
	}
	return minter, request, server, &key.PublicKey
}

func googleSessionParts(t *testing.T, result secrets.Minted) (header, claims map[string]any, input string, signature []byte) {
	t.Helper()
	parts := strings.Split(result.Value, ".")
	if len(parts) != 3 {
		t.Fatalf("JSON Web Token has %d parts, want 3", len(parts))
	}
	read := func(part string) []byte {
		t.Helper()
		decoded, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil {
			t.Fatal("invalid base64url in token")
		}
		return decoded
	}
	if json.Unmarshal(read(parts[0]), &header) != nil || json.Unmarshal(read(parts[1]), &claims) != nil {
		t.Fatal("invalid header or claims JSON")
	}
	return header, claims, parts[0] + "." + parts[1], read(parts[2])
}

// Control: sign with another version or omit a claim expected by the federation provider.
func TestGoogleSessionSignsExactClaims(t *testing.T) {
	minter, request, kms, key := googleSessionFixture(t)
	for _, row := range []struct{ name, person, service, runtime, subject string }{
		{"person on a VM", "ada@example.com", "fleet", "dev-box-acme-dev", "ada:Work-1"},
		{"service in a pod", "", "legion-worker", "legion-acme-dev-worker", "legion-worker:Work-1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			request.Person, request.Service, request.Runtime = row.person, row.service, row.runtime
			result, err := minter.Mint(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			header, claims, input, signature := googleSessionParts(t, result)
			digest := sha256.Sum256([]byte(input))
			if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
				t.Fatal(err)
			}
			if want := (map[string]any{"alg": "RS256", "kid": "sessions-1"}); !maps.Equal(header, want) {
				t.Errorf("header = %v, want %v", header, want)
			}
			want := map[string]any{
				"iss": "https://broker.example.com", "aud": "https://iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/sessions/providers/broker",
				"sub": row.subject, "iat": float64(1_800_000_000), "exp": float64(1_800_001_800), "account": row.runtime,
			}
			if !maps.Equal(claims, want) {
				t.Errorf("claims = %v, want %v", claims, want)
			}
		})
	}
	if asked := kms.Asked(); len(asked) != 2 || asked[0] != googleSessionKey || asked[1] != googleSessionKey {
		t.Errorf("KMS signatures = %v, want one for each session with the bound version", asked)
	}
}

// Control: add a second to exp. Each row needs the exact earlier bound.
func TestGoogleSessionExpiresAtEarlierBound(t *testing.T) {
	minter, request, _, _ := googleSessionFixture(t)
	for _, row := range []struct {
		name           string
		grantEnd, want int64
	}{
		{"grant ends first", 1_800_000_073, 1_800_000_073},
		{"hour ends first", 1_800_007_200, 1_800_003_600},
	} {
		t.Run(row.name, func(t *testing.T) {
			request.GrantEnd = time.Unix(row.grantEnd, 999_999_999)
			got, err := minter.Mint(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			_, claims, _, _ := googleSessionParts(t, got)
			if exp := claims["exp"]; exp != float64(row.want) || !got.Expires.Equal(time.Unix(row.want, 0)) {
				t.Fatalf("exp = %v, release expiry = %d, want both %d", exp, got.Expires.Unix(), row.want)
			}
		})
	}
}

// Control: accept a person of any domain, or drop the domain comparison. The owner is the local
// part alone, so a person outside the broker's sign-in domain would otherwise assert the subject
// of the person of that local part inside it.
func TestGoogleSessionRefusesAPersonOutsideTheSignInDomain(t *testing.T) {
	minter, request, kms, _ := googleSessionFixture(t)
	for _, person := range []string{"ada@other.example", "ada@EXAMPLE.COM", "ada@sub.example.com", "ada"} {
		t.Run(person, func(t *testing.T) {
			request.Person = person
			assertGoogleSessionRefusal(t, minter, request, kms, "refused")
		})
	}
	request.Person = "ada@example.com"
	if _, err := minter.Mint(t.Context(), request); err != nil {
		t.Fatalf("a person inside the sign-in domain: %v", err)
	}
}

// Controls: drop the expiry bound, and a grant that has ended signs. Drop the check for a grant
// with no end, and that grant is still refused, but as one with no time left.
func TestGoogleSessionRefusesAGrantWithNoTimeLeft(t *testing.T) {
	minter, request, kms, _ := googleSessionFixture(t)
	now := time.Unix(1_800_000_000, 500_000_000)
	for _, row := range []struct {
		name, want string
		grantEnd   time.Time
	}{
		{"no end", "names no end", time.Time{}},
		{"ended", "no time left", now.Add(-time.Minute)},
		{"ends this second", "no time left", time.Unix(now.Unix(), 0)},
	} {
		t.Run(row.name, func(t *testing.T) {
			request.GrantEnd = row.grantEnd
			before := len(kms.Asked())
			result, err := minter.Mint(t.Context(), request)
			if result.Value != "" || secrets.MintErrorClass(err) != "refused" || len(kms.Asked()) != before {
				t.Fatalf("mint returned token %t, class %s (%v) and %d signatures; want no token, class refused and none", result.Value != "", secrets.MintErrorClass(err), err, len(kms.Asked())-before)
			}
			if !strings.Contains(err.Error(), row.want) {
				t.Fatalf("refusal %q does not say %q, so it misstates why the grant cannot sign", err, row.want)
			}
		})
	}
	request.GrantEnd = now.Add(time.Second)
	if _, err := minter.Mint(t.Context(), request); err != nil {
		t.Fatalf("a grant with a second left: %v", err)
	}
}

// Control: wrap the signer's failure as an App's JSON Web Token again. The encoder is shared with
// the GitHub App minters, and no App signs a Google session assertion, so this refusal must say
// which credential failed to sign.
func TestGoogleSessionNamesItsOwnCredentialWhenCloudKMSRefuses(t *testing.T) {
	minter, request, kms, _ := googleSessionFixture(t)
	kms.Refuse(codes.PermissionDenied)
	result, err := minter.Mint(t.Context(), request)
	if result.Value != "" || err == nil {
		t.Fatalf("mint returned token %t and error %v; want no token and the refusal", result.Value != "", err)
	}
	if strings.Contains(err.Error(), "app JWT") || !strings.Contains(err.Error(), "Google session JWT with Cloud KMS") {
		t.Fatalf("refusal %q; want it to name the Google session assertion and no App's token", err)
	}
}

// Control: accept an empty session as part of the subject.
func TestGoogleSessionRequiresAnEnrolledSession(t *testing.T) {
	minter, request, kms, _ := googleSessionFixture(t)
	request.Session = ""
	assertGoogleSessionRefusal(t, minter, request, kms, "refused")
}

// Control: accept 128 bytes, or permit a colon in either component.
func TestGoogleSessionSubjectBoundary(t *testing.T) {
	minter, request, kms, _ := googleSessionFixture(t)
	request.Session = strings.Repeat("S", 123) // 3 owner bytes, 1 separator, 123 session bytes.
	if _, err := minter.Mint(t.Context(), request); err != nil {
		t.Fatalf("127-byte subject: %v", err)
	}
	for _, row := range []struct{ name, person, session string }{
		{"128 bytes", "ada@example.com", strings.Repeat("S", 124)},
		{"colon in owner", "ada:lee@example.com", "Session-1"},
		{"colon in session", "ada@example.com", "S:ession"},
		{"Unicode in owner", "adá@example.com", "Session-1"},
		{"underscore in session", "ada@example.com", "Session_1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			request.Person, request.Session = row.person, row.session
			assertGoogleSessionRefusal(t, minter, request, kms, "refused")
		})
	}
}

// Control: use the stored version despite a different deployment binding.
func TestGoogleSessionRequiresTheBoundKey(t *testing.T) {
	minter, request, kms, _ := googleSessionFixture(t)
	t.Run("missing binding", func(t *testing.T) {
		unbound := minter
		unbound.KeyVersions = nil
		assertGoogleSessionRefusal(t, unbound, request, kms, "binding")
	})
	t.Run("mismatched binding", func(t *testing.T) {
		minter.KeyVersions["SESSION"] = strings.TrimSuffix(googleSessionKey, "1") + "2"
		assertGoogleSessionRefusal(t, minter, request, kms, "binding")
	})
}

// Control: sign for the stored policy's account even when the runtime proved another project.
func TestGoogleSessionRequiresTheVerifiedRuntimeAccount(t *testing.T) {
	minter, request, kms, _ := googleSessionFixture(t)
	for _, row := range []struct{ name, service, runtime string }{
		{"no policy account", "unknown-fleet", "dev-box-acme-dev"},
		{"another VM project", "other-fleet", "dev-box-acme-dev"},
		{"another pod project", "legion-worker", "legion-other-dev-worker"},
		{"no verified runtime", "fleet", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			request.Service, request.Runtime = row.service, row.runtime
			assertGoogleSessionRefusal(t, minter, request, kms, "refused")
		})
	}
}

func assertGoogleSessionRefusal(t *testing.T, minter secrets.GoogleSession, request secrets.MintRequest, kms *kmssigntest.Server, want string) {
	t.Helper()
	before := len(kms.Asked())
	result, err := minter.Mint(t.Context(), request)
	if got := secrets.MintErrorClass(err); result.Value != "" || got != want {
		t.Errorf("mint returned token %t and class %s (%v), want no token and class %s", result.Value != "", got, err, want)
	}
	if calls := len(kms.Asked()) - before; calls != 0 {
		t.Errorf("AsymmetricSign calls = %d, want 0", calls)
	}
}

// Control: a check that tries to serve the request would refuse the absent session or sign;
// a check that skips value validation would accept the malformed value.
func TestGoogleSessionCreateCheckOnlyValidates(t *testing.T) {
	minter, request, kms, _ := googleSessionFixture(t)
	check := secrets.MintRequest{Name: "SESSION", Source: "SESSION", Type: "google-session", Value: request.Value, Check: true}
	got, err := minter.Mint(t.Context(), check)
	if err != nil || got.Value != "" || !got.Expires.IsZero() {
		t.Fatalf("check returned token %t and expiry %v, err %v, want an empty successful result", got.Value != "", got.Expires, err)
	}
	check.Value = `{"kid":"sessions-1"}`
	assertGoogleSessionRefusal(t, minter, check, kms, "stored-value")
	if calls := len(kms.Asked()); calls != 0 {
		t.Errorf("AsymmetricSign calls from Create's check = %d, want 0", calls)
	}
}

// TestGoogleSessionIssuesNothingOfASecretTheDeploymentDoesNotName is the default-off state: a
// stored google-session secret signs for nobody until a reviewed change names it in
// BROKER_GOOGLE_SESSION_ISSUE, whatever the policy, the enrolment and the stored value allow. The
// check a request makes before a grant exists meets the same gate, so no grant is made whose
// release would then refuse.
//
// Each row says which guard refused it, because the two answer one class: with the entry's own
// check gone, a secret with no entry has no applied keys either and is refused for that instead,
// which tells an operator to look at keys where nothing was ever enabled. Controls: drop the
// !issuing case, and the first two rows name the wrong reason; drop the applied-key check, and the
// last two mint.
func TestGoogleSessionIssuesNothingOfASecretTheDeploymentDoesNotName(t *testing.T) {
	minter, request, kms, _ := googleSessionFixture(t)
	check := request
	check.Check = true
	const (
		unnamed = "is not named by BROKER_GOOGLE_SESSION_ISSUE"
		unheld  = "the applied verification keys do not hold"
	)
	for _, row := range []struct {
		name  string
		issue map[string]secrets.GoogleSessionIssue
		says  string
	}{
		{"no secret named at all", nil, unnamed},
		{"another secret named", map[string]secrets.GoogleSessionIssue{"OTHER": {
			Keys: []secrets.GoogleSessionAppliedKey{{Kid: "sessions-1", KeyVersion: googleSessionKey}},
		}}, unnamed},
		{"named with the applied keys of another key version", map[string]secrets.GoogleSessionIssue{"SESSION": {
			Keys: []secrets.GoogleSessionAppliedKey{{Kid: "sessions-1", KeyVersion: strings.TrimSuffix(googleSessionKey, "1") + "2"}},
		}}, unheld},
		{"named with the applied keys of another key id", map[string]secrets.GoogleSessionIssue{"SESSION": {
			Keys: []secrets.GoogleSessionAppliedKey{{Kid: "sessions-2", KeyVersion: googleSessionKey}},
		}}, unheld},
	} {
		t.Run(row.name, func(t *testing.T) {
			gated := minter
			gated.Issue = row.issue
			for _, asked := range []secrets.MintRequest{request, check} {
				assertGoogleSessionRefusal(t, gated, asked, kms, "issuance")
				if _, err := gated.Mint(t.Context(), asked); err == nil || !strings.Contains(err.Error(), row.says) {
					t.Errorf("refusal (check %t) = %v; want one saying %q", asked.Check, err, row.says)
				}
			}
		})
	}
}

// TestGoogleSessionIssuesToTheOneEnrolmentItsFirstExchangeIsCheckedUnder: an entry that names an
// enrolment issues to that one while its first exchange is checked, and to no other. The check a
// request makes must ask as the enrolment that asked, or it would pass what the release refuses.
// Control: drop the Enrollment comparison in prepare, and both refused rows mint.
func TestGoogleSessionIssuesToTheOneEnrolmentItsFirstExchangeIsCheckedUnder(t *testing.T) {
	minter, request, kms, _ := googleSessionFixture(t)
	minter.Issue = map[string]secrets.GoogleSessionIssue{"SESSION": {
		Enrollment: "enrolment-a",
		Keys:       []secrets.GoogleSessionAppliedKey{{Kid: "sessions-1", KeyVersion: googleSessionKey}},
	}}
	request.Enrollment = "enrolment-a"
	if _, err := minter.Mint(t.Context(), request); err != nil {
		t.Fatalf("the enrolment the entry names: %v", err)
	}
	for _, enrolment := range []string{"enrolment-b", ""} {
		t.Run("enrolment "+enrolment, func(t *testing.T) {
			other := request
			other.Enrollment = enrolment
			assertGoogleSessionRefusal(t, minter, other, kms, "issuance")
		})
	}
}

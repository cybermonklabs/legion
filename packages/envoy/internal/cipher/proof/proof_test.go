package proof

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

func fixture(t *testing.T) (*Verifier, string, string) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	tp, err := Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	v := &Verifier{
		Skew: time.Minute,
		Lookup: func(_ context.Context, id string) (Enrollment, bool, error) {
			if id == "enr-1" {
				return Enrollment{Thumbprint: tp, Kind: "session", Session: "ses-1"}, true, nil
			}
			return Enrollment{}, false, nil
		},
		Replay: func(_ context.Context, jti string, _ time.Time) (bool, error) {
			if seen[jti] {
				return false, nil
			}
			seen[jti] = true
			return true, nil
		},
	}
	now := time.Now()
	compact, err := Sign(key, "enr-1", "POST", "https://secrets.test/v1/requests", now)
	if err != nil {
		t.Fatal(err)
	}
	return v, compact, tp
}

func TestValidProofPasses(t *testing.T) {
	v, compact, tp := fixture(t)
	sub, err := v.Verify(context.Background(), compact, "POST", "https://secrets.test/v1/requests", time.Now())
	if err != nil || sub.EnrollmentID != "enr-1" || sub.LauncherID != "" {
		t.Fatalf("expected Subject{EnrollmentID: enr-1}, got %+v %v", sub, err)
	}
	if sub.Enrollment.Thumbprint != tp || sub.Enrollment.Kind != "session" || sub.Enrollment.Session != "ses-1" {
		t.Fatalf("the subject carries the enrollment %+v, want the row Lookup read: thumbprint %s, kind session, session ses-1", sub.Enrollment, tp)
	}
}

func TestReplayedJtiFails(t *testing.T) {
	v, compact, _ := fixture(t)
	ctx := context.Background()
	if _, err := v.Verify(ctx, compact, "POST", "https://secrets.test/v1/requests", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(ctx, compact, "POST", "https://secrets.test/v1/requests", time.Now()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("replay must fail with ErrInvalid, got %v", err)
	}
}

func TestWrongURLFails(t *testing.T) {
	v, compact, _ := fixture(t)
	if _, err := v.Verify(context.Background(), compact, "POST", "https://secrets.test/v1/grants/x/values", time.Now()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("htu mismatch must fail, got %v", err)
	}
}

func TestOtherKeyForSameEnrollmentFails(t *testing.T) {
	v, _, _ := fixture(t)
	other, _ := NewKey()
	compact, _ := Sign(other, "enr-1", "POST", "https://secrets.test/v1/requests", time.Now())
	if _, err := v.Verify(context.Background(), compact, "POST", "https://secrets.test/v1/requests", time.Now()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("thumbprint mismatch must fail, got %v", err)
	}
}

func TestSkewedProofFails(t *testing.T) {
	v, compact, _ := fixture(t)
	if _, err := v.Verify(context.Background(), compact, "POST", "https://secrets.test/v1/requests", time.Now().Add(5*time.Minute)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("iat outside skew must fail, got %v", err)
	}
}

func TestAStaleOrReplayedProofIsItsOwnKindOfInvalid(t *testing.T) {
	ctx := context.Background()
	const url = "https://secrets.test/v1/requests"
	v, compact, _ := fixture(t)
	if _, err := v.Verify(ctx, compact, "POST", url, time.Now().Add(5*time.Minute)); !errors.Is(err, ErrStale) || errors.Is(err, ErrReplayed) ||
		!errors.Is(err, ErrInvalid) || err.Error() != "proof invalid: iat outside 1m0s" {
		t.Fatalf("a proof outside the skew = %v, want ErrStale, which is ErrInvalid and prints as before", err)
	}
	if _, err := v.Verify(ctx, compact, "POST", url, time.Now()); err != nil {
		t.Fatalf("the same proof inside the skew = %v, want it accepted: the stale answer took no jti", err)
	}
	if _, err := v.Verify(ctx, compact, "POST", url, time.Now()); !errors.Is(err, ErrReplayed) || errors.Is(err, ErrStale) ||
		!errors.Is(err, ErrInvalid) || err.Error() != "proof invalid: replayed jti" {
		t.Fatalf("the proof sent again = %v, want ErrReplayed, which is ErrInvalid and prints as before", err)
	}
	other, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	forged, err := Sign(other, "enr-1", "POST", url, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, otherKey := v.Verify(ctx, forged, "POST", url, time.Now())
	fresh, err := Sign(other, "enr-1", "POST", url, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, otherURL := v.Verify(ctx, fresh, "POST", "https://secrets.test/v1/grants/x/values", time.Now())
	for name, err := range map[string]error{"another key": otherKey, "another URL": otherURL} {
		if !errors.Is(err, ErrInvalid) || errors.Is(err, ErrStale) || errors.Is(err, ErrReplayed) {
			t.Errorf("a proof of %s = %v, want ErrInvalid that is neither ErrStale nor ErrReplayed", name, err)
		}
	}
}

func TestAProofWithoutAnIssueTimeIsInvalidNotStale(t *testing.T) {
	v, _, _ := fixture(t)
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://secrets.test/v1/requests"
	for _, c := range []struct {
		name, payload string
		stale         bool
	}{
		{"no iat", `{"jti":"jti-omitted","htm":"POST","htu":"` + url + `","eid":"enr-1"}`, false},
		{"a null iat", `{"jti":"jti-null","iat":null,"htm":"POST","htu":"` + url + `","eid":"enr-1"}`, false},
		{"an iat of 0", `{"jti":"jti-zero","iat":0,"htm":"POST","htu":"` + url + `","eid":"enr-1"}`, true},
	} {
		_, err := v.Verify(context.Background(), signRawPayload(t, key, []byte(c.payload)), "POST", url, time.Now())
		switch {
		case c.stale && (!errors.Is(err, ErrStale) || !errors.Is(err, ErrInvalid)):
			t.Errorf("a proof with %s = %v, want ErrStale: it states a time outside the skew", c.name, err)
		case !c.stale && (!errors.Is(err, ErrInvalid) || errors.Is(err, ErrStale) || err.Error() != "proof invalid: iat missing"):
			t.Errorf("a proof with %s = %v, want ErrInvalid \"iat missing\" that is not ErrStale", c.name, err)
		}
	}
}

func TestUnsignedTypHeaderFails(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	tp, err := Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	v := &Verifier{
		Skew: time.Minute,
		Lookup: func(_ context.Context, id string) (Enrollment, bool, error) {
			if id == "enr-1" {
				return Enrollment{Thumbprint: tp}, true, nil
			}
			return Enrollment{}, false, nil
		},
		Replay: func(_ context.Context, _ string, _ time.Time) (bool, error) {
			return true, nil
		},
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, &jose.SignerOptions{EmbedJWK: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	payload, err := json.Marshal(claims{JTI: "no-typ-jti", IssuedAt: now.Unix(), Method: "POST", URL: "https://secrets.test/v1/requests", EnrollmentID: "enr-1"})
	if err != nil {
		t.Fatal(err)
	}
	sig, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := sig.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(compact, ".")
	if len(parts) != 3 {
		t.Fatalf("expected compact JWS with 3 parts, got %d", len(parts))
	}
	jsonSerialized, err := json.Marshal(map[string]any{
		"payload":   parts[1],
		"protected": parts[0],
		"header":    map[string]string{"typ": typeHeader},
		"signature": parts[2],
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(context.Background(), string(jsonSerialized), "POST", "https://secrets.test/v1/requests", now); err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("typ present only in the unsigned header must be rejected with ErrInvalid, got %v", err)
	}
}

func TestForgedSignatureFails(t *testing.T) {
	enrolledKey, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	tp, err := Thumbprint(&enrolledKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	v := &Verifier{
		Skew: time.Minute,
		Lookup: func(_ context.Context, id string) (Enrollment, bool, error) {
			if id == "enr-1" {
				return Enrollment{Thumbprint: tp}, true, nil
			}
			return Enrollment{}, false, nil
		},
		Replay: func(_ context.Context, _ string, _ time.Time) (bool, error) {
			return true, nil
		},
	}

	attackerKey, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: attackerKey}, &jose.SignerOptions{
		ExtraHeaders: map[jose.HeaderKey]any{jose.HeaderType: typeHeader},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	payload, err := json.Marshal(claims{JTI: "forged-jti", IssuedAt: now.Unix(), Method: "POST", URL: "https://secrets.test/v1/requests", EnrollmentID: "enr-1"})
	if err != nil {
		t.Fatal(err)
	}
	sig, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := sig.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}

	parts := strings.Split(compact, ".")
	if len(parts) != 3 {
		t.Fatalf("expected compact JWS with 3 parts, got %d", len(parts))
	}
	rawProtected, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var protected map[string]any
	if err := json.Unmarshal(rawProtected, &protected); err != nil {
		t.Fatal(err)
	}
	enrolledJWK, err := (jose.JSONWebKey{Key: &enrolledKey.PublicKey}).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	var jwkMap map[string]any
	if err := json.Unmarshal(enrolledJWK, &jwkMap); err != nil {
		t.Fatal(err)
	}
	protected["jwk"] = jwkMap
	forgedProtected, err := json.Marshal(protected)
	if err != nil {
		t.Fatal(err)
	}
	forged := base64.RawURLEncoding.EncodeToString(forgedProtected) + "." + parts[1] + "." + parts[2]

	_, err = v.Verify(context.Background(), forged, "POST", "https://secrets.test/v1/requests", now)
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "signature does not verify") {
		t.Fatalf("forged signature (embedded key not the actual signer) must be rejected with ErrInvalid saying the signature does not verify, got %v", err)
	}
}

func TestJtiRetainedForTheWholeAcceptanceWindow(t *testing.T) {
	v, compact, _ := fixture(t)
	v.Skew = 20 * time.Minute
	var retainedUntil time.Time
	v.Replay = func(_ context.Context, _ string, expires time.Time) (bool, error) {
		retainedUntil = expires
		return true, nil
	}
	now := time.Now()
	if _, err := v.Verify(context.Background(), compact, "POST", "https://secrets.test/v1/requests", now); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if lastAccepted := now.Add(v.Skew); retainedUntil.Before(lastAccepted) {
		t.Fatalf("jti retained until %s, but a replay is accepted until %s", retainedUntil, lastAccepted)
	}
}

func signRawClaims(t *testing.T, key *ecdsa.PrivateKey, c claims) string {
	t.Helper()
	payload, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return signRawPayload(t, key, payload)
}

func signRawPayload(t *testing.T, key *ecdsa.PrivateKey, payload []byte) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, &jose.SignerOptions{
		EmbedJWK:     true,
		ExtraHeaders: map[jose.HeaderKey]any{jose.HeaderType: typeHeader},
	})
	if err != nil {
		t.Fatal(err)
	}
	sig, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := sig.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return compact
}

func TestEidAndLidAreMutuallyExclusive(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	tp, err := Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	v := &Verifier{
		Skew: time.Minute,
		Lookup: func(_ context.Context, _ string) (Enrollment, bool, error) {
			return Enrollment{Thumbprint: tp}, true, nil
		},
		LookupLauncher: func(_ context.Context, _ string) (string, bool, error) { return tp, true, nil },
		Replay:         func(_ context.Context, _ string, _ time.Time) (bool, error) { return true, nil },
	}
	now := time.Now()
	base := claims{IssuedAt: now.Unix(), Method: "POST", URL: "https://secrets.test/v1/requests"}

	both := base
	both.JTI, both.EnrollmentID, both.LauncherID = "both-jti", "enr-1", "lid-1"
	if _, err := v.Verify(context.Background(), signRawClaims(t, key, both), "POST", "https://secrets.test/v1/requests", now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("both eid and lid must fail with ErrInvalid, got %v", err)
	}

	neither := base
	neither.JTI = "neither-jti"
	if _, err := v.Verify(context.Background(), signRawClaims(t, key, neither), "POST", "https://secrets.test/v1/requests", now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("neither eid nor lid must fail with ErrInvalid, got %v", err)
	}
}

func TestLauncherProofResolvesThroughLookupLauncher(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	tp, err := Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	v := &Verifier{
		Skew: time.Minute,
		Lookup: func(_ context.Context, _ string) (Enrollment, bool, error) {
			t.Fatal("Lookup must not be called for an lid proof")
			return Enrollment{}, false, nil
		},
		LookupLauncher: func(_ context.Context, id string) (string, bool, error) {
			if id == "lid-1" {
				return tp, true, nil
			}
			return "", false, nil
		},
		Replay: func(_ context.Context, jti string, _ time.Time) (bool, error) {
			if seen[jti] {
				return false, nil
			}
			seen[jti] = true
			return true, nil
		},
	}
	now := time.Now()
	compact, err := SignLauncher(key, "lid-1", "POST", "https://secrets.test/v1/requests", now)
	if err != nil {
		t.Fatal(err)
	}
	sub, err := v.Verify(context.Background(), compact, "POST", "https://secrets.test/v1/requests", time.Now())
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if sub.LauncherID != "lid-1" || sub.EnrollmentID != "" {
		t.Fatalf("subject = %+v, want LauncherID=lid-1 and empty EnrollmentID", sub)
	}

	other, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	wrongKeyCompact, err := SignLauncher(other, "lid-1", "POST", "https://secrets.test/v1/requests", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(context.Background(), wrongKeyCompact, "POST", "https://secrets.test/v1/requests", time.Now()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("proof for lid-1 signed by another key must fail, got %v", err)
	}
}

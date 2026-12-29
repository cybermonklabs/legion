package record

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
)

func signRawRequest(t *testing.T, key *ecdsa.PrivateKey, audience, members string, now time.Time) string {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	base, err := json.Marshal(requestClaims{
		Issuer: thumbprint, Audience: audience, JTI: uuid.NewString(), IssuedAt: now.Unix(), Expires: now.Unix() + int64(maxRequestLifetime.Seconds()),
		AuthorizationDetails: []AuthorizationDetail{{Type: KindLauncherCredential, Identifier: "devbox.example"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := append(base[:len(base)-1:len(base)-1], ","+members+"}"...)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, &jose.SignerOptions{
		EmbedJWK:     true,
		ExtraHeaders: map[jose.HeaderKey]any{jose.HeaderType: RequestTyp},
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

func TestTheGatesLoginHintIsTheOneTheVerifierReads(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const audience = "https://secrets.test"
	now := time.Now()
	for _, row := range []struct {
		members, want string
	}{
		{`"login_hint":"ada@example.com"`, "ada@example.com"},
		{`"LOGIN_HINT":"ada@example.com"`, "ada@example.com"},
		{`"login_hint":"x@outside.example","LOGIN_HINT":"ada@example.com"`, "ada@example.com"},
		{`"LOGIN_HINT":"x@outside.example","login_hint":"ada@example.com"`, "ada@example.com"},
		{`"login_hint":"ada@example.com","Login_Hint":"x@outside.example"`, "x@outside.example"},
		{`"login_hint":"ada@example.com","login_hint":"x@outside.example"`, "x@outside.example"},
		{`"reason":"no person named"`, ""},
	} {
		compact := signRawRequest(t, key, audience, row.members, now)
		verified, err := VerifyRequestObject(compact, audience, time.Minute, now)
		if err != nil {
			t.Fatalf("VerifyRequestObject of {%s}: %v", row.members, err)
		}
		if got := ClaimedLoginHint(compact); got != verified.LoginHint || got != row.want {
			t.Errorf("for {%s} the gate reads %q and the verifier %q, want both %q", row.members, got, verified.LoginHint, row.want)
		}
	}
	if got := ClaimedLoginHint("not.a.jws"); got != "" {
		t.Errorf("ClaimedLoginHint of no JWS = %q, want none", got)
	}
}

func TestAStoredRecordIsReadBackWhateverTextItHolds(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const audience = "https://secrets.test"
	now := time.Now()
	compact, err := Sign(key, audience, []AuthorizationDetail{{Type: KindLauncherCredential, Identifier: "devbox.example"}}, "", "ada@outside.example\t", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyRequestObject(compact, audience, time.Minute, now); !errors.Is(err, ErrRequestInvalid) {
		t.Fatalf("the object as a new request = %v, want ErrRequestInvalid", err)
	}
	stored, err := VerifyStoredRequestObject(compact, audience, "", time.Minute, now)
	if err != nil {
		t.Fatalf("the object read back as a stored record = %v, want it verified", err)
	}
	if stored.LoginHint != "ada@outside.example\t" {
		t.Fatalf("the stored record's login_hint = %q, want it as it was signed", stored.LoginHint)
	}
}

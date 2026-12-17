package ciphertest

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A Rig given WithPersonSignIn takes a person's sign-in on a machine: ada's own identity token
// from the test's fake Google, for GooglePersonAudience and of SignInDomain, traded with the
// machine's own for GoogleMachineAudience as the actor, mints a token the broker reads back as
// ada on GoogleMachineAccount, and the trade records her sign-in. A Rig without the option refuses
// the same trade.
func TestARigWithPersonSignInTakesAPersonsSignInOnAMachine(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: each Rig runs the broker on Postgres", storetest.DatabaseURLEnv)
	}
	const ada = "ada@example.com"
	google := oidctest.New(t)
	key := google.PublishKey(t, "google-key")
	trade := func(rig *Rig) (int, []byte) {
		t.Helper()
		now := time.Now()
		identity := func(claims map[string]any) string {
			claims["iss"], claims["iat"], claims["exp"] = google.URL(), now.Add(-time.Minute).Unix(), now.Add(30*time.Minute).Unix()
			return google.Mint(t, key, claims)
		}
		form := url.Values{
			"grant_type":          {cipherclient.GrantTypeTokenExchange},
			"client_id":           {oauthwire.ExchangeClientID},
			"subject_token":       {identity(map[string]any{"sub": "109ada", "aud": GooglePersonAudience, "email": ada, "email_verified": true, "hd": SignInDomain})},
			"subject_token_type":  {oauthwire.SubjectTokenTypePerson},
			"actor_token":         {identity(map[string]any{"sub": "110fleet", "aud": GoogleMachineAudience, "email": GoogleMachineAccount, "email_verified": true})},
			"actor_token_type":    {oauthwire.ActorTokenTypeMachine},
			oauthwire.FormSession: {"ada-box"},
		}
		proved := &http.Client{Transport: cipherclient.NewDPoPTransport(NewSigningKey(t), http.DefaultTransport)}
		return postForm(t, proved, rig.URL+cipherclient.TokenPath, form)
	}

	rig := NewRig(t, WithPersonSignIn(google))
	status, body := trade(rig)
	var answer exchangeAnswer
	if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("ada's sign-in on %s at a Rig with WithPersonSignIn = %d %s, want 200 and an access token", GoogleMachineAccount, status, body)
	}
	if read := rig.Introspect(t, answer.AccessToken); !read.Active || read.Person != ada || read.Machine != GoogleMachineAccount {
		t.Errorf("the broker reads the minted token back as %+v, want a live token of %s on %s", read, ada, GoogleMachineAccount)
	}
	var signIns int
	if err := rig.Store.Pool.QueryRow(testwait.Context(t), `select count(*) from person_signins where person = $1 and revoked_at is null`, ada).Scan(&signIns); err != nil || signIns != 1 {
		t.Errorf("the broker records %d live sign-ins of %s (%v), want the one the trade made", signIns, ada, err)
	}

	if status, body := trade(NewRig(t)); status == http.StatusOK {
		t.Errorf("the same sign-in at a Rig without WithPersonSignIn = %d %s, want a refusal", status, body)
	}
}

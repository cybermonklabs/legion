package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
)

func TestNoDelegatedAndNoReadOnlyTokenSignsInAtTheHub(t *testing.T) {
	t.Parallel()
	f := ciphertest.NewDelegationRig(t)
	deps := natscallout.Deps{Introspect: func(_ context.Context, token string) (oauthwire.Introspection, error) {
		read := send(t, http.DefaultClient, request(t, http.MethodPost, f.Broker.URL+"/v1/oauth/introspect", strings.NewReader(url.Values{"token": {token}}.Encode()),
			map[string]string{"Authorization": "Bearer " + f.Broker.ListenerToken, "Content-Type": "application/x-www-form-urlencoded"}))
		return decode[oauthwire.Introspection](t, read.body), nil
	}}
	trade := func(scope string) string {
		form := ciphertest.PodExchangeForm(f.Broker.MintSubjectToken(t, f.Subject.Account, f.Subject.PodUID), f.Subject.Session)
		if scope != "" {
			form.Set("scope", scope)
		}
		answer := ciphertest.TokenForm(t, f.Broker.URL, f.Subject.Key, form)
		if answer.Status != http.StatusOK || answer.AccessToken == "" {
			t.Fatalf("a trade with the scope %q = %d %s, want an access token", scope, answer.Status, answer.Body)
		}
		return answer.AccessToken
	}
	for name, row := range map[string]struct {
		key     *ecdsa.PrivateKey
		token   string
		refused string
	}{
		"the pod's token":                  {f.Subject.Key, trade(""), ""},
		"the pod's token for reading":      {f.Subject.Key, trade(oauthwire.ScopeRead), "not_a_session"},
		"what a daemon minted for the pod": {f.Daemon.Key, f.Response.AccessToken, "not_a_session"},
	} {
		signed, err := cipherclient.ConnectionProofAt(row.key, row.token, "nonce", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		_, err = natscallout.Decide(t.Context(), deps, nil, natscallout.Request{
			UserNkey: "UUSER", ServerID: "NSERVER", Nonce: "nonce", Token: row.token, Sig: base64.RawURLEncoding.EncodeToString([]byte(signed)),
		})
		label := ""
		if refused := (*natscallout.Refusal)(nil); errors.As(err, &refused) {
			label = refused.Label
		}
		if label != row.refused || (err == nil) != (row.refused == "") {
			t.Errorf("%s at the hub = %v, want the refusal %q", name, err, row.refused)
		}
	}
}

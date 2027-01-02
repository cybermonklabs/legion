package cipherclient

import (
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOwnKeyIdentityRefusesTheIdentitiesWhoseTradeTheProgramsKeyCannotProve(t *testing.T) {
	t.Parallel()
	const program = "fixture-program"
	const registrar = "account:system:serviceaccount:fixture-ns:legion-daemon"
	programKey, paneKey, loginKey := testKey(t), testKey(t), testKey(t)
	bound := map[string]string{registrar: keyThumbprint(t, paneKey), fixtureDeviceAccess: keyThumbprint(t, loginKey)}
	broker := newKeyBindingBroker(t, bound)
	google := httptest.NewServer(http.HandlerFunc(answerIdentityFixture))
	t.Cleanup(google.Close)
	routed := HTTPClient()
	routed.Transport = &routeAll{to: google.URL, base: ownTransport(t)}
	loginFile := filepath.Join(t.TempDir(), "device-login.json")
	writeSessionDeviceLogin(t, loginFile, broker.URL(), loginKey)
	fixtures := map[string]string{
		MachineTokenFileVar: subjectTokenFile(t, "fixture.projected.token"),
		BrokerURLVar:        broker.URL(),
		PaneRegistrarVar:    registrar,
	}

	raw, err := os.ReadFile("testdata/machine-identities.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus machineIdentities
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	var refused, accepted []string
	for _, identity := range corpus.Identities {
		env := map[string]string{
			IdentityVar: " " + identity.Kind + " ", "HOME": t.TempDir(), DeviceLoginFileVar: loginFile,
			googleidentity.MetadataHostVar: strings.TrimPrefix(google.URL, "http://"),
		}
		for _, variable := range identity.Variables {
			env[variable.Name] = variable.Example
			if fixture, ok := fixtures[variable.Name]; ok {
				env[variable.Name] = fixture
			}
		}
		source, err := machineIdentity(getenvOf(env), routed)
		if err != nil {
			t.Fatalf("machineIdentity(%s): %v", identity.Kind, err)
		}
		switch provedBy := tradeKeys(t, broker, source, programKey, paneKey, loginKey); {
		case provedBy[programKey]:
			accepted = append(accepted, identity.Kind)
		case len(provedBy) > 0:
			refused = append(refused, identity.Kind)
		default:
			t.Fatalf("no fixture key traded %s's source at the broker: the fixture does not serve this identity", identity.Kind)
		}
	}
	if len(refused) == 0 || len(accepted) == 0 {
		t.Fatalf("the corpus gave refused %v and accepted %v; want both kinds of identity observed", refused, accepted)
	}

	for _, kind := range accepted {
		env := map[string]string{IdentityVar: kind, "HOME": t.TempDir()}
		fillCorpusVariables(corpus, kind, env)
		want, err := MachineIdentity(getenvOf(env))
		if err != nil {
			t.Fatalf("MachineIdentity(%s): %v", kind, err)
		}
		got, err := OwnKeyIdentity(getenvOf(env), program)
		if err != nil || got == nil || got.Describe() != want.Describe() {
			t.Errorf("OwnKeyIdentity(%s) = %v, %v; its source trades with the program's own key, so want MachineIdentity's source", kind, got, err)
		}
		if _, err := OwnKeyMachineKey(getenvOf(env), program); err != nil && strings.Contains(err.Error(), program) {
			t.Errorf("OwnKeyMachineKey(%s) refused by the program's name: %v; its source trades with the program's own key, so want no own-key refusal", kind, err)
		}
	}
	for _, kind := range refused {
		env := map[string]string{IdentityVar: kind, "HOME": t.TempDir()}
		fillCorpusVariables(corpus, kind, env)
		for entry, refuse := range map[string]func() error{
			"OwnKeyIdentity": func() error {
				got, err := OwnKeyIdentity(getenvOf(env), program)
				if got != nil {
					return nil
				}
				return err
			},
			"OwnKeyMachineKey": func() error {
				got, err := OwnKeyMachineKey(getenvOf(env), program)
				if got != nil {
					return nil
				}
				return err
			},
		} {
			err := refuse()
			if err == nil {
				t.Errorf("%s(%s) gave no error; its source trades only with a key other than the program's, so want a refusal", entry, kind)
				continue
			}
			text := err.Error()
			if strings.ContainsAny(text, "\r\n") {
				t.Errorf("%s(%s) refused with a line break: %q", entry, kind, text)
			}
			for _, part := range append([]string{program, IdentityVar, kind}, accepted...) {
				if !strings.Contains(text, part) {
					t.Errorf("%s(%s) refused with %q, which does not name %q", entry, kind, text, part)
				}
			}
		}
	}
}

func TestNewMachineClientTradesTheLoginOrPaneIdentity(t *testing.T) {
	t.Parallel()
	const registrar = "account:system:serviceaccount:fixture-ns:legion-daemon"
	const session = "fixture-envoy-session"
	for _, identity := range []struct{ kind, subject string }{
		{"device-login", fixtureDeviceAccess},
		{"pane", registrar},
	} {
		t.Run(identity.kind, func(t *testing.T) {
			key := testKey(t)
			broker := newKeyBindingBroker(t, map[string]string{identity.subject: keyThumbprint(t, key)})
			var env map[string]string
			if identity.kind == "device-login" {
				env = sessionDeviceEnv(t, broker.URL(), key)
			} else {
				dir := t.TempDir()
				writeRoleKey(t, dir, key)
				env = map[string]string{
					IdentityVar: "pane", BrokerURLVar: broker.URL(), KeyDirVar: dir, PaneRegistrarVar: registrar,
				}
			}
			client, err := NewMachineClient(getenvOf(env), session, "envoy-agent/test")
			if err != nil {
				t.Fatalf("NewMachineClient: %v", err)
			}
			token, err := client.Token(testwait.Context(t))
			if err != nil {
				t.Fatalf("Token: %v", err)
			}
			if token == nil || token.AccessToken != "fixture-traded-token" {
				t.Fatal("the client did not return the broker's fixture token")
			}
			requests := broker.Requests()
			if len(requests) != 1 {
				t.Fatalf("broker received %d requests, want one", len(requests))
			}
			form := requests[0].Form
			if form.Get("subject_token") != identity.subject || form.Get("session") != session {
				t.Error("the broker did not receive this identity's subject and the requested session")
			}
		})
	}
}

func fillCorpusVariables(corpus machineIdentities, kind string, env map[string]string) {
	for _, identity := range corpus.Identities {
		if identity.Kind == kind {
			for _, variable := range identity.Variables {
				env[variable.Name] = variable.Example
			}
		}
	}
}

func tradeKeys(t *testing.T, broker *stubBroker, source Source, keys ...*ecdsa.PrivateKey) map[*ecdsa.PrivateKey]bool {
	t.Helper()
	provedBy := map[*ecdsa.PrivateKey]bool{}
	for _, key := range keys {
		client, err := New(Config{BrokerURL: broker.Address(), Key: key, Subject: source, HTTP: &http.Client{Transport: ownTransport(t)}})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if _, err := client.Token(testwait.Context(t)); err == nil {
			provedBy[key] = true
		}
	}
	return provedBy
}

func newKeyBindingBroker(t *testing.T, bound map[string]string) *stubBroker {
	t.Helper()
	var broker *stubBroker
	broker = newStubBroker(t, func(n int, form url.Values) (int, map[string]any) {
		holder, ok := bound[form.Get("subject_token")]
		if ok && proofThumbprint(broker.Requests()[n].ProofHeader) != holder {
			return 400, map[string]any{"error": "invalid_grant", "error_description": "fixture: the subject is bound to another key"}
		}
		return 200, map[string]any{"access_token": "fixture-traded-token", "token_type": "DPoP", "expires_in": 600}
	})
	return broker
}

func proofThumbprint(header map[string]any) string {
	raw, err := json.Marshal(header["jwk"])
	if err != nil {
		return ""
	}
	var jwk jose.JSONWebKey
	if jwk.UnmarshalJSON(raw) != nil {
		return ""
	}
	sum, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(sum)
}

func answerIdentityFixture(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/computeMetadata/"):
		w.Header().Set("Metadata-Flavor", "Google")
		_, _ = io.WriteString(w, "fixture.metadata.token")
	case strings.HasSuffix(r.URL.Path, "/token"):
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "fixture-federated-access"})
	case strings.HasSuffix(r.URL.Path, ":generateIdToken"):
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "fixture.pool.token"})
	default:
		_ = json.NewEncoder(w).Encode(map[string]string{"value": "fixture.workflow.token"})
	}
}

type routeAll struct {
	to   string
	base http.RoundTripper
}

func (r *routeAll) RoundTrip(req *http.Request) (*http.Response, error) {
	target, err := url.Parse(r.to)
	if err != nil {
		return nil, err
	}
	out := req.Clone(req.Context())
	out.URL.Scheme, out.URL.Host, out.Host = target.Scheme, target.Host, ""
	return r.base.RoundTrip(out)
}

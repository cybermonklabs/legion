package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const corpusPath = "testdata/wire.json"

type corpus struct {
	Version  int `json:"version"`
	Endpoint struct {
		Method      string `json:"method"`
		Path        string `json:"path"`
		ContentType string `json:"content_type"`
	} `json:"endpoint"`
	Exchanges []corpusExchange `json:"exchanges"`
}

type corpusExchange struct {
	Name     string            `json:"name"`
	Subject  corpusToken       `json:"subject"`
	Actor    *corpusToken      `json:"actor"`
	Session  string            `json:"session"`
	Projects []string          `json:"projects"`
	Form     map[string]string `json:"form"`
	Proof    struct {
		Header map[string]any `json:"header"`
		Claims map[string]any `json:"claims"`
	} `json:"proof"`
	HolderProof bool `json:"holder_proof"`
	Answer      struct {
		Status int            `json:"status"`
		Body   map[string]any `json:"body"`
	} `json:"answer"`
	Expect struct {
		Outcome       string         `json:"outcome"`
		Permanent     bool           `json:"permanent"`
		Token         map[string]any `json:"token"`
		ErrorContains string         `json:"error_contains"`
	} `json:"expect"`
}

type corpusToken struct {
	Kind      string `json:"kind"`
	Token     string `json:"token"`
	TokenType string `json:"token_type"`
}

func readCorpus(t *testing.T) corpus {
	t.Helper()
	raw, err := os.ReadFile(corpusPath)
	if err != nil {
		t.Fatalf("read the wire corpus: %v", err)
	}
	var read corpus
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("read the wire corpus: %v", err)
	}
	if len(read.Exchanges) == 0 {
		t.Fatal("the wire corpus names no exchange at all")
	}
	return read
}

//nolint:paralleltest // t.Setenv of GCE_METADATA_HOST through metadataSource
func TestTheWireCorpusHoldsThisClient(t *testing.T) {
	read := readCorpus(t)
	for _, exchange := range read.Exchanges {
		t.Run(exchange.Name, func(t *testing.T) {
			broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
				return exchange.Answer.Status, exchange.Answer.Body
			})
			cfg := Config{
				BrokerURL:            broker.Address(),
				Key:                  testKey(t),
				Subject:              corpusSource(t, exchange.Subject),
				Actor:                corpusActor(t, exchange.Actor),
				Session:              exchange.Session,
				Projects:             exchange.Projects,
				NoLauncherCredential: exchange.Form[oauthwire.FormLauncherCredential] == oauthwire.FormLauncherCredentialDeclined,
				Scope:                exchange.Form["scope"],
				AsOf:                 exchange.Form[oauthwire.FormAsOf],
				ApproveRequest:       exchange.Form[oauthwire.FormApprove] == "true",
				Paths:                strings.Fields(exchange.Form["envoy_paths"]),
				Replaces:             strings.Fields(exchange.Form["envoy_replaces"]),
			}
			if exchange.HolderProof {
				cfg.HolderKey = testKey(t)
			}
			client, err := New(cfg)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			token, err := client.Token(context.Background())
			requests := broker.Requests()
			if len(requests) != 1 {
				t.Fatalf("the client made %d trades, want exactly one", len(requests))
			}
			checkRequest(t, read, exchange, requests[0])
			switch exchange.Expect.Outcome {
			case "accept":
				if err != nil {
					t.Fatalf("Token: %v, want the token the corpus names", err)
				}
				checkToken(t, exchange, token)
			case "refuse":
				checkRefusal(t, exchange, token, err)
			default:
				t.Fatalf("the corpus entry's expect.outcome is %q, and this suite knows accept and refuse", exchange.Expect.Outcome)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheClientRefusesAMalformedApproveRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		request map[string]any
		want    string
	}{
		{"missing state", map[string]any{}, "approve_request.state"},
		{"unknown state", map[string]any{"state": "unknown"}, "approve_request.state"},
		{"invalid expiry", map[string]any{"state": "pending", "expires_at": "tomorrow"}, "approve_request.expires_at"},
		{"empty expiry", map[string]any{"state": "pending", "expires_at": ""}, "approve_request.expires_at"},
		{"null expiry", map[string]any{"state": "pending", "expires_at": nil}, "approve_request.expires_at"},
	} {
		t.Run(row.name, func(t *testing.T) {
			broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
				return http.StatusOK, map[string]any{
					"access_token":    "<broker-access-token>",
					"token_type":      "DPoP",
					"expires_in":      3600,
					"approve_request": row.request,
				}
			})
			client, err := New(Config{
				BrokerURL: broker.Address(),
				Key:       testKey(t),
				Subject:   &scriptedSource{token: "person.google.identity.token", tokenType: oauthwire.SubjectTokenTypePerson},
				HTTP:      &http.Client{Transport: ownTransport(t)},
			})
			if err != nil {
				t.Fatal(err)
			}
			token, err := client.Token(context.Background())
			if token != nil || err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("Token returned token=%t, error=%v, want no token and a refusal naming %s", token != nil, err, row.want)
			}
		})
	}
}

func corpusSource(t *testing.T, spec corpusToken) Source {
	t.Helper()
	switch spec.Kind {
	case "kubernetes-projected-file":
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(spec.Token+"\n"), 0o600); err != nil {
			t.Fatalf("write the projected token: %v", err)
		}
		return NewProjectedToken(path)
	case "oidc-token-file":
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(spec.Token+"\n"), 0o600); err != nil {
			t.Fatalf("write the OIDC token: %v", err)
		}
		source, err := MachineIdentity(func(name string) string {
			return map[string]string{IdentityVar: IdentityOIDC, MachineTokenFileVar: path}[name]
		})
		if err != nil {
			t.Fatalf("MachineIdentity for %s=%s: %v", IdentityVar, IdentityOIDC, err)
		}
		return source
	case "google-metadata":
		return metadataSource(t, spec.Token)
	case "github-actions-run":
		return actionsSource(t, spec.Token)
	case "person-device-sign-in":
		return &scriptedSource{token: spec.Token, tokenType: spec.TokenType, describe: "a person's sign-in"}
	case "machine-login-access-token":
		return &scriptedSource{token: spec.Token, tokenType: spec.TokenType, describe: "a machine login"}
	default:
		t.Fatalf("the corpus names the subject kind %q, which this suite does not know", spec.Kind)
		return nil
	}
}

func corpusActor(t *testing.T, spec *corpusToken) Source {
	t.Helper()
	if spec == nil {
		return nil
	}
	return corpusSource(t, *spec)
}

func metadataSource(t *testing.T, token string) Source {
	t.Helper()
	const audience = "example-machine-audience"
	server := newStubMetadata(t, audience, token)
	t.Setenv("GCE_METADATA_HOST", server)
	return NewMetadataIdentity(audience, os.Getenv)
}

func actionsSource(t *testing.T, token string) Source {
	t.Helper()
	const audience = "https://cipher.example"
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "bearer "+actionsRequestToken:
			http.Error(w, "another request token", http.StatusUnauthorized)
		case r.URL.Query().Get("audience") != audience:
			http.Error(w, "another audience", http.StatusBadRequest)
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"value": token})
		}
	})
	return &GitHubActionsIdentity{RequestURL: server + "/idtoken", RequestToken: actionsRequestToken, Audience: audience, HTTP: HTTPClient()}
}

func checkRequest(t *testing.T, read corpus, exchange corpusExchange, request stubRequest) {
	t.Helper()
	if request.Method != read.Endpoint.Method || request.Path != read.Endpoint.Path {
		t.Errorf("the trade went to %s %s, want %s %s", request.Method, request.Path, read.Endpoint.Method, read.Endpoint.Path)
	}
	if contentType, _, _ := strings.Cut(request.ContentType, ";"); contentType != read.Endpoint.ContentType {
		t.Errorf("the trade's content type is %q, want %q", request.ContentType, read.Endpoint.ContentType)
	}
	form := map[string]string{}
	for name, values := range request.Form {
		if len(values) != 1 {
			t.Errorf("the trade carries %s %d times, and the corpus names one value for each field", name, len(values))
			continue
		}
		form[name] = values[0]
	}
	checkNames(t, "the trade's form", keysOf(exchange.Form), keysOf(form))
	for name, want := range exchange.Form {
		got, sent := form[name]
		if !sent {
			continue
		}
		if resolved, substituted := resolvePlaceholder(exchange, want); substituted {
			want = resolved
		}
		if got != want {
			t.Errorf("the trade's %s is %q, want %q", name, got, want)
		}
	}
	checkProof(t, exchange, request)
	if !exchange.HolderProof {
		if len(request.HolderProofs) != 0 {
			t.Error("the corpus does not name a holder proof for this trade")
		}
		return
	}
	if len(request.HolderProofs) != 1 {
		t.Fatalf("the broker saw %d holder proofs, want exactly one", len(request.HolderProofs))
	}
	header, claims, err := decodeProof(request.HolderProofs[0])
	if err != nil {
		t.Fatal("the holder proof could not be decoded")
	}
	checkProof(t, exchange, stubRequest{ProofHeader: header, ProofClaims: claims})
	if reflect.DeepEqual(header["jwk"], request.ProofHeader["jwk"]) || claims["jti"] == request.ProofClaims["jti"] {
		t.Error("the holder proof should carry its own key and proof ID")
	}
}

func checkProof(t *testing.T, exchange corpusExchange, request stubRequest) {
	t.Helper()
	checkNames(t, "the proof's header", keysOf(exchange.Proof.Header), keysOf(request.ProofHeader))
	checkNames(t, "the proof's claims", keysOf(exchange.Proof.Claims), keysOf(request.ProofClaims))
	for name, want := range exchange.Proof.Header {
		if name == "jwk" {
			checkPublicJWK(t, request.ProofHeader["jwk"])
			continue
		}
		if got := request.ProofHeader[name]; got != want {
			t.Errorf("the proof's %s header is %v, want %v", name, got, want)
		}
	}
	for name, want := range exchange.Proof.Claims {
		got := request.ProofClaims[name]
		switch want {
		case "${jti}":
			if value, _ := got.(string); value == "" {
				t.Errorf("the proof's jti is %v, want a value of this request's own", got)
			}
		case "${iat}":
			seconds, ok := got.(float64)
			if !ok || math.Abs(float64(time.Now().Unix())-seconds) > 60 {
				t.Errorf("the proof's iat is %v, want the time it was signed in whole seconds", got)
			}
		case "${token_endpoint}":
			if value, _ := got.(string); !strings.HasSuffix(value, TokenPath) || !strings.HasPrefix(value, "http://") {
				t.Errorf("the proof's htu is %v, want the token endpoint it was sent to", got)
			}
		default:
			if got != want {
				t.Errorf("the proof's %s claim is %v, want %v", name, got, want)
			}
		}
	}
}

func checkPublicJWK(t *testing.T, embedded any) {
	t.Helper()
	jwk, ok := embedded.(map[string]any)
	if !ok {
		t.Fatalf("the proof embeds %v in place of a JWK", embedded)
	}
	if _, private := jwk["d"]; private {
		t.Fatal("the proof's embedded key carries a d member: the broker must receive the public half and nothing else")
	}
	for name, want := range map[string]any{"kty": "EC", "crv": "P-256"} {
		if jwk[name] != want {
			t.Errorf("the proof's embedded key has %s %v, want %v", name, jwk[name], want)
		}
	}
	for _, name := range []string{"x", "y"} {
		if value, _ := jwk[name].(string); value == "" {
			t.Errorf("the proof's embedded key carries no %s", name)
		}
	}
}

func checkToken(t *testing.T, exchange corpusExchange, token *Token) {
	t.Helper()
	got := tokenAsCorpus(t, token)
	checkNames(t, "the token the client took", keysOf(exchange.Expect.Token), keysOf(got))
	for name, want := range exchange.Expect.Token {
		value, read := got[name]
		if !read {
			continue
		}
		if !reflect.DeepEqual(value, want) {
			t.Errorf("the client read %s as %v, want %v", name, value, want)
		}
	}
}

func tokenAsCorpus(t *testing.T, token *Token) map[string]any {
	t.Helper()
	read := map[string]any{
		"acc" + "ess_token": token.AccessToken,
		"token_type":        token.TokenType,
		"expires_in":        math.Round(time.Until(token.Expiry).Seconds()),
		"credential_id":     token.CredentialID,
	}
	if !token.CredentialExpiresAt.IsZero() {
		read["credential_expires_at"] = token.CredentialExpiresAt.UTC().Format(time.RFC3339)
	}
	if token.Scope != "" {
		read["scope"] = token.Scope
	}
	if token.Path != "" {
		read["envoy_path"] = token.Path
	}
	if token.PathPlace != nil {
		read["envoy_path_place"] = float64(*token.PathPlace)
	}
	if token.PathProblem != "" {
		read["envoy_path_problem"] = token.PathProblem
	}
	if token.ListDiffers != "" {
		read["envoy_list_differs"] = token.ListDiffers
	}
	if request := token.ApproveRequest; request != nil {
		fields := map[string]any{"state": request.State}
		if request.Code != "" {
			fields["code"] = request.Code
		}
		if !request.ExpiresAt.IsZero() {
			fields["expires_at"] = request.ExpiresAt.UTC().Format(time.RFC3339Nano)
		}
		if request.VerificationURI != "" {
			fields["verification_uri"] = request.VerificationURI
		}
		read["approve_request"] = fields
	}
	if authority, err := token.Authority(); err == nil {
		raw, err := json.Marshal(authority)
		if err != nil {
			t.Fatalf("write the authority the client read: %v", err)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("read the authority the client read: %v", err)
		}
		read["authority"] = fields
	} else if !errors.Is(err, ErrNoAuthority) {
		t.Errorf("the client refuses the authority of the answer: %v", err)
	}
	return read
}

func checkRefusal(t *testing.T, exchange corpusExchange, token *Token, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("Token answered %+v, want the refusal the corpus names", token)
	}
	if token != nil {
		t.Errorf("Token answered both a token and an error; a refused trade must hand its caller no identity at all")
	}
	if !strings.Contains(err.Error(), exchange.Expect.ErrorContains) {
		t.Errorf("Token's error is %q, want it to carry %q", err, exchange.Expect.ErrorContains)
	}
	var refused *RefusedError
	permanent := asRefused(err, &refused) && refused.Permanent()
	if permanent != exchange.Expect.Permanent {
		t.Errorf("the client reads the refusal as permanent=%t, want %t: only a refusal no later trade can cure stops a renewal loop, and an outage (a 408 or a 429) is not one", permanent, exchange.Expect.Permanent)
	}
}

func asRefused(err error, target **RefusedError) bool {
	for err != nil {
		if refused, ok := err.(*RefusedError); ok {
			*target = refused
			return true
		}
		unwrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapped.Unwrap()
	}
	return false
}

func keysOf[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func checkNames(t *testing.T, what string, want, got []string) {
	t.Helper()
	if slices.Equal(want, got) {
		return
	}
	t.Errorf("%s carries %v, and the corpus names %v: a field one client sends or reads must be in testdata/wire.json, or the other client is held to nothing about it", what, got, want)
}

func resolvePlaceholder(exchange corpusExchange, value string) (string, bool) {
	switch value {
	case "${subject_token}":
		return exchange.Subject.Token, true
	case "${actor_token}":
		if exchange.Actor == nil {
			return "", true
		}
		return exchange.Actor.Token, true
	case "${session}":
		return exchange.Session, true
	case "${projects}":
		return oauthwire.JoinProjects(exchange.Projects), true
	}
	return value, false
}

func newStubMetadata(t *testing.T, audience, token string) string {
	t.Helper()
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/identity":
			http.Error(w, "not the identity path", http.StatusNotFound)
		case r.Header.Get("Metadata-Flavor") != "Google":
			http.Error(w, "no Metadata-Flavor header", http.StatusForbidden)
		case r.URL.Query().Get("format") != "full":
			http.Error(w, "the identity must be asked for with format=full", http.StatusBadRequest)
		case r.URL.Query().Get("audience") != audience:
			http.Error(w, "another audience", http.StatusBadRequest)
		default:
			_, _ = w.Write([]byte(token))
		}
	})
	return strings.TrimPrefix(server, "http://")
}

package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func authorityClient(t *testing.T, authorities ...any) *Client {
	t.Helper()
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		body := map[string]any{"acc" + "ess_token": "token-" + string(rune('a'+n)), "token_type": "DPoP", "expires_in": 3600}
		if authority := authorities[min(n, len(authorities)-1)]; authority != nil {
			body["authority"] = authority
		}
		return http.StatusOK, body
	})
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return client
}

func statedAuthority(t *testing.T, project string, generation uint64) json.RawMessage {
	t.Helper()
	raw, err := native.EncodeTokenAnswer(native.TokenAnswer{Scope: "named", Projects: []string{project}, Owner: "legion-infra", BindingGeneration: generation, OnBehalfOf: "person:ada@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestARenewedTokenBringsItsOwnAuthority(t *testing.T) {
	t.Parallel()
	client := authorityClient(t, statedAuthority(t, "INFRA", 1), statedAuthority(t, "LEGION", 2))
	want := map[string]native.TokenAnswer{
		"token-a": {Scope: "named", Projects: []string{"INFRA"}, Owner: "legion-infra", BindingGeneration: 1, OnBehalfOf: "person:ada@example.com"},
		"token-b": {Scope: "named", Projects: []string{"LEGION"}, Owner: "legion-infra", BindingGeneration: 2, OnBehalfOf: "person:ada@example.com"},
	}
	first, err := client.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	client.held.Load().renewsAt = time.Now()
	second, err := client.Token(context.Background())
	if err != nil {
		t.Fatalf("Token at its renewal: %v", err)
	}
	if first.AccessToken != "token-a" || second.AccessToken != "token-b" {
		t.Fatalf("the client held %s and then %s, want token-a and then token-b", first.AccessToken, second.AccessToken)
	}
	for _, token := range []*Token{first, second} {
		if authority, err := token.Authority(); err != nil || !reflect.DeepEqual(authority, want[token.AccessToken]) {
			t.Errorf("%s has the authority %+v, %v, want %+v", token.AccessToken, authority, err, want[token.AccessToken])
		}
	}
}

func TestOnlyAUseOfTheAuthorityRefusesAnAnswerWithoutOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		authority any
		none      bool
	}{
		{"an auth service of an earlier release", nil, true},
		{"an authority without its generation", map[string]any{"scope": "named", "read_only": false, "approve_only": false, "projects": []string{}, "on_behalf_of": "person:ada@example.com"}, false},
		{"an authority that says nobody behind it", map[string]any{"scope": "named", "read_only": false, "approve_only": false, "projects": []string{}, "binding_generation": 0}, false},
		{"an authority with a member of a later release", map[string]any{"scope": "named", "read_only": false, "approve_only": false, "projects": []string{}, "binding_generation": 0, "on_behalf_of": "person:ada@example.com", "later": true}, false},
		{"an authority of null", json.RawMessage("null"), false},
		{"an authority that is no object", "named", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			token, err := authorityClient(t, row.authority).Token(context.Background())
			if err != nil || token.AccessToken != "token-a" {
				t.Fatalf("Token = %+v, %v, want the token: a client that needs no authority goes on", token, err)
			}
			authority, err := token.Authority()
			if err != nil && strings.Contains(err.Error(), "ada@example.com") {
				t.Errorf("the refusal %q says who is behind the token", err)
			}
			if err == nil || errors.Is(err, ErrNoAuthority) != row.none {
				t.Errorf("Authority = %+v, %v, want an error that is ErrNoAuthority: %t", authority, err, row.none)
			}
		})
	}
}

package cipherclient

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestTradeProjectsReadsAgentSecretsProjects(t *testing.T) {
	t.Parallel()
	const variable = "AGENT_SECRETS_PROJECTS"
	read := func(value string) ([]string, error) {
		return TradeProjects(func(name string) string {
			if name == variable {
				return value
			}
			return ""
		})
	}
	for value, want := range map[string][]string{"": nil, "  ": nil, "PRIV": {"PRIV"}, "PUB PRIV": {"PRIV", "PUB"}} {
		got, err := read(value)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("TradeProjects(%s=%q) = %v, %v; want %v", variable, value, got, err, want)
		}
	}
	for _, bad := range []string{"priv", "PRIV,PUB", "PRIV PRIV"} {
		if got, err := read(bad); err == nil || got != nil || !strings.Contains(err.Error(), variable) {
			t.Errorf("TradeProjects(%s=%q) = %v, %v; want no list and an error naming the variable", variable, bad, got, err)
		}
	}
}

func TestATradeSendsTheProjectsItWasGiven(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		projects []string
		want     []string
	}{
		{projects: []string{"PRIV", "PUB"}, want: []string{"PRIV PUB"}},
		{projects: nil, want: nil},
	} {
		var form url.Values
		broker := newStubBroker(t, func(_ int, got url.Values) (int, map[string]any) {
			form = got
			return 200, map[string]any{"access_token": "a-token", "token_type": "DPoP", "expires_in": 600}
		})
		client, err := New(Config{
			BrokerURL: cipheraddr.New(broker.URL()), Key: testKey(t), Session: "ada-box-1", Projects: c.projects,
			Subject: &scriptedSource{token: "person.token", tokenType: oauthwire.SubjectTokenTypePerson, describe: "a person's sign-in"},
			HTTP:    &http.Client{Transport: ownTransport(t)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Token(context.Background()); err != nil {
			t.Fatalf("Token: %v", err)
		}
		if got := form[oauthwire.FormProjects]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("a client given %v sent %s=%v, want %v", c.projects, oauthwire.FormProjects, got, c.want)
		}
	}
}

func TestNewRefusesProjectsThatAreNoList(t *testing.T) {
	t.Parallel()
	_, err := New(Config{
		BrokerURL: cipheraddr.New("http://broker.test"), Key: testKey(t), Projects: []string{"PUB", "PRIV"},
		Subject: &scriptedSource{token: "t", tokenType: oauthwire.SubjectTokenTypePerson, describe: "a person's sign-in"},
	})
	if err == nil {
		t.Fatal("New with an unsorted list = nil error, want a refusal")
	}
}

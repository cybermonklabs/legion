package cipherclient

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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

func TestAProjectThatATokenLeavesOutIsSaidOnceUntilTheListChanges(t *testing.T) {
	t.Parallel()
	answers := []struct {
		name  string
		named map[string]any
		says  string
	}{
		{"an answer without the lists, as a person's own sign-in gets", nil, ""},
		{"each project that was asked for", map[string]any{"issued_projects": []string{"PRIV", "PUB"}, "projects": []string{"PRIV", "PUB"}}, ""},
		{"one is missing", map[string]any{"issued_projects": []string{"PRIV", "PUB"}, "projects": []string{"PUB"}}, "left_out=PRIV"},
		{"the same one is missing", map[string]any{"issued_projects": []string{"PRIV", "PUB"}, "projects": []string{"PUB"}}, ""},
		{"both are missing", map[string]any{"issued_projects": []string{"PRIV", "PUB"}, "projects": []string{}}, `left_out="PRIV PUB"`},
		{"both are back", map[string]any{"issued_projects": []string{"PRIV", "PUB"}, "projects": []string{"PRIV", "PUB"}}, ""},
		{"both are missing again", map[string]any{"issued_projects": []string{"PRIV", "PUB"}, "projects": []string{}}, `left_out="PRIV PUB"`},
	}
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		body := map[string]any{"access_token": "a-token", "token_type": "DPoP", "expires_in": 600}
		maps.Copy(body, answers[n].named)
		return 200, body
	})
	var lines strings.Builder
	client, err := New(Config{
		BrokerURL: broker.Address(), Key: testKey(t), Session: "ada-box-1", Projects: []string{"PRIV", "PUB"},
		Subject: &scriptedSource{token: "machine.token", tokenType: oauthwire.SubjectTokenTypeGoogle, describe: "this machine"},
		HTTP:    &http.Client{Transport: ownTransport(t)}, Log: slog.New(slog.NewTextHandler(&lines, &slog.HandlerOptions{Level: slog.LevelWarn})),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range answers {
		lines.Reset()
		token, err := client.Token(context.Background())
		if err != nil {
			t.Fatalf("%s: Token: %v", c.name, err)
		}
		client.Drop(token)
		said := lines.String()
		if c.says == "" && said != "" {
			t.Errorf("%s: the client said %q, want nothing", c.name, said)
		}
		if c.says != "" && (strings.Count(said, "\n") != 1 || !strings.Contains(said, c.says+"\n") || !strings.Contains(said, SignInCommand)) {
			t.Errorf("%s: the client said %q, want one line with %s and the command that signs a person in", c.name, said, c.says)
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

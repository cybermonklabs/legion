package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
)

// TestEdgeSettingsRefuseANATSURLWithAUserOrOfAnotherMachine holds the edge's start to two rules
// of NATS_URLS, each refusal naming the variable and the URL by its position, never its text: a
// URL that carries a user name or a password is refused, since nats.go would log every session
// connection in as that user in place of its edge-session credential; and a URL of another machine
// is refused unless ENVOY_ALLOW_REMOTE_NATS=1, by the rule every listener's bus client keeps
// (bus.RefuseRemoteNATS). Control: this machine's URL, and another machine's with the opt-in, start.
func TestEdgeSettingsRefuseANATSURLWithAUserOrOfAnotherMachine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	hopFile, natsFile := filepath.Join(dir, "hop-token"), filepath.Join(dir, "nats-token")
	for _, file := range []string{hopFile, natsFile} {
		if err := os.WriteFile(file, []byte("platform-token"), 0o600); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
	}
	start := func(urls []string, extra ...string) error {
		env := map[string]string{
			edgeUpstreamURLEnv:         "http://shared.example",
			edgeUpstreamTokenFileEnv:   hopFile,
			agentTokenDispatchURLEnv:   "https://dispatch.example",
			bus.ServiceTokenFileEnvVar: natsFile,
		}
		for _, entry := range extra {
			name, value, _ := strings.Cut(entry, "=")
			env[name] = value
		}
		environ := make([]string, 0, len(env))
		for name, value := range env {
			environ = append(environ, name+"="+value)
		}
		lookup := func(name string) (string, bool) {
			value, ok := env[name]
			return value, ok
		}
		_, err := resolveEdgeSettings(config.Service{NATSURLs: urls}, lookup, environ)
		return err
	}
	// Built at run time, so the source holds no URL with a credential in it.
	withPassword := (&url.URL{Scheme: "nats", User: url.UserPassword("edge-user", "pasted-secret"), Host: "127.0.0.1:4222"}).String()
	withToken := (&url.URL{Scheme: "nats", User: url.User("pasted-token"), Host: "127.0.0.1:4223"}).String()

	for _, row := range []struct {
		name  string
		urls  []string
		extra []string
		want  string
	}{
		{name: "a user and a password", urls: []string{withPassword}, want: "NATS_URLS: server URL 1 of 1 carries a user name or a password"},
		{name: "a token after this machine's URL", urls: []string{"nats://127.0.0.1:4222", withToken}, want: "NATS_URLS: server URL 2 of 2 carries a user name or a password"},
		{name: "a user, with remote reach allowed", urls: []string{withPassword}, extra: []string{bus.AllowRemoteEnvVar + "=1"}, want: "carries a user name or a password"},
		{name: "another machine", urls: []string{"nats://127.0.0.1:4222", "nats://hub.example.test:4222"}, want: "NATS_URLS: " + bus.ErrRemoteNATS.Error() + ": NATS server URL 2 of 2 names another machine (set " + bus.AllowRemoteEnvVar + "=1"},
	} {
		err := start(row.urls, row.extra...)
		if err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: the start answered %v, want a refusal naming %q", row.name, err, row.want)
			continue
		}
		for _, secret := range []string{"edge-user", "pasted-secret", "pasted-token", "hub.example.test"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the refusal %q quotes %q of the URL", row.name, err, secret)
			}
		}
	}
	for _, row := range []struct {
		name  string
		urls  []string
		extra []string
	}{
		{name: "this machine's URL", urls: []string{"nats://127.0.0.1:4222"}},
		{name: "another machine's, with remote reach allowed", urls: []string{"nats://hub.example.test:4222"}, extra: []string{bus.AllowRemoteEnvVar + "=1"}},
	} {
		if err := start(row.urls, row.extra...); err != nil {
			t.Errorf("control: %s: the start refused %v, want it taken", row.name, err)
		}
	}
}

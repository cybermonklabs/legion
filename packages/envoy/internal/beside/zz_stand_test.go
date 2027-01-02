package beside

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/stretchr/testify/require"
)

type standLogin struct{ dispatch string }

func (l standLogin) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	token := listenerservertest.SharedToken
	if strings.HasPrefix(r.URL.String(), l.dispatch) {
		token = "e2e-token"
	}
	r.Header.Set("Authorization", "Bearer "+token)
	return http.DefaultTransport.RoundTrip(r)
}

// TestZZStand is no test: it runs NATS with the rights that natsgrant writes, the listener, and the program beside the
// agent whose socket is acp.sock in $STAND_DIR, until the file "quit" is there. It is never merged.
func TestZZStand(t *testing.T) {
	dir := os.Getenv("STAND_DIR")
	if dir == "" {
		t.Skip("no STAND_DIR")
	}
	at := func(name string) string { return filepath.Join(dir, name) }
	raw, err := os.ReadFile(at("session"))
	require.NoError(t, err)
	session := strings.TrimSpace(string(raw))
	own, err := natsgrant.Session(session)
	require.NoError(t, err)
	user := func(name string, grant natsgrant.Permissions) testnats.GrantedUser {
		return testnats.GrantedUser{User: name, Password: name, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}}
	}
	granted := testnats.StartGranted(t, user("session", own), user("dispatch", natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())))
	as := func(name string) string {
		return strings.Replace(granted.URL(), "://", "://"+name+":"+name+"@", 1)
	}
	server := listenerservertest.Start(t, listenerservertest.WithNATSURL(granted.AdminURL))
	write := func(name, text string) {
		require.NoError(t, os.WriteFile(at(name+".new"), []byte(text), 0o600))
		require.NoError(t, os.Rename(at(name+".new"), at(name)))
	}
	login := func() { write("dispatch-token", server.Token(t, listenerservertest.DispatchPrincipal)+"\n") }
	login()
	facts, err := json.Marshal(map[string]string{
		"listener": server.URL, "nats": as("dispatch"), "admin": granted.AdminURL, "session": session, "shared": listenerservertest.SharedToken,
	})
	require.NoError(t, err)
	write("envoy.json", string(facts))

	dispatch := os.Getenv("STAND_DISPATCH")
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	settings := Settings{
		Socket: at("acp.sock"), AgentSocket: at("envoy.sock"), ListenerURL: server.URL, NATSURLs: []string{as("session")}, DispatchURL: dispatch,
		Title: "INFRA-8609 implementer", Dir: at("work"), StateDir: at("state"), Version: "stand", Viewed: os.Getenv("STAND_VIEWED") != "0",
		Login: func(string) (http.RoundTripper, []bus.DialOption, error) { return standLogin{dispatch}, nil, nil },
		Log:   log,
	}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for ctx.Err() == nil {
			log.Info("the program beside the agent ended", "error", Run(ctx, settings))
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
	again := time.NewTicker(20 * time.Minute)
	defer again.Stop()
	for {
		select {
		case <-again.C:
			login()
		case <-time.After(500 * time.Millisecond):
		}
		if _, err := os.Stat(at("quit")); err == nil {
			break
		}
	}
	stop()
	<-ended
}

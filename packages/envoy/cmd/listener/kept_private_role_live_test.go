//go:build natslive

package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestTheListenerKeepsAPrivateProjectsRoleEventForAHolderWithTheProject: an event of a role of the
// private project PRIV is kept by a listener that runs as the program. A session of INFRA claims the
// role with a token that names PRIV, and the server refuses to store the projects of that claim. The
// session gets nothing, and the event stays kept. A session whose entry names PRIV then takes the role
// over and gets it.
func TestTheListenerKeepsAPrivateProjectsRoleEventForAHolderWithTheProject(t *testing.T) {
	t.Parallel()
	const role, without, with = "PRIV.kept-reviewer", "ses_kept_without_priv", "ses_kept_with_priv"
	const left = "listener kept role drain left the lane: the entry of the role's holder does not name the role's project"
	uri := testnats.URL(t)
	conn, err := natsgo.Connect(uri)
	if err != nil {
		t.Fatalf("connect the observer: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	private := createSyncedBucket(t, js)
	for _, project := range []string{"INFRA", "PRIV"} {
		if _, err := private.Put(project, []byte("private")); err != nil {
			t.Fatalf("make %s private: %v", project, err)
		}
	}
	broker, caller := ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
	says := func(session string, projects ...string) (token string) {
		token = "access-token-of-" + session + "-" + strings.Join(projects, "-")
		answer := sessionAnswer(session, "ada@example.com", caller.JKT())
		answer.Projects = projects
		broker.Says(token, answer)
		return token
	}
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "kept-private-role",
		EnvBrokerURL+"="+broker.Server.URL, EnvBrokerAccountTokenFile+"="+account, EnvPublicURL+"="+listenerBrokerOrigin)
	listener.waitHealthy(t)
	toWithout, err := conn.SubscribeSync(bus.DeliverSubject(without))
	if err != nil {
		t.Fatal(err)
	}
	toWith, err := conn.SubscribeSync(bus.DeliverSubject(with))
	if err != nil {
		t.Fatal(err)
	}

	item := edgeRoleEnvelope(contracts.RoleTopicPrefix+role, "for a holder with PRIV")
	if err := conn.Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("publish the role's event: %v", err)
	}
	client := relayRigClient(t, uri)
	waitForKeptRoleMessage(t, client, role, item.EventID)
	call := func(session, token, path, body string, want int) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the listener to answer %s of %s with %d", path, session, want), func() (string, bool) {
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, listenerOrigin(listener.port)+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header = brokerTokenRequest(t, caller, http.MethodPost, path, token, "").Header
			status, text, err := listenerTestRequest(request)
			if err == nil && status != want && !sentAgainByAClient(status) {
				t.Fatalf("%s of %s answered %d %s, want %d", path, session, status, text, want)
			}
			return fmt.Sprintf("%d %s, %v", status, text, err), status == want
		})
	}
	claimOf := func(session string) string { return `{"session_id":"` + session + `","role":"` + role + `"}` }

	call(without, says(without, "INFRA"), "/v1/interests/subscribe", holderRegistration(without), http.StatusOK)
	stream := "KV_" + bus.SessionBucket
	entry, err := js.GetLastMsg(stream, "$KV."+bus.SessionBucket+"."+without)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", without, err)
	}
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	limit := func(size int) {
		t.Helper()
		config := info.Config
		config.MaxMsgSize = int32(size)
		if _, err := js.UpdateStream(&config); err != nil {
			t.Fatalf("limit a message of %s to %d bytes: %v", stream, size, err)
		}
	}
	var projects []string
	for i := range 15 {
		projects = append(projects, fmt.Sprintf("FILLER%04d", i))
	}
	limit(len(entry.Data) + 150)
	call(without, says(without, append(projects, "PRIV")...), "/v1/roles/set", claimOf(without), http.StatusRequestEntityTooLarge)
	testwait.Until(t, "the listener to judge the kept event for a holder without the project", func() (string, bool) {
		if early, got := nextRelayFrame(t, toWithout, 50*time.Millisecond); got {
			t.Fatalf("%s, whose entry does not name PRIV, was given the kept event %s of PRIV's role", without, early.EventID)
		}
		return "no line that it left the lane", strings.Contains(listener.Output.String(), left)
	})
	waitForKeptRoleMessage(t, client, role, item.EventID)

	limit(int(info.Config.MaxMsgSize))
	call(with, says(with, "PRIV"), "/v1/interests/subscribe", holderRegistration(with), http.StatusOK)
	call(with, says(with, "PRIV"), "/v1/roles/set", claimOf(with), http.StatusOK)
	if got, ok := nextRelayFrame(t, toWith, 20*time.Second); !ok || got.EventID != item.EventID {
		t.Fatalf("%s, whose entry names PRIV, was given %q (a frame: %t), want the kept event %s:\n%s", with, got.EventID, ok, item.EventID, listener.Output.String())
	}
	if late, got := nextRelayFrame(t, toWithout, 100*time.Millisecond); got {
		t.Fatalf("%s was given the event %s after it lost the role", without, late.EventID)
	}
}

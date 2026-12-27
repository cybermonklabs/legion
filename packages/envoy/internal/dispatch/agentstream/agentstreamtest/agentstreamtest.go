package agentstreamtest

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// InboxPrefix is the reply inbox prefix that Connect configures.
const InboxPrefix = "_INBOX_envoy.dispatch.host%2Eexample"

// Relay is Dispatch's own agent-stream connection, with what a test does to its transport.
type Relay struct {
	*envoybus.SessionReplies
	*testnats.Transport
}

// Connect opens the relay's connection to the server at uri under InboxPrefix, as the nkey user of
// seed or, where seed is empty, as the user uri names, and returns once it is up.
func Connect(t testing.TB, uri, seed string) Relay {
	t.Helper()
	replies, err := envoybus.ConnectSessionReplies("dispatch-agent-stream", []string{uri}, testnats.SeedOnly(seed), InboxPrefix)
	if err != nil {
		t.Fatalf("open Dispatch's agent-stream connection: %v", err)
	}
	testcleanup.Add(t, replies.Close)
	relay := Relay{SessionReplies: replies, Transport: testnats.TransportOf(t, replies)}
	relay.AwaitConnected(t)
	return relay
}

// AsDispatch is uri with the credentials of the hub's unrestricted user.
func AsDispatch(t testing.TB, uri string) string {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the NATS URL %q: %v", uri, err)
	}
	server.User = url.UserPassword("dispatch", "dispatch")
	return server.String()
}

func Hub(t *testing.T, sessions ...string) (string, Relay, map[string]string) {
	t.Helper()
	quote := func(subjects []string) string {
		quoted := make([]string, len(subjects))
		for i, subject := range subjects {
			quoted[i] = strconv.Quote(subject)
		}
		return strings.Join(quoted, ", ")
	}
	rules := func(allow, deny []string) string {
		if len(deny) == 0 {
			return fmt.Sprintf("{ allow: [%s] }", quote(allow))
		}
		return fmt.Sprintf("{ allow: [%s], deny: [%s] }", quote(allow), quote(deny))
	}
	seeds := map[string]string{}
	entries := make([]string, 0, len(sessions))
	for _, sessionID := range sessions {
		seed, public := testnats.User(t)
		seeds[sessionID] = seed
		grant, err := natsgrant.Session(sessionID)
		if err != nil {
			t.Fatalf("the grant of %s: %v", sessionID, err)
		}
		entries = append(entries, fmt.Sprintf("{ nkey: %q, permissions: { publish: %s, subscribe: %s } }",
			public, rules(grant.Publish, grant.PublishDeny), rules(grant.Subscribe, grant.SubscribeDeny)))
	}
	config := fmt.Sprintf(`authorization {
  users = [
    { user: dispatch, password: dispatch }
    %s
  ]
}
`, strings.Join(entries, "\n    "))
	_, uri := testnats.StartConfig(t, config, nil, false)
	return uri, Connect(t, AsDispatch(t, uri), ""), seeds
}

func StandIn(t *testing.T, uri, seed, sessionID, running string) {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatalf("connect as session %s: %v", sessionID, err)
	}
	t.Cleanup(conn.Close)
	type turnFrame struct {
		Version   int    `json:"v"`
		Kind      string `json:"kind"`
		Seq       int    `json:"seq"`
		Running   bool   `json:"running"`
		Stoppable bool   `json:"stoppable"`
		TurnID    string `json:"turnId,omitempty"`
	}
	seq := 0
	nextTurn := func() turnFrame {
		seq++
		return turnFrame{Version: 1, Kind: "turn", Seq: seq, Running: running != "", Stoppable: true, TurnID: running}
	}
	if _, err := conn.Subscribe(contracts.AgentStreamControlSubject(sessionID), func(msg *nats.Msg) {
		var input struct {
			Version int    `json:"v"`
			Type    string `json:"type"`
			TurnID  string `json:"turnId"`
		}
		if json.Unmarshal(msg.Data, &input) != nil || input.Version != 1 {
			return
		}
		subject := msg.Reply
		if input.Type != "watch" && subject == "" {
			return
		}
		var payload any
		switch input.Type {
		case "watch":
			subject = contracts.AgentStreamFramesSubject(sessionID)
			payload = nextTurn()
		case "replay":
			payload = struct {
				Version   int          `json:"v"`
				SessionID string       `json:"session_id"`
				Frames    [1]turnFrame `json:"frames"`
			}{Version: 1, SessionID: sessionID, Frames: [1]turnFrame{nextTurn()}}
		case "interrupt":
			answer := `{"v":1,"outcome":"nothing_to_stop"}`
			if running != "" && running == input.TurnID {
				running = ""
				answer = `{"v":1,"outcome":"stopped","withdrawn":[]}`
			}
			if err := msg.Respond([]byte(answer)); err != nil {
				t.Errorf("answer stop of %s: %v", input.TurnID, err)
			}
			return
		default:
			return
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Errorf("encode %s for %s: %v", input.Type, sessionID, err)
			return
		}
		if err := conn.Publish(subject, body); err != nil {
			t.Errorf("publish %s for %s: %v", input.Type, sessionID, err)
		}
	}); err != nil {
		t.Fatalf("subscribe to %s's control subject: %v", sessionID, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush %s's subscription: %v", sessionID, err)
	}
}

type StopCase struct {
	Name  string          `json:"name"`
	Valid bool            `json:"valid"`
	Value json.RawMessage `json:"value"`
}

func StopCases(t *testing.T) (interrupts, answers []StopCase) {
	t.Helper()
	const path = "../../../../contracts/fixtures/agent-stream-stop.json"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var fixtures struct {
		Interrupts []StopCase `json:"interrupts"`
		Answers    []StopCase `json:"interruptAnswers"`
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if len(fixtures.Interrupts) == 0 || len(fixtures.Answers) == 0 {
		t.Fatal("the shared wire fixture needs interrupt and answer cases")
	}
	return fixtures.Interrupts, fixtures.Answers
}

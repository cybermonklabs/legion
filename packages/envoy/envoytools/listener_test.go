package envoytools_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

// The texts below are today's, from envoy-client's tool-contract.ts (sendConfirmationText,
// keyTakenText, publishConfirmationText) and its tests.

const todaysUnresponsiveRule = "An unresponsive session is not dead: it keeps its role claims and its issue claims, and a message sent to it is stored until it answers. " +
	"Start no replacement for it and take no claim from it until it is gone, or until 20 minutes have passed since its last_seen, the time of its last registration."

const storedNoSecondCopy = "an earlier attempt under the same idempotency_key was already stored, so this one stored no second copy"

func TestSendResultsKeepTodaysTexts(t *testing.T) {
	lastSeen := "1793610900000"
	for _, tc := range []struct {
		name, answer, want string
	}{
		{"live", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected","recipient_state":"live"}`,
			`{"message":"sent e-1 to ` + sessionB + ` (live)","event_id":"e-1","recipient":"` + sessionB + `","recipient_state":"live","confirmed":true,"state":"connected"}`},
		{"unconfirmed", `{"event_id":"e-1","state":"connected"}`,
			`{"message":"sent e-1 to ` + sessionB + ` (live) (recipient unconfirmed by listener)","event_id":"e-1","recipient":"` + sessionB + `","recipient_state":"live","confirmed":false,"state":"connected"}`},
		{"unresponsive", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected","recipient_state":"unresponsive","last_seen":1762000000000}`,
			`{"message":"sent e-1 to ` + sessionB + ` (unresponsive since 2025-11-01T12:26:40.000Z, so it is stored until that session answers; ` + todaysUnresponsiveRule + `)",` +
				`"event_id":"e-1","recipient":"` + sessionB + `","recipient_state":"unresponsive","confirmed":true,"state":"connected","last_seen":1762000000000}`},
		{"stopped", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"stopped","last_seen":` + lastSeen + `}`,
			`{"message":"queued e-1 for ` + sessionB + `: the session is stopped (last seen 2026-11-02T09:15:00Z); if it runs again within 72 hours, it gets the message",` +
				`"event_id":"e-1","recipient":"` + sessionB + `","recipient_state":"live","confirmed":true,"state":"stopped","last_seen":` + lastSeen + `}`},
		{"stopped, sent before", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"stopped","last_seen":` + lastSeen + `,"duplicate":true,"source":"agent","source_session":"` + sessionA + `"}`,
			`{"message":"queued once for ` + sessionB + `: ` + storedNoSecondCopy + `; the session is stopped (last seen 2026-11-02T09:15:00Z); if it runs again within 72 hours, it gets the message",` +
				`"event_id":"e-1","recipient":"` + sessionB + `","recipient_state":"live","confirmed":true,"state":"stopped","last_seen":` + lastSeen + `}`},
		{"no receiver", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"no_receiver"}`,
			`{"message":"queued e-1 for ` + sessionB + `: the session runs but takes no message into its conversation now; the message is stored, and if the session takes messages within 72 hours, it gets the message",` +
				`"event_id":"e-1","recipient":"` + sessionB + `","confirmed":true,"state":"no_receiver"}`},
		{"key taken", `{"event_id":"held","topic":"notifications.agent.` + sessionB + `","duplicate":true}`,
			`{"message":"not delivered: another sender's message (held) already holds this idempotency_key, so Envoy stored nothing for you; send it again without an idempotency_key; Envoy gives it a new one",` +
				`"event_id":"held","topic":"notifications.agent.` + sessionB + `","delivered":false,"key_taken":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: tc.answer})
			sameJSON(t, "envoy_send", succeed(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"}), tc.want)
			sends := r.Requests("/v1/messages/send")
			if len(sends) != 1 {
				t.Fatalf("%d sends, want one", len(sends))
			}
			body := decoded(t, sends[0].Body)
			if body["target_session"] != sessionB || body["source_session"] != sessionA || body["message"] != "hi" {
				t.Errorf("send body %s", sends[0].Body)
			}
		})
	}
}

func TestPublishResultsKeepTodaysTexts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		answer string
		want   string
	}{
		{"recipients", 0, `{"event_id":"e-2","topic":"notifications.team.example","recipients":2,"recipients_connected":1}`,
			`{"message":"published e-2 to 2 other sessions (1 running now)","event_id":"e-2","topic":"notifications.team.example","recipients":2,"recipients_connected":1}`},
		{"no recipient", 0, `{"event_id":"e-2","topic":"notifications.team.example","recipients":0}`,
			`{"message":"published e-2; no other session subscribes to notifications.team.example, so no other session gets it","event_id":"e-2","topic":"notifications.team.example","recipients":0}`},
		{"role holder", 0, `{"event_id":"e-2","topic":"notifications.role.reviewer","holder":"ses_holder","holder_state":"live"}`,
			`{"message":"published e-2. Its role holder is ses_holder (live).","event_id":"e-2","topic":"notifications.role.reviewer","holder":"ses_holder","holder_state":"live"}`},
		{"kept for the role", http.StatusAccepted, `{"event_id":"event-kept","topic":"notifications.role.legion-architect","kept":true,"kept_reason":"unclaimed","kept_until":1794738600000}`,
			`{"message":"published event-kept. Envoy kept it for the role until 2026-11-15T10:30:00.000Z: no live session holds the role now. The next session to hold the role before then gets it. ` +
				`If none does, Envoy drops it and sends you a message that names it, unless it drops it more than an hour late.",` +
				`"event_id":"event-kept","topic":"notifications.role.legion-architect","kept":true,"kept_reason":"unclaimed","kept_until":1794738600000}`},
		{"key taken", 0, `{"event_id":"held","topic":"notifications.team.example","duplicate":true}`,
			`{"message":"not delivered: another sender's message (held) already holds this idempotency_key, so Envoy stored nothing for you; publish it again; Envoy gives every publish a new idempotency_key",` +
				`"event_id":"held","topic":"notifications.team.example","delivered":false,"key_taken":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Listener.Script(http.MethodPost, "/v1/messages/publish", listenerclienttest.Answer{Status: tc.status, Body: tc.answer})
			topic := decoded(t, []byte(tc.answer))["topic"].(string)
			sameJSON(t, "envoy_publish", succeed(t, open(t, r), "envoy_publish", map[string]any{"topic": topic, "message": "the worker is stalled"}), tc.want)
		})
	}
}

func TestAKeyedWriteIsTriedOnceMoreWithItsKey(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"code":"bus_unanswered","error":"the bus did not answer"}`},
		listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
	succeed(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
	sends := r.Requests("/v1/messages/send")
	if len(sends) != 2 {
		t.Fatalf("%d attempts, want two", len(sends))
	}
	first, second := decoded(t, sends[0].Body)["idempotency_key"], decoded(t, sends[1].Body)["idempotency_key"]
	if first == nil || first == "" || first != second {
		t.Errorf("keys %v and %v, want one key on both attempts", first, second)
	}

	lost := envoyopstest.New(t).UnderOhMyPi(sessionA)
	lost.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true})
	if text := fail(t, open(t, lost), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"}); !strings.Contains(text, "\nApplied: unknown\n") {
		t.Errorf("a send with no answer: %q, want its outcome unknown", text)
	}
	if n := len(lost.Requests("/v1/messages/send")); n != 2 {
		t.Errorf("a keyed send with no answer was tried %d times, want two", n)
	}
}

func sessionInfo(id, machine, host, label string) listenerwire.SessionInfo {
	return listenerwire.SessionInfo{SessionID: id, State: "live", MachineID: machine, Host: host, MachineLabel: label, Dir: "/work", Title: id[len(id)-4:], Capabilities: []string{"notify"}}
}

func listing(t *testing.T, sessions ...listenerwire.SessionInfo) listenerclienttest.Answer {
	t.Helper()
	if sessions == nil {
		sessions = []listenerwire.SessionInfo{}
	}
	body, err := json.Marshal(sessions)
	if err != nil {
		t.Fatal(err)
	}
	return listenerclienttest.Answer{Body: string(body)}
}

func TestSessionsSelectAMachineByIDHostOrLabel(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t,
		sessionInfo(sessionA, "pod-3f", "", ""),
		sessionInfo(sessionB, "m-2", "pod-3f", ""),
		sessionInfo(sessionC, "m-3", "h-3", "pod-3f"),
		sessionInfo("019b1d2e-0000-7000-8000-00000000000d", "m-4", "h-4", "other"),
	))
	session := open(t, r)
	var items []map[string]any
	if err := json.Unmarshal([]byte(succeed(t, session, "envoy_sessions", map[string]any{"machine": "pod-3f"})), &items); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, item := range items {
		ids = append(ids, item["session_id"].(string))
		for name := range item {
			if !slices.Contains(todaysSessionMembers, name) {
				t.Errorf("member %s is not one of today's session members", name)
			}
		}
	}
	if want := []string{sessionA, sessionB, sessionC}; !slices.Equal(ids, want) {
		t.Errorf("machine pod-3f gives %v, want %v", ids, want)
	}
	if all := succeed(t, session, "envoy_sessions", nil); strings.Count(all, `"session_id"`) != 4 {
		t.Errorf("no filter gives %s, want all four sessions", all)
	}
}

var todaysSessionMembers = []string{"session_id", "machine_id", "host", "machine_label", "dir", "port", "title", "topics", "roles", "capabilities",
	"self_subscribed", "last_seen", "state", "plugin", "plugin_version", "delivery"}

func TestRoleGetGivesTodaysMembers(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/roles/reviewer", listenerclienttest.Answer{Body: `{"role":"reviewer","holder":"` + sessionB + `","host":"h","last_seen":1762000000000,` +
		`"state":"unresponsive","capabilities":[],"claim_revision":3,"dir":"/work","machine_id":"m","title":"t"}`})
	r.Listener.Script(http.MethodGet, "/v1/roles/missing", listenerclienttest.Answer{Status: http.StatusNotFound, Body: `{"code":"role_not_held","error":"no session holds missing"}`})
	session := open(t, r)
	sameJSON(t, "envoy_role_get", succeed(t, session, "envoy_role_get", map[string]any{"role": "reviewer"}),
		`{"role":"reviewer","holder":"`+sessionB+`","host":"h","last_seen":1762000000000,"state":"unresponsive","holder_state":"unresponsive"}`)
	if text := fail(t, session, "envoy_role_get", map[string]any{"role": "missing"}); !strings.Contains(text, "missing") {
		t.Errorf("a role nobody holds: %q", text)
	}
}

func TestSessionGetReadsOneSession(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionA, "pod-3f", "", ""), sessionInfo(sessionB, "m-2", "h-2", "")))
	session := open(t, r)
	got := decoded(t, []byte(succeed(t, session, "envoy_session_get", map[string]any{"session_id": sessionB})))
	if got["session_id"] != sessionB || got["machine_id"] != "m-2" {
		t.Errorf("session_get %v, want %s on m-2", got, sessionB)
	}
	if text := fail(t, session, "envoy_session_get", map[string]any{"session_id": sessionC}); !strings.HasPrefix(text, "SESSION_NOT_FOUND: ") {
		t.Errorf("an unlisted session: %q, want SESSION_NOT_FOUND", text)
	}
}

func TestABroadcastSendsToTheListingItReadsAtSendTime(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, envoyopstest.Machine, "", ""), sessionInfo(sessionC, envoyopstest.Machine, "", "")))
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","state":"connected"}`})
	session := open(t, r)
	preview := decoded(t, []byte(succeed(t, session, "envoy_broadcast", map[string]any{"dry_run": true})))
	if preview["total"] != float64(2) || len(r.Requests("/v1/messages/send")) != 0 {
		t.Fatalf("dry run %v, want the listing of two and no send", preview)
	}
	d := "019b1d2e-0000-7000-8000-00000000000d"
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionC, envoyopstest.Machine, "", ""), sessionInfo(d, envoyopstest.Machine, "", "")))
	invocation := "6b3c1c8e-0d55-4a8e-9c35-0a3f4d1b2e77"
	var result struct {
		InvocationID string `json:"invocation_id"`
		Total        int    `json:"total"`
		Sent         []struct {
			SessionID string `json:"session_id"`
			Key       string `json:"key"`
		} `json:"sent"`
		Failed []json.RawMessage `json:"failed"`
	}
	text := succeed(t, session, "envoy_broadcast", map[string]any{"message": "rebase on main", "invocation_id": invocation})
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	sends := r.Requests("/v1/messages/send")
	if result.InvocationID != invocation || len(result.Sent) != 2 || len(result.Failed) != 0 || len(sends) != 2 {
		t.Fatalf("broadcast %s with %d sends; want two sent, to the listing read at send time", text, len(sends))
	}
	for i, recipient := range []string{sessionC, d} {
		key := uuid.NewSHA1(uuid.MustParse(invocation), []byte(recipient)).String()
		body := decoded(t, sends[i].Body)
		if result.Sent[i].SessionID != recipient || result.Sent[i].Key != key || body["target_session"] != recipient || body["idempotency_key"] != key {
			t.Errorf("step %d: %+v, body %s; want %s with key %s", i, result.Sent[i], sends[i].Body, recipient, key)
		}
	}
	lists := r.Requests("/v1/sessions")
	if len(lists) != 2 {
		t.Fatalf("%d listing reads, want one for the dry run and one at send time", len(lists))
	}
	for _, list := range lists {
		if list.Query.Get("machine") != envoyopstest.Machine || list.Query.Get("exclude_ids") != sessionA {
			t.Errorf("a broadcast listing asked %s, want machine %q without this session %s", list.Query.Encode(), envoyopstest.Machine, sessionA)
		}
	}
}

type blocking struct{ started, ended chan struct{} }

func (b blocking) RoundTrip(req *http.Request) (*http.Response, error) {
	close(b.started)
	<-req.Context().Done()
	close(b.ended)
	return nil, req.Context().Err()
}

func TestACancelledCallStopsItsRequest(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Env["ENVOY_TOKEN"] = "token-for-the-cancel-case"
	config := r.Config()
	transport := blocking{started: make(chan struct{}), ended: make(chan struct{})}
	config.Transport = transport
	session := connect(t, envoytools.Options{Config: config})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "envoy_sessions", Arguments: map[string]any{}})
		done <- err
	}()
	select {
	case <-transport.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the call reached no listener request within 5 s: UNKNOWN")
	}
	cancel()
	select {
	case <-transport.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the listener request did not end within 5 s of the cancel")
	}
	if err := <-done; err == nil {
		t.Error("the cancelled call returned no error")
	}
	if trades := r.Broker.Sessions(); len(trades) != 0 {
		t.Errorf("the cancel case traded a credential: %v", trades)
	}
}

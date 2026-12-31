package envoytools_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

const added = `{"added":["notifications.team.example"],"already":[],"refused":[],"warnings":[]}`

func scriptListenerWrites(r *envoyopstest.Rig) {
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
	r.Listener.Script(http.MethodPost, "/v1/messages/publish", listenerclienttest.Answer{Body: `{"event_id":"e-2","topic":"notifications.team.example","recipients":1}`})
}

func serveSocket(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "envoytools-socket-")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); _ = os.RemoveAll(dir) })
	return path
}

func answerJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

func TestSubscribeGivesTodaysRowAndKeepsPartialRefusals(t *testing.T) {
	infraAll := `{"topic":"notifications.team.infra.all","source":"both"}`
	for _, tc := range []struct{ name, followed, answer, want string }{
		{"refused and warned", infraAll,
			`{"added":["notifications.team.example"],"already":[],"refused":[{"topic":"notifications.github.acme.private.pr.7","reason":"repository_not_in_project"}],"warnings":["w1"]}`,
			`{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.infra.all","notifications.team.example"],"warnings":["w1"],"refused":[{"topic":"notifications.github.acme.private.pr.7","reason":"repository_not_in_project"}]}`},
		{"a followed topic refused", infraAll + `,{"topic":"notifications.github.acme.private.pr.7","source":"live"}`,
			`{"added":["notifications.team.example"],"already":[],"refused":[{"topic":"notifications.github.acme.private.pr.7","reason":"repository_not_in_project"}],"warnings":[]}`,
			`{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.infra.all","notifications.team.example"],"refused":[{"topic":"notifications.github.acme.private.pr.7","reason":"repository_not_in_project"}]}`},
		{"all added", infraAll,
			added,
			`{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.infra.all","notifications.team.example"]}`},
		{"registration failed", infraAll,
			`{"added":["notifications.team.example"],"already":[],"refused":[],"warnings":[],"registration_error":"not connected to Envoy: this holds from the next connection"}`,
			`{"added":["notifications.team.example"],"registrationError":"not connected to Envoy: this holds from the next connection"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, `,"topics":[`+tc.followed+`],"refused":[]`))
			r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: tc.answer})
			got := succeed(t, open(t, r), "envoy_subscribe", map[string]any{"topics": []any{"notifications.team.example", "notifications.github.acme.private.pr.7"}})
			if got != tc.want {
				t.Errorf("result =\n%s\nwant\n%s", got, tc.want)
			}
			writes := r.SocketRequests("/subscribe")
			if len(writes) != 1 {
				t.Fatalf("%d subscribe writes, want one", len(writes))
			}
			sameJSON(t, "subscribe body", string(writes[0].Body), `{"topics":["notifications.team.example","notifications.github.acme.private.pr.7"]}`)
			if contacts := r.Listener.Requests(); len(contacts) != 0 {
				t.Errorf("a socket subscribe made listener requests: %v", contacts)
			}
		})
	}
}

func TestUnsubscribeGivesWhatTheSocketKept(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		sent []string
	}{
		{"every topic", map[string]any{}, nil},
		{"named topics", map[string]any{"topics": []any{"notifications.team.example"}}, []string{"notifications.team.example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
			r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["notifications.team.example"],"kept":["notifications.agent.` + sessionA + `"]}`})
			got := succeed(t, open(t, r), "envoy_unsubscribe", tc.args)
			if want := `{"removed":["notifications.team.example"],"kept":["notifications.agent.` + sessionA + `"]}`; got != want {
				t.Errorf("result = %s, want %s", got, want)
			}
			writes := r.SocketRequests("/unsubscribe")
			if len(writes) != 1 {
				t.Fatalf("%d unsubscribe writes, want one", len(writes))
			}
			var body struct {
				Topics []string `json:"topics"`
			}
			if err := json.Unmarshal(writes[0].Body, &body); err != nil || strings.Join(body.Topics, ",") != strings.Join(tc.sent, ",") {
				t.Errorf("unsubscribe body %s, want topics %v", writes[0].Body, tc.sent)
			}
		})
	}
}

func TestListWhoamiAndInboxReadTheSocketOnly(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA,
		`,"topics":[{"topic":"notifications.team.infra.all","source":"both"},{"topic":"notifications.team.example","source":"live"}],`+
			`"refused":[{"topic":"notifications.github.acme.private.pr.7","reason":"repository_not_in_project"}],"registration_error":"envoy said no"`))
	r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[{"id":"m-81","at":"2026-12-30T05:01:12Z","from":"agent:` + sessionB + `","topic":"notifications.agent.` + sessionA + `","text":"Use main.","state":"saved"}]}`})
	session := open(t, r)
	sameJSON(t, "envoy_list", succeed(t, session, "envoy_list", nil),
		`{"session_id":"`+sessionA+`","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.infra.all","notifications.team.example"],`+
			`"interests":[{"topic":"notifications.team.infra.all","source":"both"},{"topic":"notifications.team.example","source":"live"}],`+
			`"refused":[{"topic":"notifications.github.acme.private.pr.7","reason":"repository_not_in_project"}],"registrationError":"envoy said no"}`)
	sameJSON(t, "envoy_whoami", succeed(t, session, "envoy_whoami", nil), `{"session_id":"`+sessionA+`","machine_id":"pod-3f","dir":"/work/src/legion"}`)
	sameJSON(t, "envoy_inbox", succeed(t, session, "envoy_inbox", nil),
		`[{"event_id":"m-81","at":"2026-12-30T05:01:12Z","from":"agent:`+sessionB+`","summary":"Use main.","topic":"notifications.agent.`+sessionA+`","state":"saved"}]`)
	if reads := r.SocketRequests("/inbox"); len(reads) != 1 || reads[0].Target != "/inbox?limit=50" {
		t.Errorf("inbox reads %v, want one GET /inbox?limit=50", reads)
	}
	if contacts := r.Listener.Requests(); len(contacts) != 0 {
		t.Errorf("socket reads made listener requests: %v", contacts)
	}
}

func TestRoleSetNamesTheRoleAndTheReleasedOne(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, `,"topics":[{"topic":"notifications.team.infra.all","source":"both"}]`))
	r.Socket.Script(http.MethodPost, "/role", agentsockettest.Answer{Body: `{"role":"infra-lead","released":"infra-helper","warnings":["w1"]}`})
	got := succeed(t, open(t, r), "envoy_role_set", map[string]any{"role": "INFRA.infra-lead"})
	if want := `{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.infra.all"],"role":"infra-lead","released":"infra-helper","warnings":["w1"]}`; got != want {
		t.Errorf("result =\n%s\nwant\n%s", got, want)
	}
	if writes := r.SocketRequests("/role"); len(writes) != 1 || !strings.Contains(string(writes[0].Body), `"INFRA.infra-lead"`) {
		t.Errorf("role writes %v, want one naming INFRA.infra-lead", writes)
	}

	fixed := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
	fixed.Socket.Script(http.MethodPost, "/role", agentsockettest.Answer{Status: http.StatusConflict, Body: `{"code":"role_fixed","error":"Legion gave this agent the role infra-lead, and it stays"}`})
	if text := fail(t, open(t, fixed), "envoy_role_set", map[string]any{"role": "other"}); !strings.HasPrefix(text, "role_fixed: ") || !strings.Contains(text, "Legion gave this agent the role infra-lead") {
		t.Errorf("role_fixed refusal = %q", text)
	}
}

func TestTheReplyAddressNamesDirectSendsAndWhoami(t *testing.T) {
	for _, tc := range agentsockettest.ReplyAddressCases(sessionA, listenerclienttest.TaskAlias(sessionA, "task")) {
		t.Run(tc.Name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, tc.Member))
			scriptListenerWrites(r)
			session := open(t, r)
			sameJSON(t, "envoy_whoami", succeed(t, session, "envoy_whoami", nil), `{"session_id":"`+tc.Direct+`","machine_id":"pod-3f","dir":"/work/src/legion"}`)
			succeed(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
			succeed(t, session, "envoy_publish", map[string]any{"topic": "notifications.team.example", "message": "hi"})
			sends, publishes := r.Requests("/v1/messages/send"), r.Requests("/v1/messages/publish")
			if len(sends) != 1 || len(publishes) != 1 {
				t.Fatalf("%d sends and %d publishes, want one each", len(sends), len(publishes))
			}
			if got, _ := decoded(t, sends[0].Body)["source_session"].(string); got != tc.Direct {
				t.Errorf("the send names source_session %q, want %q", got, tc.Direct)
			}
			if got, _ := decoded(t, publishes[0].Body)["source_session"].(string); got != sessionA {
				t.Errorf("the publish names source_session %q, want the session %s", got, sessionA)
			}
		})
	}
}

func TestAReconnectToAnotherSessionRefusesEveryCall(t *testing.T) {
	turn := `,"turn_mode":"assigned"`
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, turn), socketSession(sessionB, turn), socketSession(sessionA, turn))
	r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[{"id":"m-1","from":"agent:` + sessionC + `","text":"for B"}]}`})
	r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: added})
	session := open(t, r)
	succeed(t, session, "envoy_whoami", nil)
	r.Socket.Stop()
	r.Socket.Start()
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"envoy_inbox", nil},
		{"envoy_subscribe", map[string]any{"topics": []any{"notifications.team.example"}}},
		{"envoy_whoami", nil},
	} {
		text := fail(t, session, tc.tool, tc.args)
		if !strings.HasPrefix(text, "SESSION_CHANGED: ") || strings.Contains(text, "for B") {
			t.Errorf("%s after the reconnect: %q; want SESSION_CHANGED and none of B's messages", tc.tool, text)
		}
	}
	if reads, writes := r.SocketRequests("/inbox"), r.SocketRequests("/subscribe"); len(reads) != 0 || len(writes) != 0 {
		t.Errorf("after the change of session the socket saw %d inbox reads and %d writes, want none", len(reads), len(writes))
	}
}

func TestAReconnectDuringAnInboxReadReturnsNoneOfTheOtherSessionsMessages(t *testing.T) {
	var mu sync.Mutex
	owner := sessionA
	var inboxes []string
	writes := 0
	r := envoyopstest.New(t)
	r.Env["ENVOY_AGENT_SOCKET"] = serveSocket(t, func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		mu.Lock()
		current := owner
		switch req.Method + " " + req.URL.Path {
		case "GET /inbox":
			inboxes = append(inboxes, current)
			if current == sessionA {
				owner = sessionB
			}
		case "POST /subscribe":
			writes++
		}
		mu.Unlock()
		switch req.Method + " " + req.URL.Path {
		case "GET /session":
			answerJSON(w, socketSession(current, `,"turn_mode":"assigned"`).Body)
		case "GET /inbox":
			if current == sessionA {
				if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
					_ = conn.Close()
				}
				return
			}
			answerJSON(w, `{"messages":[{"id":"m-1","from":"agent:`+sessionC+`","text":"for B"}]}`)
		case "POST /subscribe":
			answerJSON(w, added)
		default:
			http.NotFound(w, req)
		}
	})
	session := open(t, r)
	cut, failed := call(t, session, "envoy_inbox", nil)
	if !failed || strings.Contains(cut, "for B") {
		t.Errorf("the read the owner change cut off: %q (error %t); want a failure with none of B's messages", cut, failed)
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"envoy_inbox", nil},
		{"envoy_subscribe", map[string]any{"topics": []any{"notifications.team.example"}}},
	} {
		if text, _ := call(t, session, tc.tool, tc.args); !strings.HasPrefix(text, "SESSION_CHANGED: ") || strings.Contains(text, "for B") {
			t.Errorf("%s after the owner change: %q; want SESSION_CHANGED and none of B's messages", tc.tool, text)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(inboxes, []string{sessionA}) || writes != 0 {
		t.Errorf("the socket saw inbox reads while it answered for %v and %d writes; want A's one read and no write", inboxes, writes)
	}
}

func TestTheFirstValidSessionBindsAfterARefusedStart(t *testing.T) {
	subscribe := map[string]any{"topics": []any{"notifications.team.example"}}
	for _, start := range agentsockettest.FirstBindingStarts() {
		t.Run(start.Body, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", start, socketSession(sessionA, ""), socketSession(sessionA, ""), socketSession(sessionB, ""))
			r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: added})
			session := open(t, r)
			fail(t, session, "envoy_subscribe", subscribe)
			if n := len(r.SocketRequests("/subscribe")); n != 0 {
				t.Fatalf("the refused start wrote %d times, want none", n)
			}
			succeed(t, session, "envoy_subscribe", subscribe)
			if n := len(r.SocketRequests("/subscribe")); n != 1 {
				t.Fatalf("the first valid session wrote %d times, want one", n)
			}
			if text := fail(t, session, "envoy_subscribe", subscribe); !strings.HasPrefix(text, "SESSION_CHANGED: ") || len(r.SocketRequests("/subscribe")) != 1 {
				t.Errorf("a later session: %q with %d writes; want SESSION_CHANGED and no more writes", text, len(r.SocketRequests("/subscribe")))
			}
		})
	}
	t.Run("two concurrent first writes", func(t *testing.T) {
		inFlight := make(chan struct{})
		var mu sync.Mutex
		started, holding := false, false
		later, writes := 0, 0
		var unknown string
		r := envoyopstest.New(t)
		r.Env["ENVOY_AGENT_SOCKET"] = serveSocket(t, func(w http.ResponseWriter, req *http.Request) {
			_, _ = io.Copy(io.Discard, req.Body)
			switch req.Method + " " + req.URL.Path {
			case "GET /session":
				mu.Lock()
				first, current := !started, sessionA
				switch {
				case first:
					started, holding = true, true
				case holding:
					current = sessionB
				default:
					later++
					if later%3 == 0 {
						current = sessionB
					}
				}
				mu.Unlock()
				if first {
					select {
					case <-inFlight:
					case <-time.After(5 * time.Second):
						mu.Lock()
						unknown = "the second call did not reach the server within 5 s of the first session read, so the writes did not overlap: UNKNOWN"
						mu.Unlock()
					}
					time.Sleep(500 * time.Millisecond)
					mu.Lock()
					holding = false
					mu.Unlock()
				}
				answerJSON(w, socketSession(current, "").Body)
			case "POST /subscribe":
				mu.Lock()
				writes++
				mu.Unlock()
				answerJSON(w, added)
			default:
				http.NotFound(w, req)
			}
		})
		config := r.Config()
		config.SocketTimeout = 10 * time.Second
		server, err := envoytools.NewServer(envoytools.Options{Config: config})
		if err != nil {
			t.Fatal(err)
		}
		var calls sync.Mutex
		entered := 0
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/call" {
					calls.Lock()
					entered++
					if entered == 2 {
						close(inFlight)
					}
					calls.Unlock()
				}
				return next(ctx, method, req)
			}
		})
		session := connectServer(t, server)
		var wait sync.WaitGroup
		texts := make([]string, 2)
		failed := make([]bool, 2)
		for i := range texts {
			wait.Go(func() { texts[i], failed[i] = call(t, session, "envoy_subscribe", subscribe) })
		}
		wait.Wait()
		mu.Lock()
		defer mu.Unlock()
		if unknown != "" {
			t.Fatal(unknown)
		}
		succeeded := 0
		for i := range texts {
			switch {
			case !failed[i]:
				succeeded++
			case !strings.HasPrefix(texts[i], "SESSION_CHANGED: "):
				t.Errorf("a concurrent first write: %q; want success or SESSION_CHANGED", texts[i])
			}
		}
		if succeeded != 1 || writes != 1 {
			t.Errorf("%d successes and %d writes from two overlapping first writes (%q); want one owner bound, with one write", succeeded, writes, texts)
		}
	})
}

func TestALostLocalWriteIsReportedUnknownAndNotRepeated(t *testing.T) {
	tools := map[string]struct {
		tool string
		args map[string]any
	}{
		"/subscribe":   {"envoy_subscribe", map[string]any{"topics": []any{"notifications.team.example"}}},
		"/unsubscribe": {"envoy_unsubscribe", map[string]any{"topics": []any{"notifications.team.example"}}},
		"/role":        {"envoy_role_set", map[string]any{"role": "lead"}},
	}
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			tc, ok := tools[route]
			if !ok {
				t.Fatalf("no tool writes %s in this test: UNKNOWN", route)
			}
			r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
			r.Socket.Script(http.MethodPost, route, agentsockettest.Answer{Drop: true}, agentsockettest.Answer{Body: `{}`})
			if text := fail(t, open(t, r), tc.tool, tc.args); !strings.Contains(text, "\nApplied: unknown\n") {
				t.Errorf("%s: %q; want an outcome reported unknown", tc.tool, text)
			}
			if writes := r.SocketRequests(route); len(writes) != 1 {
				t.Errorf("%d writes to %s, want exactly one", len(writes), route)
			}
		})
	}
}

func TestAGoHarnessSendsOnlyWhatItsTurnGrants(t *testing.T) {
	g := agentsockettest.NewGrantCase(t)
	grant, err := json.Marshal(map[string]string{"recipient": g.Recipient, "delivery": g.Delivery, "route": g.Route, "destination": g.Destination})
	if err != nil {
		t.Fatal(err)
	}
	if g.Route != "envoy.send" {
		t.Fatalf("the grant case grants %s, and this test sends only envoy.send: UNKNOWN", g.Route)
	}
	r := envoyopstest.New(t).WithSocket(t, "go-harness",
		agentsockettest.Answer{Status: http.StatusConflict, Body: `{"code":"turn_over","error":"turn ended"}`},
		socketSession(sessionA, `,"turn_mode":"message","reply_grant":`+string(grant)))
	scriptListenerWrites(r)
	session := open(t, r)
	if text := fail(t, session, "envoy_send", map[string]any{"session_id": g.Destination, "message": "hi"}); !strings.HasPrefix(text, "turn_over: ") {
		t.Errorf("an ended turn: %q; want turn_over", text)
	}
	fail(t, session, "envoy_send", map[string]any{"session_id": sessionC, "message": "hi"})
	fail(t, session, "envoy_publish", map[string]any{"topic": "notifications.team.example", "message": "hi"})
	if n := len(r.Requests("/v1/messages/send")) + len(r.Requests("/v1/messages/publish")); n != 0 {
		t.Fatalf("%d writes before the granted one, want none", n)
	}
	succeed(t, session, "envoy_send", map[string]any{"session_id": g.Destination, "message": "hi"})
	sends := r.Requests("/v1/messages/send")
	if len(sends) != 1 {
		t.Fatalf("%d sends, want the one granted", len(sends))
	}
	body := decoded(t, sends[0].Body)
	if body["target_session"] != g.Destination || body["idempotency_key"] != g.Key {
		t.Errorf("the granted send %s, want target %s with key %s", sends[0].Body, g.Destination, g.Key)
	}
	succeed(t, session, "envoy_send", map[string]any{"session_id": g.Destination, "message": "hi", "idempotency_key": g.Key})
	if sends = r.Requests("/v1/messages/send"); len(sends) != 2 || decoded(t, sends[1].Body)["idempotency_key"] != g.Key {
		t.Errorf("a resend under the grant's key: %d sends; want a second one with key %s", len(sends), g.Key)
	}
	if text := fail(t, session, "envoy_send", map[string]any{"session_id": g.Destination, "message": "hi", "idempotency_key": "0123456789abcdef0123456789abcdef"}); !strings.HasPrefix(text, "refused: ") {
		t.Errorf("a send under another 32-digit key: %q; want the socket's refusal", text)
	}
	if n := len(r.Requests("/v1/messages/send")); n != 2 {
		t.Errorf("%d sends after a key the grant does not give, want two", n)
	}
}

func TestAGoHarnessTurnWithoutAGrantSendsNothing(t *testing.T) {
	for i, answer := range agentsockettest.UngrantedSessions() {
		answer.Body = strings.Replace(answer.Body, `"session":"A"`, `"session":"`+sessionA+`"`, 1)
		if !strings.Contains(answer.Body, sessionA) {
			t.Fatalf("ungranted answer %d names no session A to replace: UNKNOWN", i)
		}
		r := envoyopstest.New(t).WithSocket(t, "go-harness", answer)
		scriptListenerWrites(r)
		session := open(t, r)
		fail(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
		fail(t, session, "envoy_publish", map[string]any{"topic": "notifications.team.example", "message": "hi"})
		if n := len(r.Requests("/v1/messages/send")) + len(r.Requests("/v1/messages/publish")); n != 0 {
			t.Errorf("ungranted answer %s: %d writes, want none", answer.Body, n)
		}
	}
}

func TestAKeyOf32DigitsWithoutAGrantIsSentAsTheCallerGaveIt(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
	scriptListenerWrites(r)
	text, failed := call(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": key})
	sends := r.Requests("/v1/messages/send")
	if failed || len(sends) != 1 || decoded(t, sends[0].Body)["idempotency_key"] != key {
		t.Errorf("a send under %s on a socket with no grant: %q (error %t) with %d sends; want one send under that key", key, text, failed, len(sends))
	}
}

func TestATerminalAndAToolClientOnOneSocketMakeOneRegistration(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, `,"topics":[{"topic":"notifications.team.example","source":"both"}]`))
	r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: added})
	r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["notifications.team.example"],"kept":[]}`})
	r.Socket.Script(http.MethodPost, "/role", agentsockettest.Answer{Body: `{"role":"lead","released":"","warnings":[]}`})
	r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[]}`})
	scriptListenerWrites(r)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, "m-2", "h-2", "")))
	r.Listener.Script(http.MethodGet, "/v1/roles/lead", listenerclienttest.Answer{Body: `{"role":"lead","holder":"` + sessionB + `","host":"h","last_seen":1762000000000,"state":"live","holder_state":"live"}`})
	r.Listener.Script(http.MethodPost, "/v1/interests/subscribe", listenerclienttest.Answer{Body: `{"session_id":"` + sessionA + `","topics":["notifications.team.example"]}`})
	terminalRegisters := func() int {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.Listener.URL()+"/v1/interests/subscribe",
			strings.NewReader(`{"session_id":"`+sessionA+`","topics":["notifications.team.example"]}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("User-Agent", "terminal")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		return response.StatusCode
	}
	if status := terminalRegisters(); status != http.StatusOK {
		t.Fatalf("the terminal's registration got %d, want 200, so the socket has no registration to share", status)
	}
	terminalCommand, err := envoyops.New(r.Config())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := terminalCommand.Follow(t.Context(), []string{"notifications.team.example"}); err != nil {
		t.Fatalf("the terminal's command follows through the socket: %v", err)
	}
	session := open(t, r)
	for _, name := range listed(t, session) {
		if args, ok := standaloneArguments[name]; ok && name != "slack_post" && !strings.HasPrefix(name, "envoy_config") {
			if text, failed := call(t, session, name, args); failed {
				t.Errorf("%s through the shared socket: %q; want it to work", name, text)
			}
		}
	}
	terminal := func(request listenerclienttest.Request) bool {
		return request.Header.Get("User-Agent") == "terminal" && request.Method == http.MethodPost && request.Path == "/v1/interests/subscribe"
	}
	checked, registered := 0, 0
	for _, request := range r.Listener.Requests() {
		switch {
		case terminal(request):
			registered++
		case allowedListenerRoute(request):
			checked++
		default:
			t.Errorf("beside the terminal's registration, the listener got %s %s, which an agent without a shell may not call", request.Method, request.Path)
		}
	}
	if checked == 0 {
		t.Error("the tool client made no listener request, so no route was checked: UNKNOWN")
	}
	if registered != 1 {
		t.Errorf("%d registrations from the terminal; want its one", registered)
	}
	for route, want := range map[string]int{"/subscribe": 2, "/unsubscribe": 1, "/role": 1} {
		if writes := r.SocketRequests(route); len(writes) != want {
			t.Errorf("%d socket writes to %s, want %d, each through the terminal's registration", len(writes), route, want)
		}
	}
	if status := terminalRegisters(); status != http.StatusOK {
		t.Fatalf("control: the terminal's second registration got %d, want 200", status)
	}
	if got := slices.DeleteFunc(r.Listener.Requests(), func(request listenerclienttest.Request) bool { return !terminal(request) }); len(got) != 2 {
		t.Errorf("control: after a second terminal registration the count sees %d, want 2", len(got))
	}
}

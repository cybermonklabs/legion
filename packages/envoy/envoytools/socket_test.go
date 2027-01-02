package envoytools_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

const added = `{"added":["notifications.team.example"],"already":[],"refused":[],"warnings":[]}`

func scriptListenerWrites(r *envoyopstest.Rig) {
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
	r.Listener.Script(http.MethodPost, "/v1/messages/publish", listenerclienttest.Answer{Body: `{"event_id":"e-2","topic":"notifications.team.example","recipients":1}`})
}

// The expected results are the socket's answers (agentsocket.SubscribeAnswer and UnsubscribeAnswer),
// the shapes of main's SubscribeAnswer and UnsubscribeAnswer (packages/envoy-client/src/host/
// follow-answers.ts:8-21 at fc89d94ba358), which ruling 111m makes rows P1 and P10 of spec v109 R17.
func TestSubscribeGivesTheSocketsAnswerWithEveryArray(t *testing.T) {
	infraAll := `{"topic":"notifications.team.infra.all","source":"both"}`
	refused := `{"added":["notifications.team.example"],"already":[],"refused":[{"topic":"notifications.github.acme.private.pr.7","reason":"repository_not_in_project"}],"warnings":["w1"]}`
	failed := `{"added":["notifications.team.example"],"already":[],"refused":[],"warnings":[],"registration_error":"not connected to Envoy: this holds from the next connection"}`
	for _, tc := range []struct{ name, followed, answer, want string }{
		{"refused and warned", infraAll, refused, refused},
		{"a followed topic refused", infraAll + `,{"topic":"notifications.github.acme.private.pr.7","source":"live"}`, refused, refused},
		{"all added", infraAll, added, added},
		{"registration failed", infraAll, failed, failed},
		{"arrays the socket leaves out or sends as null", infraAll,
			`{"added":["notifications.team.example"],"already":null}`,
			`{"added":["notifications.team.example"],"already":[],"refused":[],"warnings":[]}`},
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
			if reads := r.SocketRequests("/session"); len(reads) != 2 {
				t.Errorf("%d GET /session, want 2: the first read and the read again before the write (R10, ruling 111k)", len(reads))
			}
			if contacts := r.Listener.Requests(); len(contacts) != 0 {
				t.Errorf("a socket subscribe made listener requests: %v", contacts)
			}
		})
	}
}

func TestSubscribeWithNoTopicsReadsTheSessionAndGivesFourEmptyArrays(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, `,"topics":[{"topic":"notifications.team.infra.all","source":"both"}],"refused":[]`))
	got := succeed(t, open(t, r), "envoy_subscribe", map[string]any{"topics": []any{}})
	if want := `{"added":[],"already":[],"refused":[],"warnings":[]}`; got != want {
		t.Errorf("result = %s, want %s", got, want)
	}
	if reads, writes := len(r.SocketRequests("/session")), len(r.SocketRequests("/subscribe")); reads != 1 || writes != 0 {
		t.Errorf("%d GET /session and %d POST /subscribe, want the one identity read and no write", reads, writes)
	}
}

func TestUnsubscribeGivesWhatTheSocketKept(t *testing.T) {
	kept := `{"removed":["notifications.team.example"],"kept":["notifications.agent.` + sessionA + `"]}`
	failed := `{"removed":["notifications.team.example"],"kept":["notifications.agent.` + sessionA + `"],"registration_error":"not connected to Envoy: this holds from the next connection"}`
	for _, tc := range []struct {
		name         string
		args         map[string]any
		sent         []string
		answer, want string
	}{
		{"every topic", map[string]any{}, nil, kept, kept},
		{"named topics", map[string]any{"topics": []any{"notifications.team.example"}}, []string{"notifications.team.example"}, kept, kept},
		{"a failed registration", map[string]any{"topics": []any{"notifications.team.example"}}, []string{"notifications.team.example"}, failed, failed},
		{"arrays the socket leaves out", map[string]any{"topics": []any{"notifications.team.example"}}, []string{"notifications.team.example"}, `{}`, `{"removed":[],"kept":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
			r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: tc.answer})
			got := succeed(t, open(t, r), "envoy_unsubscribe", tc.args)
			if got != tc.want {
				t.Errorf("result = %s, want %s", got, tc.want)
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

func sessionReadsBefore(t *testing.T, requests []agentsockettest.Request, method, path string) (before, after int) {
	t.Helper()
	at := slices.IndexFunc(requests, func(r agentsockettest.Request) bool { return r.Method == method && r.Path == path })
	if at < 0 {
		t.Fatalf("the socket saw no %s %s among %d requests", method, path, len(requests))
	}
	for i, r := range requests {
		if r.Method == http.MethodGet && r.Path == "/session" {
			if i < at {
				before++
			} else {
				after++
			}
		}
	}
	return before, after
}

func TestARoleClaimGivesTheTopicsThatTheSocketListsAfterTheClaim(t *testing.T) {
	agentInbox := `{"topic":"notifications.agent.` + sessionA + `","source":"both"}`
	before := socketSession(sessionA, `,"topics":[`+agentInbox+`],"refused":[]`)
	claim := agentsockettest.Answer{Body: `{"role":"capture-free","warnings":[]}`}
	probe := envoyopstest.New(t).WithSocket(t, "", before)
	probe.Socket.Script(http.MethodPost, "/role", claim)
	succeed(t, open(t, probe), "envoy_role_set", map[string]any{"role": "capture-free"})
	reads, _ := sessionReadsBefore(t, probe.Socket.Requests(), http.MethodPost, "/role")
	if reads == 0 {
		t.Fatal("the claim read no GET /session before its POST /role, so the reads after it cannot be told apart: UNKNOWN")
	}
	for _, tc := range []struct{ name, after, want string }{
		{"the role's topic", socketSession(sessionA, `,"role":"capture-free","topics":[`+agentInbox+`,{"topic":"notifications.role.capture-free","source":"both"}],"refused":[]`).Body,
			`{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.agent.` + sessionA + `","notifications.role.capture-free"],"role":"capture-free"}`},
		{"another session after the claim", agentsockettest.Session(sessionB, `,"connected":true,"topics":[],"refused":[]`).Body, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", append(slices.Repeat([]agentsockettest.Answer{before}, reads), agentsockettest.Answer{Body: tc.after})...)
			r.Socket.Script(http.MethodPost, "/role", claim)
			text, failed := call(t, open(t, r), "envoy_role_set", map[string]any{"role": "capture-free"})
			if tc.want != "" {
				if failed {
					t.Fatalf("envoy_role_set: %q; want a result", text)
				}
				sameJSON(t, "envoy_role_set after the claim", text, tc.want)
			} else if lines := strings.Split(text, "\n"); !failed || !strings.HasPrefix(lines[0], "SESSION_CHANGED: ") || !slices.Contains(lines, "Applied: yes") {
				t.Errorf("envoy_role_set when the read after the claim names another session: %q (error %t); want a SESSION_CHANGED error (spec R10) that says the claim applied", text, failed)
			}
			if _, after := sessionReadsBefore(t, r.Socket.Requests(), http.MethodPost, "/role"); after != 1 {
				t.Errorf("%d GET /session after the POST /role; want the one read that gives the topics after the claim", after)
			}
			if writes := r.SocketRequests("/role"); len(writes) != 1 {
				t.Errorf("%d role writes, want one", len(writes))
			}
			if contacts := r.Listener.Requests(); len(contacts) != 0 {
				t.Errorf("a socket claim made listener requests: %v", contacts)
			}
		})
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
			source, named := decoded(t, sends[0].Body)["source_session"]
			switch {
			case tc.Direct == "" && named:
				t.Errorf("the send names source_session %v; want no source_session member at all", source)
			case tc.Direct != "" && source != tc.Direct:
				t.Errorf("the send names source_session %v, want %q", source, tc.Direct)
			}
			if got, _ := decoded(t, publishes[0].Body)["source_session"].(string); got != sessionA {
				t.Errorf("the publish names source_session %q, want the session %s", got, sessionA)
			}
		})
	}
}

func TestAGoHarnessSendsOnlyWhatItsTurnGrants(t *testing.T) {
	g := agentsockettest.NewGrantCase(t)
	if g.Route != "envoy.send" {
		t.Fatalf("the grant case grants %s, and this test sends only envoy.send: UNKNOWN", g.Route)
	}
	r := envoyopstest.New(t).WithServer(g.Server, "go-harness")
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
	fail(t, session, "envoy_send", map[string]any{"session_id": g.Destination, "message": "hi", "idempotency_key": "0123456789abcdef0123456789abcdef"})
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

func TestAKeyOf32DigitsWithoutAGrantIsRefusedBeforeAnySend(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
	scriptListenerWrites(r)
	text, failed := call(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": key})
	if sends := r.Requests("/v1/messages/send"); !failed || len(sends) != 0 || !strings.Contains(text, "idempotency_key") || !strings.Contains(text, key) {
		t.Errorf("a send under %s with no grant: %q (error %t) with %d sends; want it refused before any send, naming the key (row P6 (b))", key, text, failed, len(sends))
	}
}

func TestAnUpperCaseUUIDKeyIsRefusedBeforeAnySend(t *testing.T) {
	const upper, lower = "019B1D2E-0000-7000-8000-0000000000C1", "019b1d2e-0000-7000-8000-0000000000c1"
	for _, rig := range []struct {
		name string
		r    func() *envoyopstest.Rig
	}{
		{"with a socket", func() *envoyopstest.Rig { return envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, "")) }},
		{"under Oh My Pi without a socket", func() *envoyopstest.Rig { return envoyopstest.New(t).UnderOhMyPi(sessionA) }},
	} {
		t.Run(rig.name, func(t *testing.T) {
			r := rig.r()
			scriptListenerWrites(r)
			session := open(t, r)
			text, failed := call(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": upper})
			if sends := r.Requests(sendRoute); !failed || len(sends) != 0 {
				t.Errorf("a send under the upper-case UUID %s: %q (error %t) with %d sends; want it refused before any send (row P6 (b))", upper, text, failed, len(sends))
			}
			if failed {
				problemLines(t, text, "envoy_send", [][]string{{"idempotency_key", upper}})
			}
			succeed(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": lower})
			if keys := sendKeys(t, r.Requests(sendRoute)); len(keys) != 1 || keys[0] != lower {
				t.Errorf("control: a send under the lower-case UUID %s made sends under keys %q; want one under it, so a refused send would show", lower, keys)
			}
		})
	}
}

func TestATerminalAndAToolClientOnOneSocketMakeOneRegistration(t *testing.T) {
	for _, k := range socketKinds() {
		t.Run(k.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, k.kind, socketSession(sessionA, `,"topics":[{"topic":"notifications.team.example","source":"both"}]`+k.member(sessionA)))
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
		})
	}
}

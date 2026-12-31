package envoytools_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/envoytools/envoytoolstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

func openWith(t *testing.T, r *envoyopstest.Rig, choices envoytools.Choices) *mcp.ClientSession {
	t.Helper()
	return connect(t, envoytools.Options{Config: r.Config(), Choices: choices})
}

func callWithoutArguments(t *testing.T, options envoytools.Options, name string) (string, bool) {
	t.Helper()
	server, err := envoytools.NewServer(options)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := server.Connect(t.Context(), serverEnd, nil); err != nil {
		t.Fatalf("server Connect: %v", err)
	}
	conn, err := clientEnd.Connect(t.Context())
	if err != nil {
		t.Fatalf("client end Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	exchange := func(id, method, params string) *jsonrpc.Response {
		requestID, err := jsonrpc.MakeID(id)
		if err != nil {
			t.Fatalf("MakeID: %v", err)
		}
		if err := conn.Write(t.Context(), &jsonrpc.Request{ID: requestID, Method: method, Params: json.RawMessage(params)}); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		for {
			message, err := conn.Read(t.Context())
			if err != nil {
				t.Fatalf("%s: %v", method, err)
			}
			if response, ok := message.(*jsonrpc.Response); ok && response.ID == requestID {
				return response
			}
		}
	}
	if response := exchange("1", "initialize", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"envoytools-test","version":"1"}}`); response.Error != nil {
		t.Fatalf("initialize: %v", response.Error)
	}
	if err := conn.Write(t.Context(), &jsonrpc.Request{Method: "notifications/initialized", Params: json.RawMessage(`{}`)}); err != nil {
		t.Fatalf("notifications/initialized: %v", err)
	}
	response := exchange("2", "tools/call", `{"name":"`+name+`"}`)
	if response.Error != nil {
		t.Fatalf("%s without arguments: protocol error %v", name, response.Error)
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil || len(result.Content) != 1 {
		t.Fatalf("%s without arguments: result %s (%v), want one text", name, response.Result, err)
	}
	return result.Content[0].Text, result.IsError
}

func listed(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func protocolError(t *testing.T, session *mcp.ClientSession, name string) *jsonrpc.Error {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
	if err == nil {
		t.Fatalf("%s: result %v, want a JSON-RPC error", name, result)
	}
	var wire *jsonrpc.Error
	if !errors.As(err, &wire) {
		t.Fatalf("%s: %v (%T), want a JSON-RPC error", name, err, err)
	}
	return wire
}

const refusedTopic = `{"topic":"notifications.github.acme.private.pr.7","reason":"repository_not_in_project"}`

func TestListRefusalsChangeAndAlternative(t *testing.T) {
	interests := `"interests":[{"topic":"notifications.team.example","source":"registry"}]`
	for _, tc := range []struct {
		choices envoytools.Choices
		want    string
	}{
		{envoytools.Choices{}, `{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.example"],` + interests + `,"refused":[` + refusedTopic + `],"registrationError":"envoy said no"}`},
		{envoytools.Choices{DeclineP2: true}, `{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.example"],` + interests + `}`},
	} {
		r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, `,"topics":[{"topic":"notifications.team.example","source":"registry"}],"refused":[`+refusedTopic+`],"registration_error":"envoy said no"`))
		sameJSON(t, "envoy_list", succeed(t, openWith(t, r, tc.choices), "envoy_list", nil), tc.want)
	}
}

func TestRoleSetMembersChangeAndAlternative(t *testing.T) {
	row := `{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":[]`
	for _, tc := range []struct {
		choices envoytools.Choices
		want    string
	}{
		{envoytools.Choices{}, row + `,"role":"infra-lead","released":"infra-helper","warnings":["w1"]}`},
		{envoytools.Choices{DeclineP4: true}, row + `,"warnings":["w1"]}`},
	} {
		r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
		r.Socket.Script(http.MethodPost, "/role", agentsockettest.Answer{Body: `{"role":"infra-lead","released":"infra-helper","warnings":["w1"]}`})
		if got := succeed(t, openWith(t, r, tc.choices), "envoy_role_set", map[string]any{"role": "infra-lead"}); got != tc.want {
			t.Errorf("%+v: %s, want %s", tc.choices, got, tc.want)
		}
	}
}

func TestWhoamiAddressChangeAndAlternative(t *testing.T) {
	alias := listenerclienttest.TaskAlias(sessionA, "task")
	for _, tc := range []struct {
		choices envoytools.Choices
		want    string
	}{
		{envoytools.Choices{}, alias},
		{envoytools.Choices{DeclineP5: true}, sessionA},
	} {
		r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, `,"reply_address":"`+alias+`"`))
		sameJSON(t, "envoy_whoami", succeed(t, openWith(t, r, tc.choices), "envoy_whoami", nil), `{"session_id":"`+tc.want+`","machine_id":"pod-3f","dir":"/work/src/legion"}`)
	}
}

func TestAKeptSendGivesItsKeptResult(t *testing.T) {
	kept := `{"event_id":"e-9","recipient":"` + sessionB + `","kept":true,"kept_until":1798696800000}`
	send := func(choices envoytools.Choices) string {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusAccepted, Body: kept})
		return succeed(t, openWith(t, r, choices), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
	}

	var changed struct {
		Message   string `json:"message"`
		EventID   string `json:"event_id"`
		Recipient string `json:"recipient"`
		State     string `json:"state"`
		KeptUntil int64  `json:"kept_until"`
	}
	text := send(envoytools.Choices{})
	if err := json.Unmarshal([]byte(text), &changed); err != nil {
		t.Fatal(err)
	}
	if changed.State != "kept" || changed.KeptUntil != 1798696800000 || changed.EventID != "e-9" || changed.Recipient != sessionB ||
		!strings.Contains(changed.Message, "2026-12-31T06:00:00.000Z") || strings.HasPrefix(changed.Message, "sent ") {
		t.Errorf("change: %s; want state kept until 2026-12-31T06:00:00.000Z, not sent", text)
	}

	for _, body := range []string{`{}`, `null`, `{"event_id":"e-9","kept":"yes"}`} {
		for _, choices := range []envoytools.Choices{{}} {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusAccepted, Body: body})
			text, failed := call(t, openWith(t, r, choices), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
			if !failed || !strings.HasPrefix(text, "INVALID_ANSWER: ") || !strings.Contains(text, "\nApplied: answer_lost\n") {
				t.Errorf("%+v, a kept message whose receipt is %s: %q (error %t); want INVALID_ANSWER with its answer lost", choices, body, text, failed)
			}
		}
	}
}

func TestAnUncertainPublishChangeAndAlternative(t *testing.T) {
	for _, choices := range []envoytools.Choices{{}, {DeclineP6a: true}} {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		failedAnswer := listenerclienttest.Answer{Status: http.StatusInternalServerError, Body: `{"code":"internal","error":"the listener failed"}`}
		r.Listener.Script(http.MethodPost, "/v1/messages/publish", failedAnswer, failedAnswer)
		text, failed := call(t, openWith(t, r, choices), "envoy_publish", map[string]any{"topic": "notifications.team.example", "message": "hi"})
		if len(r.Requests("/v1/messages/publish")) == 0 {
			t.Errorf("%+v: no publish reached the listener (%q): UNKNOWN", choices, text)
			continue
		}
		lower := strings.ToLower(text)
		if !failed || strings.Contains(lower, "same idempotency key") || strings.Contains(lower, "send it again") {
			t.Errorf("%+v, a publish the listener answered 500: %q (error %t); want a failure that does not resend under a key the tool cannot take", choices, text, failed)
		}
		if choices.DeclineP6a {
			if !strings.Contains(lower, "the listener failed") || strings.Contains(text, "\n") {
				t.Errorf("alternative: %q; want today's one line with the listener's error", text)
			}
			continue
		}
		if !strings.Contains(text, "\nApplied: unknown") {
			t.Errorf("change: %q gives no unknown outcome, so the uncertain case was not reached: UNKNOWN", text)
		}
	}
}

func TestLocalToolsWithoutASocketRefuseWithNoRequest(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, envoyopstest.Machine, envoyopstest.Machine, "")))
	changed := open(t, r)
	listedChanged := listed(t, changed)
	for _, name := range envoytoolstest.Local {
		if !slices.Contains(listedChanged, name) {
			t.Errorf("change: %s is not listed", name)
		}
		before, trades := r.Listener.Requests(), r.Broker.Sessions()
		if text := fail(t, changed, name, standaloneArguments[name]); !strings.HasPrefix(text, "NO_SOCKET: ") || !strings.Contains(text, " "+name+" ") {
			t.Errorf("change: %s refused with %q, want NO_SOCKET naming the tool as it is spelled", name, text)
		}
		if after := r.Listener.Requests(); len(after) != len(before) || len(r.Broker.Sessions()) != len(trades) {
			t.Errorf("change: %s refused with NO_SOCKET after listener requests %v and %d credential trades; want none", name, after[len(before):], len(r.Broker.Sessions())-len(trades))
		}
	}
	before := r.Listener.Requests()
	succeed(t, changed, "envoy_sessions", map[string]any{})
	if after := r.Listener.Requests(); len(after) != len(before)+1 || after[len(before)].Method != http.MethodGet || after[len(before)].Path != "/v1/sessions" {
		t.Errorf("control: envoy_sessions made listener requests %v, want one GET /v1/sessions", after[len(before):])
	}
	if registered := registrations(r.Listener.Requests()); len(registered) != 0 {
		t.Errorf("registration requests: %v", registered)
	}
}

func TestUnsubscribeKeptChangeAndAlternative(t *testing.T) {
	for _, tc := range []struct {
		choices envoytools.Choices
		want    string
	}{
		{envoytools.Choices{}, `{"removed":["notifications.team.example"],"kept":["notifications.agent.` + sessionA + `","notifications.role.infra-lead"]}`},
		{envoytools.Choices{DeclineP10: true}, `{"removed":["notifications.team.example"],"kept":[]}`},
	} {
		r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
		r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["notifications.team.example"],"kept":["notifications.agent.` + sessionA + `","notifications.role.infra-lead"]}`})
		if got := succeed(t, openWith(t, r, tc.choices), "envoy_unsubscribe", map[string]any{}); got != tc.want {
			t.Errorf("%+v: %s, want %s", tc.choices, got, tc.want)
		}
	}
}

func description(t *testing.T, session *mcp.ClientSession, name string) string {
	t.Helper()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == name {
			return tool.Description
		}
	}
	t.Fatalf("the server lists no %s: UNKNOWN", name)
	return ""
}

func TestEachAlternativeDescribesOnlyWhatItGives(t *testing.T) {
	for _, tc := range []struct {
		choices      envoytools.Choices
		tool, member string
	}{
		{envoytools.Choices{DeclineP1: true}, "envoy_subscribe", "`refused`"},
		{envoytools.Choices{DeclineP10: true}, "envoy_unsubscribe", "own inbox"},
		{envoytools.Choices{DeclineP3a: true}, "envoy_inbox", "agent:<session>"},
		{envoytools.Choices{DeclineP3b: true}, "envoy_inbox", "`state`"},
		{envoytools.Choices{DeclineP4: true}, "envoy_role_set", "`released`"},
		{envoytools.Choices{DeclineP5: true}, "envoy_whoami", "reply address"},
	} {
		r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
		if change := description(t, open(t, r), tc.tool); !strings.Contains(change, tc.member) {
			t.Errorf("control: the change's %s description does not name %s, so the check cannot fail: UNKNOWN", tc.tool, tc.member)
		}
		if alternative := description(t, openWith(t, r, tc.choices), tc.tool); strings.Contains(alternative, tc.member) {
			t.Errorf("%+v: the %s description names %s, which this form does not give:\n%s", tc.choices, tc.tool, tc.member, alternative)
		}
	}
}

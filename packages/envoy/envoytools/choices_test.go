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

func TestSubscribeRefusalsChangeAndAlternative(t *testing.T) {
	for _, tc := range []struct {
		choices envoytools.Choices
		want    string
	}{
		{envoytools.Choices{}, `{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.example"],"refused":[` + refusedTopic + `]}`},
		{envoytools.Choices{SubscribeWithoutRefusals: true}, `{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.example"]}`},
	} {
		r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
		r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["notifications.team.example"],"already":[],"refused":[` + refusedTopic + `],"warnings":[]}`})
		got := succeed(t, openWith(t, r, tc.choices), "envoy_subscribe", map[string]any{"topics": []any{"notifications.team.example", "notifications.github.acme.private.pr.7"}})
		if got != tc.want {
			t.Errorf("%+v: %s, want %s", tc.choices, got, tc.want)
		}
	}
}

func TestListRefusalsChangeAndAlternative(t *testing.T) {
	interests := `"interests":[{"topic":"notifications.team.example","source":"registry"}]`
	for _, tc := range []struct {
		choices envoytools.Choices
		want    string
	}{
		{envoytools.Choices{}, `{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.example"],` + interests + `,"refused":[` + refusedTopic + `],"registrationError":"envoy said no"}`},
		{envoytools.Choices{ListWithoutRefusals: true}, `{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.example"],` + interests + `}`},
	} {
		r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, `,"topics":[{"topic":"notifications.team.example","source":"registry"}],"refused":[`+refusedTopic+`],"registration_error":"envoy said no"`))
		sameJSON(t, "envoy_list", succeed(t, openWith(t, r, tc.choices), "envoy_list", nil), tc.want)
	}
}

func TestInboxSenderChangeAndAlternative(t *testing.T) {
	for _, tc := range []struct {
		choices envoytools.Choices
		want    string
	}{
		{envoytools.Choices{}, `[{"event_id":"m-1","at":"2026-12-30T05:01:12Z","from":"agent:` + sessionB + `","summary":"Use main.","topic":"notifications.agent.` + sessionA + `","state":"waiting"},` +
			`{"event_id":"m-2","at":"2026-12-30T05:02:00Z","from":"dispatch","summary":"INFRA-1 moved.","topic":"notifications.dispatch.issue.INFRA.INFRA-1","state":"saved"}]`},
		{envoytools.Choices{InboxBareSender: true}, `[{"event_id":"m-1","at":"2026-12-30T05:01:12Z","from":"` + sessionB + `","summary":"Use main."},` +
			`{"event_id":"m-2","at":"2026-12-30T05:02:00Z","from":"dispatch","summary":"INFRA-1 moved."}]`},
	} {
		r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
		r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[` +
			`{"id":"m-1","at":"2026-12-30T05:01:12Z","from":"agent:` + sessionB + `","topic":"notifications.agent.` + sessionA + `","text":"Use main.","state":"waiting"},` +
			`{"id":"m-2","at":"2026-12-30T05:02:00Z","from":"dispatch","topic":"notifications.dispatch.issue.INFRA.INFRA-1","text":"INFRA-1 moved.","state":"saved"}]}`})
		if got := succeed(t, openWith(t, r, tc.choices), "envoy_inbox", nil); got != tc.want {
			t.Errorf("%+v:\n%s\nwant\n%s", tc.choices, got, tc.want)
		}
	}
}

func TestRoleSetMembersChangeAndAlternative(t *testing.T) {
	row := `{"session_id":"` + sessionA + `","machine_id":"pod-3f","dir":"/work/src/legion","topics":[]`
	for _, tc := range []struct {
		choices envoytools.Choices
		want    string
	}{
		{envoytools.Choices{}, row + `,"role":"infra-lead","released":"infra-helper","warnings":["w1"]}`},
		{envoytools.Choices{RoleSetWithoutRole: true}, row + `,"warnings":["w1"]}`},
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
		{envoytools.Choices{WhoamiSession: true}, sessionA},
	} {
		r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, `,"reply_address":"`+alias+`"`))
		sameJSON(t, "envoy_whoami", succeed(t, openWith(t, r, tc.choices), "envoy_whoami", nil), `{"session_id":"`+tc.want+`","machine_id":"pod-3f","dir":"/work/src/legion"}`)
	}
}

var todaysRefusals = []struct {
	tool string
	args any
	want string
}{
	{"envoy_send", map[string]any{}, `[
  {
    "expected": "string",
    "code": "invalid_type",
    "path": [
      "session_id"
    ],
    "message": "Invalid input: expected string, received undefined"
  },
  {
    "expected": "string",
    "code": "invalid_type",
    "path": [
      "message"
    ],
    "message": "Invalid input: expected string, received undefined"
  }
]`},
	{"envoy_send", map[string]any{"session_id": 5, "message": "hi", "urgency": "now", "expects_reply": "no", "expires_at": 1.5}, `[
  {
    "expected": "string",
    "code": "invalid_type",
    "path": [
      "session_id"
    ],
    "message": "Invalid input: expected string, received number"
  },
  {
    "code": "invalid_value",
    "values": [
      "low",
      "med",
      "high",
      "blocking"
    ],
    "path": [
      "urgency"
    ],
    "message": "Invalid option: expected one of \"low\"|\"med\"|\"high\"|\"blocking\""
  },
  {
    "code": "invalid_value",
    "values": [
      false,
      "optional",
      "required"
    ],
    "path": [
      "expects_reply"
    ],
    "message": "Invalid option: expected one of false|\"optional\"|\"required\""
  },
  {
    "expected": "int",
    "format": "safeint",
    "code": "invalid_type",
    "path": [
      "expires_at"
    ],
    "message": "Invalid input: expected int, received number"
  }
]`},
	{"envoy_publish", map[string]any{"topic": nil, "message": []any{"hi"}}, `[
  {
    "expected": "string",
    "code": "invalid_type",
    "path": [
      "topic"
    ],
    "message": "Invalid input: expected string, received null"
  },
  {
    "expected": "string",
    "code": "invalid_type",
    "path": [
      "message"
    ],
    "message": "Invalid input: expected string, received array"
  }
]`},
	{"envoy_subscribe", map[string]any{"topics": []any{"notifications.team.example", 7}}, `[
  {
    "expected": "string",
    "code": "invalid_type",
    "path": [
      "topics",
      1
    ],
    "message": "Invalid input: expected string, received number"
  }
]`},
	{"slack_post", map[string]any{"channel": "", "text": strings.Repeat("\U0001F600", 2001)}, `[
  {
    "origin": "string",
    "code": "too_small",
    "minimum": 1,
    "inclusive": true,
    "path": [
      "channel"
    ],
    "message": "Too small: expected string to have >=1 characters"
  },
  {
    "origin": "string",
    "code": "too_big",
    "maximum": 4000,
    "inclusive": true,
    "path": [
      "text"
    ],
    "message": "is 2 characters over the 4000-character limit (4002/4000)"
  }
]`},
	{"envoy_sessions", map[string]any{"machine": 5, "dir": true}, `[
  {
    "expected": "string",
    "code": "invalid_type",
    "path": [
      "machine"
    ],
    "message": "Invalid input: expected string, received number"
  },
  {
    "expected": "string",
    "code": "invalid_type",
    "path": [
      "dir"
    ],
    "message": "Invalid input: expected string, received boolean"
  }
]`},
	{"envoy_list", []any{}, `[
  {
    "expected": "object",
    "code": "invalid_type",
    "path": [],
    "message": "Invalid input: expected object, received array"
  }
]`},
}

const todaysAbsentArguments = `[
  {
    "expected": "object",
    "code": "invalid_type",
    "path": [],
    "message": "Invalid input: expected object, received undefined"
  }
]`

const todaysNullArguments = `[
  {
    "expected": "record",
    "code": "invalid_type",
    "path": [
      "params",
      "arguments"
    ],
    "message": "Invalid input: expected record, received null"
  }
]`

func TestErrorTextsChangeAndAlternative(t *testing.T) {
	t.Run("refused arguments", func(t *testing.T) {
		for _, tc := range todaysRefusals {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			if got := fail(t, openWith(t, r, envoytools.Choices{TodaysErrorTexts: true}), tc.tool, tc.args); got != tc.want {
				t.Errorf("%s %v:\n%s\nwant today's\n%s", tc.tool, tc.args, got, tc.want)
			}
			changed := fail(t, open(t, r), tc.tool, tc.args)
			if !strings.HasPrefix(changed, tc.tool+" was not called: ") {
				t.Errorf("%s with the change: %q, want the problem list", tc.tool, changed)
			}
			if contacts := r.Listener.Requests(); len(contacts) != 0 {
				t.Errorf("%s: refused calls made listener requests: %v", tc.tool, contacts)
			}
		}
	})

	t.Run("an unknown tool", func(t *testing.T) {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		today := protocolError(t, openWith(t, r, envoytools.Choices{TodaysErrorTexts: true}), "no_such_tool")
		if today.Message != "Unsupported Envoy tool: no_such_tool" || today.Code != jsonrpc.CodeInternalError {
			t.Errorf("alternative: %d %q, want today's -32603 \"Unsupported Envoy tool: no_such_tool\"", today.Code, today.Message)
		}
		sdk := protocolError(t, open(t, r), "no_such_tool")
		if sdk.Message != `unknown tool "no_such_tool"` || sdk.Code != jsonrpc.CodeInvalidParams {
			t.Errorf("change: %d %q, want the SDK's -32602 unknown tool", sdk.Code, sdk.Message)
		}
	})

	t.Run("absent or null arguments", func(t *testing.T) {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t))
		alternative := envoytools.Options{Config: r.Config(), Choices: envoytools.Choices{TodaysErrorTexts: true}}
		if text, failed := callWithoutArguments(t, alternative, "envoy_sessions"); !failed || text != todaysAbsentArguments {
			t.Errorf("alternative, absent arguments: %q (error %t); want today's error result\n%s", text, failed, todaysAbsentArguments)
		}
		_, err := connect(t, alternative).CallTool(t.Context(), &mcp.CallToolParams{Name: "envoy_sessions", Arguments: json.RawMessage("null")})
		var wire *jsonrpc.Error
		if !errors.As(err, &wire) || wire.Code != jsonrpc.CodeInternalError || wire.Message != todaysNullArguments {
			t.Errorf("alternative, null arguments: %v; want today's -32603\n%s", err, todaysNullArguments)
		}
		if contacts := r.Listener.Requests(); len(contacts) != 0 {
			t.Errorf("the alternative's refused calls made listener requests: %v", contacts)
		}
		if text, failed := callWithoutArguments(t, envoytools.Options{Config: r.Config()}, "envoy_sessions"); failed {
			t.Errorf("change, absent arguments: %q; want them read as {}", text)
		}
		if got, want := fail(t, open(t, r), "envoy_sessions", json.RawMessage("null")), "envoy_sessions was not called: 1 problem\n- arguments must be an object, not null"; got != want {
			t.Errorf("change, null arguments: %q, want %q", got, want)
		}
		if reads := r.Requests("/v1/sessions"); len(reads) != 1 {
			t.Errorf("change: %d listing reads, want one, for the absent arguments read as {}", len(reads))
		}

		socket := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
		socket.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["notifications.team.example"],"kept":[]}`})
		for _, choices := range []envoytools.Choices{{}, {TodaysErrorTexts: true}} {
			options := envoytools.Options{Config: socket.Config(), Choices: choices}
			text, failed := callWithoutArguments(t, options, "envoy_unsubscribe")
			switch {
			case !failed:
				t.Errorf("%+v: envoy_unsubscribe without arguments gave %q, want a refusal", choices, text)
			case choices.TodaysErrorTexts && text != todaysAbsentArguments:
				t.Errorf("alternative: envoy_unsubscribe without arguments gave %q, want today's\n%s", text, todaysAbsentArguments)
			case !choices.TodaysErrorTexts:
				problemLines(t, text, "envoy_unsubscribe", [][]string{{"arguments", "{}"}})
			}
			_, _ = connect(t, options).CallTool(t.Context(), &mcp.CallToolParams{Name: "envoy_unsubscribe", Arguments: json.RawMessage("null")})
			if writes := socket.SocketRequests("/unsubscribe"); len(writes) != 0 {
				t.Errorf("%+v: envoy_unsubscribe with absent or null arguments wrote %d times, want none", choices, len(writes))
			}
		}
		succeed(t, openWith(t, socket, envoytools.Choices{}), "envoy_unsubscribe", map[string]any{})
		if writes := socket.SocketRequests("/unsubscribe"); len(writes) != 1 {
			t.Errorf("control: envoy_unsubscribe with {} wrote %d times, want one", len(writes))
		}
	})

	t.Run("checks today's server does not make", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, `,"topics":[{"topic":"notifications.team.example","source":"both"}]`))
		r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":[],"kept":[]}`})
		scriptListenerWrites(r)
		session := openWith(t, r, envoytools.Choices{TodaysErrorTexts: true})
		succeed(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": "ABC"})
		if sends := r.Requests("/v1/messages/send"); len(sends) != 1 || decoded(t, sends[0].Body)["idempotency_key"] != "ABC" {
			t.Errorf("today's server sends a key that is not a UUID; sends %v", sends)
		}
		sameJSON(t, "subscribe []", succeed(t, session, "envoy_subscribe", map[string]any{"topics": []any{}}),
			`{"session_id":"`+sessionA+`","machine_id":"pod-3f","dir":"/work/src/legion","topics":["notifications.team.example"]}`)
		sameJSON(t, "unsubscribe []", succeed(t, session, "envoy_unsubscribe", map[string]any{"topics": []any{}}), `{"removed":[],"kept":[]}`)
		if writes := len(r.SocketRequests("/subscribe")) + len(r.SocketRequests("/unsubscribe")); writes != 0 {
			t.Errorf("an empty topic list made %d socket writes, want none, as today", writes)
		}
		changed := open(t, r)
		for _, tc := range []struct {
			tool string
			args map[string]any
		}{
			{"envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": "ABC"}},
			{"envoy_subscribe", map[string]any{"topics": []any{}}},
			{"envoy_unsubscribe", map[string]any{"topics": []any{}}},
		} {
			fail(t, changed, tc.tool, tc.args)
		}
	})

	t.Run("a failed operation", func(t *testing.T) {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true})
		session := openWith(t, r, envoytools.Choices{TodaysErrorTexts: true})
		got := fail(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
		sends := r.Requests("/v1/messages/send")
		if len(sends) == 0 {
			t.Fatal("no send reached the listener: UNKNOWN")
		}
		key, _ := decoded(t, sends[0].Body)["idempotency_key"].(string)
		want := "Sending it again with idempotency_key " + key + " within 72 hours is the safe resend: Envoy drops it as a repeat if the first copy arrived " +
			"(a recipient that restarted in between can rarely see it twice)."
		if !strings.HasPrefix(got, "The send to "+sessionB+" is not confirmed delivered. ") || !strings.HasSuffix(got, " It may or may not have arrived. "+want) || strings.Contains(got, "\n") {
			t.Errorf("alternative:\n%s\nwant today's one message that ends %q", got, want)
		}
		changed := fail(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
		if !strings.Contains(changed, "\nApplied: unknown\n") {
			t.Errorf("change: %q, want the problem with its applied line", changed)
		}

		safe := func(key string) string {
			return "Sending it again with idempotency_key " + key + " within 72 hours is the safe resend: Envoy drops it as a repeat if the first copy arrived " +
				"(a recipient that restarted in between can rarely see it twice)."
		}
		unsafe := func(key string) string {
			return "Envoy cannot recognise a resend under idempotency_key " + key + " as a repeat (the key is not a lower-case UUID, or the session id holds a dot): " +
				"ask the recipient whether it arrived before sending it again."
		}
		for _, tc := range []struct {
			name, target, key string
			want              func(string) string
		}{
			{"a key that is not a UUID", sessionB, "ABC", unsafe},
			{"a dotted session id", sessionB + ".task", "", unsafe},
			{"a reply address, which holds no dot", listenerclienttest.TaskAlias(sessionB, "task"), "", safe},
			{"a key of 32 hexadecimal digits", sessionB, "6041bc1025cc00a518507a9545f61e00", safe},
		} {
			lost := envoyopstest.New(t).UnderOhMyPi(sessionA)
			lost.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true})
			args := map[string]any{"session_id": tc.target, "message": "hi"}
			if tc.key != "" {
				args["idempotency_key"] = tc.key
			}
			got := fail(t, openWith(t, lost, envoytools.Choices{TodaysErrorTexts: true}), "envoy_send", args)
			sends := lost.Requests("/v1/messages/send")
			if len(sends) == 0 {
				t.Errorf("%s: no send reached the listener (%q): UNKNOWN", tc.name, got)
				continue
			}
			key, _ := decoded(t, sends[0].Body)["idempotency_key"].(string)
			if want := tc.want(key); !strings.HasPrefix(got, "The send to "+tc.target+" is not confirmed delivered. ") || !strings.HasSuffix(got, " It may or may not have arrived. "+want) {
				t.Errorf("alternative, %s:\n%s\nwant today's message that ends %q", tc.name, got, want)
			}
		}

		const callersKey = "0b6f2f84-8f6e-4a4f-9a43-0f0d8f2c1a77"
		retried := envoyopstest.New(t).UnderOhMyPi(sessionA)
		retried.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Drop: true})
		fail(t, open(t, retried), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": callersKey})
		sends = retried.Requests("/v1/messages/send")
		if len(sends) != 2 {
			t.Fatalf("change: %d attempts of a keyed send whose answers were lost, want two", len(sends))
		}
		for i, send := range sends {
			if got := decoded(t, send.Body)["idempotency_key"]; got != callersKey {
				t.Errorf("change: attempt %d sent idempotency_key %v, want the caller's %s", i+1, got, callersKey)
			}
		}
	})
}

func TestSendKeptChangeAndAlternative(t *testing.T) {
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

	sameJSON(t, "alternative", send(envoytools.Choices{SendKeptAsSent: true}),
		`{"message":"sent e-9 to `+sessionB+` (live)","event_id":"e-9","recipient":"`+sessionB+`","recipient_state":"live","confirmed":true,"state":"connected"}`)

	for _, body := range []string{`{}`, `null`, `{"event_id":"e-9","kept":"yes"}`} {
		for _, choices := range []envoytools.Choices{{}, {SendKeptAsSent: true}} {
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
	const check = "Check whether the message arrived before publishing again: a new publish uses a new key."
	for _, choices := range []envoytools.Choices{{}, {TodaysErrorTexts: true}} {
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
		if choices.TodaysErrorTexts {
			if !strings.Contains(lower, "the listener failed") || strings.Contains(text, "\n") {
				t.Errorf("alternative: %q; want today's one line with the listener's error", text)
			}
			continue
		}
		if !strings.Contains(text, "\nApplied: unknown") {
			t.Errorf("change: %q gives no unknown outcome, so the uncertain case was not reached: UNKNOWN", text)
		}
		if !strings.Contains(text, check) {
			t.Errorf("change: %q; want the check %q", text, check)
		}
	}
}

func TestNewToolsChangeAndAlternative(t *testing.T) {
	today := envoytoolstest.Names(envoytoolstest.Today(t))
	for _, tc := range []struct {
		choices envoytools.Choices
		extra   []string
	}{
		{envoytools.Choices{}, envoytoolstest.Added},
		{envoytools.Choices{BroadcastOnly: true}, []string{"envoy_broadcast"}},
	} {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		session := openWith(t, r, tc.choices)
		got := listed(t, session)
		want := append(slices.Clone(today), tc.extra...)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%+v lists %v, want %v", tc.choices, got, want)
		}
		for _, name := range envoytoolstest.Added {
			if slices.Contains(tc.extra, name) {
				continue
			}
			if wire := protocolError(t, session, name); wire.Code != jsonrpc.CodeInvalidParams {
				t.Errorf("%+v: %s gives %d %q, want the SDK's unknown-tool error", tc.choices, name, wire.Code, wire.Message)
			}
		}
	}
}

func TestLocalToolsWithoutASocketChangeAndAlternative(t *testing.T) {
	every := everyTool(t)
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
	alternative := openWith(t, r, envoytools.Choices{LocalToolsNeedASocket: true})
	listedAlternative := listed(t, alternative)
	for _, name := range every {
		if local, shown := slices.Contains(envoytoolstest.Local, name), slices.Contains(listedAlternative, name); local == shown {
			t.Errorf("alternative without a socket: %s listed %t; want only the tools that need no local registration", name, shown)
		}
	}
	for _, name := range envoytoolstest.Local {
		if wire := protocolError(t, alternative, name); wire.Code != jsonrpc.CodeInvalidParams {
			t.Errorf("alternative: %s gives %d %q, want the SDK's unknown-tool error", name, wire.Code, wire.Message)
		}
	}
	withSocket := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
	got := listed(t, openWith(t, withSocket, envoytools.Choices{LocalToolsNeedASocket: true}))
	slices.Sort(got)
	slices.Sort(every)
	if !slices.Equal(got, every) {
		t.Errorf("alternative with a socket lists %v, want every tool %v", got, every)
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
		{envoytools.Choices{UnsubscribeKeptEmpty: true}, `{"removed":["notifications.team.example"],"kept":[]}`},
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
		{envoytools.Choices{SubscribeWithoutRefusals: true}, "envoy_subscribe", "`refused`"},
		{envoytools.Choices{UnsubscribeKeptEmpty: true}, "envoy_unsubscribe", "own inbox"},
		{envoytools.Choices{InboxBareSender: true}, "envoy_inbox", "agent:<session>"},
		{envoytools.Choices{InboxBareSender: true}, "envoy_inbox", "`state`"},
		{envoytools.Choices{SendKeptAsSent: true}, "envoy_send", "`kept_until`"},
		{envoytools.Choices{RoleSetWithoutRole: true}, "envoy_role_set", "`released`"},
		{envoytools.Choices{WhoamiSession: true}, "envoy_whoami", "reply address"},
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

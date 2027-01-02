package envoytools_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/envoytools/envoytoolstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

func rawCaller(t *testing.T, options envoytools.Options) func(params string) *jsonrpc.Response {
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
	calls := 1
	return func(params string) *jsonrpc.Response {
		calls++
		return exchange(strconv.Itoa(calls), "tools/call", params)
	}
}

func toolResult(t *testing.T, name string, response *jsonrpc.Response) (string, bool) {
	t.Helper()
	if response.Error != nil {
		t.Fatalf("%s: protocol error %v", name, response.Error)
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil || len(result.Content) != 1 {
		t.Fatalf("%s: result %s (%v), want one text", name, response.Result, err)
	}
	return result.Content[0].Text, result.IsError
}

func callWithoutArguments(t *testing.T, call func(params string) *jsonrpc.Response, name string) (string, bool) {
	t.Helper()
	return toolResult(t, name+" without arguments", call(`{"name":"`+name+`"}`))
}

func TestACallWithNoArgumentsOrNullArgumentsIsRefusedBeforeAnyRequest(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
	scriptListenerWrites(r)
	r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["notifications.team.example"],"kept":[]}`})
	options, broker := slackOptions(t, r, slack.URL)
	call := rawCaller(t, options)
	records := func() string {
		return fmt.Sprintf("listener %d, socket %d, agent-secrets %d, Slack %d", len(r.Listener.Requests()), len(r.Socket.Requests()), len(broker.Calls(t)), len(slack.Reads())+len(slack.Calls()))
	}
	tools := everyTool(t)
	if len(tools) == 0 {
		t.Fatal("no tool to call: UNKNOWN")
	}
	for _, name := range tools {
		before := records()
		text, failed := callWithoutArguments(t, call, name)
		if want := fmt.Sprintf("%s was not called: %d problem", name, 1) + "\n-  is required (object)"; !failed || text != want {
			t.Errorf("%s with no arguments member: %q (error %t); want the tool error %q, the header of R17 P6 (a) and the line that formatZodIssues in tool-input-errors.ts at ae66beb1fd56 gives for today's issue of capture (b), invalid_type at path [] expecting object", name, text, failed, want)
		}
		response := call(`{"name":"` + name + `","arguments":null}`)
		if response.Error == nil || len(response.Result) != 0 {
			t.Errorf("%s with null arguments: result %s, error %v; want a JSON-RPC error and no result, as today's capture (c) and the ruling on null give", name, response.Result, response.Error)
		}
		if after := records(); after != before {
			t.Errorf("%s with no or null arguments made requests: %s before, %s after; want none", name, before, after)
		}
	}
	before := records()
	if text, failed := toolResult(t, "envoy_unsubscribe with {}", call(`{"name":"envoy_unsubscribe","arguments":{}}`)); failed {
		t.Errorf("control: envoy_unsubscribe with {} failed with %q; want today's result of capture (d), which removes every topic", text)
	}
	if after := records(); after == before {
		t.Errorf("control: envoy_unsubscribe with {} left the records at %s, so a request would not show: UNKNOWN", after)
	}
}

func TestANonObjectArgumentsMemberIsTodaysJSONRPCErrorWithNoRequest(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
	scriptListenerWrites(r)
	r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["notifications.team.example"],"kept":[]}`})
	options, broker := slackOptions(t, r, slack.URL)
	call := rawCaller(t, options)
	records := func() string {
		return fmt.Sprintf("listener %d, socket %d, agent-secrets %d, Slack %d", len(r.Listener.Requests()), len(r.Socket.Requests()), len(broker.Calls(t)), len(slack.Reads())+len(slack.Calls()))
	}
	tools := everyTool(t)
	if len(tools) == 0 {
		t.Fatal("no tool to call: UNKNOWN")
	}
	const todaysCode = -32603
	for _, name := range tools {
		for _, value := range []string{`5`, `"x"`, `[]`, `true`, `[{}]`, `null`} {
			before := records()
			response := call(`{"name":"` + name + `","arguments":` + value + `}`)
			var wire *jsonrpc.Error
			if !errors.As(response.Error, &wire) || len(response.Result) != 0 || wire.Code != todaysCode {
				t.Errorf("%s with arguments %s: result %s, error %v; want a JSON-RPC error %d and no result, as today gives for 55 of 55 such calls (today-captures-r5/06-non-object-arguments.json) and for null (02-inputs class (c))", name, value, response.Result, response.Error, todaysCode)
			}
			if after := records(); after != before {
				t.Errorf("%s with arguments %s made requests: %s before, %s after; want none", name, value, before, after)
			}
		}
	}
	before := records()
	if text, failed := toolResult(t, "envoy_unsubscribe with {}", call(`{"name":"envoy_unsubscribe","arguments":{}}`)); failed {
		t.Errorf("control: envoy_unsubscribe with {} failed with %q", text)
	}
	if after := records(); after == before {
		t.Errorf("control: envoy_unsubscribe with {} left the records at %s, so a request would not show: UNKNOWN", after)
	}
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

func TestAKeptSendGivesItsKeptResult(t *testing.T) {
	kept := `{"event_id":"e-9","recipient":"` + sessionB + `","kept":true,"kept_until":1798696800000}`
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusAccepted, Body: kept})
	text := succeed(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})

	var changed struct {
		Message   string `json:"message"`
		EventID   string `json:"event_id"`
		Recipient string `json:"recipient"`
		State     string `json:"state"`
		KeptUntil int64  `json:"kept_until"`
	}
	if err := json.Unmarshal([]byte(text), &changed); err != nil {
		t.Fatal(err)
	}
	if changed.State != "kept" || changed.KeptUntil != 1798696800000 || changed.EventID != "e-9" || changed.Recipient != sessionB ||
		!strings.Contains(changed.Message, "2026-12-31T06:00:00.000Z") || strings.HasPrefix(changed.Message, "sent ") {
		t.Errorf("%s; want state kept until 2026-12-31T06:00:00.000Z, not sent", text)
	}

	for _, body := range []string{`{}`, `null`, `{"event_id":"e-9","kept":"yes"}`} {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusAccepted, Body: body})
		text, failed := call(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
		if !failed || !strings.HasPrefix(text, "INVALID_ANSWER: ") || !strings.Contains(text, "\nApplied: answer_lost\n") {
			t.Errorf("a kept message whose receipt is %s: %q (error %t); want INVALID_ANSWER with its answer lost", body, text, failed)
		}
	}
}

func liveValues(path string, value any) []string {
	switch v := value.(type) {
	case map[string]any:
		var out []string
		for key, member := range v {
			out = append(out, liveValues(path+"/"+key, member)...)
		}
		return out
	case []any:
		var out []string
		for i, item := range v {
			out = append(out, liveValues(fmt.Sprintf("%s/%d", path, i), item)...)
		}
		return out
	case string:
		if v == listenerwire.SessionLive {
			return []string{path}
		}
	}
	return nil
}

func TestAKeptSendNamesNoLiveRecipient(t *testing.T) {
	if got := liveValues("", map[string]any{"a": []any{"x", map[string]any{"b": listenerwire.SessionLive}}}); !slices.Equal(got, []string{"/a/1/b"}) {
		t.Fatalf("control: the search for a live value found %v in a value that holds one at /a/1/b", got)
	}
	answer, err := json.Marshal(listenerwire.KeptSendResponse{Envelope: listenerwire.Envelope{EventID: "e-9"}, Recipient: sessionB, Kept: true, KeptUntil: 1798696800000})
	if err != nil {
		t.Fatal(err)
	}
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusAccepted, Body: string(answer)})
	text := succeed(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
	result := decoded(t, []byte(text))
	if result["state"] != "kept" || result["kept_until"] != float64(1798696800000) {
		t.Errorf("%s; want state kept and the kept_until of the listener's 202 answer (row P7)", text)
	}
	if state, named := result["recipient_state"]; named && state == listenerwire.SessionLive {
		t.Errorf("%s gives recipient_state %v, which row P7 says a 202 answer never gives", text, state)
	}
	if found := liveValues("", result); len(found) != 0 {
		t.Errorf("%s holds the value %q at %v; a 202 answer names no live session (row P7)", text, listenerwire.SessionLive, found)
	}
	if strings.Contains(text, "("+listenerwire.SessionLive+")") {
		t.Errorf("%s holds today's text (%s), which row P7 replaces", text, listenerwire.SessionLive)
	}
}

func TestAnUncertainPublishIsNotResentUnderAKey(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	failedAnswer := listenerclienttest.Answer{Status: http.StatusInternalServerError, Body: `{"code":"internal","error":"the listener failed"}`}
	r.Listener.Script(http.MethodPost, "/v1/messages/publish", failedAnswer, failedAnswer)
	text, failed := call(t, open(t, r), "envoy_publish", map[string]any{"topic": "notifications.team.example", "message": "hi"})
	if len(r.Requests("/v1/messages/publish")) == 0 {
		t.Fatalf("no publish reached the listener (%q): UNKNOWN", text)
	}
	lower := strings.ToLower(text)
	if !failed || strings.Contains(lower, "same idempotency key") || strings.Contains(lower, "send it again") {
		t.Errorf("a publish the listener answered 500: %q (error %t); want a failure that does not resend under a key the tool cannot take", text, failed)
	}
	if !strings.Contains(text, "\nApplied: unknown") {
		t.Errorf("%q gives no unknown outcome, so the uncertain case was not reached: UNKNOWN", text)
	}
}

func TestLocalToolsWithoutASocketRefuseWithNoRequest(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, envoyopstest.Machine, envoyopstest.Machine, "")))
	session := open(t, r)
	listedTools := listed(t, session)
	for _, name := range envoytoolstest.Local {
		if !slices.Contains(listedTools, name) {
			t.Errorf("%s is not listed", name)
		}
		before, trades := r.Listener.Requests(), r.Broker.Sessions()
		if text := fail(t, session, name, standaloneArguments[name]); !strings.HasPrefix(text, "NO_SOCKET: ") || !strings.Contains(text, agentsession.SocketVar) {
			t.Errorf("%s refused with %q, want NO_SOCKET naming %s", name, text, agentsession.SocketVar)
		}
		if after := r.Listener.Requests(); len(after) != len(before) || len(r.Broker.Sessions()) != len(trades) {
			t.Errorf("%s refused with NO_SOCKET after listener requests %v and %d credential trades; want none", name, after[len(before):], len(r.Broker.Sessions())-len(trades))
		}
	}
	before := r.Listener.Requests()
	succeed(t, session, "envoy_sessions", map[string]any{})
	if after := r.Listener.Requests(); len(after) != len(before)+1 || after[len(before)].Method != http.MethodGet || after[len(before)].Path != "/v1/sessions" {
		t.Errorf("control: envoy_sessions made listener requests %v, want one GET /v1/sessions", after[len(before):])
	}
	if registered := registrations(r.Listener.Requests()); len(registered) != 0 {
		t.Errorf("registration requests: %v", registered)
	}
}

func TestUnsubscribeGivesTheSocketsKeptList(t *testing.T) {
	answer := `{"removed":["notifications.team.example"],"kept":["notifications.agent.` + sessionA + `","notifications.role.infra-lead"]}`
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
	r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: answer})
	if got := succeed(t, open(t, r), "envoy_unsubscribe", map[string]any{}); got != answer {
		t.Errorf("%s, want the socket's removed and kept %s (row P10)", got, answer)
	}
}

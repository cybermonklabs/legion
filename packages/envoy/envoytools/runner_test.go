package envoytools_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

var runnerFixtures = []string{"bad-input.json", "broadcast.json", "catalogue.json", "inbox.json", "interest.json", "socketless.json", "unknown-tools.json", "unsubscribe.json", "whoami-socketless.json"}

func routeOf(t *testing.T, route string) (string, string) {
	t.Helper()
	method, path, ok := strings.Cut(route, " ")
	if !ok || method == "" || !strings.HasPrefix(path, "/") {
		t.Fatalf("route %q; want METHOD /path", route)
	}
	return method, path
}

func socketAnswers(list []scriptAnswer) []agentsockettest.Answer {
	out := make([]agentsockettest.Answer, 0, len(list))
	for _, a := range list {
		out = append(out, agentsockettest.Answer{Status: a.Status, Body: string(a.Body), Drop: a.Drop})
	}
	return out
}

func rigOf(t *testing.T, c fixtureCase) *envoyopstest.Rig {
	t.Helper()
	r := envoyopstest.New(t)
	if c.Under == "omp" {
		r.UnderOhMyPi(sessionA)
	} else if c.Under != "" {
		t.Fatalf("case %q: under %q; want omp or nothing", c.Name, c.Under)
	}
	if c.Socket != nil {
		r.WithSocket(t, c.Socket.Kind, socketAnswers(c.Socket.Routes["GET /session"])...)
		for route, answers := range c.Socket.Routes {
			if route == "GET /session" {
				continue
			}
			method, path := routeOf(t, route)
			r.Socket.Script(method, path, socketAnswers(answers)...)
		}
	}
	for route, answers := range c.Listener {
		method, path := routeOf(t, route)
		script := make([]listenerclienttest.Answer, 0, len(answers))
		for _, a := range answers {
			script = append(script, listenerclienttest.Answer{Status: a.Status, Body: string(a.Body), Drop: a.Drop})
		}
		r.Listener.Script(method, path, script...)
	}
	for name, value := range c.Env {
		if value == nil {
			delete(r.Env, name)
		} else {
			r.Env[name] = *value
		}
	}
	return r
}

func requestCount(t *testing.T, r *envoyopstest.Rig, key string) (int, string) {
	t.Helper()
	switch {
	case key == "listener":
		return len(r.Listener.Requests()), ""
	case key == "socket":
		if r.Socket == nil {
			return 0, ""
		}
		return len(r.Socket.Requests()), ""
	case strings.HasPrefix(key, "listener "):
		method, path := routeOf(t, strings.TrimPrefix(key, "listener "))
		count := 0
		for _, request := range r.Listener.Requests() {
			if request.Method == method && request.Path == path {
				count++
			}
		}
		return count, ""
	case strings.HasPrefix(key, "socket "):
		if r.Socket == nil {
			return 0, ""
		}
		method, path := routeOf(t, strings.TrimPrefix(key, "socket "))
		count, target := 0, ""
		for _, request := range r.Socket.Requests() {
			if request.Method == method && request.Path == path {
				count++
				if target == "" {
					target = request.Target
				}
			}
		}
		return count, target
	}
	t.Fatalf("request key %q; want listener, listener METHOD /path, socket or socket METHOD /path", key)
	return 0, ""
}

func checkError(t *testing.T, tool, text string, want errorProperties) {
	t.Helper()
	p := problemOf(text)
	if want.Code != "" && p.code != want.Code {
		t.Errorf("%q: code %q, want %s", text, p.code, want.Code)
	}
	if want.Applied != "" && p.facts["Applied"] != want.Applied {
		t.Errorf("%q: applied %q, want %s", text, p.facts["Applied"], want.Applied)
	}
	for _, part := range want.Contains {
		if !strings.Contains(text, part) {
			t.Errorf("%q; want it to hold %q", text, part)
		}
	}
	for _, part := range want.Lacks {
		if strings.Contains(text, part) {
			t.Errorf("%q; want it without %q", text, part)
		}
	}
	if want.Text != "" && text != want.Text {
		t.Errorf("error text\n%s\nwant exactly\n%s", text, want.Text)
	}
	if want.Problems != nil {
		lines := strings.Split(text, "\n")
		header := fmt.Sprintf("%s was not called: %d problem", tool, len(want.Problems))
		if len(want.Problems) != 1 {
			header += "s"
		}
		if lines[0] != header {
			t.Errorf("first line %q, want %q", lines[0], header)
		}
		if len(lines)-1 != len(want.Problems) {
			t.Errorf("%q: %d problem lines, want %d", text, len(lines)-1, len(want.Problems))
			return
		}
		for i, path := range want.Problems {
			if line := lines[i+1]; !strings.HasPrefix(line, "- "+path+" ") && !strings.HasPrefix(line, "- "+path+": ") {
				t.Errorf("problem line %q, want one about %s", line, path)
			}
		}
	}
}

func absentMembers(t *testing.T, text string, absent []string) {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("%q is not JSON: %v", text, err)
	}
	items := []any{value}
	if list, ok := value.([]any); ok {
		items = list
	}
	for _, item := range items {
		object, _ := item.(map[string]any)
		for _, member := range absent {
			if _, ok := object[member]; ok {
				t.Errorf("%q has %s; want it absent", text, member)
			}
		}
	}
}

func runCase(t *testing.T, c fixtureCase) (*envoyopstest.Rig, *mcp.ClientSession) {
	o := c.Want
	r := rigOf(t, c)
	session := open(t, r)
	if c.List {
		listed, err := session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatalf("tools/list: %v", err)
		}
		var names []string
		for _, tool := range listed.Tools {
			names = append(names, tool.Name)
		}
		want := slices.Clone(o.Tools)
		slices.Sort(names)
		slices.Sort(want)
		if !slices.Equal(names, want) {
			t.Errorf("tools/list\n%v\nwant\n%v", names, o.Tools)
		}
	} else {
		var args any = map[string]any{}
		if len(c.Arguments) > 0 {
			args = c.Arguments
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: c.Tool, Arguments: args})
		var wire *jsonrpc.Error
		switch {
		case o.RPCError != nil:
			if !errors.As(err, &wire) || wire.Code != o.RPCError.Code || wire.Message != o.RPCError.Message {
				t.Errorf("%s: %v (result %v); want the JSON-RPC error %d %q", c.Tool, err, result, o.RPCError.Code, o.RPCError.Message)
			}
		case err != nil:
			t.Fatalf("%s: protocol error %v; want a tool result", c.Tool, err)
		case len(result.Content) != 1:
			t.Fatalf("%s: %d content items, want one", c.Tool, len(result.Content))
		default:
			item, ok := result.Content[0].(*mcp.TextContent)
			if !ok {
				t.Fatalf("%s: content %T, want text", c.Tool, result.Content[0])
			}
			switch {
			case o.Result != nil:
				if result.IsError {
					t.Fatalf("%s failed: %s", c.Tool, item.Text)
				}
				sameJSON(t, c.Tool, item.Text, string(o.Result))
				absentMembers(t, item.Text, o.Absent)
			case o.Error != nil:
				if !result.IsError {
					t.Fatalf("%s succeeded with %s; want an error result", c.Tool, item.Text)
				}
				checkError(t, c.Tool, item.Text, *o.Error)
			}
		}
	}
	for key, want := range o.Requests {
		if got, _ := requestCount(t, r, key); got != want {
			t.Errorf("%d requests to %s, want %d", got, key, want)
		}
	}
	if o.Bearer != "" {
		requests := r.Listener.Requests()
		if len(requests) == 0 {
			t.Errorf("the listener got no request, so no credential was checked: UNKNOWN")
		}
		for _, request := range requests {
			if got := request.Header.Get("Authorization"); got != "Bearer "+o.Bearer {
				t.Errorf("%s %s carried Authorization %q, want the caller's bearer", request.Method, request.Path, got)
			}
		}
	}
	for key, want := range o.Targets {
		if _, got := requestCount(t, r, key); got != want {
			t.Errorf("target %q for %s, want %q", got, key, want)
		}
	}
	return r, session
}

func TestEachFixtureCaseGivesItsResult(t *testing.T) {
	for _, name := range runnerFixtures {
		var file fixtureFile
		readFixture(t, name, &file)
		if len(file.Cases) == 0 {
			t.Fatalf("%s holds no case, so nothing ran: UNKNOWN", name)
		}
		for _, c := range file.Cases {
			t.Run(name+"/"+c.Name, func(t *testing.T) { runCase(t, c) })
		}
	}
}

type addedTool struct {
	Name   string          `json:"name"`
	Source string          `json:"source"`
	Schema json.RawMessage `json:"schema"`
	Bad    struct {
		Arguments  json.RawMessage `json:"arguments"`
		Source     string          `json:"source"`
		Problems   int             `json:"problems"`
		Text       string          `json:"text"`
		TextSource string          `json:"text_source"`
	} `json:"bad"`
	Valid   fixtureCase `json:"valid"`
	Unknown struct {
		Source string          `json:"source"`
		Call   fixtureCase     `json:"call"`
		Send   json.RawMessage `json:"send"`
	} `json:"unknown"`
}

func withoutDescriptions(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, member := range v {
			if key != "description" {
				out[key] = withoutDescriptions(member)
			}
		}
		return out
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, withoutDescriptions(item))
		}
		return out
	}
	return value
}

func TestEachAddedToolServesItsFixtureSchemaAndRefusesItsBadCall(t *testing.T) {
	var file struct {
		Source string      `json:"source"`
		Tools  []addedTool `json:"tools"`
	}
	readFixture(t, "added-tools.json", &file)
	if len(file.Tools) == 0 {
		t.Fatal("added-tools.json holds no tool, so nothing was compared: UNKNOWN")
	}
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	session := open(t, r)
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	served := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		served[tool.Name] = tool
	}
	for _, want := range file.Tools {
		t.Run(want.Name, func(t *testing.T) {
			if want.Source == "" || want.Bad.Source == "" {
				t.Errorf("the fixture of %s names no source", want.Name)
			}
			tool, ok := served[want.Name]
			if !ok {
				t.Fatalf("the server does not serve %s", want.Name)
			}
			got, err := json.Marshal(withoutDescriptions(tool.InputSchema))
			if err != nil {
				t.Fatal(err)
			}
			sameJSON(t, want.Name+" input schema without descriptions", string(got), string(want.Schema))
			before := len(r.Listener.Requests())
			text, failed := call(t, session, want.Name, want.Bad.Arguments)
			header := fmt.Sprintf("%s was not called: %d problem", want.Name, want.Bad.Problems)
			if want.Bad.Problems != 1 {
				header += "s"
			}
			if !failed || strings.Split(text, "\n")[0] != header {
				t.Errorf("%s bad call: %q (error %t); want an error result that starts %q", want.Name, text, failed, header)
			}
			if n := len(r.Listener.Requests()) - before; n != 0 {
				t.Errorf("%s bad call made %d listener requests, want none", want.Name, n)
			}
			if want.Bad.Text == "" || want.Bad.TextSource == "" {
				t.Errorf("the fixture of %s gives no whole text for its bad call, or no source for that text", want.Name)
			} else if text != want.Bad.Text {
				t.Errorf("%s bad call:\n%s\nwant exactly\n%s", want.Name, text, want.Bad.Text)
			}
			for _, c := range []fixtureCase{want.Valid, want.Unknown.Call} {
				if c.Tool != want.Name || c.Source == "" || c.Want.Source == "" {
					t.Fatalf("the fixture of %s: case %q calls %q with sources %q and %q; want a call of %s with both sources", want.Name, c.Name, c.Tool, c.Source, c.Want.Source, want.Name)
				}
			}
			if want.Valid.Want.Result == nil || want.Unknown.Call.Want.Error == nil || want.Unknown.Source == "" || len(want.Unknown.Send) == 0 {
				t.Fatalf("the fixture of %s lacks the whole result of its valid call, the error of its unknown send, or the send that recovers it", want.Name)
			}
			t.Run("valid call", func(t *testing.T) { runCase(t, want.Valid) })
			t.Run("unknown send", func(t *testing.T) {
				r, session := runCase(t, want.Unknown.Call)
				var send struct {
					SessionID string `json:"session_id"`
					Key       string `json:"idempotency_key"`
				}
				if err := json.Unmarshal(want.Unknown.Send, &send); err != nil || send.SessionID == "" || send.Key == "" {
					t.Fatalf("the recovering send %s names no recipient or no key (%v)", want.Unknown.Send, err)
				}
				succeed(t, session, "envoy_send", want.Unknown.Send)
				var stored []string
				for _, effect := range r.Listener.Effects("/v1/messages/send") {
					if body := decoded(t, effect.Body); body["target_session"] == send.SessionID {
						stored = append(stored, fmt.Sprint(body["idempotency_key"]))
					}
				}
				if !slices.Equal(stored, []string{send.Key}) {
					t.Errorf("%s holds the stored messages with keys %v after one envoy_send with the unknown send's key; want one, under %s (R18)", send.SessionID, stored, send.Key)
				}
			})
		})
	}
}

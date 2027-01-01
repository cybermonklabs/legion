package envoytools_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/slackpost"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

const sectionBRows = 143

type replayFile struct {
	Source string       `json:"source"`
	Cases  []replayCase `json:"cases"`
}

type replayCase struct {
	Row      string                    `json:"row"`
	Name     string                    `json:"name"`
	Capture  string                    `json:"capture"`
	Tool     string                    `json:"tool"`
	Params   string                    `json:"params"`
	Setup    string                    `json:"setup"`
	Socket   map[string][]scriptAnswer `json:"socket,omitempty"`
	Listener map[string][]scriptAnswer `json:"listener,omitempty"`
	Slack    *replaySlack              `json:"slack,omitempty"`
	Want     replayWant                `json:"want"`
}

type replaySlack struct {
	SecretName string        `json:"secret_name,omitempty"`
	Unset      bool          `json:"unset,omitempty"`
	Info       *scriptAnswer `json:"info,omitempty"`
	Post       *scriptAnswer `json:"post,omitempty"`
}

type replayWant struct {
	Source           string                     `json:"source"`
	Kind             string                     `json:"kind"`
	Requests         map[string]int             `json:"requests"`
	Text             string                     `json:"text,omitempty"`
	Code             string                     `json:"code,omitempty"`
	Result           json.RawMessage            `json:"result,omitempty"`
	Body             map[string]json.RawMessage `json:"body,omitempty"`
	Key              string                     `json:"key,omitempty"`
	NotKey           string                     `json:"not_key,omitempty"`
	AbsentFromBodies string                     `json:"absent_from_bodies,omitempty"`
	Query            url.Values                 `json:"query,omitempty"`
	BrokerArgs       []string                   `json:"broker_args,omitempty"`
	SocketBody       map[string]json.RawMessage `json:"socket_body,omitempty"`
	SlackReadChannel string                     `json:"slack_read_channel,omitempty"`
	SlackPostBody    map[string]json.RawMessage `json:"slack_post_body,omitempty"`
}

type replayed struct {
	rig    *envoyopstest.Rig
	slack  *slackposttest.Slack
	broker *slackposttest.Broker
	poster []string
}

func slackAnswer(a *scriptAnswer) func(string) slackposttest.Answer {
	if a == nil {
		return nil
	}
	return slackposttest.Fixed(slackposttest.Answer{Status: a.Status, Body: string(a.Body), Drop: a.Drop})
}

func listenerAnswers(list []scriptAnswer) []listenerclienttest.Answer {
	out := make([]listenerclienttest.Answer, 0, len(list))
	for _, a := range list {
		out = append(out, listenerclienttest.Answer{Status: a.Status, Body: string(a.Body), Drop: a.Drop})
	}
	return out
}

func replayServer(t *testing.T, c replayCase) (replayed, envoytools.Options) {
	t.Helper()
	r := envoyopstest.New(t)
	switch c.Setup {
	case "socket":
		r.WithSocket(t, "", socketAnswers(c.Socket["GET /session"])...)
		for route, answers := range c.Socket {
			if route != "GET /session" {
				method, path := routeOf(t, route)
				r.Socket.Script(method, path, socketAnswers(answers)...)
			}
		}
	case "nosocket", "none", "slack", "slack-unset":
		r.UnderOhMyPi(sessionA)
	default:
		t.Fatalf("case %s: setup %q", c.Name, c.Setup)
	}
	for route, answers := range c.Listener {
		method, path := routeOf(t, route)
		r.Listener.Script(method, path, listenerAnswers(answers)...)
	}
	config := r.Config()
	config.Transport = sessionPages{}
	options := envoytools.Options{Config: config}
	out := replayed{rig: r}
	if c.Slack != nil {
		if err := posterCopyRefusal(); err != nil {
			t.Fatal(err)
		}
		out.slack = slackposttest.NewSlack(t, slackAnswer(c.Slack.Post), slackAnswer(c.Slack.Info))
		out.broker = slackposttest.NewBroker(t)
		env := append(out.broker.Env("granted", out.slack.URL), posterVariable+"=1")
		if !c.Slack.Unset {
			env = append(env, "SLACK_POST_SECRET_NAME="+c.Slack.SecretName)
		}
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		out.poster = []string{executable}
		options.Slack = slackpost.Environment{Lookup: slackposttest.Lookup(env), Environ: env, Poster: out.poster}
	}
	return out, options
}

type replayAnswer struct {
	kind string
	text string
	rpc  *jsonrpc.Error
}

func replayCall(t *testing.T, options envoytools.Options, params string) replayAnswer {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(params), &members); err != nil {
		t.Fatalf("params %s: %v", params, err)
	}
	var name string
	if err := json.Unmarshal(members["name"], &name); err != nil || name == "" {
		t.Fatalf("params %s name no tool", params)
	}
	args, present := members["arguments"]
	if present && bytes.HasPrefix(bytes.TrimSpace(args), []byte("{")) {
		result, err := connect(t, options).CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		var wire *jsonrpc.Error
		switch {
		case errors.As(err, &wire):
			return replayAnswer{kind: "rpc_error", rpc: wire}
		case err != nil:
			t.Fatalf("%s: %v", name, err)
		case len(result.Content) != 1 || result.StructuredContent != nil:
			t.Fatalf("%s: %d content items and structured content %v; want one text item", name, len(result.Content), result.StructuredContent)
		}
		item, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatalf("%s: content %T, want text", name, result.Content[0])
		}
		if result.IsError {
			return replayAnswer{kind: "tool_error", text: item.Text}
		}
		return replayAnswer{kind: "result", text: item.Text}
	}
	response := rawCaller(t, options)(params)
	if response.Error != nil {
		var wire *jsonrpc.Error
		if !errors.As(response.Error, &wire) || len(response.Result) != 0 {
			t.Fatalf("%s: error %v (%T) and result %s; want a JSON-RPC error and no result", name, response.Error, response.Error, response.Result)
		}
		return replayAnswer{kind: "rpc_error", rpc: wire}
	}
	text, failed := toolResult(t, name, response)
	if failed {
		return replayAnswer{kind: "tool_error", text: text}
	}
	return replayAnswer{kind: "result", text: text}
}

func replayCount(t *testing.T, got replayed, key string) int {
	t.Helper()
	switch key {
	case "socket writes":
		writes := 0
		if got.rig.Socket != nil {
			for _, request := range got.rig.Socket.Requests() {
				if request.Method != http.MethodGet {
					writes++
				}
			}
		}
		return writes
	case "broker":
		if got.broker == nil {
			return 0
		}
		return len(got.broker.Calls(t))
	case "slack", "slack reads", "slack posts":
		if got.slack == nil {
			return 0
		}
		reads, posts := len(got.slack.Reads()), len(got.slack.Calls())
		return map[string]int{"slack": reads + posts, "slack reads": reads, "slack posts": posts}[key]
	}
	count, _ := requestCount(t, got.rig, key)
	return count
}

func bodyMembers(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("request body %q: %v", raw, err)
	}
	return out
}

func sameMembers(t *testing.T, what string, got map[string]json.RawMessage, want map[string]json.RawMessage) {
	t.Helper()
	for name, value := range want {
		if have, ok := got[name]; !ok {
			t.Errorf("%s has no %s member; want %s", what, name, value)
		} else {
			sameJSON(t, what+" member "+name, string(have), string(value))
		}
	}
}

func checkReplay(t *testing.T, c replayCase, got replayed, answer replayAnswer) {
	t.Helper()
	w := c.Want
	if answer.kind != w.Kind {
		t.Fatalf("a %s (text %q, JSON-RPC error %v); want a %s", answer.kind, answer.text, answer.rpc, w.Kind)
	}
	if w.Text != "" && answer.text != w.Text {
		t.Errorf("text\n%s\nwant exactly\n%s", answer.text, w.Text)
	}
	if w.Code != "" && !strings.HasPrefix(answer.text, w.Code+": ") {
		t.Errorf("text %q; want a first line that starts %s", answer.text, w.Code+": ")
	}
	if w.Result != nil {
		sameJSON(t, "result", answer.text, string(w.Result))
	}
	for key, want := range w.Requests {
		if n := replayCount(t, got, key); n != want {
			t.Errorf("%d requests to %s, want %d", n, key, want)
		}
	}
	listener := got.rig.Listener.Requests()
	if w.Body != nil || w.Key != "" || w.NotKey != "" {
		if len(listener) != 1 {
			t.Fatalf("%d listener requests; want the one whose body the row names", len(listener))
		}
		body := bodyMembers(t, listener[0].Body)
		sameMembers(t, "the listener request's body", body, w.Body)
		var key string
		_ = json.Unmarshal(body["idempotency_key"], &key)
		if w.Key != "" && key != w.Key {
			t.Errorf("the request's key %q, want the sent key %q", key, w.Key)
		}
		if w.NotKey != "" && (key == w.NotKey || key == "") {
			t.Errorf("the request's key %q; want a key, and not the sent %q", key, w.NotKey)
		}
	}
	if w.AbsentFromBodies != "" {
		var bodies [][]byte
		for _, request := range listener {
			bodies = append(bodies, request.Body)
		}
		if got.rig.Socket != nil {
			for _, request := range got.rig.Socket.Requests() {
				bodies = append(bodies, request.Body)
			}
		}
		if got.slack != nil {
			for _, call := range got.slack.Calls() {
				bodies = append(bodies, call.Body)
			}
		}
		for _, body := range bodies {
			if bytes.Contains(body, []byte(w.AbsentFromBodies)) {
				t.Errorf("a request body holds %s: %s", w.AbsentFromBodies, body)
			}
		}
	}
	if w.Query != nil {
		var queries []url.Values
		for _, request := range listener {
			if request.Path == "/v1/sessions" {
				queries = append(queries, request.Query)
			}
		}
		if len(queries) != 1 {
			t.Fatalf("%d GET /v1/sessions, want one", len(queries))
		}
		gotQuery, _ := json.Marshal(queries[0])
		wantQuery, _ := json.Marshal(w.Query)
		sameJSON(t, "the listing's query", string(gotQuery), string(wantQuery))
	}
	if w.BrokerArgs != nil {
		asked, command := got.broker.Asked(t)
		if !slices.Equal(asked, w.BrokerArgs) || !slices.Equal(command, got.poster) {
			t.Errorf("the broker was asked %q to run %q; want %q and the poster %q", asked, command, w.BrokerArgs, got.poster)
		}
	}
	for route, want := range w.SocketBody {
		method, path := routeOf(t, route)
		var found int
		for _, request := range got.rig.Socket.Requests() {
			if request.Method == method && request.Path == path {
				found++
				sameJSON(t, route+" body", string(request.Body), string(want))
			}
		}
		if found != 1 {
			t.Errorf("%d socket %s, want one", found, route)
		}
	}
	if w.SlackReadChannel != "" {
		reads := got.slack.Reads()
		if len(reads) != 1 || reads[0].Channel != w.SlackReadChannel {
			t.Errorf("conversations.info reads %+v; want one of %s", reads, w.SlackReadChannel)
		}
	}
	if w.SlackPostBody != nil {
		calls := got.slack.Calls()
		if len(calls) != 1 {
			t.Fatalf("%d chat.postMessage calls, want one", len(calls))
		}
		sameMembers(t, "the post", bodyMembers(t, calls[0].Body), w.SlackPostBody)
	}
}

func TestEachSectionBRowReplaysItsCaptureWithTheRowsResult(t *testing.T) {
	var file replayFile
	readFixture(t, "replay/b-rows.json", &file)
	rows := map[string]bool{}
	for _, c := range file.Cases {
		if c.Row == "" || c.Capture == "" || c.Want.Source == "" || !strings.HasPrefix(c.Want.Source, c.Row+": ") {
			t.Errorf("case %q names row %q, capture %q and source %q; want each, the source led by the row", c.Name, c.Row, c.Capture, c.Want.Source)
		}
		rows[c.Row] = true
	}
	if len(rows) != sectionBRows {
		t.Fatalf("the fixture holds %d rows of section B, and case-table-B.md holds %d: UNKNOWN", len(rows), sectionBRows)
	}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			got, options := replayServer(t, c)
			checkReplay(t, c, got, replayCall(t, options, c.Params))
		})
	}
}

package envoytools_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/envoytools/envoytoolstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

func everyTool(t *testing.T) []string {
	t.Helper()
	return append(envoytoolstest.Names(envoytoolstest.Today(t)), envoytoolstest.Added...)
}

func inputOf(t *testing.T, tool *mcp.Tool) (map[string]json.RawMessage, []string) {
	t.Helper()
	data, err := json.Marshal(tool.InputSchema)
	var schema struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err != nil || json.Unmarshal(data, &schema) != nil || schema.Type != "object" {
		t.Errorf("%s: input schema %s, want an object schema", tool.Name, data)
	}
	return schema.Properties, schema.Required
}

func TestTheServerListsTodaysToolsWithTheirArgumentsAndTheAddedTools(t *testing.T) {
	today := envoytoolstest.Today(t)
	r := envoyopstest.New(t)
	listed, err := open(t, r).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*mcp.Tool{}
	var names []string
	for _, tool := range listed.Tools {
		if byName[tool.Name] != nil {
			t.Errorf("the server lists %s twice", tool.Name)
		}
		byName[tool.Name] = tool
		names = append(names, tool.Name)
		properties, required := inputOf(t, tool)
		if tool.Description == "" {
			t.Errorf("%s has no description", tool.Name)
		}
		for _, name := range required {
			if _, ok := properties[name]; !ok {
				t.Errorf("%s: requires %s, which it does not describe", tool.Name, name)
			}
		}
	}
	want := everyTool(t)
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("the server lists %v, want today's tools and the added ones %v", names, want)
	}
	for _, tool := range today {
		got := byName[tool.Name]
		if got == nil {
			continue
		}
		properties, required := inputOf(t, got)
		var wantRequired []string
		for name, isRequired := range tool.Arguments {
			if isRequired {
				wantRequired = append(wantRequired, name)
			}
		}
		slices.Sort(wantRequired)
		slices.Sort(required)
		if gotNames, wantNames := slices.Sorted(maps.Keys(properties)), slices.Sorted(maps.Keys(tool.Arguments)); !slices.Equal(gotNames, wantNames) || !slices.Equal(required, wantRequired) {
			t.Errorf("%s takes %v and requires %v; today's takes %v and requires %v", tool.Name, gotNames, required, wantNames, wantRequired)
		}
	}
	compared := 0
	var todaysDraft any
	for _, tool := range today {
		got := byName[tool.Name]
		if got == nil {
			continue
		}
		if gotSchema, wantSchema := schemaWithoutDescriptions(t, got.InputSchema), schemaWithoutDescriptions(t, tool.Input); gotSchema != wantSchema {
			t.Errorf("%s: the server advertises %s; today's server advertises %s", tool.Name, gotSchema, wantSchema)
		}
		todaysDraft = tool.Input["$schema"]
		compared++
	}
	if compared == 0 {
		t.Error("no input schema of today's tools was compared: UNKNOWN")
	}
	for _, name := range envoytoolstest.Added {
		got := byName[name]
		if got == nil {
			t.Errorf("%s is not listed", name)
			continue
		}
		var top map[string]any
		data, _ := json.Marshal(got.InputSchema)
		_ = json.Unmarshal(data, &top)
		if top["$schema"] != todaysDraft || top["additionalProperties"] != false {
			t.Errorf("%s advertises $schema %v and additionalProperties %v; want today's tools' %v and false", name, top["$schema"], top["additionalProperties"], todaysDraft)
		}
	}
	if contacts := r.Listener.Requests(); len(contacts) != 0 {
		t.Errorf("listing the tools made listener requests: %v", contacts)
	}
}

func TestEachKeptToolServesTodaysInputSchemaWithItsDescriptions(t *testing.T) {
	var today struct {
		Source  string                     `json:"source"`
		Schemas map[string]json.RawMessage `json:"schemas"`
	}
	readFixture(t, "today/input-schemas.json", &today)
	if today.Source == "" || len(today.Schemas) == 0 {
		t.Fatal("testdata/today/input-schemas.json gives no source or no schema: UNKNOWN")
	}
	listed, err := open(t, envoyopstest.New(t)).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	compared := 0
	for _, tool := range listed.Tools {
		want, kept := today.Schemas[tool.Name]
		if !kept {
			continue
		}
		got, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		sameJSON(t, tool.Name+" input schema, against today-captures-r5/01-catalogue.json", string(got), string(want))
		compared++
	}
	if compared != len(today.Schemas) {
		t.Errorf("compared the input schemas of %d tools; today's server has %d, so the server lists too few of them", compared, len(today.Schemas))
	}
}

func todaysDescriptionsWithTheRowsChanges(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "today", "descriptions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var today struct {
		Source        string            `json:"source"`
		Descriptions  map[string]string `json:"descriptions"`
		ChangesSource string            `json:"changes_source"`
		Changes       []struct {
			Tool  string `json:"tool"`
			Row   string `json:"row"`
			Old   string `json:"old"`
			After string `json:"after"`
			New   string `json:"new"`
		} `json:"changes"`
	}
	if err := json.Unmarshal(data, &today); err != nil || today.Source == "" || today.ChangesSource == "" {
		t.Fatalf("testdata/today/descriptions.json: %v; want a source, the descriptions and the source of the changes", err)
	}
	if len(today.Descriptions) == 0 {
		t.Fatal("testdata/today/descriptions.json holds no description, so nothing was compared: UNKNOWN")
	}
	want := maps.Clone(today.Descriptions)
	for i, change := range today.Changes {
		text, ok := want[change.Tool]
		if !ok || change.Row == "" || (change.Old == "") == (change.After == "") {
			t.Fatalf("change %d of testdata/today/descriptions.json: want a kept tool, its row, and one of old and after: %+v", i, change)
		}
		anchor, replacement := change.Old, change.New
		if change.After != "" {
			anchor, replacement = change.After, change.After+change.New
		}
		if n := strings.Count(text, anchor); n != 1 {
			t.Fatalf("change %d: the %s description holds %q %d times; want once, so the change has one place", i, change.Tool, anchor, n)
		}
		want[change.Tool] = strings.Replace(text, anchor, replacement, 1)
	}
	return want
}

func TestEachKeptToolGivesTodaysDescription(t *testing.T) {
	expected := todaysDescriptionsWithTheRowsChanges(t)
	for _, rig := range []struct {
		name string
		r    *envoyopstest.Rig
	}{
		{"with a socket", envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))},
		{"without a socket", envoyopstest.New(t)},
	} {
		listed, err := open(t, rig.r).ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		served := map[string]string{}
		var kept []string
		for _, tool := range listed.Tools {
			served[tool.Name] = tool.Description
			if !slices.Contains(envoytoolstest.Added, tool.Name) {
				kept = append(kept, tool.Name)
			}
		}
		slices.Sort(kept)
		if named := slices.Sorted(maps.Keys(expected)); !slices.Equal(named, kept) {
			t.Errorf("%s: the server lists the kept tools %v; today's descriptions name %v", rig.name, kept, named)
		}
		for _, name := range slices.Sorted(maps.Keys(expected)) {
			got, want := served[name], expected[name]
			if got == want {
				continue
			}
			at := 0
			for at < len(got) && at < len(want) && got[at] == want[at] {
				at++
			}
			t.Errorf("%s: the %s description first differs from today's text with its rows' changes at byte %d:\n got …%q\nwant …%q", rig.name, name, at, got[at:min(len(got), at+120)], want[at:min(len(want), at+120)])
		}
	}
}

func problemLines(t *testing.T, got, tool string, lines [][]string) {
	t.Helper()
	header := fmt.Sprintf("%s was not called: %d problem", tool, len(lines))
	if len(lines) != 1 {
		header += "s"
	}
	text := strings.Split(got, "\n")
	if len(text) != len(lines)+1 || text[0] != header {
		t.Errorf("refusal =\n%s\nwant %q and %d problem lines", got, header, len(lines))
		return
	}
	for i, names := range lines {
		for _, name := range names {
			if !strings.HasPrefix(text[i+1], "- ") || !strings.Contains(text[i+1], name) {
				t.Errorf("%s: problem line %q does not name %s", tool, text[i+1], name)
			}
		}
	}
}

func TestArgumentsThatDoNotFitRefuseTheCallBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		tool  string
		args  map[string]any
		want  string
		lines [][]string
	}{
		{"envoy_send", nil, "envoy_send was not called: 2 problems\n- session_id is required (string)\n- message is required (string)", nil},
		{"envoy_send", map[string]any{"session_id": 5, "message": "hi", "urgency": "now", "expects_reply": "no", "expires_at": 1.5},
			"envoy_send was not called: 4 problems\n- session_id must be a string, not 5\n- urgency must be one of low|med|high|blocking; got \"now\"\n" +
				"- expects_reply must be one of false|optional|required; got \"no\"\n- expires_at must be an integer, not 1.5", nil},
		{"envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": "ABC"}, "",
			[][]string{{"idempotency_key", `"ABC"`}}},
		{"envoy_publish", map[string]any{"topic": nil, "message": []any{"hi"}},
			"envoy_publish was not called: 2 problems\n- topic must be a string, not null\n- message must be a string, not an array", nil},
		{"envoy_subscribe", map[string]any{"topics": "notifications.team.example"},
			"envoy_subscribe was not called: 1 problem\n- topics must be an array, not a string", nil},
		{"envoy_subscribe", map[string]any{"topics": []any{"notifications.team.example", 7}},
			"envoy_subscribe was not called: 1 problem\n- topics.1 must be a string, not 7", nil},
		{"slack_post", map[string]any{"channel": "", "text": strings.Repeat("\U0001F600", 2001)}, "",
			[][]string{{"channel"}, {"text", "is 2 characters over the 4000-character limit (4002/4000)"}}},
		{"envoy_broadcast", map[string]any{"machine": "pod-3f", "all_machines": true, "invocation_id": "not-a-uuid"}, "",
			[][]string{{"machine", "all_machines"}, {"message"}, {"invocation_id", "UUID"}}},
		{"envoy_broadcast", map[string]any{"dry_run": "yes"},
			"envoy_broadcast was not called: 1 problem\n- dry_run must be a boolean, not a string", nil},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			got := fail(t, open(t, r), tc.tool, tc.args)
			if tc.lines != nil {
				problemLines(t, got, tc.tool, tc.lines)
			} else if got != tc.want {
				t.Errorf("refusal =\n%s\nwant\n%s", got, tc.want)
			}
			if contacts := r.Listener.Requests(); len(contacts) != 0 {
				t.Errorf("a refused call made listener requests: %v", contacts)
			}
		})
	}
}

func TestExpectsReplyKeepsTodaysSpellingsAndUnknownMembersAreIgnored(t *testing.T) {
	for _, tc := range []struct {
		given any
		sent  string
	}{
		{false, "false"}, {"false", "false"}, {"none", "false"}, {"optional", `"optional"`}, {"required", `"required"`}, {true, `"required"`}, {"true", `"required"`},
		{json.RawMessage(`"requ\u0069red"`), `"required"`}, {json.RawMessage(`"n\u006fne"`), "false"}, {json.RawMessage(`"\u0074rue"`), `"required"`},
	} {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
		succeed(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "expects_reply": tc.given, "msg": "an unknown member"})
		sends := r.Requests("/v1/messages/send")
		if len(sends) != 1 {
			t.Fatalf("expects_reply %v: %d sends, want one", tc.given, len(sends))
		}
		var body struct {
			ExpectsReply json.RawMessage `json:"expects_reply"`
			Msg          *string         `json:"msg"`
		}
		if err := json.Unmarshal(sends[0].Body, &body); err != nil || string(body.ExpectsReply) != tc.sent || body.Msg != nil {
			t.Errorf("expects_reply %#v sent %s (msg %v, %v), want %s and no msg", tc.given, body.ExpectsReply, body.Msg, err, tc.sent)
		}
	}
}

type todaysOff struct {
	Source        string          `json:"source"`
	MessagePrefix string          `json:"message_prefix"`
	Capabilities  json.RawMessage `json:"capabilities"`
}

type todaysInitialize struct {
	Source string `json:"source"`
	Result struct {
		ProtocolVersion string          `json:"protocolVersion"`
		Capabilities    json.RawMessage `json:"capabilities"`
		ServerInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
		Instructions string `json:"instructions"`
	} `json:"result"`
}

func envoyOffRig(t *testing.T) *envoyopstest.Rig {
	t.Helper()
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	file := filepath.Join(t.TempDir(), "envoy.json")
	if err := os.WriteFile(file, []byte(`{"envoy":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.Env["ENVOY_CONFIG_FILE"] = file
	return r
}

func TestEnvoyOffListsNoToolAndRefusesEveryCall(t *testing.T) {
	var today todaysOff
	readFixture(t, "today/envoy-off.json", &today)
	if today.Source == "" || today.MessagePrefix == "" {
		t.Fatal("testdata/today/envoy-off.json gives no source or no message prefix: UNKNOWN")
	}
	r := envoyOffRig(t)
	session := open(t, r)
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil || len(listed.Tools) != 0 {
		t.Fatalf("ListTools = %v, %v; want no tool", listed, err)
	}
	names := append(everyTool(t), "no_such_tool")
	for _, tool := range names {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"session_id": sessionB, "message": "hi"}})
		var wire *jsonrpc.Error
		if !errors.As(err, &wire) || result != nil || !strings.HasPrefix(wire.Message, today.MessagePrefix) || len(wire.Message) == len(today.MessagePrefix) {
			t.Errorf("%s: result %v, error %v; want a JSON-RPC error and no result, whose message is %q and the reason (%s)", tool, result, err, today.MessagePrefix, today.Source)
		}
	}
	if contacts := r.Listener.Requests(); len(contacts) != 0 {
		t.Errorf("Envoy off made listener requests: %v", contacts)
	}
}

func TestInitializeGivesTodaysAnswerWithTheBuildsVersion(t *testing.T) {
	var on todaysInitialize
	readFixture(t, "today/initialize.json", &on)
	var off todaysOff
	readFixture(t, "today/envoy-off.json", &off)
	if on.Source == "" || on.Result.Instructions == "" || on.Result.ServerInfo.Name == "" || off.Source == "" {
		t.Fatal("testdata/today/initialize.json or envoy-off.json gives no source, no instructions or no name: UNKNOWN")
	}
	const version = "0.0.0-initialize-test"
	for _, tc := range []struct {
		name         string
		r            *envoyopstest.Rig
		capabilities json.RawMessage
		instructions string
		source       string
	}{
		{"Envoy on", envoyopstest.New(t).UnderOhMyPi(sessionA), on.Result.Capabilities, on.Result.Instructions, on.Source},
		{"Envoy off", envoyOffRig(t), off.Capabilities, "", off.Source},
	} {
		config := tc.r.Config()
		answer := connect(t, envoytools.Options{Config: config, Version: version}).InitializeResult()
		got, err := json.Marshal(answer.Capabilities)
		if err != nil {
			t.Fatal(err)
		}
		sameJSON(t, tc.name+" capabilities", string(got), string(tc.capabilities))
		if answer.Instructions != tc.instructions {
			t.Errorf("%s: instructions %q; want %q (%s)", tc.name, answer.Instructions, tc.instructions, tc.source)
		}
		if answer.ServerInfo == nil || answer.ServerInfo.Name != on.Result.ServerInfo.Name || answer.ServerInfo.Version != version {
			t.Errorf("%s: serverInfo %+v; want the name %q of today's answer and the version the server was given, %q (NC-6, r5/rulings-nc.md item 2)", tc.name, answer.ServerInfo, on.Result.ServerInfo.Name, version)
		}
	}
}

func TestAGoHarnessWithoutASocketMakesNoServer(t *testing.T) {
	r := envoyopstest.New(t)
	r.Env["ENVOY_AGENT_SOCKET_KIND"] = "go-harness"
	_, err := envoytools.NewServer(envoytools.Options{Config: r.Config()})
	if err == nil || envoyops.Problem(err).Code != envoyops.CodeGoHarnessWithoutSocket {
		t.Fatalf("NewServer: %v; want GO_HARNESS_WITHOUT_SOCKET", err)
	}
}

var standaloneArguments = map[string]map[string]any{
	"envoy_subscribe":   {"topics": []any{"notifications.team.example"}},
	"envoy_unsubscribe": {},
	"envoy_list":        {},
	"envoy_inbox":       {},
	"envoy_send":        {"session_id": sessionB, "message": "hi"},
	"envoy_publish":     {"topic": "notifications.team.example", "message": "hi"},
	"envoy_role_set":    {"role": "lead"},
	"envoy_role_get":    {"role": "lead"},
	"envoy_whoami":      {},
	"envoy_sessions":    {},
	"slack_post":        {"channel": "C00000000", "text": "hi"},
	"envoy_broadcast":   {"message": "hi", "all_machines": true},
}

func allowedListenerRoute(r listenerclienttest.Request) bool {
	switch {
	case r.Method == http.MethodPost && (r.Path == "/v1/messages/send" || r.Path == "/v1/messages/publish"):
		return true
	case r.Method == http.MethodGet && r.Path == "/v1/sessions":
		return true
	case r.Method == http.MethodGet && strings.HasPrefix(r.Path, "/v1/roles/") && r.Path != "/v1/roles/set" && r.Path != "/v1/roles/set-if-holder":
		return true
	}
	return false
}

func registrations(requests []listenerclienttest.Request) []string {
	var out []string
	for _, r := range requests {
		if strings.HasPrefix(r.Path, "/v1/interests") || r.Path == "/v1/roles/set" || r.Path == "/v1/roles/set-if-holder" {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	return out
}

func TestTheStandalonePathBesideARegisteredTerminalRegistersNothing(t *testing.T) {
	terminal := listenerwire.SessionInfo{SessionID: sessionA, State: "live", MachineID: envoyopstest.Machine, Host: envoyopstest.Machine, Dir: "/work", Title: "terminal", Capabilities: []string{"notify"}, Topics: []string{"notifications.team.example"}}
	peer := listenerwire.SessionInfo{SessionID: sessionB, State: "live", MachineID: envoyopstest.Machine, Host: envoyopstest.Machine, Dir: "/work", Title: "peer"}
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, terminal, peer))
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
	r.Listener.Script(http.MethodPost, "/v1/messages/publish", listenerclienttest.Answer{Body: `{"event_id":"e-2","topic":"notifications.team.example","recipients":1}`})
	r.Listener.Script(http.MethodGet, "/v1/roles/lead", listenerclienttest.Answer{Body: `{"holder":"` + sessionB + `","role":"lead","holder_state":"live","capabilities":[],"claim_revision":1,"dir":"/work","host":"h","last_seen":null,"machine_id":"m","title":"t"}`})
	session := open(t, r)
	names := listed(t, session)
	if want := everyTool(t); len(names) != len(want) {
		t.Errorf("the standalone server lists %v, want every tool %v", names, want)
	}
	for _, name := range names {
		args, ok := standaloneArguments[name]
		if !ok {
			t.Errorf("the test has no arguments for %s: UNKNOWN", name)
			continue
		}
		before, trades := r.Listener.Requests(), r.Broker.Sessions()
		text, failed := call(t, session, name, args)
		switch {
		case slices.Contains(envoytoolstest.Local, name):
			if !failed || !strings.HasPrefix(text, "NO_SOCKET: ") {
				t.Errorf("%s on the standalone path: %q (error %t); want a NO_SOCKET refusal", name, text, failed)
			}
			if after := r.Listener.Requests(); len(after) != len(before) || len(r.Broker.Sessions()) != len(trades) {
				t.Errorf("%s refused with NO_SOCKET after listener requests %v and %d credential trades; want none", name, after[len(before):], len(r.Broker.Sessions())-len(trades))
			}
		case name == "slack_post":
			if strings.HasPrefix(text, "NO_SOCKET: ") {
				t.Errorf("%s on the standalone path: %q; it needs no local registration", name, text)
			}
		case failed:
			t.Errorf("%s on the standalone path: %q; want its listener call to work", name, text)
		}
	}
	if len(r.Broker.Sessions()) == 0 {
		t.Error("the broker saw no credential trade, so the trade count of the NO_SOCKET refusals saw nothing: UNKNOWN")
	}
	requests := r.Listener.Requests()
	if len(requests) == 0 {
		t.Fatal("the listener saw no request, so no route was checked: UNKNOWN")
	}
	for _, request := range requests {
		if !allowedListenerRoute(request) {
			t.Errorf("the tool server called %s %s, which an agent without a shell may not call", request.Method, request.Path)
		}
	}
	if got := registrations(requests); len(got) != 0 {
		t.Errorf("the tool server made registration requests beside the terminal: %v", got)
	}

	control := envoyopstest.New(t)
	for _, path := range []string{"/v1/interests/subscribe", "/v1/roles/set", "/v1/roles/set-if-holder"} {
		response, err := http.Post(control.Listener.URL()+path, "application/json", strings.NewReader(`{"session_id":"`+sessionA+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}
	if got := control.Listener.Requests(); len(registrations(got)) != 3 || slices.ContainsFunc(got, allowedListenerRoute) {
		t.Errorf("control: the registration requests %v pass the checks", got)
	}
}

type unknownMemberOutcome struct {
	text     string
	failed   bool
	requests []string
	bodies   []string
}

func callOnEveryRoute(t *testing.T, name string, args map[string]any) unknownMemberOutcome {
	t.Helper()
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
	r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: added})
	r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["notifications.team.example"],"kept":[]}`})
	r.Socket.Script(http.MethodPost, "/role", agentsockettest.Answer{Body: `{"role":"lead","released":"","warnings":[]}`})
	r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[]}`})
	scriptListenerWrites(r)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, envoyopstest.Machine, envoyopstest.Machine, "")))
	r.Listener.Script(http.MethodGet, "/v1/roles/lead", listenerclienttest.Answer{Body: `{"role":"lead","holder":"` + sessionB + `","host":"h","last_seen":1762000000000,"state":"live","holder_state":"live"}`})
	options, broker := slackOptions(t, r, slack.URL)
	options.Config.Transport = sessionPages{}
	var got unknownMemberOutcome
	got.text, got.failed = call(t, connect(t, options), name, args)
	for _, request := range r.Listener.Requests() {
		got.requests = append(got.requests, "listener "+request.Method+" "+request.Path+"?"+request.Query.Encode())
		got.bodies = append(got.bodies, string(request.Body))
	}
	for _, request := range r.Socket.Requests() {
		got.requests = append(got.requests, "socket "+request.Method+" "+request.Target)
		got.bodies = append(got.bodies, string(request.Body))
	}
	for _, asked := range broker.Calls(t) {
		got.requests = append(got.requests, "agent-secrets "+strings.Join(asked, " "))
	}
	for _, read := range slack.Reads() {
		got.requests = append(got.requests, "Slack read ?"+read.RawQuery)
	}
	for _, post := range slack.Calls() {
		got.requests = append(got.requests, "Slack "+post.Method+" "+post.Path)
		got.bodies = append(got.bodies, string(post.Body))
	}
	return got
}

func TestAValidCallWithAMemberItsSchemaDoesNotNameWorksAsTheCallWithout(t *testing.T) {
	const member, oneInvocation = "capture_unknown_member", "0f8fad5b-d9cb-469f-a165-70867728950e"
	recorded := 0
	for _, name := range everyTool(t) {
		valid, ok := standaloneArguments[name]
		if !ok {
			t.Errorf("the test has no valid call of %s: UNKNOWN", name)
			continue
		}
		valid = maps.Clone(valid)
		if name == "envoy_broadcast" {
			valid["invocation_id"] = oneInvocation
		}
		extra := maps.Clone(valid)
		extra[member] = "capture"
		without, with := callOnEveryRoute(t, name, valid), callOnEveryRoute(t, name, extra)
		if without.failed {
			t.Errorf("%s with %v: %q; want it to work, so the member's case has a call to compare", name, valid, without.text)
			continue
		}
		if with.failed || with.text != without.text {
			t.Errorf("%s with the member %s: %q (error %t); want today's result of capture (e), the result without it: %q", name, member, with.text, with.failed, without.text)
		}
		if !slices.Equal(with.requests, without.requests) {
			t.Errorf("%s with the member %s made\n%s\nwithout it\n%s", name, member, strings.Join(with.requests, "\n"), strings.Join(without.requests, "\n"))
		}
		for _, text := range append(slices.Clone(with.requests), with.bodies...) {
			if strings.Contains(text, member) {
				t.Errorf("%s passed on the member %s, which today's server drops: %s", name, member, text)
			}
		}
		recorded += len(with.requests)
	}
	if recorded == 0 {
		t.Fatal("no call made a request, so no request was checked for the member: UNKNOWN")
	}
}

func schemaWithoutDescriptions(t *testing.T, schema any) string {
	t.Helper()
	data, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatalf("the input schema %s is no JSON object: %v", data, err)
	}
	if properties, ok := object["properties"].(map[string]any); ok {
		for _, property := range properties {
			if p, ok := property.(map[string]any); ok {
				delete(p, "description")
			}
		}
	}
	if required, ok := object["required"].([]any); ok {
		slices.SortFunc(required, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	}
	out, _ := json.Marshal(object)
	return string(out)
}

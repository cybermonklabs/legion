package envoytools_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testcheckout"
)

// todaysToolNames reads the names of today's tools from the TypeScript tool contract.
func todaysToolNames(t *testing.T) []string {
	t.Helper()
	path := filepath.Join(testcheckout.RepositoryRoot(t), "packages", "envoy-client", "src", "tool-contract.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read today's tool contract: %v", err)
	}
	source := string(data)
	start := strings.Index(source, "export const envoyToolSpecs = [")
	end := strings.Index(source, "] as const satisfies readonly ToolSpec[]")
	if start < 0 || end < start {
		t.Fatalf("%s holds no envoyToolSpecs list: UNKNOWN", path)
	}
	var names []string
	for _, match := range regexp.MustCompile(`(?m)^    name: "([a-z_]+)",$`).FindAllStringSubmatch(source[start:end], -1) {
		names = append(names, match[1])
	}
	if len(names) == 0 {
		t.Fatalf("no tool name read from %s: UNKNOWN", path)
	}
	return names
}

func TestTheCatalogueKeepsTodaysToolNames(t *testing.T) {
	today := todaysToolNames(t)
	t.Logf("today's tools: %v", today)
	var names []string
	for _, tool := range envoytools.Tools() {
		names = append(names, tool.Name)
	}
	for _, name := range today {
		if !slices.Contains(names, name) {
			t.Errorf("today's tool %s is not in the catalogue %v", name, names)
		}
	}
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			t.Errorf("the catalogue names %s twice", name)
		}
		seen[name] = true
	}
}

func TestTheServerListsEachToolWithAnObjectSchema(t *testing.T) {
	r := envoyopstest.New(t)
	listed, err := open(t, r).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	catalogue := envoytools.Tools()
	if len(catalogue) == 0 {
		t.Fatal("the catalogue is empty: UNKNOWN")
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		byName[tool.Name] = tool
	}
	if len(byName) != len(catalogue) {
		t.Errorf("the server lists %d tools, the catalogue has %d", len(byName), len(catalogue))
	}
	for _, want := range catalogue {
		got := byName[want.Name]
		if got == nil {
			t.Errorf("the server does not list %s", want.Name)
			continue
		}
		if got.Description != want.Description || got.Description == "" {
			t.Errorf("%s: the listed description differs from the catalogue's or is empty", want.Name)
		}
		data, _ := json.Marshal(got.InputSchema)
		var schema struct {
			Type       string                     `json:"type"`
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if err := json.Unmarshal(data, &schema); err != nil || schema.Type != "object" {
			t.Errorf("%s: input schema %s, want an object schema", want.Name, data)
		}
		for _, name := range schema.Required {
			if _, ok := schema.Properties[name]; !ok {
				t.Errorf("%s: requires %s, which it does not describe", want.Name, name)
			}
		}
		if len(want.Command) == 0 {
			t.Errorf("%s names no envoy command", want.Name)
		}
	}
	if contacts := r.Listener.Requests(); len(contacts) != 0 {
		t.Errorf("listing the tools made listener requests: %v", contacts)
	}
}

func TestArgumentsThatDoNotFitRefuseTheCallBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"envoy_send", nil, "envoy_send was not called: 2 problems\n- session_id is required (string)\n- message is required (string)"},
		{"envoy_send", map[string]any{"session_id": 5, "message": "hi", "urgency": "now", "expects_reply": "no", "expires_at": 1.5},
			"envoy_send was not called: 4 problems\n- session_id must be a string, not 5\n- urgency must be one of low|med|high|blocking; got \"now\"\n" +
				"- expects_reply must be one of false|optional|required; got \"no\"\n- expires_at must be an integer, not 1.5"},
		{"envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": "ABC"},
			"envoy_send was not called: 1 problem\n- idempotency_key must be the key an unconfirmed send named, a lower-case UUID; got \"ABC\""},
		{"envoy_publish", map[string]any{"topic": nil, "message": []any{"hi"}},
			"envoy_publish was not called: 2 problems\n- topic must be a string, not null\n- message must be a string, not an array"},
		{"envoy_subscribe", map[string]any{"topics": "notifications.team.example"},
			"envoy_subscribe was not called: 1 problem\n- topics must be an array, not a string"},
		{"envoy_subscribe", map[string]any{"topics": []any{"notifications.team.example", 7}},
			"envoy_subscribe was not called: 1 problem\n- topics.1 must be a string, not 7"},
		{"envoy_subscribe", map[string]any{"topics": []any{}},
			"envoy_subscribe was not called: 1 problem\n- topics must name at least one topic"},
		{"envoy_unsubscribe", map[string]any{"topics": []any{}},
			"envoy_unsubscribe was not called: 1 problem\n- topics must name at least one topic; omit topics to remove every topic you can remove"},
		{"slack_post", map[string]any{"channel": "", "text": strings.Repeat("\U0001F600", 2001)},
			"slack_post was not called: 2 problems\n- channel must have at least 1 character\n- text is 2 characters over the 4000-character limit (4002/4000)"},
		{"envoy_broadcast", map[string]any{"machine": "pod-3f", "all_machines": true, "invocation_id": "not-a-uuid"},
			"envoy_broadcast was not called: 3 problems\n- choose machine or all_machines, not both\n- message is required unless dry_run is true\n" +
				"- invocation_id must be a UUID; got \"not-a-uuid\""},
		{"envoy_broadcast", map[string]any{"dry_run": "yes"},
			"envoy_broadcast was not called: 1 problem\n- dry_run must be a boolean, not a string"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			got := fail(t, open(t, r), tc.tool, tc.args)
			if got != tc.want {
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

func TestEnvoyOffListsNoToolAndRefusesEveryCall(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	file := filepath.Join(t.TempDir(), "envoy.json")
	if err := os.WriteFile(file, []byte(`{"envoy":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.Env["ENVOY_CONFIG_FILE"] = file
	session := open(t, r)
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil || len(listed.Tools) != 0 {
		t.Fatalf("ListTools = %v, %v; want no tool", listed, err)
	}
	for _, tool := range []string{"envoy_sessions", "envoy_send", "no_such_tool"} {
		_, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"session_id": sessionB, "message": "hi"}})
		if err == nil || !strings.Contains(err.Error(), "Envoy is off for this session: ") || strings.HasSuffix(err.Error(), "Envoy is off for this session: ") {
			t.Errorf("%s: %v; want the JSON-RPC error that says why Envoy is off", tool, err)
		}
	}
	if contacts := r.Listener.Requests(); len(contacts) != 0 {
		t.Errorf("Envoy off made listener requests: %v", contacts)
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

// standaloneArguments are valid arguments for each tool on the standalone path.
var standaloneArguments = map[string]map[string]any{
	"envoy_subscribe":    {"topics": []any{"notifications.team.example"}},
	"envoy_unsubscribe":  {},
	"envoy_list":         {},
	"envoy_inbox":        {},
	"envoy_send":         {"session_id": sessionB, "message": "hi"},
	"envoy_publish":      {"topic": "notifications.team.example", "message": "hi"},
	"envoy_role_set":     {"role": "lead"},
	"envoy_role_get":     {"role": "lead"},
	"envoy_whoami":       {},
	"envoy_sessions":     {},
	"slack_post":         {"channel": "C00000000", "text": "hi"},
	"envoy_broadcast":    {"message": "hi", "all_machines": true},
	"envoy_session_get":  {"session_id": sessionB},
	"envoy_config_get":   {},
	"envoy_config_check": {},
}

// allowedListenerRoute says whether an agent without a shell may call a listener route, by the
// local contract's section "An agent without a shell".
func allowedListenerRoute(r listenerclienttest.Request) bool {
	switch {
	case r.Method == http.MethodPost && (r.Path == "/v1/messages/send" || r.Path == "/v1/messages/publish"):
		return true
	case r.Method == http.MethodGet && r.Path == "/v1/sessions":
		return true
	case r.Method == http.MethodGet && strings.HasPrefix(r.Path, "/v1/roles/") && r.Path != "/v1/roles/set":
		return true
	}
	return false
}

func registrations(requests []listenerclienttest.Request) []string {
	var out []string
	for _, r := range requests {
		if strings.HasPrefix(r.Path, "/v1/interests") || r.Path == "/v1/roles/set" {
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
	for _, tool := range envoytools.Tools() {
		args, ok := standaloneArguments[tool.Name]
		if !ok {
			t.Errorf("the test has no arguments for %s: UNKNOWN", tool.Name)
			continue
		}
		text, failed := call(t, session, tool.Name, args)
		if tool.Local && (!failed || !strings.HasPrefix(text, "NO_SOCKET: ")) {
			t.Errorf("%s on the standalone path: %q (error %t); want a NO_SOCKET refusal", tool.Name, text, failed)
		}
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

	control := envoyopstest.New(t).UnderOhMyPi(sessionA)
	control.Listener.Script(http.MethodPost, "/v1/interests/subscribe", listenerclienttest.Answer{Body: `{"session_id":"` + sessionA + `","topics":["notifications.team.example"]}`})
	ops, err := envoyops.New(control.Config())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ops.Follow(t.Context(), []string{"notifications.team.example"})
	if got := control.Listener.Requests(); len(registrations(got)) == 0 || allowedListenerRoute(got[len(got)-1]) {
		t.Errorf("control: the command's own standalone follow made %v, which the checks do not catch", got)
	}
}

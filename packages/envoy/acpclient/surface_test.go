package acpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

// rpcReply is one answer the client sent the agent.
type rpcReply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"error"`
}

// sentLines is every line the client has sent so far.
func sentLines(a *agent) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.lines...)
}

// ask sends one request from the agent to the client and gives back the client's answer. It is how
// a test reads what the client answers the agent's own calls, which the rig does not answer.
func ask(t *testing.T, a *agent, id, method, params string) rpcReply {
	t.Helper()
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":%q,"params":%s}`, id, method, params))
	deadline := time.After(wait)
	for {
		for _, line := range sentLines(a) {
			var r rpcReply
			if json.Unmarshal([]byte(line), &r) != nil {
				continue
			}
			if string(r.ID) != id || (len(r.Result) == 0 && r.Error == nil) {
				continue
			}
			return r
		}
		// Every line the client sends is in a.lines before the rig passes it on, so a line
		// arriving is the fact this waits on, and nothing here sleeps.
		select {
		case <-a.got:
		case <-deadline:
			t.Fatalf("the client sent no answer to %s within %s; it sent %v", method, wait, sentLines(a))
		}
	}
}

// Options.Client and Options.Capabilities are what the agent is told, and nothing of them is the
// package's own.
func TestInitializeCarriesTheCallersNameAndCapabilities(t *testing.T) {
	t.Parallel()
	a, clientEnd := startAgent(t, resumeAndLoad, nil)
	meta, err := acp.NewMeta(map[string]any{"vendor.example/shim": map[string]any{"v": 3}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := Connect(t.Context(), clientEnd, Options{
		Client:       acp.Implementation{Name: "legion-shim", Version: "7.1"},
		Capabilities: acp.ClientCapabilities{Fs: acp.FileSystemCapabilities{ReadTextFile: true}, Meta: meta},
		Handler:      newRecorder(),
	})
	if err != nil {
		t.Fatalf("Connect = %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	for _, want := range []string{
		`"name":"legion-shim"`,
		`"version":"7.1"`,
		`"readTextFile":true`,
		`"vendor.example/shim"`,
		`"protocolVersion":1`,
	} {
		if !a.sent(want) {
			t.Errorf("initialize did not carry %s; the client sent %v", want, sentLines(a))
		}
	}
}

// The SDK has no field for session.cursors, so Connect adds it to the line itself, and changes nothing else.
func TestInitializeAsksForCursorsOnlyWhenTheCallerDoes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		session *acp.ClientSessionCapabilities
		cursors bool
		want    string
	}{
		"with other capabilities": {&acp.ClientSessionCapabilities{Compaction: &acp.CompactionCapabilities{}}, true, `{"compaction":{},"cursors":{}}`},
		"alone":                   {nil, true, `{"cursors":{}}`},
		"not at all":              {&acp.ClientSessionCapabilities{Compaction: &acp.CompactionCapabilities{}}, false, `{"compaction":{}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, clientEnd := startAgent(t, resumeAndLoad, nil)
			c, err := Connect(t.Context(), clientEnd, Options{
				Client:       acp.Implementation{Name: "legion", Version: "1"},
				Capabilities: acp.ClientCapabilities{Subagents: &acp.SubagentCapabilities{}, Session: tc.session},
				Cursors:      tc.cursors,
				Handler:      newRecorder(),
			})
			if err != nil {
				t.Fatalf("Connect = %v", err)
			}
			t.Cleanup(func() { _ = c.Close() })
			var sent struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params struct {
					Version int `json:"protocolVersion"`
					Client  struct {
						Name string `json:"name"`
					} `json:"clientInfo"`
					Capabilities struct {
						Subagents *struct{}       `json:"subagents"`
						Session   json.RawMessage `json:"session"`
					} `json:"clientCapabilities"`
				} `json:"params"`
			}
			lines := sentLines(a)
			if err := json.Unmarshal([]byte(lines[0]), &sent); err != nil {
				t.Fatal(err)
			}
			if params := sent.Params; len(lines) != 1 || sent.ID == nil || sent.Method != "initialize" || params.Version != 1 || params.Client.Name != "legion" ||
				params.Capabilities.Subagents == nil || string(params.Capabilities.Session) != tc.want {
				t.Fatalf("the agent got %q, want the capabilities %s for the session", lines, tc.want)
			}
		})
	}
}

// Agent is the agent's own answer, which a caller reads to know what the agent offers.
func TestAgentIsTheAgentsOwnAnswer(t *testing.T) {
	t.Parallel()
	c, _ := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
	got := c.Agent()
	if got.ProtocolVersion != acp.ProtocolVersionNumber {
		t.Errorf("Agent().ProtocolVersion = %d, want %d", got.ProtocolVersion, acp.ProtocolVersionNumber)
	}
	if got.AgentInfo == nil || got.AgentInfo.Name != "scripted" || got.AgentInfo.Version != "1" {
		t.Errorf("Agent().AgentInfo = %+v, want the agent's own name and version", got.AgentInfo)
	}
	if !got.AgentCapabilities.LoadSession || got.AgentCapabilities.SessionCapabilities.Resume == nil {
		t.Errorf("Agent().AgentCapabilities = %+v, want what the agent stated", got.AgentCapabilities)
	}
	if _, ok := got.Meta[legionacp.SteeringKey]; !ok {
		t.Errorf("Agent().Meta = %v, want the agent's own _meta", got.Meta)
	}
}

// Authenticate sends the caller's method and nothing else.
func TestAuthenticateSendsTheCallersMethod(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, nil, newRecorder())
	done := make(chan error, 1)
	go func() {
		_, err := c.Authenticate(t.Context(), acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken})
		done <- err
	}()
	m := a.next(acp.AgentMethodAuthenticate)
	if !strings.Contains(string(m.Params), fmt.Sprintf(`"methodId":%q`, legionacp.AuthMethodToken)) {
		t.Errorf("authenticate carried %s, want the caller's own method id", m.Params)
	}
	a.reply(m.ID, acp.AuthenticateResponse{})
	if err := <-done; err != nil {
		t.Fatalf("Authenticate = %v", err)
	}
}

// Notify sends a notification, which has no id and gets no answer.
func TestNotifySendsANotificationWithNoID(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, nil, newRecorder())
	if err := c.Notify(t.Context(), "_vendor.example/note", map[string]any{"n": 1}); err != nil {
		t.Fatalf("Notify = %v", err)
	}
	m := a.next("_vendor.example/note")
	if m.ID != nil {
		t.Errorf("Notify sent a request with id %s; a notification has none", *m.ID)
	}
	if !strings.Contains(string(m.Params), `"n":1`) {
		t.Errorf("the notification carried %s", m.Params)
	}
}

// Every method that starts with "_" reaches Handler.Extension, as a request and as a
// notification, and the handler's own answer is what the agent gets.
func TestExtensionMethodsReachTheHandler(t *testing.T) {
	t.Parallel()
	type call struct{ method, params string }
	calls := make(chan call, 8)
	h := newRecorder()
	h.extension = func(method string, params json.RawMessage) (any, *acp.RequestError) {
		calls <- call{method: method, params: string(params)}
		if method == "_vendor.example/fail" {
			return nil, &acp.RequestError{Code: -32010, Message: "no", Data: json.RawMessage(`{"vendor.example/why":{"tries":2}}`)}
		}
		return map[string]any{"ok": true}, nil
	}
	_, a := connect(t, resumeAndLoad, nil, h)

	got := ask(t, a, "9001", "_vendor.example/do", `{"n":1}`)
	if got.Error != nil || !strings.Contains(string(got.Result), `"ok":true`) {
		t.Errorf("the agent got %+v, want the handler's own result", got)
	}
	if c := <-calls; c.method != "_vendor.example/do" || !strings.Contains(c.params, `"n":1`) {
		t.Errorf("the handler got %+v, want the agent's own method and params", c)
	}

	got = ask(t, a, "9002", "_vendor.example/fail", `{}`)
	if got.Error == nil || got.Error.Code != -32010 {
		t.Fatalf("the agent got %+v, want the handler's own error", got)
	}
	if !strings.Contains(string(got.Error.Data), `"vendor.example/why"`) {
		t.Errorf("the handler's Data reached the agent as %s", got.Error.Data)
	}
	<-calls

	a.send(`{"jsonrpc":"2.0","method":"_vendor.example/note","params":{"n":2}}`)
	select {
	case c := <-calls:
		if c.method != "_vendor.example/note" || !strings.Contains(c.params, `"n":2`) {
			t.Errorf("the handler got %+v for the notification", c)
		}
	case <-time.After(wait):
		t.Fatalf("an extension notification did not reach the handler within %s", wait)
	}
}

// A tool permission request is the handler's to answer, because no person is present.
func TestPermissionReachesTheHandler(t *testing.T) {
	t.Parallel()
	seen := make(chan acp.RequestPermissionRequest, 1)
	h := newRecorder()
	h.permission = func(p acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
		seen <- p
		return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{
			Selected: &acp.RequestPermissionOutcomeSelected{OptionId: "allow", Outcome: "selected"},
		}}, nil
	}
	_, a := connect(t, resumeAndLoad, nil, h)

	got := ask(t, a, "9100", acp.ClientMethodSessionRequestPermission,
		`{"sessionId":"ses-1","options":[{"kind":"allow_once","name":"Allow","optionId":"allow"}],"toolCall":{"toolCallId":"call-1"}}`)
	if got.Error != nil {
		t.Fatalf("the agent got %+v, want the handler's answer", got.Error)
	}
	if !strings.Contains(string(got.Result), `"optionId":"allow"`) {
		t.Errorf("the handler's outcome reached the agent as %s", got.Result)
	}
	select {
	case p := <-seen:
		if p.SessionId != "ses-1" || len(p.Options) != 1 {
			t.Errorf("the handler got %+v, want the agent's own request", p)
		}
	case <-time.After(wait):
		t.Fatalf("the permission request did not reach the handler within %s", wait)
	}
}

// This package serves no file-system, terminal or elicitation method of its own, so the agent is
// told so rather than left waiting.
func TestUnservedClientMethodsAnswerMethodNotFound(t *testing.T) {
	t.Parallel()
	_, a := connect(t, resumeAndLoad, nil, newRecorder())
	for i, tc := range []struct{ method, params string }{
		{acp.ClientMethodFsReadTextFile, `{"sessionId":"ses-1","path":"/w/x"}`},
		{acp.ClientMethodFsWriteTextFile, `{"sessionId":"ses-1","path":"/w/x","content":"hi"}`},
		{acp.ClientMethodTerminalCreate, `{"sessionId":"ses-1","command":"ls"}`},
		{acp.ClientMethodTerminalKill, `{"sessionId":"ses-1","terminalId":"t1"}`},
		{acp.ClientMethodTerminalOutput, `{"sessionId":"ses-1","terminalId":"t1"}`},
		{acp.ClientMethodTerminalRelease, `{"sessionId":"ses-1","terminalId":"t1"}`},
		{acp.ClientMethodTerminalWaitForExit, `{"sessionId":"ses-1","terminalId":"t1"}`},
	} {
		got := ask(t, a, fmt.Sprint(9200+i), tc.method, tc.params)
		// The code is written out: a test that scripts the agent, or reads its answer, with the
		// package's own constant cannot fail when that constant moves.
		if got.Error == nil || got.Error.Code != -32601 {
			t.Errorf("%s answered %+v, want method not found (-32601)", tc.method, got)
		}
	}
}

// ACP states session/update as a notification. One sent as a request is refused, and never reaches
// the handler as an update.
func TestSessionUpdateSentAsARequestIsRefused(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	_, a := connect(t, resumeAndLoad, nil, h)
	got := ask(t, a, "9300", acp.ClientMethodSessionUpdate,
		`{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"x"}}}`)
	if got.Error == nil || got.Error.Code != -32600 {
		t.Fatalf("session/update as a request answered %+v, want an invalid request", got)
	}
	if n := h.count(); n != 0 {
		t.Errorf("the handler got %d updates from a session/update sent as a request", n)
	}
}

// A steer that joins the running turn is no error.
func TestSteerThatJoinsTheTurnIsNoError(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
	s := newSession(t, c, a, "ses-1", "")
	done := make(chan error, 1)
	go func() { done <- s.Steer(t.Context(), []acp.ContentBlock{acp.TextBlock("take this")}, nil) }()
	m := a.next(legionacp.MethodSteering)
	a.reply(m.ID, legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected})
	if err := <-done; err != nil {
		t.Fatalf("Steer that joined the turn = %v", err)
	}
}

// The package always asks for the prompt-required behaviour, and a caller's own _meta cannot
// change it: otherwise an idle agent starts a turn of its own and ErrIdle stops meaning what it
// says.
func TestSteerIgnoresACallersIdleBehavior(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
	s := newSession(t, c, a, "ses-1", "")
	done := make(chan error, 1)
	go func() {
		done <- s.Steer(t.Context(), []acp.ContentBlock{acp.TextBlock("x")}, map[string]any{
			legionacp.SteeringKey: map[string]any{"idleBehavior": "startTurn"},
		})
	}()
	m := a.next(legionacp.MethodSteering)
	var params struct {
		Meta acp.Meta `json:"_meta"`
	}
	if err := json.Unmarshal(m.Params, &params); err != nil {
		t.Fatalf("the steering params: %v", err)
	}
	var steering legionacp.SteeringMeta
	if err := params.Meta.Get(legionacp.SteeringKey, &steering); err != nil {
		t.Fatalf("the steering _meta: %v", err)
	}
	if steering.IdleBehavior != legionacp.IdlePromptRequired {
		t.Errorf("the steer asked for idleBehavior %q, want %q, which a caller cannot change",
			steering.IdleBehavior, legionacp.IdlePromptRequired)
	}
	a.reply(m.ID, legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected})
	if err := <-done; err != nil {
		t.Fatalf("Steer = %v", err)
	}
}

// Resume and Load send the caller's directory and _meta, and never a null list of servers. The SDK
// itself sees to that: LoadSessionRequest's MarshalJSON writes a nil list as [], and
// ResumeSessionRequest leaves an empty or nil list out (`json:"mcpServers,omitempty"`). So this
// holds the wire, and not the package's own servers function, which changes nothing on it.
func TestReopenSendsTheCallersFieldsAndNoNullServerList(t *testing.T) {
	t.Parallel()
	role := &acp.SystemPrompt{Mode: acp.SystemPromptModeAppend, Content: []acp.ContentBlock{acp.TextBlock("the role")}}
	for _, tc := range []struct {
		name, method string
		want         []string
		absent       string
		call         func(*Conn) error
	}{
		{"Resume", acp.AgentMethodSessionResume, nil, `"mcpServers"`, func(c *Conn) error {
			_, err := c.Resume(t.Context(), "ses-7", ReopenRequest{Cwd: "/w/dir", SystemPrompt: role, Meta: map[string]any{"vendor.example/k": "v"}})
			return err
		}},
		{"Load", acp.AgentMethodSessionLoad, []string{`"mcpServers":[]`}, `"mcpServers":null`, func(c *Conn) error {
			_, err := c.Load(t.Context(), "ses-7", ReopenRequest{Cwd: "/w/dir", SystemPrompt: role, Meta: map[string]any{"vendor.example/k": "v"}})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, a := connect(t, resumeAndLoad, nil, newRecorder())
			done := make(chan error, 1)
			go func() { done <- tc.call(c) }()
			m := a.next(tc.method)
			for _, want := range append([]string{`"sessionId":"ses-7"`, `"cwd":"/w/dir"`, `"vendor.example/k":"v"`,
				`"systemPrompt":{"content":[{"text":"the role","type":"text"}],"mode":"append"}`}, tc.want...) {
				if !strings.Contains(string(m.Params), want) {
					t.Errorf("%s carried %s, want %s in it", tc.method, m.Params, want)
				}
			}
			if strings.Contains(string(m.Params), tc.absent) {
				t.Errorf("%s carried %s, and %s may not be in it", tc.method, m.Params, tc.absent)
			}
			a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{}}`, string(*m.ID)))
			if err := <-done; err != nil {
				t.Fatalf("%s = %v", tc.name, err)
			}
		})
	}
}

func TestASessionHasTheSettingsOfTheAnswerThatOpenedIt(t *testing.T) {
	t.Parallel()
	for method, open := range map[string]func(*Conn) (*Session, error){
		acp.AgentMethodSessionNew: func(c *Conn) (*Session, error) {
			return c.New(t.Context(), acp.NewSessionRequest{Cwd: "/w/dir"})
		},
		acp.AgentMethodSessionResume: func(c *Conn) (*Session, error) {
			return c.Resume(t.Context(), "ses-7", ReopenRequest{Cwd: "/w/dir"})
		},
		acp.AgentMethodSessionLoad: func(c *Conn) (*Session, error) {
			return c.Load(t.Context(), "ses-7", ReopenRequest{Cwd: "/w/dir"})
		},
	} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			c, a := connect(t, resumeAndLoad, nil, newRecorder())
			type answer struct {
				session *Session
				err     error
			}
			done := make(chan answer, 1)
			go func() {
				session, err := open(c)
				done <- answer{session, err}
			}()
			m := a.next(method)
			a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses-7","configOptions":[{"id":"model","name":"Model","type":"select","currentValue":"fast","options":[{"name":"Fast","value":"fast"}]}]}}`, string(*m.ID)))
			got := <-done
			if got.err != nil {
				t.Fatal(got.err)
			}
			if options := got.session.ConfigOptions(); len(options) != 1 || options[0].Select == nil || options[0].Select.CurrentValue != "fast" {
				t.Errorf("the session has the settings %+v, want the model fast", options)
			}
		})
	}
}

// A list the caller gave reaches the agent as the caller's own, on both requests.
func TestReopenSendsTheCallersServers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method string
		call         func(*Conn) error
	}{
		{"Resume", acp.AgentMethodSessionResume, func(c *Conn) error {
			_, err := c.Resume(t.Context(), "ses-7", ReopenRequest{Cwd: "/w", McpServers: []acp.McpServer{{
				Http: &acp.McpServerHttpInline{Name: "docs", Type: "http", Url: "https://example.invalid/mcp"},
			}}})
			return err
		}},
		{"Load", acp.AgentMethodSessionLoad, func(c *Conn) error {
			_, err := c.Load(t.Context(), "ses-7", ReopenRequest{Cwd: "/w", McpServers: []acp.McpServer{{
				Http: &acp.McpServerHttpInline{Name: "docs", Type: "http", Url: "https://example.invalid/mcp"},
			}}})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, a := connect(t, resumeAndLoad, nil, newRecorder())
			done := make(chan error, 1)
			go func() { done <- tc.call(c) }()
			m := a.next(tc.method)
			if !strings.Contains(string(m.Params), `"name":"docs"`) {
				t.Errorf("%s carried %s, want the caller's own server in it", tc.method, m.Params)
			}
			a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{}}`, string(*m.ID)))
			if err := <-done; err != nil {
				t.Fatalf("%s = %v", tc.name, err)
			}
		})
	}
}

// closeAndResume offers session/close beside resume and load.
var closeAndResume = acp.AgentCapabilities{
	LoadSession: true,
	SessionCapabilities: acp.SessionCapabilities{
		Resume: &acp.SessionResumeCapabilities{},
		Close:  &acp.SessionCloseCapabilities{},
	},
}

// Close sends session/close, and is ErrNotOffered where the agent does not offer it.
func TestSessionClose(t *testing.T) {
	t.Parallel()

	t.Run("the agent offers it", func(t *testing.T) {
		t.Parallel()
		c, a := connect(t, closeAndResume, nil, newRecorder())
		s := newSession(t, c, a, "ses-1", "")
		done := make(chan error, 1)
		go func() { done <- s.Close(t.Context()) }()
		m := a.next(acp.AgentMethodSessionClose)
		if !strings.Contains(string(m.Params), `"sessionId":"ses-1"`) {
			t.Errorf("session/close carried %s", m.Params)
		}
		a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{}}`, string(*m.ID)))
		if err := <-done; err != nil {
			t.Fatalf("Close = %v", err)
		}
	})

	t.Run("the agent does not offer it", func(t *testing.T) {
		t.Parallel()
		c, a := connect(t, resumeAndLoad, nil, newRecorder())
		s := newSession(t, c, a, "ses-1", "")
		if err := s.Close(t.Context()); !errors.Is(err, ErrNotOffered) {
			t.Fatalf("Close with no close capability = %v, want ErrNotOffered", err)
		}
		a.quiet(200 * time.Millisecond)
	})
}

// SetOption names the session, the option and its value.
func TestSetOptionSendsTheConfigOption(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, nil, newRecorder())
	s := newSession(t, c, a, "ses-1", "")
	done := make(chan error, 1)
	go func() { done <- s.SetOption(t.Context(), "model", "sonnet") }()
	m := a.next(acp.AgentMethodSessionSetConfigOption)
	for _, want := range []string{`"sessionId":"ses-1"`, `"configId":"model"`, `"value":"sonnet"`} {
		if !strings.Contains(string(m.Params), want) {
			t.Errorf("session/set_config_option carried %s, want %s in it", m.Params, want)
		}
	}
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{}}`, string(*m.ID)))
	if err := <-done; err != nil {
		t.Fatalf("SetOption = %v", err)
	}
}

// Configure gives the settings of the answer, and SetMode names the mode. Both let the handler have what
// came before the answer first.
func TestAChangeOfASettingWaitsForTheUpdatesBeforeItsAnswer(t *testing.T) {
	t.Parallel()
	for method, change := range map[string]func(context.Context, *Session) (string, error){
		acp.AgentMethodSessionSetConfigOption: func(ctx context.Context, s *Session) (string, error) {
			options, err := s.Configure(ctx, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{SessionId: "ses-1", ConfigId: "effort", Value: "max"}})
			if err != nil || len(options) != 1 || options[0].Select == nil {
				return "", fmt.Errorf("the settings %+v: %w", options, err)
			}
			return string(options[0].Select.CurrentValue), nil
		},
		acp.AgentMethodSessionSetMode: func(ctx context.Context, s *Session) (string, error) { return "max", s.SetMode(ctx, "max") },
	} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			h := newRecorder()
			h.holdAt(1)
			c, a := connect(t, resumeAndLoad, nil, h)
			s := newSession(t, c, a, "ses-1", "")
			done := make(chan error, 1)
			go func() {
				value, err := change(t.Context(), s)
				if err == nil && value != "max" {
					err = fmt.Errorf("the value is %q", value)
				}
				done <- err
			}()
			m := a.next(method)
			if !strings.Contains(string(m.Params), `"max"`) || !strings.Contains(string(m.Params), `"sessionId":"ses-1"`) {
				t.Errorf("%s carried %s", method, m.Params)
			}
			a.send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"current_mode_update","currentModeId":"max"}}}`)
			a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"configOptions":[{"id":"effort","name":"Effort","type":"select","currentValue":"max","options":[]}]}}`, string(*m.ID)))
			select {
			case err := <-done:
				t.Errorf("the change returned %v before the handler had the update", err)
			case <-time.After(100 * time.Millisecond):
			}
			h.release()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
}

// Rewind gives the agent's answer as it is, after the updates that came before it.
func TestRewindGivesTheAgentsAnswer(t *testing.T) {
	t.Parallel()
	for answer, want := range map[string]legionacp.RewindResult{
		`"result":{"rewound":true}`:                          {Rewound: true},
		`"result":{"rewound":false,"reason":"busy"}`:         {Reason: "busy"},
		`"error":{"code":-32602,"message":"Invalid params"}`: {},
	} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			h := newRecorder()
			h.holdAt(1)
			c, a := connect(t, resumeAndLoad, nil, h)
			s := newSession(t, c, a, "ses-1", "")
			type answered struct {
				result legionacp.RewindResult
				err    error
			}
			done := make(chan answered, 1)
			go func() {
				result, err := s.Rewind(t.Context(), "before:7a")
				done <- answered{result, err}
			}()
			m := a.next(legionacp.MethodRewind)
			if string(m.Params) != `{"sessionId":"ses-1","cursorId":"before:7a"}` {
				t.Errorf("the agent got %s", m.Params)
			}
			a.update(`{"sessionId":"ses-1","update":{"sessionUpdate":"config_option_update","configOptions":[]}}`)
			a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,%s}`, string(*m.ID), answer))
			if strings.Contains(answer, "error") {
				h.release()
				var refused *acp.RequestError
				if got := <-done; !errors.As(got.err, &refused) || refused.Code != -32602 {
					t.Fatalf("Rewind = %+v, want the agent's own error", got)
				}
				return
			}
			select {
			case got := <-done:
				t.Errorf("Rewind returned %+v before the handler had the update", got)
			case <-time.After(100 * time.Millisecond):
			}
			h.release()
			if got := <-done; got.err != nil || got.result != want {
				t.Fatalf("Rewind = %+v, want %+v", got, want)
			}
		})
	}
}

// Close ends the connection, and Err says who ended it.
func TestCloseEndsTheConnection(t *testing.T) {
	t.Parallel()
	c, _ := connect(t, resumeAndLoad, nil, newRecorder())
	if err := c.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	select {
	case <-c.Done():
	case <-time.After(wait):
		t.Fatalf("Done did not close within %s of Close", wait)
	}
	if !errors.Is(c.Err(), errClosedByCaller) {
		t.Errorf("Err after Close = %v, want the caller's own cause", c.Err())
	}
}

// A queued notification keeps its own copy of the agent's bytes: the reader writes the next line
// over the ones it was read from.
func TestAQueuedNotificationKeepsItsOwnBytes(t *testing.T) {
	t.Parallel()
	c, _ := connect(t, resumeAndLoad, nil, newRecorder())
	read := func(line string) notification {
		t.Helper()
		buffer := []byte(line)
		n, ok := c.queued(buffer)
		if !ok {
			t.Fatalf("the queue does not take %s", line)
		}
		for i := range buffer {
			buffer[i] = 'z'
		}
		return n
	}

	const params = `{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"first"}}}`
	update := read(`{"jsonrpc":"2.0","method":"session/update","params":` + params + `}`).update
	if update == nil || string(update.Raw) != params {
		t.Fatalf("the update reads back as %+v, want its params as they were sent", update)
	}
	if update.Typed == nil || update.Typed.Update.AgentMessageChunk == nil {
		t.Errorf("the update lost its typed value: fault %s, err %v", update.Fault, update.Err)
	}
	const end = `{"sessionId":"ses-1","turnId":"t1"}`
	if n := read(`{"jsonrpc":"2.0","method":"_omp/turn/end","params":` + end + `}`); n.method != "_omp/turn/end" || string(n.params) != end {
		t.Errorf("the notification reads back as %s %s", n.method, n.params)
	}
}

// An update that is an object but states no session or no kind is a fault of the envelope, and
// reaches the handler as one.
func TestAnEnvelopeWithNoHeadIsAFault(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	_, a := connect(t, resumeAndLoad, nil, h)
	a.update(`{"sessionId":"ses-1"}`)
	a.update(`{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"x"}}}`)
	h.awaitUpdates(t, 2)

	for i, got := range h.all() {
		if got.Fault != FaultEnvelope {
			t.Errorf("update %d has fault %s, want %s (raw %s)", i, got.Fault, FaultEnvelope, got.Raw)
		}
		if got.Typed != nil {
			t.Errorf("update %d has a typed value with fault %s", i, got.Fault)
		}
		if !errors.Is(got.Err, errNoHead) {
			t.Errorf("update %d has err %v, want it to say what the envelope lacks", i, got.Err)
		}
	}
}

// A turn that ends well returns the agent's own answer, after the handler had the updates that
// came before it. settle_test holds the same for Load, Resume and a turn that fails.
func TestASuccessfulPromptWaitsForTheUpdatesBeforeIt(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	h.holdAt(1)
	c, a := connect(t, resumeAndLoad, nil, h)
	s := newSession(t, c, a, "ses-1", "")

	type answer struct {
		resp acp.PromptResponse
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		resp, err := s.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		done <- answer{resp: resp, err: err}
	}()
	m := a.next(acp.AgentMethodSessionPrompt)
	a.update(fmt.Sprintf(chunk, "one"))
	a.update(fmt.Sprintf(chunk, "two"))
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn","_meta":{"vendor.example/turn":{"n":4}}}}`, string(*m.ID)))

	select {
	case got := <-done:
		h.release()
		t.Fatalf("Prompt returned (%+v) while the handler was held on the first of two updates", got)
	case <-time.After(200 * time.Millisecond):
	}
	h.release()

	got := <-done
	if got.err != nil {
		t.Fatalf("Prompt = %v", got.err)
	}
	if got.resp.StopReason != acp.StopReasonEndTurn {
		t.Errorf("Prompt answered stop reason %q, want the agent's own", got.resp.StopReason)
	}
	if _, ok := got.resp.Meta["vendor.example/turn"]; !ok {
		t.Errorf("the answer's own _meta reached the caller as %v", got.resp.Meta)
	}
	if n := h.count(); n != 2 {
		t.Errorf("the handler had %d updates when Prompt returned, want 2", n)
	}
}

// A ctx that ends while the handler is still being given the turn's updates gives the caller the
// agent's own answer beside the error, so a caller tells it from a turn that never ended by the
// stop reason.
func TestPromptAnswersTheTurnBesideAWaitThatEnded(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	h.holdAt(1)
	c, a := connect(t, resumeAndLoad, nil, h)
	s := newSession(t, c, a, "ses-1", "")

	// The wait ends 2s after the handler is held, by which time the answer, written after the
	// update the handler holds, has long since arrived.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	type answer struct {
		resp acp.PromptResponse
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		resp, err := s.Prompt(ctx, acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		done <- answer{resp: resp, err: err}
	}()
	m := a.next(acp.AgentMethodSessionPrompt)
	a.update(fmt.Sprintf(chunk, "one"))
	a.reply(m.ID, acp.PromptResponse{StopReason: acp.StopReasonEndTurn})
	select {
	case <-h.entered:
	case <-time.After(wait):
		t.Fatalf("the handler did not get the update within %s", wait)
	}

	got := <-done
	h.release()
	if !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("Prompt = %v, want the wait's own error", got.err)
	}
	if got.resp.StopReason != acp.StopReasonEndTurn {
		t.Errorf("Prompt answered stop reason %q beside that error, want the agent's own, because the turn did end",
			got.resp.StopReason)
	}
}

// Where the agent opened the session and only the wait for its updates ended, Resume and Load give
// the caller that session beside the error: the agent holds it open either way.
func TestReopenKeepsTheSessionWhenTheWaitEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method string
		call         func(context.Context, *Conn) (*Session, error)
	}{
		{"Resume", acp.AgentMethodSessionResume, func(ctx context.Context, c *Conn) (*Session, error) {
			return c.Resume(ctx, "ses-9", ReopenRequest{Cwd: "/w"})
		}},
		{"Load", acp.AgentMethodSessionLoad, func(ctx context.Context, c *Conn) (*Session, error) {
			return c.Load(ctx, "ses-9", ReopenRequest{Cwd: "/w"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newRecorder()
			h.holdAt(1)
			c, a := connect(t, resumeAndLoad, nil, h)

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			type opened struct {
				session *Session
				err     error
			}
			done := make(chan opened, 1)
			go func() {
				s, err := tc.call(ctx, c)
				done <- opened{session: s, err: err}
			}()
			m := a.next(tc.method)
			a.update(fmt.Sprintf(chunk, "one"))
			a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{}}`, string(*m.ID)))
			select {
			case <-h.entered:
			case <-time.After(wait):
				t.Fatalf("the handler did not get the update within %s", wait)
			}

			got := <-done
			h.release()
			if !errors.Is(got.err, context.DeadlineExceeded) {
				t.Fatalf("%s = %v, want the wait's own error", tc.name, got.err)
			}
			if got.session == nil {
				t.Fatalf("%s gave no session beside that error, and the agent holds it open", tc.name)
			}
			if got.session.ID() != "ses-9" {
				t.Errorf("%s gave the session %q", tc.name, got.session.ID())
			}
		})
	}
}

// A named error that an agent's answer caused keeps that answer, so a caller's profile reads the
// agent's own code and Data through it.
func TestNamedErrorsKeepTheAgentsAnswer(t *testing.T) {
	t.Parallel()

	t.Run("ErrNotOffered", func(t *testing.T) {
		t.Parallel()
		c, a := connect(t, resumeAndLoad, nil, newRecorder())
		done := make(chan error, 1)
		go func() {
			_, err := c.Load(t.Context(), "ses-1", ReopenRequest{Cwd: "/w"})
			done <- err
		}()
		m := a.next(acp.AgentMethodSessionLoad)
		a.replyError(m.ID, -32601, "Method not found", `{"vendor.example/why":{"tries":2}}`)
		err := <-done
		if !errors.Is(err, ErrNotOffered) {
			t.Fatalf("Load = %v, want ErrNotOffered", err)
		}
		var re *acp.RequestError
		if !errors.As(err, &re) || !strings.Contains(string(re.Data), `"vendor.example/why"`) {
			t.Fatalf("ErrNotOffered did not keep the agent's own answer: %v", err)
		}
	})

	t.Run("ErrNoSteering", func(t *testing.T) {
		t.Parallel()
		c, a := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
		s := newSession(t, c, a, "ses-1", "")
		done := make(chan error, 1)
		go func() { done <- s.Steer(t.Context(), []acp.ContentBlock{acp.TextBlock("x")}, nil) }()
		m := a.next(legionacp.MethodSteering)
		a.replyError(m.ID, -32601, "Method not found", `{"vendor.example/why":{"tries":2}}`)
		err := <-done
		if !errors.Is(err, ErrNoSteering) {
			t.Fatalf("Steer = %v, want ErrNoSteering", err)
		}
		var re *acp.RequestError
		if !errors.As(err, &re) || !strings.Contains(string(re.Data), `"vendor.example/why"`) {
			t.Fatalf("ErrNoSteering did not keep the agent's own answer: %v", err)
		}
	})
}

// Fault says why Typed is nil, in words a caller can log.
func TestFaultString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fault Fault
		want  string
	}{
		{FaultNone, "none"},
		{FaultEnvelope, "envelope"},
		{FaultContent, "content"},
		{FaultKind, "kind"},
		{Fault(9), "Fault(9)"},
	} {
		if got := tc.fault.String(); got != tc.want {
			t.Errorf("Fault(%d).String() = %q, want %q", int(tc.fault), got, tc.want)
		}
	}
}

// Every kind the agents beside Legion are seen to send reaches the handler, in its place in the
// order, with its session and its own bytes, whether or not this SDK lists it. The kinds come
// from the agents themselves: codex-acp 2.18.0's own source (src/async-tasks/AcpAsyncTasks.ts,
// src/SessionCursors.ts) for the async task and subagent kinds it sends on ACP version 1, and the
// Oh My Pi 18.18.6 runs captured for INFRA-8609 (omp-pi-acp exp/runs/*/log.jsonl) for the rest.
func TestTheKindsTheAgentsSendReachTheHandler(t *testing.T) {
	t.Parallel()
	kinds := []struct{ kind, body string }{
		// Oh My Pi 18.18.6, in the order of how often the captures hold them.
		{"agent_message_chunk", `,"content":{"type":"text","text":"x"}`},
		{"session_info_update", `,"title":"a session"`},
		{"usage_update", `,"size":200000,"used":12`},
		{"tool_call_update", `,"toolCallId":"call-1","status":"completed"`},
		{"user_message_chunk", `,"content":{"type":"text","text":"x"}`},
		{"available_commands_update", `,"availableCommands":[]`},
		{"tool_call", `,"toolCallId":"call-2","title":"ls","status":"pending"`},
		{"config_option_update", `,"configOptions":[]`},
		{"current_mode_update", `,"currentModeId":"default"`},
		// codex-acp 2.18.0 on ACP version 1.
		{"async_task_spawned", `,"asyncTaskId":"t1","name":"npm test","taskType":"shell"`},
		{"async_task_progress", `,"asyncTaskId":"t1","summary":"Tests are running"`},
		{"async_task_state_update", `,"asyncTaskId":"t1","state":"completed"`},
		{"subagent_state_update", `,"subagentSessionId":"child-1","state":"completed"`},
	}

	h := newRecorder()
	_, a := connect(t, resumeAndLoad, nil, h)
	for i, k := range kinds {
		a.update(fmt.Sprintf(`{"sessionId":"ses-%d","update":{"sessionUpdate":%q%s},"_meta":{"vendor.example/n":%d}}`,
			i, k.kind, k.body, i))
	}
	h.awaitUpdates(t, len(kinds))

	got := h.all()
	unlisted := 0
	for i, k := range kinds {
		u := got[i]
		if u.Kind != k.kind || string(u.SessionID) != fmt.Sprintf("ses-%d", i) {
			t.Fatalf("update %d is %q of %q, want %q of ses-%d", i, u.Kind, u.SessionID, k.kind, i)
		}
		if u.Fault == FaultEnvelope {
			t.Errorf("%s came through as a fault of the envelope: %v (raw %s)", k.kind, u.Err, u.Raw)
		}
		if !strings.Contains(string(u.Raw), fmt.Sprintf(`"vendor.example/n":%d`, i)) {
			t.Errorf("%s lost the agent's own _meta: %s", k.kind, u.Raw)
		}
		if listsKind(k.kind) {
			if u.Typed == nil || u.Fault != FaultNone {
				t.Errorf("%s is a kind this SDK lists, and came through with fault %s: %v", k.kind, u.Fault, u.Err)
			}
			continue
		}
		unlisted++
		if u.Typed != nil || u.Fault != FaultKind {
			t.Errorf("%s is a kind this SDK does not list, and came through with Typed %v and fault %s",
				k.kind, u.Typed, u.Fault)
		}
	}
	if unlisted == 0 {
		t.Fatal("this SDK lists every kind in the table, so nothing here holds rule 7; add a kind it does not list")
	}
	t.Logf("%d of the %d kinds the agents send are not listed by this SDK", unlisted, len(kinds))
}

// outcome waits for a call that must end without another request to the agent. A request that the
// agent gets instead fails the test by name, where a bare receive would wait on it for ever,
// because nothing answers that request.
func outcome(t *testing.T, a *agent, what string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		a.quiet(100 * time.Millisecond)
		return err
	case m := <-a.got:
		t.Fatalf("%s sent %s, and must send nothing", what, m.Method)
	case <-time.After(wait):
		t.Fatalf("%s did not return within %s", what, wait)
	}
	return nil
}

// Rule 1, for both calls and each refusal an agent is seen to send: a refused Resume or Load is an
// error that sends nothing else, and a refusal this package has no name for stays the agent's own.
func TestARefusedReopenSendsNothingElse(t *testing.T) {
	t.Parallel()
	calls := []struct {
		name, method string
		call         func(context.Context, *Conn) (*Session, error)
	}{
		{"Resume", "session/resume", func(ctx context.Context, c *Conn) (*Session, error) {
			return c.Resume(ctx, "gone", ReopenRequest{Cwd: "/w"})
		}},
		{"Load", "session/load", func(ctx context.Context, c *Conn) (*Session, error) {
			return c.Load(ctx, "gone", ReopenRequest{Cwd: "/w"})
		}},
	}
	refusals := []struct {
		code int
		want error
	}{{-32002, ErrNoSession}, {-32601, ErrNotOffered}, {-32603, nil}}
	for _, tc := range calls {
		for _, refusal := range refusals {
			t.Run(fmt.Sprintf("%s %d", tc.name, refusal.code), func(t *testing.T) {
				t.Parallel()
				c, a := connect(t, resumeAndLoad, nil, newRecorder())
				done := make(chan error, 1)
				go func() {
					_, err := tc.call(t.Context(), c)
					done <- err
				}()
				a.replyError(a.next(tc.method).ID, refusal.code, "refused", `{"sessionId":"gone"}`)

				err := outcome(t, a, "a refused "+tc.name, done)
				var re *acp.RequestError
				if !errors.As(err, &re) || re.Code != refusal.code {
					t.Fatalf("%s = %v, want the agent's own answer %d", tc.name, err, refusal.code)
				}
				for _, name := range []error{ErrNoSession, ErrNotOffered} {
					if got, want := errors.Is(err, name), name == refusal.want; got != want {
						t.Errorf("errors.Is(%v, %v) = %t, want %t", err, name, got, want)
					}
				}
			})
		}
	}
}

// A method that initialize did not offer is refused here, and the agent gets no request at all.
func TestAMethodNotOfferedSendsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want error
		call func(context.Context, *Conn) error
	}{
		{"Resume", ErrNotOffered, func(ctx context.Context, c *Conn) error {
			_, err := c.Resume(ctx, "ses-1", ReopenRequest{Cwd: "/w"})
			return err
		}},
		{"Load", ErrNotOffered, func(ctx context.Context, c *Conn) error {
			_, err := c.Load(ctx, "ses-1", ReopenRequest{Cwd: "/w"})
			return err
		}},
		{"Session.Close", ErrNotOffered, func(ctx context.Context, c *Conn) error {
			return (&Session{c: c, id: "ses-1"}).Close(ctx)
		}},
		{"Session.Fork", ErrNotOffered, func(ctx context.Context, c *Conn) error {
			_, _, err := (&Session{c: c, id: "ses-1"}).Fork(ctx, acp.UnstableForkSessionRequest{Cwd: "/w"})
			return err
		}},
		{"Session.Delete", ErrNotOffered, func(ctx context.Context, c *Conn) error {
			return (&Session{c: c, id: "ses-1"}).Delete(ctx)
		}},
		{"Steer", ErrNoSteering, func(ctx context.Context, c *Conn) error {
			return (&Session{c: c, id: "ses-1"}).Steer(ctx, []acp.ContentBlock{acp.TextBlock("x")}, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, a := connect(t, acp.AgentCapabilities{}, nil, newRecorder())
			done := make(chan error, 1)
			go func() { done <- tc.call(t.Context(), c) }()
			if err := outcome(t, a, tc.name, done); !errors.Is(err, tc.want) {
				t.Fatalf("%s = %v, want %v", tc.name, err, tc.want)
			}
		})
	}
}

// A connection lost during a turn ends Prompt with an error, and the handler still gets each
// update that came before the loss.
func TestALostConnectionEndsTheTurnAndDropsNoUpdate(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	h.holdAt(1)
	c, a := connect(t, resumeAndLoad, nil, h)
	s := newSession(t, c, a, "ses-1", "")
	done := make(chan error, 1)
	go func() {
		_, err := s.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		done <- err
	}()
	a.next("session/prompt")
	for i := range 3 {
		a.update(fmt.Sprintf(chunk, fmt.Sprint(i)))
	}
	_ = a.conn.Close()
	select {
	case <-c.Done():
	case <-time.After(wait):
		h.release()
		t.Fatalf("the connection did not end within %s of the agent's exit", wait)
	}
	h.release()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Prompt = nil after the connection was lost during its turn")
		}
	case <-time.After(wait):
		t.Fatalf("Prompt did not return within %s of the connection's end", wait)
	}
	awaitDrained(t, c, h)
	if n := h.count(); n != 3 {
		t.Errorf("the handler had %d updates after the loss, want the 3 the agent sent before it", n)
	}
}

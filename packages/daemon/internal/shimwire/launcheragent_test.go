package shimwire

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func agentOrder() LauncherStart {
	return LauncherStart{ID: "start-3", Generation: 9, Argv: []string{"/bin/sh", "-c", `exec "$@"`, "legion-start", "/opt/adapter"}, Env: []string{"A=B"},
		Agent: &LauncherAgentOrder{
			Program: "claude-code", Issue: "ACME-945", Role: "implementer-2", RoleType: "implementer", Directory: "/legion/work/ACME-945",
			Conversation: "7f1d2c3b-1111-4222-8333-444455556666", Executable: "/state/g9/claude", Model: "claude-opus-5-6", RoleTextFile: "/state/g9/role.md",
			PluginDirs:     []string{"/plugins/legion"},
			ToolServers:    []LauncherToolServer{{Name: "legion", Command: "/opt/bun", Args: []string{"channel.js"}, Env: map[string]string{"DATA": "/state/data"}}},
			SkillInstaller: "/opt/legion/bin/activate-role", ProviderEnvDir: "/var/run/legion/providers", NewTries: 5,
			CallLimits: LauncherCallLimits{ToolSeconds: 3600, WaitSeconds: 14400, ModelSeconds: 7200},
			Beside:     [][]string{{"/opt/envoy", "agent"}},
		}}
}

func turnEnded() LauncherTurnEnded {
	return LauncherTurnEnded{ID: "end-1", Generation: 9, Session: "ses_1", End: LauncherTurnEnd{
		Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonCompleted, At: time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)}}
}

func taskLaunch() LauncherTaskLaunch {
	return LauncherTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: "ACME-945", Task: "implement", Attempt: "run-1", Launch: 3}, BindingID: "bind-1"}
}

func loggedIn() *AgentSecretsHello {
	return &AgentSecretsHello{Thumbprint: "C5WQkXy3u2nFSfiNT7VQ0ZQ6nLhxr9Dv4KpYmJ1t8Ag", PodToken: "head.body.signature"}
}

func TestTheFramesOfAnAgentRunRoundTripTheirWireLine(t *testing.T) {
	retryable := true
	at := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, line string
		frame      Frame
	}{
		{"a hello with programs", `{"type":"launcher_hello","token":"t","sandbox":"s","role":"r","podUid":"u","launcherId":"l","agentPrograms":["claude-code"]}`,
			LauncherHello{Token: "t", Sandbox: "s", Role: "r", PodUID: "u", LauncherID: "l", AgentPrograms: []string{"claude-code"}}},
		{"a hello with the controller's orders", `{"type":"launcher_hello","token":"t","sandbox":"s","role":"r","podUid":"u","launcherId":"l","agentPrograms":["claude-code"],"orders":["cancel-turn","compact"]}`,
			LauncherHello{Token: "t", Sandbox: "s", Role: "r", PodUID: "u", LauncherID: "l", AgentPrograms: []string{"claude-code"}, Orders: []string{LauncherOrderCancelTurn, LauncherOrderCompact}}},
		{"a hello of a launcher that sends its reports itself and has dispatch task start", `{"type":"launcher_hello","token":"t","sandbox":"s","role":"r","podUid":"u","launcherId":"l","agentPrograms":["claude-code"],"sendsReports":true,"dispatchTaskStart":true}`,
			LauncherHello{Token: "t", Sandbox: "s", Role: "r", PodUID: "u", LauncherID: "l", AgentPrograms: []string{"claude-code"}, SendsReports: true, DispatchTaskStart: true}},
		{"a saved report of a launcher of v49.2.0", `{"type":"launcher_saved_report","id":"rep-1","generation":9,"request":{"kind":"report","unknown":[1.0]}}`,
			LauncherSavedReport{ID: "rep-1", Generation: 9, Request: json.RawMessage(`{"kind":"report","unknown":[1.0]}`)}},
		{"the daemon's answer to it", `{"type":"launcher_saved_report_answer","id":"rep-1","error":"no report here"}`,
			LauncherSavedReportAnswer{ID: "rep-1", Error: "no report here"}},
		{"an acknowledgement of a daemon that takes agent runs", `{"type":"launcher_hello_ack","agentRuns":true}`, LauncherHelloAck{AgentRuns: true}},
		{"an acknowledgement of a daemon from before both", `{"type":"launcher_hello_ack"}`, LauncherHelloAck{}},
		{"a state with an open conversation", `{"type":"launcher_state","child":{"generation":9,"pid":42,"agent":{"session":"ses_1","conversation":"row-17"}}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, Agent: &LauncherAgent{Session: "ses_1", Conversation: "row-17"}}}},
		{"a state with a late report", `{"type":"launcher_state","unsentReports":1,"unansweredReports":1,"lateReports":[{"key":"r1","issue":"LEG-7","attempt":"a1","launch":1,"savedAt":"2026-12-29T07:00:00Z","why":"Dispatch answered 502"}]}`,
			LauncherState{UnsentReports: 1, UnansweredReports: 1, LateReports: []LauncherLateReport{{Key: "r1", Issue: "LEG-7", Attempt: "a1", Launch: 1, SavedAt: at, Why: "Dispatch answered 502"}}}},
		{"a start that waits for a report", `{"type":"launcher_start_result","id":"start-1","ok":false,"waitsFor":"the report r1"}`,
			LauncherStartResult{ID: "start-1", WaitsFor: "the report r1"}},
		{"a state whose child has logged in", `{"type":"launcher_state","child":{"generation":9,"pid":42,"agentSecrets":{"thumbprint":"C5WQkXy3u2nFSfiNT7VQ0ZQ6nLhxr9Dv4KpYmJ1t8Ag","podToken":"head.body.signature"}}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, AgentSecrets: loggedIn()}}},
		{"an enrolment of one run", `{"type":"agent-secrets-enrollment","id":"enr-1","enrollmentId":"pod-7","generation":9}`,
			AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9}},
		{"an enrolment of a shim", `{"type":"agent-secrets-enrollment","id":"enr-1","enrollmentId":"pod-7"}`,
			AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7"}},
		{"a token request of one run", `{"type":"agent-secrets-token","id":"tok-1","generation":9}`, AgentSecretsToken{ID: "tok-1", Generation: 9}},
		{"a token request of a shim", `{"type":"agent-secrets-token","id":"tok-1"}`, AgentSecretsToken{ID: "tok-1"}},
		{"a state of a pane's agent with its key", `{"type":"launcher_state","child":{"generation":9,"pid":42,"processKey":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, ProcessKey: strings.Repeat("A", 43)}}},
		{"a state with an open turn", `{"type":"launcher_state","child":{"generation":9,"pid":42,"agent":{"session":"ses_1","conversation":"row-17","turn":"turn-1"}}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, Agent: &LauncherAgent{Session: "ses_1", Conversation: "row-17", Turn: "turn-1"}}}},
		{"a state whose agent is compacted", `{"type":"launcher_state","child":{"generation":9,"pid":42,"agent":{"session":"ses_1","conversation":"row-17","turn":"turn-2","compacting":true}}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, Agent: &LauncherAgent{Session: "ses_1", Conversation: "row-17", Turn: "turn-2", Compacting: true}}}},
		{"the end of a compaction", `{"type":"launcher_turn_ended","id":"end-4","generation":9,"session":"ses_1","end":{"turn":"turn-4","number":4,"reason":"completed","at":"2026-12-29T07:00:00Z","compaction":true}}`,
			LauncherTurnEnded{ID: "end-4", Generation: 9, Session: "ses_1", End: LauncherTurnEnd{Turn: "turn-4", Number: 4,
				Reason: launcherwire.EndReasonCompleted, At: at, Compaction: true}}},
		{"a state whose turn has asked the model nothing yet", `{"type":"launcher_state","child":{"generation":9,"pid":42,"agent":{"session":"ses_1","conversation":"row-17","turn":"turn-5","unasked":true}}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, Agent: &LauncherAgent{Session: "ses_1", Conversation: "row-17", Turn: "turn-5", Unasked: true}}}},
		{"a state whose turn was stopped", `{"type":"launcher_state","child":{"generation":9,"pid":42,"agent":{"session":"ses_1","conversation":"row-17","turn":"turn-5","stopped":true}}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, Agent: &LauncherAgent{Session: "ses_1", Conversation: "row-17", Turn: "turn-5", Stopped: true}}}},
		{"a state of an agent that owes a turn", `{"type":"launcher_state","child":{"generation":9,"pid":42,"agent":{"session":"ses_1","conversation":"row-17","owesTurn":true}}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, Agent: &LauncherAgent{Session: "ses_1", Conversation: "row-17", OwesTurn: new(true)}}}},
		{"a state of an agent that owes no turn", `{"type":"launcher_state","child":{"generation":9,"pid":42,"agent":{"session":"ses_1","conversation":"row-17","owesTurn":false}}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, Agent: &LauncherAgent{Session: "ses_1", Conversation: "row-17", OwesTurn: new(false)}}}},
		{"an order after a turn that was cut off and work that was stopped", `{"type":"launcher_start","id":"start-4","generation":9,"argv":["/opt/adapter"],"env":null,` +
			`"agent":{"program":"claude-code","role":"tester","roleType":"tester","directory":"/work","cutTurn":true,"callLimits":{"toolSeconds":3600},"stoppedGeneration":7}}`,
			LauncherStart{ID: "start-4", Generation: 9, Argv: []string{"/opt/adapter"}, Agent: &LauncherAgentOrder{Program: "claude-code", Role: "tester", RoleType: "tester",
				Directory: "/work", CutTurn: true, CallLimits: LauncherCallLimits{ToolSeconds: 3600}, StoppedGeneration: 7}}},
		{"a state that names the last turn told as one without a request", `{"type":"launcher_state","child":{"generation":9,"pid":42,"agent":{"session":"ses_1","conversation":"row-17","turn":"turn-6","lastUnasked":"turn-5"}}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, Agent: &LauncherAgent{Session: "ses_1", Conversation: "row-17", Turn: "turn-6", LastUnasked: "turn-5"}}}},
		{"the end of a turn that asked the model nothing", `{"type":"launcher_turn_ended","id":"end-5","generation":9,"session":"ses_1","end":{"turn":"turn-5","number":5,"reason":"completed","at":"2026-12-29T07:00:00Z","unasked":true}}`,
			LauncherTurnEnded{ID: "end-5", Generation: 9, Session: "ses_1", End: LauncherTurnEnd{Turn: "turn-5", Number: 5,
				Reason: launcherwire.EndReasonCompleted, At: at, Unasked: true}}},
		{"an order", `{"type":"launcher_start","id":"start-3","generation":9,"argv":["/bin/sh","-c","exec \"$@\"","legion-start","/opt/adapter"],"env":["A=B"],` +
			`"agent":{"program":"claude-code","issue":"ACME-945","role":"implementer-2","roleType":"implementer","directory":"/legion/work/ACME-945",` +
			`"conversation":"7f1d2c3b-1111-4222-8333-444455556666","executable":"/state/g9/claude","model":"claude-opus-5-6","roleTextFile":"/state/g9/role.md",` +
			`"pluginDirs":["/plugins/legion"],"toolServers":[{"name":"legion","command":"/opt/bun","args":["channel.js"],"env":{"DATA":"/state/data"}}],` +
			`"skillInstaller":"/opt/legion/bin/activate-role","providerEnvDir":"/var/run/legion/providers","newTries":5,"beside":[["/opt/envoy","agent"]],"callLimits":{"toolSeconds":3600,"waitSeconds":14400,"modelSeconds":7200}}}`, agentOrder()},
		{"the end of a turn", `{"type":"launcher_turn_ended","id":"end-1","generation":9,"session":"ses_1","end":{"turn":"turn-1","number":1,"reason":"completed","at":"2026-12-29T07:00:00Z"}}`,
			turnEnded()},
		{"the end of a turn that was cancelled for a call", `{"type":"launcher_turn_ended","id":"end-4","generation":9,"session":"ses_1","end":{"turn":"turn-4","number":4,"reason":"interrupted","at":"2026-12-29T07:00:00Z",` +
			`"overdue":{"name":"Bash","since":"2026-12-29T07:00:00Z","limitSeconds":3600}}}`,
			LauncherTurnEnded{ID: "end-4", Generation: 9, Session: "ses_1", End: LauncherTurnEnd{Turn: "turn-4", Number: 4, Reason: launcherwire.EndReasonInterrupted, At: at,
				Overdue: &LauncherOverdueCall{Name: "Bash", Since: at, LimitSeconds: 3600}}}},
		{"the end of a turn that saved a report", `{"type":"launcher_turn_ended","id":"end-2","generation":9,"session":"ses_1","end":{"turn":"turn-2","number":2,"reason":"failed","at":"2026-12-29T07:00:00Z",` +
			`"launches":[{"issue":"ACME-945","task":"implement","attempt":"run-1","launch":3,"bindingId":"bind-1"}],"saved":["key-1"],"model":"claude-opus-5-6","costUsd":0.25,` +
			`"error":{"code":"","message":"529 Overloaded"}}}`,
			LauncherTurnEnded{ID: "end-2", Generation: 9, Session: "ses_1", End: LauncherTurnEnd{Turn: "turn-2", Number: 2, Reason: launcherwire.EndReasonFailed, At: at,
				Launches: []LauncherTaskLaunch{taskLaunch()}, Saved: []string{"key-1"}, Model: "claude-opus-5-6", CostUSD: 0.25, Error: &LauncherTurnError{Message: "529 Overloaded"}}}},
		{"the end of a turn that left a launch open", `{"type":"launcher_turn_ended","id":"end-1","generation":9,"session":"ses_1","end":{"turn":"turn-1","number":1,"reason":"completed","at":"2026-12-29T07:00:00Z",` +
			`"launches":[{"issue":"ACME-945","task":"","attempt":"run-1","launch":3,"bindingId":"bind-1"}],"silent":{"issue":"ACME-945","task":"","attempt":"run-1","launch":3}}}`,
			LauncherTurnEnded{ID: "end-1", Generation: 9, Session: "ses_1", End: LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonCompleted, At: at,
				Launches: []LauncherTaskLaunch{{TaskLaunch: claim.TaskLaunch{Issue: "ACME-945", Attempt: "run-1", Launch: 3}, BindingID: "bind-1"}},
				Silent:   &claim.TaskLaunch{Issue: "ACME-945", Attempt: "run-1", Launch: 3}}}},
		{"the end of a failed turn with a next try", `{"type":"launcher_turn_ended","id":"end-3","generation":9,"session":"ses_1","end":{"turn":"turn-3","number":3,"reason":"failed","at":"2026-12-29T07:00:00Z",` +
			`"error":{"code":"overloaded","message":"529 Overloaded","retryable":true,"retryAt":"2026-12-29T07:00:00Z"},"nextTry":"2026-12-29T07:00:00Z"}}`,
			LauncherTurnEnded{ID: "end-3", Generation: 9, Session: "ses_1", End: LauncherTurnEnd{Turn: "turn-3", Number: 3, Reason: launcherwire.EndReasonFailed, At: at,
				Error: &LauncherTurnError{Code: "overloaded", Message: "529 Overloaded", Retryable: &retryable, RetryAt: at}, NextTry: at}}},
		{"the order to cancel a turn", `{"type":"launcher_cancel_turn","id":"cancel-1","generation":9,"session":"ses_1","turn":"turn-1"}`,
			LauncherCancelTurn{ID: "cancel-1", Generation: 9, Session: "ses_1", Turn: "turn-1"}},
		{"a cancelled turn", `{"type":"launcher_cancel_turn_answer","id":"cancel-1","cancelled":true}`, LauncherCancelTurnAnswer{ID: "cancel-1", Cancelled: new(true)}},
		{"a turn that had ended before its cancel", `{"type":"launcher_cancel_turn_answer","id":"cancel-1","cancelled":false}`, LauncherCancelTurnAnswer{ID: "cancel-1", Cancelled: new(false)}},
		{"a cancel that the program did not confirm", `{"type":"launcher_cancel_turn_answer","id":"cancel-1","error":{"code":"not-known","message":"Claude Code did not confirm the cancel in 3.5 s."}}`,
			LauncherCancelTurnAnswer{ID: "cancel-1", Error: &LauncherOrderError{Code: OrderNotKnown, Message: "Claude Code did not confirm the cancel in 3.5 s."}}},
		{"the order to compact", `{"type":"launcher_compact","id":"compact-1","generation":9,"session":"ses_1","instructions":"Keep the task."}`,
			LauncherCompact{ID: "compact-1", Generation: 9, Session: "ses_1", Instructions: "Keep the task."}},
		{"a compacted conversation", `{"type":"launcher_compact_answer","id":"compact-1","compacted":true}`, LauncherCompactAnswer{ID: "compact-1", Compacted: new(true)}},
		{"a compaction that failed", `{"type":"launcher_compact_answer","id":"compact-1","compacted":false,"reason":"Not enough messages to compact."}`,
			LauncherCompactAnswer{ID: "compact-1", Compacted: new(false), Reason: "Not enough messages to compact."}},
		{"a compaction of a replaced run", `{"type":"launcher_compact_answer","id":"compact-1","error":{"code":"stale","message":"Generation 9 has ended."}}`,
			LauncherCompactAnswer{ID: "compact-1", Error: &LauncherOrderError{Code: OrderStale, Message: "Generation 9 has ended."}}},
		{"a compaction during a turn", `{"type":"launcher_compact_answer","id":"compact-1","error":{"code":"busy","message":"The turn turn-1 runs."}}`,
			LauncherCompactAnswer{ID: "compact-1", Error: &LauncherOrderError{Code: OrderBusy, Message: "The turn turn-1 runs."}}},
		{"the word that a task waits", `{"type":"launcher_task_waits","id":"waits-1","generation":9,"session":"ses_1","launch":{"issue":"ACME-945","task":"implement","attempt":"run-1","launch":3,"bindingId":"bind-1"}}`,
			LauncherTaskWaits{ID: "waits-1", Generation: 9, Session: "ses_1", Launch: taskLaunch()}},
		{"a launcher that heard it", `{"type":"launcher_task_waits_answer","id":"waits-1","heard":true}`, LauncherTaskWaitsAnswer{ID: "waits-1", Heard: new(true)}},
		{"a launcher whose agent has another session", `{"type":"launcher_task_waits_answer","id":"waits-1","error":{"code":"stale","message":"ses_2 is open."}}`,
			LauncherTaskWaitsAnswer{ID: "waits-1", Error: &LauncherOrderError{Code: OrderStale, Message: "ses_2 is open."}}},
		{"a saved end", `{"type":"launcher_turn_ended_answer","id":"end-1"}`, LauncherTurnEndedAnswer{ID: "end-1"}},
		{"an end that is not saved", `{"type":"launcher_turn_ended_answer","id":"end-1","error":"the store is away"}`, LauncherTurnEndedAnswer{ID: "end-1", Error: "the store is away"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := Decode([]byte(tc.line))
			if err != nil {
				t.Fatalf("Decode(%s): %v", tc.line, err)
			}
			if !reflect.DeepEqual(decoded, tc.frame) {
				t.Fatalf("Decode(%s) = %#v, want %#v", tc.line, decoded, tc.frame)
			}
			encoded, err := json.Marshal(tc.frame)
			if err != nil {
				t.Fatalf("Marshal(%#v): %v", tc.frame, err)
			}
			if string(encoded) != tc.line {
				t.Fatalf("Marshal = %s, want %s", encoded, tc.line)
			}
		})
	}
}

// A daemon of an earlier release gets each new field of a later launcher, such as unasked. It reads the line as it read it
// before that field, so a turn that asked the model nothing counts for it as each other turn.
func TestAFieldOfALaterLauncherChangesNothingInItsLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		line string
		want Frame
	}{
		{`{"type":"launcher_state","child":{"generation":9,"pid":42,"agent":{"session":"ses_1","conversation":"row-17","turn":"turn-5","later":true}}}`,
			LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, Agent: &LauncherAgent{Session: "ses_1", Conversation: "row-17", Turn: "turn-5"}}}},
		{`{"type":"launcher_turn_ended","id":"end-1","generation":9,"session":"ses_1","end":{"turn":"turn-1","number":1,"reason":"completed","at":"2026-12-29T07:00:00Z","later":true}}`, turnEnded()},
	} {
		if got, err := Decode([]byte(tc.line)); err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Decode(%s) = %#v, %v, want %#v", tc.line, got, err, tc.want)
		}
	}
}

func TestTheFramesOfAnAgentRunRefuseTheirMalformedForms(t *testing.T) {
	order := func(change func(*LauncherStart)) error {
		frame := agentOrder()
		change(&frame)
		return frame.Validate()
	}
	end := func(change func(*LauncherTurnEnded)) error {
		frame := turnEnded()
		change(&frame)
		return frame.Validate()
	}
	loggedInChild := func(change func(*AgentSecretsHello)) error {
		id := loggedIn()
		change(id)
		return LauncherState{Child: &LauncherChild{Generation: 9, PID: 42, AgentSecrets: id}}.Validate()
	}
	for name, err := range map[string]error{
		"an order":                 order(func(*LauncherStart) {}),
		"an order without a model": order(func(f *LauncherStart) { f.Agent.Model = "" }),
		"an order with a gateway and the file of its key": order(func(f *LauncherStart) {
			f.Agent.ModelGateway = &LauncherModelGateway{URL: "https://models.example/v1", TokenFile: "/run/token"}
		}),
		"an order with a gateway and the command of its key": order(func(f *LauncherStart) {
			f.Agent.ModelGateway = &LauncherModelGateway{URL: "https://models.example/v1", CommandFile: "/run/7/key-command"}
		}),
		"an order of a new conversation of the controller": order(func(f *LauncherStart) { f.Agent.Conversation, f.Agent.Issue = "", "" }),
		"an end": end(func(*LauncherTurnEnded) {}),
		"a failed end with a next try": end(func(f *LauncherTurnEnded) {
			f.End.Reason, f.End.NextTry = launcherwire.EndReasonFailed, f.End.At
		}),
		"an end with a launch that does not name its task": end(func(f *LauncherTurnEnded) {
			f.End.Launches = []LauncherTaskLaunch{{TaskLaunch: claim.TaskLaunch{Issue: "ACME-945", Attempt: "run-1", Launch: 3}, BindingID: "bind-1"}}
		}),
		"a state without a child":               LauncherState{}.Validate(),
		"a state whose child has not logged in": LauncherState{Child: &LauncherChild{Generation: 9, PID: 42}}.Validate(),
		"a state whose child has logged in":     loggedInChild(func(*AgentSecretsHello) {}),
		"an enrolment of one run":               (AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9}).Validate(),
		"an enrolment of a shim":                (AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7"}).Validate(),
		"a token request of one run":            (AgentSecretsToken{ID: "tok-1", Generation: 9}).Validate(),
		"the order to cancel":                   (LauncherCancelTurn{ID: "cancel-1", Generation: 9, Session: "ses_1", Turn: "turn-1"}).Validate(),
		"a turn that had ended":                 (LauncherCancelTurnAnswer{ID: "cancel-1", Cancelled: new(false)}).Validate(),
		"an unconfirmed cancel":                 (LauncherCancelTurnAnswer{ID: "cancel-1", Error: &LauncherOrderError{Code: OrderNotKnown}}).Validate(),
		"the order to compact":                  (LauncherCompact{ID: "compact-1", Generation: 9, Session: "ses_1", Instructions: "Keep the task."}).Validate(),
		"a compacted conversation":              (LauncherCompactAnswer{ID: "compact-1", Compacted: new(true)}).Validate(),
		"a compaction that failed":              (LauncherCompactAnswer{ID: "compact-1", Compacted: new(false), Reason: "It is too short."}).Validate(),
		"a compaction of a busy agent":          (LauncherCompactAnswer{ID: "compact-1", Error: &LauncherOrderError{Code: OrderBusy}}).Validate(),
		"the word that a task waits":            (LauncherTaskWaits{ID: "waits-1", Generation: 9, Session: "ses_1", Launch: taskLaunch()}).Validate(),
		"a launcher that heard it":              (LauncherTaskWaitsAnswer{ID: "waits-1", Heard: new(true)}).Validate(),
		"a launcher that did not hear it":       (LauncherTaskWaitsAnswer{ID: "waits-1", Error: &LauncherOrderError{Code: OrderStale}}).Validate(),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, tc := range []struct {
		name, says string
		err        error
	}{
		{"an order with a session file", "resumeFile", order(func(f *LauncherStart) { f.ResumeFile = "/sessions/a.jsonl" })},
		{"an order with a session to resume", "resumeSession", order(func(f *LauncherStart) { f.ResumeSession = "ses_1"; f.Argv = append(f.Argv, "--resume=ses_1") })},
		{"an order with a peer's executable", "agentExecutable", order(func(f *LauncherStart) { f.AgentExecutable = "/opt/omp" })},
		{"an order without a program", "program", order(func(f *LauncherStart) { f.Agent.Program = "" })},
		{"an order without a role", "role", order(func(f *LauncherStart) { f.Agent.Role = "" })},
		{"an order without a role's type", "roleType", order(func(f *LauncherStart) { f.Agent.RoleType = "" })},
		{"an order with a relative directory", "directory", order(func(f *LauncherStart) { f.Agent.Directory = "work" })},
		{"an order with a negative limit", "newTries", order(func(f *LauncherStart) { f.Agent.NewTries = -1 })},
		{"an order with a negative limit of a call", "callLimits", order(func(f *LauncherStart) { f.Agent.CallLimits.WaitSeconds = -1 })},
		{"an order whose providers directory is relative", "providerEnvDir", order(func(f *LauncherStart) { f.Agent.ProviderEnvDir = "providers" })},
		{"an order with a gateway without a key", "modelGateway", order(func(f *LauncherStart) { f.Agent.ModelGateway = &LauncherModelGateway{URL: "https://models.example/v1"} })},
		{"an order with a gateway with two keys", "modelGateway", order(func(f *LauncherStart) {
			f.Agent.ModelGateway = &LauncherModelGateway{URL: "https://models.example/v1", TokenFile: "/run/token", CommandFile: "/run/7/key-command"}
		})},
		{"an order with an empty command beside the agent", "beside", order(func(f *LauncherStart) { f.Agent.Beside = [][]string{{"/opt/envoy"}, nil} })},
		{"an end without an id", "id", end(func(f *LauncherTurnEnded) { f.ID = "" })},
		{"an end without a generation", "generation", end(func(f *LauncherTurnEnded) { f.Generation = 0 })},
		{"an end without a session", "session", end(func(f *LauncherTurnEnded) { f.Session = "" })},
		{"an end without its turn", "turn", end(func(f *LauncherTurnEnded) { f.End.Turn = "" })},
		{"an end without a number", "number", end(func(f *LauncherTurnEnded) { f.End.Number = 0 })},
		{"an end with an unknown reason", "reason", end(func(f *LauncherTurnEnded) { f.End.Reason = "tired" })},
		{"an end without its time", "at", end(func(f *LauncherTurnEnded) { f.End.At = time.Time{} })},
		{"an error of a turn that did not fail", "error", end(func(f *LauncherTurnEnded) { f.End.Error = &LauncherTurnError{Message: "no"} })},
		{"a next try after a stop", "nextTry", end(func(f *LauncherTurnEnded) {
			f.End.Reason, f.End.NextTry = launcherwire.EndReasonStopped, f.End.At
		})},
		{"a next try after a saved report", "nextTry", end(func(f *LauncherTurnEnded) {
			f.End.Reason, f.End.NextTry, f.End.Saved = launcherwire.EndReasonFailed, f.End.At, []string{"key-1"}
		})},
		{"an end whose launch has no binding", "launches", end(func(f *LauncherTurnEnded) {
			launch := taskLaunch()
			launch.BindingID = ""
			f.End.Launches = []LauncherTaskLaunch{launch}
		})},
		{"a cancel without an id", "id", (LauncherCancelTurn{Generation: 9, Session: "ses_1", Turn: "turn-1"}).Validate()},
		{"a cancel without a generation", "generation", (LauncherCancelTurn{ID: "cancel-1", Session: "ses_1", Turn: "turn-1"}).Validate()},
		{"a cancel without a session", "session", (LauncherCancelTurn{ID: "cancel-1", Generation: 9, Turn: "turn-1"}).Validate()},
		{"a cancel without its turn", "turn", (LauncherCancelTurn{ID: "cancel-1", Generation: 9, Session: "ses_1"}).Validate()},
		{"a cancel's answer without an id", "id", (LauncherCancelTurnAnswer{Cancelled: new(true)}).Validate()},
		{"a cancel's answer that says nothing", "cancelled", (LauncherCancelTurnAnswer{ID: "cancel-1"}).Validate()},
		{"a cancel's answer with an error and an outcome", "cancelled", (LauncherCancelTurnAnswer{ID: "cancel-1", Cancelled: new(true), Error: &LauncherOrderError{Code: OrderStale}}).Validate()},
		{"a cancel's answer with an unknown error", "code", (LauncherCancelTurnAnswer{ID: "cancel-1", Error: &LauncherOrderError{Code: "tired"}}).Validate()},
		{"a compaction without a session", "session", (LauncherCompact{ID: "compact-1", Generation: 9, Instructions: "Keep the task."}).Validate()},
		{"a compaction without instructions", "instructions", (LauncherCompact{ID: "compact-1", Generation: 9, Session: "ses_1"}).Validate()},
		{"a compaction's answer that says nothing", "compacted", (LauncherCompactAnswer{ID: "compact-1"}).Validate()},
		{"a compaction's answer with an error and an outcome", "compacted", (LauncherCompactAnswer{ID: "compact-1", Compacted: new(false), Reason: "It is too short.", Error: &LauncherOrderError{Code: OrderBusy}}).Validate()},
		{"a compaction's answer with an unknown error", "code", (LauncherCompactAnswer{ID: "compact-1", Error: &LauncherOrderError{Code: "tired"}}).Validate()},
		{"a failed compaction without a reason", "reason", (LauncherCompactAnswer{ID: "compact-1", Compacted: new(false)}).Validate()},
		{"a word that a task waits without a session", "session", (LauncherTaskWaits{ID: "waits-1", Generation: 9, Launch: taskLaunch()}).Validate()},
		{"a word that a task waits without its binding", "launch", (LauncherTaskWaits{ID: "waits-1", Generation: 9, Session: "ses_1",
			Launch: LauncherTaskLaunch{TaskLaunch: taskLaunch().TaskLaunch}}).Validate()},
		{"an answer to that word that says nothing", "heard", (LauncherTaskWaitsAnswer{ID: "waits-1"}).Validate()},
		{"an answer to that word with an unknown error", "code", (LauncherTaskWaitsAnswer{ID: "waits-1", Error: &LauncherOrderError{Code: "tired"}}).Validate()},
		{"a login without a thumbprint", "thumbprint", loggedInChild(func(id *AgentSecretsHello) { id.Thumbprint = "" })},
		{"a login whose thumbprint is no digest", "thumbprint", loggedInChild(func(id *AgentSecretsHello) { id.Thumbprint = "C5WQkXy3" })},
		{"a login without a token", "podToken", loggedInChild(func(id *AgentSecretsHello) { id.PodToken = "" })},
		{"a login whose token is no JWT", "podToken", loggedInChild(func(id *AgentSecretsHello) { id.PodToken = "head.body" })},
	} {
		if !errors.Is(tc.err, ErrMalformedFrame) || !strings.Contains(tc.err.Error(), tc.says) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame that names %s", tc.name, tc.err, tc.says)
		}
	}
}

func TestAnAdmissionOrderAndItsAnswerRoundTripTheirWireLine(t *testing.T) {
	t.Parallel()
	status := &LauncherAdmissionStatus{Closed: true, TurnOpen: true, ResultWaiting: true, InputSinceClose: true}
	for _, tc := range []struct {
		name, line string
		frame      Frame
	}{
		{"a hello that takes the order", `{"type":"launcher_hello","token":"t","sandbox":"s","role":"r","podUid":"u","launcherId":"l","orders":["cancel-turn","compact","admission"]}`,
			LauncherHello{Token: "t", Sandbox: "s", Role: "r", PodUID: "u", LauncherID: "l", Orders: []string{LauncherOrderCancelTurn, LauncherOrderCompact, LauncherOrderAdmission}}},
		{"a close", `{"type":"launcher_admission","id":"adm-1","generation":9,"op":"close"}`, LauncherAdmission{ID: "adm-1", Generation: 9, Op: AdmissionOpClose}},
		{"an open", `{"type":"launcher_admission","id":"adm-2","generation":9,"op":"open"}`, LauncherAdmission{ID: "adm-2", Generation: 9, Op: AdmissionOpOpen}},
		{"a question", `{"type":"launcher_admission","id":"adm-3","generation":9,"op":"status"}`, LauncherAdmission{ID: "adm-3", Generation: 9, Op: AdmissionOpStatus}},
		{"the status after a close", `{"type":"launcher_admission_answer","id":"adm-1","status":{"closed":true,"turnOpen":true,"jobsRunning":false,"resultWaiting":true,"workOwed":false,"inputSinceClose":true}}`,
			LauncherAdmissionAnswer{ID: "adm-1", Status: status}},
		{"an open gate with a job and owed work", `{"type":"launcher_admission_answer","id":"adm-3","status":{"closed":false,"turnOpen":false,"jobsRunning":true,"resultWaiting":false,"workOwed":true,"inputSinceClose":false}}`,
			LauncherAdmissionAnswer{ID: "adm-3", Status: &LauncherAdmissionStatus{JobsRunning: true, WorkOwed: true}}},
		{"an open gate with nothing in it", `{"type":"launcher_admission_answer","id":"adm-2","status":{"closed":false,"turnOpen":false,"jobsRunning":false,"resultWaiting":false,"workOwed":false,"inputSinceClose":false}}`,
			LauncherAdmissionAnswer{ID: "adm-2", Status: &LauncherAdmissionStatus{}}},
		{"a launcher without a runner", `{"type":"launcher_admission_answer","id":"adm-1","unsupported":true}`, LauncherAdmissionAnswer{ID: "adm-1", Unsupported: true}},
		{"an order for a replaced run", `{"type":"launcher_admission_answer","id":"adm-1","error":{"code":"stale","message":"Generation 9 does not run."}}`,
			LauncherAdmissionAnswer{ID: "adm-1", Error: &LauncherOrderError{Code: OrderStale, Message: "Generation 9 does not run."}}},
		{"a malformed order", `{"type":"launcher_admission_answer","id":"adm-1","error":{"code":"malformed","message":"launcher_admission op is \"pause\""}}`,
			LauncherAdmissionAnswer{ID: "adm-1", Error: &LauncherOrderError{Code: OrderMalformed, Message: `launcher_admission op is "pause"`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := Decode([]byte(tc.line))
			if err != nil {
				t.Fatalf("Decode(%s): %v", tc.line, err)
			}
			if !reflect.DeepEqual(decoded, tc.frame) {
				t.Fatalf("Decode(%s) = %#v, want %#v", tc.line, decoded, tc.frame)
			}
			encoded, err := json.Marshal(tc.frame)
			if err != nil {
				t.Fatalf("Marshal(%#v): %v", tc.frame, err)
			}
			if string(encoded) != tc.line {
				t.Fatalf("Marshal = %s, want %s", encoded, tc.line)
			}
			if valid, ok := tc.frame.(interface{ Validate() error }); ok {
				if err := valid.Validate(); err != nil {
					t.Fatalf("Validate = %v", err)
				}
			}
		})
	}
}

func TestAnAdmissionOrderAndItsAnswerRefuseTheirMalformedForms(t *testing.T) {
	t.Parallel()
	order := func(op AdmissionOp) LauncherAdmission { return LauncherAdmission{ID: "adm-1", Generation: 9, Op: op} }
	for name, err := range map[string]error{
		"a close":                         order(AdmissionOpClose).Validate(),
		"an open":                         order(AdmissionOpOpen).Validate(),
		"a question":                      order(AdmissionOpStatus).Validate(),
		"a status":                        (LauncherAdmissionAnswer{ID: "adm-1", Status: &LauncherAdmissionStatus{Closed: true}}).Validate(),
		"a launcher without a runner":     (LauncherAdmissionAnswer{ID: "adm-1", Unsupported: true}).Validate(),
		"a run that has not opened":       (LauncherAdmissionAnswer{ID: "adm-1", Error: &LauncherOrderError{Code: OrderNotKnown}}).Validate(),
		"a malformed order":               (LauncherAdmissionAnswer{ID: "adm-1", Error: &LauncherOrderError{Code: OrderMalformed}}).Validate(),
		"an order of a run that has gone": (LauncherAdmissionAnswer{ID: "adm-1", Error: &LauncherOrderError{Code: OrderStale}}).Validate(),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, tc := range []struct {
		name, says string
		err        error
	}{
		{"an order of an unknown op", "op", order("pause").Validate()},
		{"an order without an op", "op", order("").Validate()},
		{"an order without an id", "id", (LauncherAdmission{Generation: 9, Op: AdmissionOpClose}).Validate()},
		{"an order without a generation", "generation", (LauncherAdmission{ID: "adm-1", Op: AdmissionOpClose}).Validate()},
		{"an answer without an id", "id", (LauncherAdmissionAnswer{Unsupported: true}).Validate()},
		{"an answer that says nothing", "exactly one", (LauncherAdmissionAnswer{ID: "adm-1"}).Validate()},
		{"an answer with a status that is unsupported", "exactly one", (LauncherAdmissionAnswer{ID: "adm-1", Status: &LauncherAdmissionStatus{}, Unsupported: true}).Validate()},
		{"an answer with a status and an error", "exactly one",
			(LauncherAdmissionAnswer{ID: "adm-1", Status: &LauncherAdmissionStatus{}, Error: &LauncherOrderError{Code: OrderStale}}).Validate()},
		{"an answer with an unknown error", "code", (LauncherAdmissionAnswer{ID: "adm-1", Error: &LauncherOrderError{Code: "tired"}}).Validate()},
		{"an answer that says busy, which the launcher never answers to an admission order", "code",
			(LauncherAdmissionAnswer{ID: "adm-1", Error: &LauncherOrderError{Code: "busy", Message: "A turn runs."}}).Validate()},
		{"a cancel's answer with the code of a malformed admission order", "code",
			(LauncherCancelTurnAnswer{ID: "c-1", Error: &LauncherOrderError{Code: OrderMalformed}}).Validate()},
	} {
		if !errors.Is(tc.err, ErrMalformedFrame) || !strings.Contains(tc.err.Error(), tc.says) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame that names %s", tc.name, tc.err, tc.says)
		}
	}
}

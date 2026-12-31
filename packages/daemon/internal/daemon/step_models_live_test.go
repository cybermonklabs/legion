//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stepModelsReply = "Standing by for the daemon's next task."

const stepModelsSubagentMarker = "STEP-MODELS-SUBAGENT"

const stepModelsSubagentReport = "The subagent ran the scratch check and reports that it printed nothing."

const stepModelsCaptureMarker = "STEP-MODELS-CAPTURE"

type servedResponse struct {
	Claim     string    `json:"claim"`
	ID        string    `json:"id"`
	Subagent  bool      `json:"subagent"`
	Side      bool      `json:"side,omitempty"`
	Asked     string    `json:"asked"`
	Model     string    `json:"model"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt"`
	Turn      string    `json:"turn"`
	Step      int       `json:"step,omitempty"`
	Place     int       `json:"place,omitempty"`
}

func (s servedResponse) main() bool {
	return !s.Subagent && !s.Side
}

type stepModelsRequestEvidence struct {
	Request                uint64          `json:"request"`
	At                     time.Time       `json:"at"`
	Stage                  string          `json:"stage"`
	Event                  string          `json:"event,omitempty"`
	Claim                  string          `json:"claim"`
	Harness                runtime.Backend `json:"harness"`
	Asked                  string          `json:"asked"`
	Model                  string          `json:"model"`
	Subagent               bool            `json:"subagent"`
	SubagentSystemMatch    bool            `json:"subagentSystemMatch"`
	SubagentFirstUserMatch bool            `json:"subagentFirstUserMatch"`
	Side                   bool            `json:"side"`
	SideQuestion           bool            `json:"sideQuestion"`
	PhaseSystemMatch       bool            `json:"phaseSystemMatch"`
	PhaseFirstUserMatch    bool            `json:"phaseFirstUserMatch"`
	PhaseTurnMatch         bool            `json:"phaseTurnMatch"`
	Continues              bool            `json:"continues"`
	Reports                int             `json:"reports"`
	Tools                  []string        `json:"tools"`
	Step                   int             `json:"step"`
	Place                  int             `json:"place"`
	ID                     string          `json:"id"`
	StartedAt              time.Time       `json:"startedAt"`
	EndedAt                time.Time       `json:"endedAt"`
}

type stepModelsStep struct {
	ended   bool
	verdict string
}

type stepModelsEvent struct {
	token  claim.Token
	step   int
	report chan string
	live   chan struct{}
}

type stepModelsStandin struct {
	*modelStandin

	token         claim.Token
	harness       runtime.Backend
	served, asked string
	marker        string
	steps         []stepModelsStep
	events        chan<- stepModelsEvent
	stopped       <-chan struct{}
	partner       *stepModelsStandin

	t           *testing.T
	evidence    *json.Encoder
	evidenceMu  sync.Mutex
	nextRequest atomic.Uint64

	mu                 sync.Mutex
	next, step, inStep int
	inTurn             bool
	identity           string
	list               []servedResponse
	asking             int
	running            int
	changed            chan struct{}
}

func newStepModelsStandin(t *testing.T, name string, harness runtime.Backend, served, asked, marker string, token claim.Token, steps []stepModelsStep,
	events chan<- stepModelsEvent, stopped <-chan struct{}, evidencePath string,
) *stepModelsStandin {
	t.Helper()
	s := &stepModelsStandin{
		modelStandin: &modelStandin{name: name}, token: token, harness: harness, served: served, asked: asked, marker: marker,
		steps: steps, events: events, stopped: stopped,
		t: t, evidence: json.NewEncoder(evidenceFile(t, evidencePath)),
	}
	s.serve(t, s)
	return s
}

func (s *stepModelsStandin) keepRequest(evidence *stepModelsRequestEvidence, stage, event string) {
	s.evidenceMu.Lock()
	defer s.evidenceMu.Unlock()
	evidence.At, evidence.Stage, evidence.Event = time.Now(), stage, event
	if err := s.evidence.Encode(evidence); err != nil {
		s.t.Errorf("write the sanitized request evidence of %s: %v", s.token, err)
	}
}

var (
	claudeTools = [3][]string{{"Bash"}, {"Task", "Agent"}, {"mcp__legion__legion"}}
	ompTools    = [3][]string{{"bash"}, {"task"}, {"legion"}}
)

func (s *stepModelsStandin) toolName(offered []string, place int) string {
	names := ompTools[place]
	if s.harness == runtime.BackendClaude {
		names = claudeTools[place]
	}
	for _, name := range names {
		if at := slices.IndexFunc(offered, func(tool string) bool { return strings.TrimLeft(tool, "_") == name }); at >= 0 {
			return offered[at]
		}
	}
	return names[0]
}

func (s *stepModelsStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, ok := s.take(w, req)
	if !ok {
		return
	}
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	requestedAt := time.Now()
	s.mu.Lock()
	s.asking++
	partner := s.partner
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.asking--
		if s.changed != nil {
			close(s.changed)
			s.changed = nil
		}
		s.mu.Unlock()
	}()
	turn := readStepModelsTurn([]byte(body))
	served := servedResponse{Claim: string(s.token), Asked: turn.model, Model: s.served, Turn: turn.shape}
	if s.harness == runtime.BackendClaude {
		served.Subagent = strings.Contains(turn.firstUser, stepModelsSubagentMarker)
	} else {
		served.Subagent = strings.Contains(turn.system, subagentContext(stepModelsSubagentMarker))
	}
	served.Side = !served.Subagent && (turn.side || len(turn.tools) == 0 || (turn.model != "" && turn.model != s.asked))
	evidence := stepModelsRequestEvidence{
		Request: s.nextRequest.Add(1), Claim: string(s.token), Harness: s.harness,
		Asked: turn.model, Model: s.served, Subagent: served.Subagent, Side: served.Side,
		SubagentSystemMatch:    strings.Contains(turn.system, subagentContext(stepModelsSubagentMarker)),
		SubagentFirstUserMatch: strings.Contains(turn.firstUser, stepModelsSubagentMarker),
		SideQuestion:           turn.side, PhaseSystemMatch: strings.Contains(turn.system, s.marker),
		PhaseFirstUserMatch: strings.Contains(turn.firstUser, s.marker), PhaseTurnMatch: strings.Contains(turn.text, s.marker),
		Continues: turn.continues, Reports: turn.reports, Tools: turn.tools, StartedAt: requestedAt,
	}
	s.keepRequest(&evidence, "request", "")
	if served.main() {
		s.reported(turn.reports)
	}

	var answer stepModelsAnswer
	var turnEnded, completes, startsSubagent bool
	step := -1
	switch {
	case served.Subagent:
		answer = s.text(stepModelsSubagentReport)
	case served.Side:
		answer = s.text("PROCEEDING")
	default:
		var script stepModelsStep
		var place int
		step, script, place = s.place(turn)
		evidence.Step, evidence.Place = step+1, place
		s.keepRequest(&evidence, "selected", "")
		if place > 0 {
			served.Step, served.Place = step+1, place
		}
		completes = place == 3 && script.ended
		startsSubagent = place == 2
		if place == 1 && !script.ended && s.events != nil && !s.observed(req.Context(), step, &evidence) {
			return
		}
		report := ""
		if completes && s.events != nil {
			var told bool
			if report, told = s.reportOf(req.Context(), step, &evidence); !told {
				return
			}
		}
		answer, turnEnded = s.answerAt(turn.tools, script, place, report, s.identityOf())
	}

	if completes && partner != nil {
		s.keepRequest(&evidence, "quiet-wait", "")
		if !s.awaitQuiet(req.Context(), partner) {
			s.keepRequest(&evidence, "quiet-canceled", "")
			return
		}
		s.keepRequest(&evidence, "quiet-ready", "")
	}
	if startsSubagent {
		s.startedSubagent()
	}
	served.StartedAt = requestedAt
	s.keepRequest(&evidence, "response-started", "")
	served.ID = answer(w)
	served.EndedAt = time.Now()
	s.mu.Lock()
	s.list = append(s.list, served)
	s.mu.Unlock()
	evidence.ID, evidence.EndedAt = served.ID, served.EndedAt
	s.keepRequest(&evidence, "response-written", "")
	if turnEnded && s.events != nil {
		s.tell(req.Context(), stepModelsEvent{token: s.token, step: step}, &evidence)
	}
}

func (s *stepModelsStandin) tell(asked context.Context, event stepModelsEvent, evidence *stepModelsRequestEvidence) bool {
	kind := "turn-ended"
	switch {
	case event.report != nil:
		kind = "report-request"
	case event.live != nil:
		kind = "live-request"
	}
	s.keepRequest(evidence, "event-produced", kind)
	select {
	case s.events <- event:
		s.keepRequest(evidence, "event-sent", kind)
		return true
	case <-s.stopped:
		s.keepRequest(evidence, "event-stopped", kind)
		return false
	case <-asked.Done():
		s.keepRequest(evidence, "event-canceled", kind)
		return false
	}
}

func (s *stepModelsStandin) startedSubagent() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running++
}

func (s *stepModelsStandin) reported(n int) {
	if n == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = max(0, s.running-n)
}

func (s *stepModelsStandin) reportOf(asked context.Context, step int, evidence *stepModelsRequestEvidence) (string, bool) {
	report := make(chan string, 1)
	s.keepRequest(evidence, "report-started", "")
	if !s.tell(asked, stepModelsEvent{token: s.token, step: step, report: report}, evidence) {
		return "", asked.Err() == nil
	}
	s.keepRequest(evidence, "report-wait", "")
	select {
	case told := <-report:
		s.keepRequest(evidence, "report-received", "")
		return told, true
	case <-s.stopped:
		s.keepRequest(evidence, "report-stopped", "")
		return "", true
	case <-asked.Done():
		s.keepRequest(evidence, "report-canceled", "")
		return "", false
	}
}

func (s *stepModelsStandin) observed(asked context.Context, step int, evidence *stepModelsRequestEvidence) bool {
	live := make(chan struct{})
	if !s.tell(asked, stepModelsEvent{token: s.token, step: step, live: live}, evidence) {
		return asked.Err() == nil
	}
	s.keepRequest(evidence, "live-wait", "")
	select {
	case <-live:
		s.keepRequest(evidence, "live-observed", "")
		return true
	case <-s.stopped:
		s.keepRequest(evidence, "live-stopped", "")
		return true
	case <-asked.Done():
		s.keepRequest(evidence, "live-canceled", "")
		return false
	}
}

func (s *stepModelsStandin) awaitQuiet(asked context.Context, partner *stepModelsStandin) bool {
	for changed := partner.unsettled(); changed != nil; changed = partner.unsettled() {
		select {
		case <-changed:
		case <-s.stopped:
			return true
		case <-asked.Done():
			return false
		}
	}
	return true
}

type stepModelsAnswer func(w http.ResponseWriter) string

func (s *stepModelsStandin) text(text string) stepModelsAnswer {
	return s.blocks("end_turn", anthropicText(text))
}

func (s *stepModelsStandin) blocks(stop string, blocks ...anthropicBlock) stepModelsAnswer {
	return func(w http.ResponseWriter) string { return streamAnthropicBlocks(w, s.served, stop, blocks...) }
}

func (s *stepModelsStandin) identityOf() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.identity
}

func stepModelsIdentityIn(text string) string {
	_, object, found := strings.Cut(text, stepModelsIdentityLine)
	if !found {
		return ""
	}
	var identity json.RawMessage
	if json.NewDecoder(strings.NewReader(object)).Decode(&identity) != nil {
		return ""
	}
	return string(identity)
}

const stepModelsIdentityLine = "Task report identity: "

func (s *stepModelsStandin) answerAt(offered []string, script stepModelsStep, place int, report, identity string) (answer stepModelsAnswer, stoppedTurnEnded bool) {
	switch {
	case place == 1:
		return s.blocks("tool_use",
			anthropicText("I will run the scratch check of this step."),
			stepModelsToolUse(s.name+"-shell", s.toolName(offered, 0), s.input(map[string]any{"command": "true"}))), false
	case place == 2:
		return s.blocks("tool_use",
			stepModelsToolUse(s.name+"-subagent", s.toolName(offered, 1), s.input(s.subagentInput()))), false
	case place == 3 && script.ended:
		completion := map[string]any{"op": "handoff_complete", "summary": "The step is done, and this reports it.", "report": report}
		if script.verdict != "" {
			completion["verdict"] = script.verdict
		}
		if identity != "" {
			var carried map[string]any
			if json.Unmarshal([]byte(identity), &carried) == nil {
				completion["task_report"] = carried
			}
		}
		if script.verdict == "fail" {
			completion["failed_tasks"] = []string{stepModelsTask}
		}
		return s.blocks("tool_use", stepModelsToolUse(s.name+"-legion", s.toolName(offered, 2), s.input(completion))), false
	case place == 3:
		wait := map[string]any{"op": "declare_wait", "waiting_on": "a person's stop of this step",
			"wake_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
		return s.blocks("tool_use", stepModelsToolUse(s.name+"-wait", s.toolName(offered, 2), s.input(wait))), false
	default:
		return s.text(stepModelsReply), place == 4 && !script.ended
	}
}

func (s *stepModelsStandin) input(input map[string]any) map[string]any {
	if s.harness == runtime.BackendClaude {
		return input
	}
	called := map[string]any{"i": "Running the chain's step"}
	maps.Copy(called, input)
	return called
}

func (s *stepModelsStandin) subagentInput() map[string]any {
	if s.harness == runtime.BackendClaude {
		return map[string]any{
			"subagent_type": "general-purpose",
			"description":   "Run the scratch check",
			"prompt":        stepModelsSubagentMarker + ": run the scratch check in the workspace and report what it printed.",
		}
	}
	return subagentCall(stepModelsSubagentMarker)
}

func (s *stepModelsStandin) place(turn stepModelsTurn) (int, stepModelsStep, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !turn.continues {
		if !strings.Contains(turn.text, s.marker) || s.next >= len(s.steps) {
			s.inTurn = false
			return -1, stepModelsStep{}, 0
		}
		s.step, s.inStep, s.inTurn = s.next, 0, true
		s.identity = stepModelsIdentityIn(turn.text)
		s.next++
	} else if !s.inTurn {
		return -1, stepModelsStep{}, 0
	}
	s.inStep++
	script := s.steps[s.step]
	if s.inStep >= 4 {
		s.inTurn = false
	}
	return s.step, script, s.inStep
}

func (s *stepModelsStandin) settled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.inTurn && s.asking == 0 && s.running == 0
}

func (s *stepModelsStandin) unsettled() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.inTurn && s.asking == 0 && s.running == 0 {
		return nil
	}
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}

func (s *stepModelsStandin) pairWith(partner *stepModelsStandin) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.partner = partner
}

func (s *stepModelsStandin) servedList() []servedResponse {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]servedResponse(nil), s.list...)
}

func (s *stepModelsStandin) where() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var last []string
	for _, served := range s.list[max(0, len(s.list)-3):] {
		last = append(last, fmt.Sprintf("{place %d of step %d, subagent %t, side %t, asked %q: %s}",
			served.Place, served.Step, served.Subagent, served.Side, served.Asked, served.Turn))
	}
	return fmt.Sprintf("%s started %d of %d steps, served %d responses, last at place %d of step %d (turn open %t), %d subagents not reported, the last answered %s",
		s.token, s.next, len(s.steps), len(s.list), s.inStep, s.step+1, s.inTurn, s.running, strings.Join(last, " "))
}

func (s *stepModelsStandin) mainResponsesBetween(after, until time.Time) int {
	count := 0
	for _, served := range s.servedList() {
		if served.main() && served.EndedAt.After(after) && !served.EndedAt.After(until) {
			count++
		}
	}
	return count
}

type stepModelsTurn struct {
	model, system, firstUser, text string
	tools                          []string
	continues, side                bool
	reports                        int
	shape                          string
}

func readStepModelsTurn(body []byte) stepModelsTurn {
	turn := stepModelsTurn{side: isSideQuestion(string(body))}
	var asked struct {
		Model  string          `json:"model"`
		System json.RawMessage `json:"system"`
	}
	var request messagesRequest
	if json.Unmarshal(body, &asked) != nil || json.Unmarshal(body, &request) != nil || len(request.Messages) == 0 {
		return turn
	}
	turn.model = asked.Model
	turn.system, _ = contentText(asked.System)
	for _, tool := range request.Tools {
		turn.tools = append(turn.tools, tool.Name)
	}
	for _, message := range request.Messages {
		if message.Role == "user" {
			turn.firstUser, _ = contentText(message.Content)
			break
		}
	}
	blocks := turnOf(request)
	turn.text = blocksText(blocks)
	turn.continues = slices.ContainsFunc(blocks, func(block requestBlock) bool { return block.Type == "tool_result" })
	for _, block := range blocks {
		turn.reports += strings.Count(block.Text, stepModelsSubagentReport) + strings.Count(string(block.Content), stepModelsSubagentReport)
	}
	turn.shape = stepModelsShape(request, blocks, turn.text)
	return turn
}

func TestStepModelsStandinIdentifiesOnlyItsSystemContext(t *testing.T) {
	t.Parallel()
	for _, row := range standinIdentityCases(t, stepModelsSubagentMarker) {
		t.Run(row.name, func(t *testing.T) {
			stand := newStepModelsStandin(t, "identity", runtime.BackendOmp, "identity-model", "identity-model",
				standinIdentityPhase, "", []stepModelsStep{{ended: true}}, nil, nil, filepath.Join(t.TempDir(), "requests.jsonl"))
			response := httptest.NewRecorder()
			stand.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages",
				bytes.NewReader(standinIdentityBody(t, row.system, row.messages))))
			want := `"name":"bash"`
			if row.child {
				want = stepModelsSubagentReport
			}
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), want) {
				t.Fatalf("child %t: got HTTP %d %s, want %s", row.child, response.Code, response.Body.String(), want)
			}
			served := stand.servedList()
			if len(served) != 1 || served[0].Subagent != row.child || served[0].Side ||
				(!row.child && (served[0].Step != 1 || served[0].Place != 1)) {
				t.Fatalf("child %t: served %+v", row.child, served)
			}
		})
	}
}

func TestStepModelsStandinProgressesFromMainThroughChildAndBack(t *testing.T) {
	t.Parallel()
	stand := newStepModelsStandin(t, "identity", runtime.BackendOmp, "identity-model", "identity-model",
		standinIdentityPhase, "", []stepModelsStep{{ended: true}}, nil, nil, filepath.Join(t.TempDir(), "requests.jsonl"))
	system := "⁂ Role\n## Principles\nWork on the assigned step."
	messages := []map[string]any{{"role": "user", "content": standinIdentityPhase}}
	ask := func(system any, messages []map[string]any, wants ...string) {
		t.Helper()
		response := httptest.NewRecorder()
		stand.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages",
			bytes.NewReader(standinIdentityBody(t, system, messages))))
		for _, want := range wants {
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), want) {
				t.Fatalf("got HTTP %d %s, want %s", response.Code, response.Body.String(), want)
			}
		}
	}
	continueWith := func(tool string, input map[string]any, result string) {
		messages = append(messages,
			map[string]any{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": tool, "name": tool, "input": input}}},
			map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": tool, "content": result}}},
		)
	}
	ask(system, messages, `"name":"bash"`)
	continueWith("bash", map[string]any{"command": "true"}, "")
	ask(system, messages, `"name":"task"`, subagentContext(stepModelsSubagentMarker))
	ask([]map[string]any{{"type": "text", "text": system}, {"type": "text", "text": subagentCall(stepModelsSubagentMarker)["context"]}},
		[]map[string]any{{"role": "user", "content": "Run the scratch check and report what it printed."}}, stepModelsSubagentReport)
	continueWith("task", subagentCall(stepModelsSubagentMarker), stepModelsSubagentReport)
	ask(system, messages, `"name":"legion"`)
	continueWith("legion", map[string]any{"op": "handoff_complete"}, "The completion was recorded.")
	ask(system, messages, stepModelsReply)
	served := stand.servedList()
	if len(served) != 5 {
		t.Fatalf("served %d responses, want five: %+v", len(served), served)
	}
	for i, wantPlace := range []int{1, 2, 0, 3, 4} {
		if served[i].Subagent != (i == 2) || served[i].Side || served[i].Place != wantPlace {
			t.Fatalf("response %d: %+v, want child %t, side false, place %d", i, served[i], i == 2, wantPlace)
		}
	}
	if !stand.settled() {
		t.Fatalf("the main continuation did not settle: %s", stand.where())
	}
}

func TestStepModelsStandinKeepsSideAndPhaseGates(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		side       bool
	}{
		{"side-question", `{"model":"identity-model","tools":[{"name":"bash"}],"messages":[{"role":"user","content":"<btw>Phase: implementing.</btw>"}]}`, true},
		{"no-tools", `{"model":"identity-model","messages":[{"role":"user","content":"Phase: implementing."}]}`, true},
		{"other-model", `{"model":"other-model","tools":[{"name":"bash"}],"messages":[{"role":"user","content":"Phase: implementing."}]}`, true},
		{"no-phase-marker", `{"model":"identity-model","tools":[{"name":"bash"}],"messages":[{"role":"user","content":"Wait for the next step."}]}`, false},
		{"malformed-request", `{"messages":`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			stand := newStepModelsStandin(t, "identity", runtime.BackendOmp, "identity-model", "identity-model",
				standinIdentityPhase, "", []stepModelsStep{{ended: true}}, nil, nil, filepath.Join(t.TempDir(), "requests.jsonl"))
			response := httptest.NewRecorder()
			stand.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(row.body)))
			want := stepModelsReply
			if row.side {
				want = "PROCEEDING"
			}
			served := stand.servedList()
			if !strings.Contains(response.Body.String(), want) || strings.Contains(response.Body.String(), `"type":"tool_use"`) ||
				len(served) != 1 || served[0].Subagent || served[0].Side != row.side || served[0].Place != 0 {
				t.Fatalf("side %t, no step: got %s; served %+v", row.side, response.Body.String(), served)
			}
		})
	}
}

func TestStepModelsStandinKeepsClaudePromptIdentity(t *testing.T) {
	t.Parallel()
	for _, child := range []bool{false, true} {
		stand := newStepModelsStandin(t, "identity", runtime.BackendClaude, "identity-model", "identity-model",
			standinIdentityPhase, "", []stepModelsStep{{ended: true}}, nil, nil, filepath.Join(t.TempDir(), "requests.jsonl"))
		firstUser := standinIdentityPhase
		if child {
			firstUser = stepModelsSubagentMarker + ": run the scratch check."
		}
		response := httptest.NewRecorder()
		stand.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(standinIdentityBody(t,
			subagentCall(stepModelsSubagentMarker)["context"], []map[string]any{{"role": "user", "content": firstUser}}))))
		want := `"name":"Bash"`
		if child {
			want = stepModelsSubagentReport
		}
		served := stand.servedList()
		if !strings.Contains(response.Body.String(), want) || len(served) != 1 || served[0].Subagent != child || served[0].Side {
			t.Fatalf("Claude child %t: got %s; served %+v", child, response.Body.String(), served)
		}
	}
}

func stepModelsShape(request messagesRequest, blocks []requestBlock, text string) string {
	var roles []string
	for i := len(request.Messages) - 1; i >= 0 && request.Messages[i].Role != "assistant"; i-- {
		roles = append([]string{request.Messages[i].Role}, roles...)
	}
	types := make([]string, 0, len(blocks))
	for _, block := range blocks {
		types = append(types, block.Type)
	}
	if len(text) > 160 {
		text = text[:160] + "…"
	}
	return fmt.Sprintf("%d messages %v after the last answer, blocks %v, text %q", len(roles), roles, types, text)
}

func stepModelsToolUse(id, name string, input map[string]any) anthropicBlock {
	return anthropicToolUse("toolu_"+id+"_"+strconv.FormatUint(stepModelsToolCalls.Add(1), 10), name, input)
}

var stepModelsToolCalls atomic.Uint64

const stepModelsSpareProvider = "stepmodelsspare"

const (
	stepModelsClaudeModel   = "claude-model"
	stepModelsCaptureServed = "claude-served-model"
)

const stepModelsEvidenceEnv = "LEGION_E2E_STEP_MODELS_EVIDENCE"

const (
	stepModelsEndedByAgent = "agent"
	stepModelsEndedByStop  = "Backlog"
)

const stepModelsTask = "a"

const stepModelsCheckTask = "t"

const stepModelsChainBound = 75 * time.Second

const stepModelsStall = 30 * time.Second

const stepModelsWait = 30 * time.Second

const stepModelsProbeInterval = time.Second

const stepModelsOutboxSweep = time.Second

var stepModelsTitles = map[string]string{
	"A": "Alpha widget counts its clicks",
	"B": "Second gadget drops stale caches",
}

var stepModelsRuns = map[string]int{"A": 5, "B": 4}

var stepModelsClaudeQuiet = []string{"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1"}

type stepModelsIssue struct {
	name                           string
	key, title, spec, rank         string
	lastSeq                        int64
	head, workspace                string
	number                         int
	implementer, tester, architect claim.Token
	printed                        string
	lines                          []stepLine
	readErr                        error
}

type stepModelsLive struct {
	liveAgentProof
	top                                             *testing.T
	dispatch                                        *handoffDispatch
	tokens                                          *workflowTokenRecorder
	githubAPI                                       string
	root, work, home, profile, cliHome, personsPath string
	bun, claude, pluginDir                          string
	evidence                                        string
	reader                                          string
	issues                                          []*stepModelsIssue
	panes                                           map[claim.Token]*stepModelsStandin
	spare                                           *paneStandin
	events                                          chan stepModelsEvent
	done                                            chan struct{}
	overlays                                        map[claim.Token][]string
	spareOverlays                                   []string
	gitRunner                                       fixturegit.Runner
	architects                                      map[claim.Token]*stepModelsArchitect
	seen                                            map[claim.Token]api.OperatorClaim
	chained                                         bool
	observations                                    []stepModelsObservation
	sessions                                        map[claim.Token][]stepModelsSession
	compared                                        *stepModelsCompared
	compareWorkflows                                [][2]string
	compareEvents                                   [][2]string
	captures                                        map[string]*stepModelsCapture
	failedAt                                        string
	stops                                           []stepModelsStop
	watches                                         map[string]*stepModelsStopWatch
	watching                                        bool
	steps                                           map[string][2]int
	scripted                                        map[string][2][]string
	notes                                           *bytes.Buffer
}

func TestStepModelsLive(t *testing.T) {
	t.Parallel()
	r := newStepModelsLive(t)
	r.run("the-chain", r.driveChain)
	r.run("the-captures", r.runCaptures)
	r.run("claude-pane-registers", r.claudePaneRegisters)
	r.run("omp-agent-ended-recorded", func() { r.recordHolds("A", claim.RoleImplementer, 2, stepModelsEndedByAgent) })
	r.run("claude-agent-ended-recorded", func() { r.recordHolds("A", claim.RoleTester, 2, stepModelsEndedByAgent) })
	r.run("omp-stopped-recorded", func() { r.recordHolds("A", claim.RoleImplementer, 3, stepModelsEndedByStop) })
	r.run("claude-stopped-recorded", func() { r.recordHolds("B", claim.RoleTester, 2, stepModelsEndedByStop) })
	r.run("live-at-both-reads-verdict", r.liveAtBothReadsVerdict)
	r.run("c-real-verdict", r.cRealVerdict)
	r.runControls(
		stepModelsControl{"control-lower-one", (*stepModelsLive).controlLowerOne},
		stepModelsControl{"control-wrong-settings", (*stepModelsLive).controlWrongSettings},
		stepModelsControl{"control-wrong-session", (*stepModelsLive).controlWrongSession},
		stepModelsControl{"control-session-labels", (*stepModelsLive).controlSessionLabels},
		stepModelsControl{"control-same-session-twice", (*stepModelsLive).controlSameSessionTwice},
		stepModelsControl{"control-no-launch-identity", (*stepModelsLive).controlNoLaunchIdentity},
		stepModelsControl{"control-other-attempt", (*stepModelsLive).controlOtherAttempt},
		stepModelsControl{"control-stray-attempt", (*stepModelsLive).controlStrayAttempt},
		stepModelsControl{"control-mixed-session-ids", (*stepModelsLive).controlMixedSessionIDs},
		stepModelsControl{"control-no-session-ids", (*stepModelsLive).controlNoSessionIDs},
		stepModelsControl{"control-no-session-label", (*stepModelsLive).controlNoSessionLabel},
		stepModelsControl{"control-workflow-disagrees", (*stepModelsLive).controlWorkflowDisagrees},
		stepModelsControl{"control-workflow-twice", (*stepModelsLive).controlWorkflowTwice},
		stepModelsControl{"control-read-order", (*stepModelsLive).controlReadOrder},
		stepModelsControl{"control-duplicate-receipt", (*stepModelsLive).controlDuplicateReceipt},
		stepModelsControl{"control-early-retirement", (*stepModelsLive).controlEarlyRetirement},
		stepModelsControl{"control-retired-before-end", (*stepModelsLive).controlRetiredBeforeEnd},
		stepModelsControl{"control-live-reads-overlap", (*stepModelsLive).controlLiveReadsOverlap},
		stepModelsControl{"control-observation-order", (*stepModelsLive).controlObservationOrder},
		stepModelsControl{"control-workflow-waiting", (*stepModelsLive).controlWorkflowWaiting},
		stepModelsControl{"control-report-applied", (*stepModelsLive).controlReportApplied},
		stepModelsControl{"control-acceptance-time", (*stepModelsLive).controlAcceptanceTime},
		stepModelsControl{"control-retired-unended", (*stepModelsLive).controlRetiredUnended},
		stepModelsControl{"control-not-ended", (*stepModelsLive).controlNotEnded},
		stepModelsControl{"control-scripted-records", (*stepModelsLive).controlScriptedRecords},
	)
	r.run("claude-capture", r.claudeCapture)
	r.run("set-model-held", r.setModelHeld)
	if !t.Failed() {
		r.writeEvidence("passed.txt", []byte("TestStepModelsLive passed every check at "+time.Now().UTC().Format(time.RFC3339)+"\n"))
	}
}

func (r *stepModelsLive) run(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.d.t, r.dispatch.t, r.failedAt = t, t, t, ""
		started := time.Now()
		defer func() {
			at := r.failedAt
			if t.Failed() && r.watching {
				r.watching = false
				if chosen := r.joinWatches(); chosen != nil {
					t.Errorf("%s", chosen.why)
					at = chosen.failed
				}
			}
			r.t, r.d.t, r.dispatch.t = parent, parent, parent
			if t.Failed() {
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
			}
		}()
		fmt.Printf("== %s\n", name)
		body()
		fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	})
}

type stepModelsControl struct {
	name string
	body func(*stepModelsLive)
}

const stepModelsControlsAtOnce = 8

var (
	stepModelsPrinting sync.Mutex
	stepModelsSlots    = make(chan struct{}, stepModelsControlsAtOnce)
)

func (r *stepModelsLive) runControls(controls ...stepModelsControl) {
	r.t.Run("controls", func(t *testing.T) {
		for _, control := range controls {
			r.parallel(t, control.name, control.body)
		}
	})
}

func (r *stepModelsLive) parallel(parent *testing.T, name string, body func(*stepModelsLive)) {
	parent.Run(name, func(t *testing.T) {
		c := *r
		var notes bytes.Buffer
		c.t, c.failedAt, c.notes = t, "", &notes
		c.cliHome = t.TempDir()
		c.personsPath = personsDispatchPATH(t, c.root, c.cliHome)
		var started time.Time
		t.Cleanup(func() {
			verdict := fmt.Sprintf("ok %s (%ds)", name, int(time.Since(started).Seconds()))
			if t.Failed() {
				at := c.failedAt
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				verdict = fmt.Sprintf("FAIL %s at %s (%ds)", name, at, int(time.Since(started).Seconds()))
			}
			stepModelsPrinting.Lock()
			defer stepModelsPrinting.Unlock()
			fmt.Printf("== %s\n%s%s\n", name, notes.String(), verdict)
		})
		t.Parallel()
		stepModelsSlots <- struct{}{}
		defer func() { <-stepModelsSlots }()
		started = time.Now()
		if r.compared == nil {
			c.fails("the comparison", "the run's own comparison did not complete, so the control has no honest verdicts to change")
		}
		body(&c)
	})
}

func (r *stepModelsLive) note(format string, args ...any) {
	if r.notes == nil {
		r.liveProof.note(format, args...)
		return
	}
	fmt.Fprintf(r.notes, "   "+format+"\n", args...)
}

func (r *stepModelsLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	if r.watching {
		r.watching = false
		if chosen := r.joinWatches(); chosen != nil {
			r.t.Logf("the chain also failed at %s: %s", assertion, fmt.Sprintf(format, args...))
			r.failedAt = chosen.failed
			r.t.Fatalf("%s", chosen.why)
		}
	}
	r.failedAt = assertion
	r.t.Fatalf(format, args...)
}

func (r *stepModelsLive) issueNamed(name string) *stepModelsIssue {
	for _, issue := range r.issues {
		if issue.name == name {
			return issue
		}
	}
	r.t.Fatalf("this run has no issue %s", name)
	return nil
}

func (r *stepModelsLive) issueOf(token claim.Token) *stepModelsIssue {
	for _, issue := range r.issues {
		if token == issue.implementer || token == issue.tester || token == issue.architect {
			return issue
		}
	}
	return nil
}

func (r *stepModelsLive) isArchitect(token claim.Token) bool {
	issue := r.issueOf(token)
	return issue != nil && token == issue.architect
}

func (r *stepModelsLive) token(key string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *stepModelsLive) setModelOf(pane *stepModelsStandin) string {
	if pane.harness == runtime.BackendClaude {
		return stepModelsClaudeModel
	}
	return standinModel(pane.name)
}

func (r *stepModelsLive) evidenceFileAt(name string) string {
	return filepath.Join(r.evidence, name)
}

func (r *stepModelsLive) writeEvidence(name string, body []byte) {
	r.t.Helper()
	if err := os.WriteFile(r.evidenceFileAt(name), body, 0o600); err != nil {
		r.t.Errorf("write the evidence file %s: %v", name, err)
	}
}

func (r *stepModelsLive) writeEvidenceJSON(name string, value any) {
	r.t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		r.t.Errorf("encode the evidence file %s: %v", name, err)
		return
	}
	r.writeEvidence(name, append(encoded, '\n'))
}

func newStepModelsLive(t *testing.T) *stepModelsLive {
	t.Helper()
	omp, claudeCode := testbin.OMP(t), testbin.Claude(t)
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("the chain builds the claude-envoy plugin and reads each record with bun: %v", err)
	}
	for _, tool := range []string{"jj", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH: %v", tool, err)
		}
	}
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	proof.cfg.Project = "SM" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 4
	proof.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleTester: runtime.BackendClaude}
	proof.cfg.Models = stepModelsPlanModels()
	proof.cfg.ProbeInterval = stepModelsProbeInterval
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}

	r := &stepModelsLive{
		liveAgentProof: liveAgentProof{liveProof: proof, omp: omp},
		top:            t,
		tokens:         &workflowTokenRecorder{},
		bun:            bun,
		claude:         claudeCode,
		panes:          map[claim.Token]*stepModelsStandin{},
		events:         make(chan stepModelsEvent, 16),
		done:           make(chan struct{}),
		overlays:       map[claim.Token][]string{},
		sessions:       map[claim.Token][]stepModelsSession{},
		architects:     map[claim.Token]*stepModelsArchitect{},
		seen:           map[claim.Token]api.OperatorClaim{},
		steps:          map[string][2]int{},
		scripted:       map[string][2][]string{},
	}
	r.root = proofCheckoutRoot(t)
	r.work = t.TempDir()
	r.cliHome = filepath.Join(r.work, "person")
	if err := os.MkdirAll(r.cliHome, 0o700); err != nil {
		t.Fatal(err)
	}
	r.personsPath = personsDispatchPATH(t, r.root, r.cliHome)
	r.evidence = os.Getenv(stepModelsEvidenceEnv)
	if r.evidence == "" {
		r.evidence = filepath.Join(r.work, "step-models-evidence")
	}
	if err := os.MkdirAll(r.evidence, 0o700); err != nil {
		t.Fatalf("make the evidence directory %s: %v", r.evidence, err)
	}
	r.note("the run writes its evidence to %s", r.evidence)
	r.note("probe_interval_seconds %d: the daemon finds a dead worker within a probe, so a relaunch after a stop would come within the %s the stop check watches; the wait for each stopped launch's stopped record keeps its bound of %s",
		int(stepModelsProbeInterval/time.Second), stepModelsLaunchWindow, stepModelsWait)
	r.note("the daemon sweeps its outbox every %s: a stopped worker's end is queued with no wake of its lane and reaches Dispatch at the next sweep, 30s apart in production; the INFRA-3570 owner accepts that later delivery, so the short sweep tests the eventual accounting, and the stop itself is checked on the daemon's own record within %s", stepModelsOutboxSweep, stepModelsLocalStopBound)
	for _, binary := range []string{omp, claudeCode} {
		version, err := exec.Command(binary, "--version").Output()
		if err != nil {
			t.Fatalf("read the version of %s: %v", binary, err)
		}
		r.note("%s at %s", strings.TrimSpace(string(version)), binary)
	}

	r.dispatch = &handoffDispatch{scratchDispatch: startScratchDispatchOn(t, scratchDispatchOptions{
		root: r.root, natsURL: nats, log: evidenceFile(t, r.evidenceFileAt("dispatch.log")),
		env: []string{"DISPATCH_CREATE_HELD_PLAN_FIELDS=on"},
	}), client: &http.Client{Timeout: 10 * time.Second}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base

	r.legion = buildProofLegion(t, r.root, r.work)
	r.home = filepath.Join(r.work, "omp-home")
	r.profile = "legion-step-models-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, r.root, r.work, r.home, r.profile, omp)
	r.pluginDir = buildClaudeEnvoy(t, r.root, r.work, r.bun)
	r.note("built the claude-envoy plugin this checkout ships into %s", r.pluginDir)

	r.setUpDispatch()
	r.mintReader()
	r.serveStandins()
	r.writeOmpProfile()
	r.writeOverlays()
	r.startRuntime()
	r.gitRunner = fixturegit.Isolated(t, r.home)
	for _, issue := range r.issues {
		r.initWorkspace(issue)
	}
	r.serveGitHub()
	r.boot()
	for _, issue := range r.issues {
		r.architects[issue.architect] = r.meetArchitect(issue)
	}
	return r
}

func buildClaudeEnvoy(t *testing.T, root, work, bun string) string {
	t.Helper()
	if plugins := proofPluginsDir(); plugins != "" {
		return filepath.Join(plugins, "claude-envoy")
	}
	out := filepath.Join(work, "claude-envoy")
	build := exec.Command(bun, filepath.Join(root, "packages", "claude-envoy", "scripts", "build.ts"), "--out", out)
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the claude-envoy plugin into %s: %v\n%s", out, err, output)
	}
	return out
}

func (r *stepModelsLive) setUpDispatch() {
	t := r.t
	t.Helper()
	r.dispatch.user(http.MethodPost, "/api/v1/projects",
		map[string]string{"key": r.cfg.Project, "name": "Step models chain"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository",
		map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	for _, name := range []string{"A", "B"} {
		issue := &stepModelsIssue{name: name, title: stepModelsTitles[name]}
		var created struct {
			Key               string `json:"key"`
			Rank              string `json:"rank"`
			LastSeq           int64  `json:"last_seq"`
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]string{
			"project": r.cfg.Project, "title": issue.title, "spec": "The issue's change, as its owner states it.\n",
		}, http.StatusCreated, &created)
		if created.Key == "" || created.PrimaryArtifactID == "" {
			t.Fatalf("Dispatch created the issue %q as %q with the spec %q; want a key and a spec", issue.title, created.Key, created.PrimaryArtifactID)
		}
		r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+created.Key,
			map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, &created)
		issue.key, issue.spec, issue.rank, issue.lastSeq = created.Key, created.PrimaryArtifactID, created.Rank, created.LastSeq
		number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
		if err != nil {
			t.Fatal(err)
		}
		issue.number = int(number) + 1
		issue.implementer = r.token(issue.key, claim.RoleImplementer)
		issue.tester = r.token(issue.key, claim.RoleTester)
		issue.architect = r.token(issue.key, claim.RoleArchitect)
		r.issues = append(r.issues, issue)
		r.note("issue %s: %s, %q, spec %s, pull request #%d", name, issue.key, issue.title, issue.spec, issue.number)
	}
}

func (r *stepModelsLive) mintReader() {
	r.t.Helper()
	var minted struct {
		Token string `json:"token"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "step-models-reader"}, http.StatusCreated, &minted)
	if minted.Token == "" {
		r.t.Fatal("Dispatch minted the person a personal token with no plaintext")
	}
	r.reader = minted.Token
}

func (r *stepModelsLive) personsShell() cliShell {
	return cliShell{t: r.t, dir: r.cliHome, session: "ses_step_models_reader", base: r.dispatch.base, token: r.reader}
}

func (r *stepModelsLive) serveStandins() {
	t := r.t
	t.Helper()
	ended := stepModelsStep{ended: true}
	failed := stepModelsStep{ended: true, verdict: "fail"}
	stopped := stepModelsStep{}
	scripts := map[string][2][]stepModelsStep{
		"A": {{ended, ended, stopped}, {failed, failed}},
		"B": {{ended, ended}, {failed, stopped}},
	}
	for name, script := range scripts {
		r.steps[name] = [2]int{len(script[0]), len(script[1])}
		r.scripted[name] = [2][]string{stepModelsResults(script[0]), stepModelsResults(script[1])}
	}
	for _, issue := range r.issues {
		script := scripts[issue.name]
		lower := strings.ToLower(issue.name)
		implementer := "smimplementer" + lower
		implementerPane := newStepModelsStandin(t, implementer, runtime.BackendOmp, implementer+standinModelID, implementer+standinModelID,
			stepModelsBriefOf(stepModelsTask, issue.key, claim.RoleImplementer), issue.implementer, script[0], r.events, r.done, r.evidenceFileAt(implementer+"-requests.jsonl"))
		testerPane := newStepModelsStandin(t, "smtester"+lower, runtime.BackendClaude, stepModelsClaudeModel, stepModelsClaudeModel,
			stepModelsBriefOf(stepModelsCheckTask, issue.key, claim.RoleTester), issue.tester, script[1], r.events, r.done, r.evidenceFileAt("smtester"+lower+"-requests.jsonl"))
		implementerPane.pairWith(testerPane)
		testerPane.pairWith(implementerPane)
		r.panes[issue.implementer], r.panes[issue.tester] = implementerPane, testerPane
	}
	r.spare = newPaneStandin(t, stepModelsSpareProvider)
	t.Cleanup(func() { close(r.done) })
}

func stepModelsResults(script []stepModelsStep) []string {
	results := make([]string, len(script))
	for i, step := range script {
		switch {
		case !step.ended:
			results[i] = "stopped"
		case step.verdict == "fail":
			results[i] = "failed"
		default:
			results[i] = "passed"
		}
	}
	return results
}

func stepModelsBriefOf(task, issue string, role claim.Role) string {
	return fmt.Sprintf("Work on task %s of %s as %s.", stepModelsTaskKey(task, issue), issue, role)
}

func stepModelsTaskKey(task, issue string) string {
	return fmt.Sprintf("%s/plan-md#%s@1", issue, task)
}

func (r *stepModelsLive) ompStandins() []*modelStandin {
	var standins []*modelStandin
	for _, issue := range r.issues {
		standins = append(standins, r.panes[issue.implementer].modelStandin)
	}
	return append(standins, r.spare.modelStandin)
}

func (r *stepModelsLive) writeOmpProfile() {
	t := r.t
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	var models, enabled strings.Builder
	models.WriteString("# Written by packages/daemon/internal/daemon/step_models_live_test.go.\nproviders:\n")
	for _, stand := range r.ompStandins() {
		fmt.Fprintf(&models, "  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n",
			stand.name, stand.url, stand.name+standinModelID, stand.name)
		fmt.Fprintf(&enabled, "  - %s\n", standinModel(stand.name))
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), models.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/step_models_live_test.go.\n"+
			"enabledModels:\n"+enabled.String()+
			"startup:\n  setupWizard: false\n")
}

func (r *stepModelsLive) writeOverlays() {
	t := r.t
	t.Helper()
	dir := filepath.Join(r.work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator, "# The operator's pane overlay (runtime.tmux.pi_config_files).\nretry:\n  enabled: false\n")
	for _, issue := range r.issues {
		pane := r.panes[issue.implementer]
		path := filepath.Join(dir, pane.name+".yml")
		writeRoleOverlay(t, path, standinModel(pane.name))
		r.overlays[issue.implementer] = []string{operator, path}
	}
	spare := filepath.Join(dir, "spare.yml")
	writeRoleOverlay(t, spare, standinModel(stepModelsSpareProvider))
	r.spareOverlays = []string{operator, spare}
}

const (
	claudeKeyVariable    = "ANTHROPIC_API_KEY"
	stepModelsStandinKey = "a-literal-value-no-endpoint-checks"
)

func claudeStandinEnvironment(url string) []string {
	return append([]string{
		"ANTHROPIC_BASE_URL=" + url,
		claudeKeyVariable + "=" + stepModelsStandinKey,
		"ANTHROPIC_MODEL=" + stepModelsClaudeModel,
	}, stepModelsClaudeQuiet...)
}

func (r *stepModelsLive) startRuntime() {
	r.rt = newLocalRuntime(r.t, r.cfg.StateDir, r.legion, r.omp, r.home, r.profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = r.cfg.DaemonURL, newPaneListener(r.t), r.cfg.NatsURLs
	r.rt.dispatchURL, r.rt.dispatchTokenFile = r.cfg.DispatchURL, ""
	r.dispatch.acceptProofsAt(r.cfg.DispatchURL)
	r.rt.environment = append(r.rt.environment, sharedScratchBroker().withDaemonIdentity([]string{"DISPATCH_TOKEN_BROKER=1"})...)
	r.rt.claude = tmux.ClaudeLaunch{Binary: r.claude, PluginDir: r.pluginDir, Bun: r.bun}
	r.rt.overlays = func(token claim.Token) []string {
		if overlays, driven := r.overlays[token]; driven {
			return overlays
		}
		if pane, driven := r.panes[token]; driven && pane.harness == runtime.BackendClaude {
			return nil
		}
		return r.spareOverlays
	}
	r.rt.claimEnvironment = func(token claim.Token) []string {
		if pane, driven := r.panes[token]; driven && pane.harness == runtime.BackendClaude {
			return claudeStandinEnvironment(pane.url)
		}
		return nil
	}
	r.rt.standsIn = r.isArchitect
}

func (r *stepModelsLive) initWorkspace(issue *stepModelsIssue) {
	t := r.t
	t.Helper()
	issue.workspace = r.rt.workDir(liveRepo, issue.key)
	if err := os.MkdirAll(issue.workspace, 0o700); err != nil {
		t.Fatalf("make the working directory of %s's panes %s: %v", issue.key, issue.workspace, err)
	}
	origin := filepath.Join(r.work, "origin-"+strings.ToLower(issue.key)+".git")
	branch := "legion/" + issue.key
	r.gitRunner.Run(issue.workspace, fixturegit.JJInit("", true)...)
	writeProofFile(t, filepath.Join(issue.workspace, "implementation.txt"), "The change "+issue.key+" asks for.\n")
	r.workspaceJJ(issue, "commit", "-m", "implement "+issue.key, "implementation.txt")
	r.workspaceJJ(issue, "bookmark", "set", branch, "-r", "@-")
	issue.head = r.workspaceJJ(issue, "log", "-r", "@-", "--no-graph", "-T", "commit_id")
	ref := "refs/heads/" + branch
	r.gitRunner.Run(r.work, fixturegit.InitBare(origin, "")...)
	r.gitRunner.Run(r.work, "git", "--git-dir", origin, "fetch", "--quiet", r.workspaceJJ(issue, "git", "root"), ref+":"+ref)
	r.workspaceJJ(issue, "git", "remote", "add", "origin", origin)
	r.workspaceJJ(issue, "git", "fetch", "--remote", "origin")
	pushed := r.workspaceJJ(issue, "log", "-r", fmt.Sprintf("remote_bookmarks(exact:%q, exact:\"origin\")", branch), "--no-graph", "-T", "commit_id")
	if pushed != issue.head {
		t.Fatalf("%s@origin is %q, want the implementer's commit %s", branch, pushed, issue.head)
	}
	r.note("%s's workspace %s stands on the implementer's commit %s, which %s@origin is", issue.key, issue.workspace, issue.head, branch)
}

func (r *stepModelsLive) workspaceJJ(issue *stepModelsIssue, args ...string) string {
	r.t.Helper()
	return strings.TrimSpace(r.gitRunner.Out(issue.workspace, append([]string{"jj"}, args...)...))
}

type stepModelsGitHub struct {
	pulls []stepModelsPull
}

type stepModelsPull struct {
	number       int
	branch, head string
}

func (p stepModelsPull) answer() string {
	return fmt.Sprintf(`{"number":%d,"state":"open","merged":false,"merge_commit_sha":%q,"mergeable":true,"mergeable_state":"clean",`+
		`"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":"2026-11-24T00:00:00Z"}`, p.number, "merge-"+p.head, p.branch, p.head, liveRepo, liveRepo)
}

func (r *stepModelsLive) serveGitHub() {
	g := &stepModelsGitHub{}
	for _, issue := range r.issues {
		g.pulls = append(g.pulls, stepModelsPull{number: issue.number, branch: "legion/" + issue.key, head: issue.head})
	}
	r.githubAPI = githubtest.Server(r.t, githubtest.Spec{Handle: g.ServeHTTP})
}

func (g *stepModelsGitHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	rest, ours := strings.CutPrefix(req.URL.Path, "/repos/"+liveRepo)
	number, reviews := strings.CutSuffix(strings.TrimPrefix(rest, "/pulls/"), "/reviews")
	var pull *stepModelsPull
	if n, err := strconv.Atoi(number); err == nil && strings.HasPrefix(rest, "/pulls/") {
		if at := slices.IndexFunc(g.pulls, func(p stepModelsPull) bool { return p.number == n }); at >= 0 {
			pull = &g.pulls[at]
		}
	}
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/graphql":
		_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
	case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/repos/") && strings.Count(req.URL.Path, "/") == 3:
		parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/repos/"), "/")
		_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
	case req.Method == http.MethodGet && ours && rest == "/git/ref/heads/main":
		_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"base-main"}}`)
	case req.Method == http.MethodPost && ours && rest == "/git/refs":
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
	case req.Method == http.MethodGet && ours && rest == "/pulls":
		answers := make([]string, len(g.pulls))
		for i, p := range g.pulls {
			answers[i] = p.answer()
		}
		_, _ = fmt.Fprintf(w, "[%s]", strings.Join(answers, ","))
	case req.Method == http.MethodGet && ours && pull != nil && !reviews:
		_, _ = io.WriteString(w, pull.answer())
	case req.Method == http.MethodGet && ours && pull != nil && reviews:
		_, _ = io.WriteString(w, `[]`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

type stepModelsAdmission struct {
	phase, status, dispatchStatus string
	generation                    uint64
	seq                           int64
	slots                         int
	active                        bool
	snapshotStatus                string
	snapshotRevision              int64
	labeled, open                 bool
}

func (r *stepModelsLive) admissionOf(issue *stepModelsIssue) stepModelsAdmission {
	r.top.Helper()
	ctx := context.Background()
	read := stepModelsAdmission{}
	read.active = slices.Contains(r.d.state().Admission.Active, issue.key)
	if err := store.TransactWith(ctx, r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		held, err := r.records.Issue(ctx, tx, issue.key)
		if err != nil {
			return err
		}
		if held != nil {
			read.phase, read.status, read.dispatchStatus = string(held.Phase), held.Status, held.DispatchStatus
			read.generation, read.seq = held.Generation, held.LastDispatchSeq
		}
		return tx.QueryRow(ctx, "select count(*) from slots where issue = $1", issue.key).Scan(&read.slots)
	}); err != nil {
		r.top.Fatalf("read the admission of %s: %v", issue.key, err)
	}
	var snapshot struct {
		Status   string `json:"status"`
		Revision int64  `json:"revision"`
		Labeled  bool   `json:"labeled"`
		Open     bool   `json:"open"`
	}
	r.workflowOf(issue, &snapshot)
	read.snapshotStatus, read.snapshotRevision = snapshot.Status, snapshot.Revision
	read.labeled, read.open = snapshot.Labeled, snapshot.Open
	return read
}

func (r *stepModelsLive) boot() {
	t := r.t
	t.Helper()
	jsonLog := slog.NewJSONHandler(evidenceFile(t, r.evidenceFileAt("daemon.jsonl")), &slog.HandlerOptions{Level: slog.LevelDebug})
	r.daemon = newRecordingLog(slog.New(slog.NewMultiHandler(r.log().Handler(), jsonLog)))
	r.d = startDaemonLogging(t, r.cfg, r.overrides(), slog.New(r.daemon))
	r.note("Dispatch %s (database of its own), project %s with default repository %s, issues %s and %s; daemon at dispatch_url %s",
		r.dispatch.base, r.cfg.Project, liveRepo, r.issues[0].key, r.issues[1].key, r.cfg.DispatchURL)
}

func (r *stepModelsLive) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	o.workflowTokens, o.githubAPI, o.outboxSweep = r.tokens, r.githubAPI, stepModelsOutboxSweep
	o.environ = append(os.Environ(),
		toolEnv("claude")+"="+r.claude, toolEnv("bun")+"="+r.bun, claudePluginDirEnv+"="+r.pluginDir)
	o.environ = append(o.environ, tmuxBootEnviron(r.cfg.StateDir)...)
	return o
}

type stepModelsArchitect struct {
	session, secret string
	sh              *shim
}

func (r *stepModelsLive) awaitAdmission(issue *stepModelsIssue) stepModelsAdmission {
	t := r.top
	t.Helper()
	var read stepModelsAdmission
	admitted := testwait.Holds(stepModelsWait, 200*time.Millisecond, func() bool {
		read = r.admissionOf(issue)
		return read.phase == string(phase.Admitted) && read.slots == 1 && read.active &&
			read.status == "in_progress" && read.snapshotStatus == "in_progress" &&
			read.labeled && read.open && read.seq >= issue.lastSeq && read.snapshotRevision >= read.seq && read.generation == 1
	})
	switch {
	case admitted:
	case read.phase == "":
		r.top.Fatalf("the daemon did not admit %s within %s: it holds no record of it", issue.key, stepModelsWait)
	case read.phase != string(phase.Admitted):
		r.top.Fatalf("%s stands in %s after its admission, want admitted while its plan task runs: last read %+v", issue.key, read.phase, read)
	case read.slots != 1 || !read.active:
		r.top.Fatalf("%s holds %d admission slots and the daemon's active admission is %t, want one slot held actively", issue.key, read.slots, read.active)
	case read.status != "in_progress" || read.snapshotStatus != "in_progress":
		r.top.Fatalf("%s stands at status %q in the daemon's record and %q in Dispatch's workflow after its admission, want in_progress at both",
			issue.key, read.status, read.snapshotStatus)
	case !read.labeled || !read.open:
		r.top.Fatalf("%s's workflow reads labeled %t and open %t, want both of an admitted issue", issue.key, read.labeled, read.open)
	case read.seq < issue.lastSeq || read.snapshotRevision < read.seq:
		r.top.Fatalf("%s was created at sequence %d, the daemon read sequence %d and the workflow stands at revision %d: the launch would judge a stale read",
			issue.key, issue.lastSeq, read.seq, read.snapshotRevision)
	case read.generation != 1:
		r.top.Fatalf("%s stands at generation %d after its admission, want 1", issue.key, read.generation)
	default:
		r.top.Fatalf("the admission of %s did not hold within %s: last read %+v", issue.key, stepModelsWait, read)
	}
	r.note("%s was admitted by the daemon: phase %s, status %s, one slot held, the daemon's active admission holds it, and its workflow stands at revision %d, at or past the daemon's read %d of its spec",
		issue.key, read.phase, read.status, read.snapshotRevision, read.seq)
	return read
}

func (r *stepModelsLive) meetArchitect(issue *stepModelsIssue) *stepModelsArchitect {
	t := r.top
	t.Helper()
	r.awaitAdmission(issue)
	var spec runtime.SpawnSpec
	r.await("the daemon's launch of "+string(issue.architect), stepModelsWait, func() bool {
		launches := r.rt.LaunchesOf(issue.architect)
		if len(launches) == 0 {
			return false
		}
		spec = launches[len(launches)-1]
		return true
	})
	a := &stepModelsArchitect{session: "ses_architect_" + strings.ToLower(issue.name) + "_" + randomSuffix(t)[:6]}
	sessionFile := filepath.Join(r.work, "architect-sessions", a.session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(sessionFile), 0o700); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, sessionFile, "")
	a.sh = dialShim(t, r.rt.stream, spec.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: spec.BootToken, SessionID: a.session, OmpSessionFile: sessionFile, AgentID: a.session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", issue.architect, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", issue.architect, err)
	}
	a.secret = registered.Secret
	a.sh.serve(a.serve)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: issue.architect, SessionID: a.session, Secret: a.secret, Generation: spec.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", issue.architect, status, body)
	}
	r.note("%s's architect %s is the driver's own session %s, registered and ready", issue.key, issue.architect, a.session)
	return a
}

func (a *stepModelsArchitect) serve() {
	reply := func(frame shimwire.Frame) { _ = a.sh.writer.WriteFrame(frame) }
	for {
		line, err := a.sh.lines.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			reply(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			streaming := false
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			reply(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			reply(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			reply(shimwire.AgentStart{DeliveryID: f.DeliveryID})
			reply(shimwire.AgentEnd{})
			reply(shimwire.PromptResult{ID: f.ID, AgentInvoked: true})
		}
	}
}

func (r *stepModelsLive) architectGrant(issue *stepModelsIssue) string {
	r.t.Helper()
	a := r.architects[issue.architect]
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: a.session, Secret: a.secret, Tree: issue.key, Issue: issue.key}, false)
	if status != http.StatusOK {
		r.fails("the architect's grant", "the grant of %s = %d %s, want 200", issue.architect, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		r.fails("the architect's grant", "decode the grant of %s: %v", issue.architect, err)
	}
	return granted.GrantID
}

func (r *stepModelsLive) driveChain() {
	defer r.keepEvidence()
	for _, issue := range r.issues {
		r.givePlan(issue)
	}
	for _, issue := range r.issues {
		r.openGate(issue)
	}
	r.driveTurns()
	r.awaitStopRecordedLocally()
	r.awaitStopEnded()
	r.stopLeftNoLaunch()
	for _, issue := range r.issues {
		r.readSteps(issue)
	}
	r.chained = true
}

func (r *stepModelsLive) givePlan(issue *stepModelsIssue) {
	r.t.Helper()
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues/"+issue.key+"/artifacts",
		map[string]string{"name": "plan.md", "content": r.planText(issue)}, http.StatusCreated, &created)
	if created.Artifact.ID == "" {
		r.fails("the plan's upload", "Dispatch answered the upload of %s's plan.md with no artifact id", issue.key)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: r.architectGrant(issue), Issue: issue.key, ArtifactID: created.Artifact.ID, Version: 1}, false)
	if status != http.StatusOK {
		r.fails("the plan's registration", "register_plan of %s's plan = %d %s, want 200", issue.key, status, body)
	}
	var registered json.RawMessage
	r.workflowOf(issue, &registered)
	r.writeEvidence("workflow-after-plan-"+issue.name+".json", registered)
	r.note("%s's architect gave version 1 of plan.md %s: task %s on %s as implementer and task %s on %s as tester",
		issue.key, created.Artifact.ID, stepModelsTask, r.implementerModel(issue), stepModelsCheckTask, stepModelsClaudeModel)
}

func (r *stepModelsLive) implementerModel(issue *stepModelsIssue) string {
	return standinModel("smimplementer" + strings.ToLower(issue.name))
}

func stepModelsPlanModels() []string {
	models := []string{stepModelsClaudeModel}
	for _, name := range []string{"A", "B"} {
		models = append(models, standinModel("smimplementer"+strings.ToLower(name)))
	}
	return models
}

func (r *stepModelsLive) planText(issue *stepModelsIssue) string {
	return fmt.Sprintf(":::plan_task{#%s role=\"implementer\" agent=\"implementer\" model=%q merges=\"false\"}\nImplement the change %s asks for.\n:::\n\n"+
		":::plan_task{#%s role=\"tester\" agent=\"tester\" model=%q needs=%q attests=%q}\nCheck the implementation. If the check fails, name the implementation as the failed task.\n:::\n",
		stepModelsTask, r.implementerModel(issue), issue.key, stepModelsCheckTask, stepModelsClaudeModel, r.blockOf(issue, stepModelsTask), r.blockOf(issue, stepModelsTask))
}

func (r *stepModelsLive) blockOf(issue *stepModelsIssue, task string) string {
	return "dispatch://" + issue.key + "/artifact/plan-md#b-" + task
}

func (r *stepModelsLive) openGate(issue *stepModelsIssue) {
	r.t.Helper()
	r.dispatch.user(http.MethodPost, "/api/v1/artifacts/"+issue.spec+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: r.architectGrant(issue), Issue: issue.key, ArtifactID: issue.spec, Version: 1}, false)
	if status != http.StatusOK {
		r.fails("the gate's registration", "register_gate of %s = %d %s, want 200", issue.key, status, body)
	}
	launched := testwait.Holds(stepModelsWait, 100*time.Millisecond, func() bool {
		return len(r.rt.LaunchesOf(issue.implementer)) > 0 || len(r.rt.LaunchesOf(issue.tester)) > 0
	})
	if !launched {
		var claims []string
		for _, spec := range r.rt.Launches() {
			if spec.Issue == issue.key {
				claims = append(claims, fmt.Sprintf("%s (role %s)", spec.Claim, spec.Role))
			}
		}
		r.fails("the first step", "%s's gate opened, and within %s neither %s nor %s launched; the daemon launched %v",
			issue.key, stepModelsWait, issue.implementer, issue.tester, claims)
	}
	if launched := r.rt.LaunchesOf(issue.tester); len(launched) > 0 {
		r.fails("the first step", "%s's gate opened and its tester launched first, want task %s's implementer, the plan's first task", issue.key, stepModelsTask)
	}
	r.note("%s's gate opened: the daemon launched task %s's implementer first, and %s stands in %s",
		issue.key, stepModelsTask, issue.key, r.d.state().Issues[issue.key].Phase)
}

func (r *stepModelsLive) driveTurns() {
	deadline := time.NewTimer(stepModelsChainBound)
	defer deadline.Stop()
	stall := time.NewTimer(stepModelsStall)
	defer stall.Stop()
	stopped := map[string]bool{}
	ended := func(why string) {
		var where []string
		for _, issue := range r.issues {
			where = append(where, r.panes[issue.implementer].where(), r.panes[issue.tester].where())
		}
		r.fails("the chain's turns", "the chain's turns stopped %d of %d issues' tasks: %s; the stand-ins: %s",
			len(stopped), len(r.issues), why, strings.Join(where, "; "))
	}
	for len(stopped) < len(r.issues) {
		r.reportWatches(false)
		select {
		case event := <-r.events:
			stall.Reset(stepModelsStall)
			issue := r.issueOf(event.token)
			if event.live != nil {
				r.observe(issue, event.token, "live before the step's first response")
				close(event.live)
				continue
			}
			if event.report != nil {
				r.settleIssue(issue, event.token)
				event.report <- r.stepReport(issue, event)
				continue
			}
			r.stopTask(issue, event)
			stopped[issue.name] = true
		case <-stall.C:
			ended(fmt.Sprintf("no stand-in told the driver anything for %s", stepModelsStall))
		case <-deadline.C:
			ended(fmt.Sprintf("the chain's bound of %s ran out", stepModelsChainBound))
		}
	}
}

type stepModelsObservation struct {
	Kind       string    `json:"kind"`
	Issue      string    `json:"issue"`
	Task       string    `json:"task"`
	Claim      string    `json:"claim"`
	Session    string    `json:"session,omitempty"`
	Launch     uint64    `json:"launch,omitempty"`
	Attempt    string    `json:"attempt,omitempty"`
	Ordinal    int       `json:"ordinal,omitempty"`
	Ended      bool      `json:"ended,omitempty"`
	Retired    bool      `json:"retired,omitempty"`
	AskedAt    time.Time `json:"askedAt"`
	AnsweredAt time.Time `json:"answeredAt"`
	Status     int       `json:"status,omitempty"`
	Why        string    `json:"why,omitempty"`
}

type stepModelsSession struct {
	Session, File string
}

func (r *stepModelsLive) workflowOf(issue *stepModelsIssue, into any) {
	r.t.Helper()
	request, err := http.NewRequest(http.MethodGet, r.dispatch.base+"/api/v2/issues/"+issue.key+"/workflow", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	status, answer := r.dispatch.do(request)
	if status != http.StatusOK {
		r.t.Fatalf("Dispatch GET the workflow of %s = %d %s, want 200", issue.key, status, answer)
	}
	if err := json.Unmarshal(answer, into); err != nil {
		r.t.Fatalf("decode the workflow of %s: %v", issue.key, err)
	}
}

func (r *stepModelsLive) keepSession(token claim.Token, held api.OperatorClaim) {
	if held.Session == "" || held.SessionFile == "" {
		return
	}
	kept := r.sessions[token]
	if slices.ContainsFunc(kept, func(seen stepModelsSession) bool { return seen.Session == held.Session }) {
		return
	}
	r.sessions[token] = append(kept, stepModelsSession{Session: held.Session, File: held.SessionFile})
}

func (r *stepModelsLive) observe(issue *stepModelsIssue, token claim.Token, why string) string {
	r.t.Helper()
	seen, state := r.observation(issue, token, why)
	r.observations = append(r.observations, seen)
	return state
}

func (r *stepModelsLive) observation(issue *stepModelsIssue, token claim.Token, why string) (stepModelsObservation, string) {
	r.t.Helper()
	return r.observationOf(issue, token, why, "")
}

func (r *stepModelsLive) observationOf(issue *stepModelsIssue, token claim.Token, why, attemptID string) (stepModelsObservation, string) {
	r.t.Helper()
	role := claim.RoleImplementer
	task := stepModelsTask
	if token == issue.tester {
		role, task = claim.RoleTester, stepModelsCheckTask
	}
	asked := time.Now().UTC()
	var snapshot struct {
		Attempts []struct {
			ID         string `json:"id"`
			Task       string `json:"task"`
			Current    bool   `json:"current"`
			Definition struct {
				Role string `json:"role"`
			} `json:"definition"`
			Launches []struct {
				Number  uint64     `json:"number"`
				Session string     `json:"session"`
				EndedAt *time.Time `json:"ended_at"`
				Retired bool       `json:"retired"`
			} `json:"launches"`
		} `json:"attempts"`
	}
	r.workflowOf(issue, &snapshot)
	answered := time.Now().UTC()
	seen := stepModelsObservation{Kind: "launch", Issue: issue.key, Task: task, Claim: string(token), AskedAt: asked, AnsweredAt: answered, Why: why}
	state := "none"
	ordinal := 0
	for _, attempt := range snapshot.Attempts {
		if attempt.Task != task || len(attempt.Launches) == 0 {
			continue
		}
		ordinal++
		if attempt.Definition.Role != string(role) || (attemptID == "" && !attempt.Current) || (attemptID != "" && attempt.ID != attemptID) {
			continue
		}
		launch := attempt.Launches[len(attempt.Launches)-1]
		seen.Attempt, seen.Ordinal, seen.Launch, seen.Session = attempt.ID, ordinal, launch.Number, launch.Session
		seen.Ended, seen.Retired = launch.EndedAt != nil, launch.Retired
		state = stepModelsLaunchState(seen)
	}
	seen.Why = why + ": " + state
	return seen, state
}

func stepModelsLaunchState(seen stepModelsObservation) string {
	switch {
	case seen.Retired && seen.Ended:
		return "retired"
	case seen.Retired:
		return "retired, not ended"
	case seen.Ended:
		return "ended"
	}
	return "live"
}

func (r *stepModelsLive) settleIssue(issue *stepModelsIssue, token claim.Token) {
	r.t.Helper()
	other := issue.implementer
	if token == issue.implementer {
		other = issue.tester
	}
	pane := r.panes[other]
	ctx, cancel := context.WithTimeout(context.Background(), stepModelsWait)
	defer cancel()
	if !r.panes[token].awaitQuiet(ctx, pane) {
		r.fails("the completion's hold", "timed out after %s waiting for %s's stand-in to settle before %s's step completes: %s",
			stepModelsWait, other, token, pane.where())
	}
}

func (r *stepModelsLive) stepReport(issue *stepModelsIssue, event stepModelsEvent) string {
	r.t.Helper()
	held := r.claim(event.token)
	r.seen[event.token] = held
	word := "implement"
	if event.token == issue.tester {
		word = "test"
	}
	r.keepSession(event.token, held)
	r.note("%s's step %d calls handoff_complete next, as session %s, with a %s report naming head %s",
		event.token, event.step+1, held.Session, word, issue.head)
	return string(headBody(issue.key, word, issue.head))
}

func (r *stepModelsLive) stopTask(issue *stepModelsIssue, event stepModelsEvent) {
	r.t.Helper()
	pane := r.panes[event.token]
	var state string
	settled := testwait.Holds(stepModelsWait, 50*time.Millisecond, func() bool {
		held := r.claim(event.token)
		r.seen[event.token] = held
		state = held.State
		idle := claimHeldIn(held, supervise.StateIdle, nil) || claimHeldIn(held, supervise.StateReady, nil)
		return idle && pane.settled()
	})
	if !settled {
		r.fails("the stop of the task", "timed out after %s waiting for %s to sit idle with its stand-in settled: the claim is %s, and %s",
			stepModelsWait, event.token, state, pane.where())
	}
	r.keepSession(event.token, r.seen[event.token])
	if state := r.observe(issue, event.token, "live after the step's last response"); state != "live" {
		r.fails("the stop of the task", "before the stop, the launch of %s's current %s attempt stands %s, want live", issue.key, event.token, state)
	}
	before := r.observations[len(r.observations)-1]
	task := stepModelsTask
	if event.token == issue.tester {
		task = stepModelsCheckTask
	}
	var launches stepModelsTaskLaunches
	r.workflowOf(issue, &launches)
	stopping, binding, outside, why := stepModelsStopNamed(issue.key, before, launches)
	if why != "" {
		r.fails("the stop of the task", "%s", why)
	}
	clock := time.Now()
	asked := clock.UTC()
	status, body := r.moveToBacklog(issue)
	answered := time.Now().UTC()
	r.observations = append(r.observations, stepModelsObservation{
		Kind: "stop", Issue: issue.key, Task: task, Claim: string(event.token), AskedAt: asked, AnsweredAt: answered, Status: status,
	})
	if status != http.StatusOK {
		r.fails("the stop of the task", "the person's move of %s to Backlog = %d %s, want 200", issue.key, status, body)
	}
	r.note("%s's step %d ended its turn, and the claim sat idle with its stand-in settled: a person moved %s to Backlog, which stops its task %s",
		event.token, event.step+1, issue.key, task)
	r.stops = append(r.stops, stepModelsStop{issue: issue, token: event.token, task: task, attempt: before.Attempt, launch: before.Launch,
		session: before.Session, binding: binding, outside: outside, launches: launches.keys(task), asked: asked, clock: clock})
	r.watchStop(r.stops[len(r.stops)-1])
	needs := "same-issue work, so the stop needs its matched end and its stopped record"
	if outside {
		needs = "outside work, so the stop needs its matched end, its scope end and its stopped record"
	}
	r.note("the stop names launch %d of attempt %s, bound to session %s (binding %q); its team issue is %q: %s",
		before.Launch, before.Attempt, before.Session, binding, stopping.TeamIssue, needs)
}

func (r *stepModelsLive) moveToBacklog(issue *stepModelsIssue) (int, []byte) {
	r.t.Helper()
	request, err := http.NewRequest(http.MethodPatch, r.dispatch.base+"/api/v1/issues/"+issue.key, strings.NewReader(`{"status":"backlog"}`))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	return r.dispatch.do(request)
}

func stepModelsStopNamed(key string, before stepModelsObservation, launches stepModelsTaskLaunches) (stepModelsTaskAttempt, string, bool, string) {
	stopping, found := launches.attempt(before.Attempt)
	if !found || len(stopping.Launches) == 0 || stopping.Launches[len(stopping.Launches)-1].Number != before.Launch ||
		stopping.Launches[len(stopping.Launches)-1].Session != before.Session {
		return stopping, "", false, fmt.Sprintf("before the stop, %s's workflow does not hold launch %d of attempt %s bound to session %s as its read just did", key, before.Launch, before.Attempt, before.Session)
	}
	binding := stopping.Launches[len(stopping.Launches)-1].BindingID
	outside := stopping.TeamIssue != "" && stopping.TeamIssue != key
	if outside && binding == "" {
		return stopping, "", true, fmt.Sprintf("before the stop, launch %d of %s's attempt %s does outside work for %s but Dispatch serves no binding for it", before.Launch, key, before.Attempt, stopping.TeamIssue)
	}
	return stopping, binding, outside, ""
}

type stepModelsStop struct {
	issue         *stepModelsIssue
	token         claim.Token
	task, attempt string
	launch        uint64
	session       string
	binding       string
	outside       bool
	launches      []stepModelsLaunchKey
	asked         time.Time
	clock         time.Time
}

type stepModelsLaunchKey struct {
	attempt string
	number  uint64
}

// stepModelsStopOrder names the checks that a stopped launch is retired or recorded stopped only
// after its matched end, and outside work only after its scope end too.
const stepModelsStopOrder = "the stopped launch's end order"

type stepModelsStopWatch struct {
	done    chan struct{}
	reads   []stepModelsObservation
	notes   []string
	state   string
	last    time.Duration
	counted bool
	failed  string
	why     string
}

func (r *stepModelsLive) watchStop(stop stepModelsStop) {
	watch := &stepModelsStopWatch{done: make(chan struct{})}
	if r.watches == nil {
		r.watches = map[string]*stepModelsStopWatch{}
	}
	r.watches[stop.issue.name] = watch
	r.watching = true
	deadline := stop.clock.Add(stepModelsWait)
	go func() {
		defer close(watch.done)
		for {
			asked := time.Now()
			if stepModelsPastBound(stop.clock, stepModelsWait, asked) {
				return
			}
			read, cancel := context.WithDeadline(context.Background(), deadline)
			var snapshot stepModelsTaskLaunches
			err := r.readWorkflow(read, stop.issue, &snapshot)
			answered := time.Now()
			cancel()
			if stepModelsPastBound(stop.clock, stepModelsWait, answered) {
				return
			}
			if err != nil {
				watch.failed, watch.why = "the stopped launch's read", err.Error()
				return
			}
			watch.last, watch.counted = asked.Sub(stop.clock), true
			seen, state, assertion, why := stepModelsStoppedLaunch(stop, snapshot)
			seen.Claim, seen.AskedAt, seen.AnsweredAt = string(stop.token), asked.UTC(), answered.UTC()
			if assertion != "" {
				watch.failed, watch.why = assertion, why
				return
			}
			if state != watch.state {
				watch.notes = append(watch.notes, stepModelsStopNote(stop, state, answered.Sub(stop.clock)))
			}
			watch.state = state
			if seen.Ended || seen.Retired {
				watch.reads = append(watch.reads, seen)
			}
			if stepModelsStopRecorded(state) {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}()
}

func stepModelsPastBound(clock time.Time, bound time.Duration, at time.Time) bool {
	return !at.Before(clock.Add(bound))
}

func stepModelsStopRecorded(state string) bool {
	return state == "stopped" || state == "retired"
}

func (r *stepModelsLive) watchFailure(wait bool) *stepModelsStopWatch {
	var chosen *stepModelsStopWatch
	for _, stop := range r.stops {
		watch := r.watches[stop.issue.name]
		if watch == nil {
			continue
		}
		if wait {
			<-watch.done
		} else {
			select {
			case <-watch.done:
			default:
				continue
			}
		}
		if watch.failed == "" {
			continue
		}
		if chosen == nil || (chosen.failed != stepModelsStopOrder && watch.failed == stepModelsStopOrder) {
			chosen = watch
		}
	}
	return chosen
}

func (r *stepModelsLive) reportWatches(wait bool) {
	r.t.Helper()
	if r.watchFailure(wait) == nil {
		return
	}
	r.watching = false
	chosen := r.joinWatches()
	r.fails(chosen.failed, "%s", chosen.why)
}

func (r *stepModelsLive) joinWatches() *stepModelsStopWatch {
	r.t.Helper()
	chosen := r.watchFailure(true)
	for _, stop := range r.stops {
		if watch := r.watches[stop.issue.name]; watch != nil && watch != chosen && watch.failed != "" {
			r.t.Logf("another stop watcher also failed at %s: %s", watch.failed, watch.why)
		}
	}
	return chosen
}

func stepModelsStopNote(stop stepModelsStop, state string, since time.Duration) string {
	switch state {
	case "retired":
		return fmt.Sprintf("Dispatch retired the launch of %s's stopped task %s %s after the stop", stop.issue.key, stop.task, since.Round(time.Second))
	case "stopped":
		return fmt.Sprintf("Dispatch recorded the launch of %s's stopped task %s stopped %s after the stop", stop.issue.key, stop.task, since.Round(time.Second))
	}
	return fmt.Sprintf("the launch of %s's stopped task %s stands %s %s after the stop", stop.issue.key, stop.task, state, since.Round(time.Second))
}

func (r *stepModelsLive) readWorkflow(ctx context.Context, issue *stepModelsIssue, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.dispatch.base+"/api/v2/issues/"+issue.key+"/workflow", nil)
	if err != nil {
		return err
	}
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	response, err := r.dispatch.client.Do(request)
	if err != nil {
		return fmt.Errorf("Dispatch GET the workflow of %s: %w", issue.key, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("read Dispatch's answer for the workflow of %s: %w", issue.key, err)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Dispatch GET the workflow of %s = %d %s, want 200", issue.key, response.StatusCode, answer)
	}
	return json.Unmarshal(answer, into)
}

const stepModelsLocalStopBound = 10 * time.Second

func (r *stepModelsLive) awaitStopRecordedLocally() {
	r.t.Helper()
	var deadline time.Time
	for _, stop := range r.stops {
		if at := stop.clock.Add(stepModelsLocalStopBound); at.After(deadline) {
			deadline = at
		}
	}
	ended := map[string]time.Time{}
	testwait.Holds(time.Until(deadline), 50*time.Millisecond, func() bool {
		r.reportWatches(false)
		for _, stop := range r.stops {
			if _, seen := ended[stop.issue.name]; seen {
				continue
			}
			at, recorded := r.localStopEnd(stop)
			answered := time.Now()
			if recorded && !stepModelsPastBound(stop.clock, stepModelsLocalStopBound, answered) {
				ended[stop.issue.name] = at
			}
		}
		return len(ended) == len(r.stops)
	})
	for _, stop := range r.stops {
		at, recorded := ended[stop.issue.name]
		if !recorded {
			r.fails("the stop's local end", "within %s of the stop request at %s, no read of the daemon's own store answered with an end of launch %d of %s's attempt %s bound to session %s",
				stepModelsLocalStopBound, stop.asked.Format(time.RFC3339Nano), stop.launch, stop.issue.key, stop.attempt, stop.session)
		}
		if at.Before(stop.asked) || at.After(stop.asked.Add(stepModelsLocalStopBound)) {
			r.fails("the stop's local end", "the daemon's own store records the end of launch %d of %s's attempt %s at %s; want an end within %s after the stop request at %s",
				stop.launch, stop.issue.key, stop.attempt, at.UTC().Format(time.RFC3339Nano), stepModelsLocalStopBound, stop.asked.Format(time.RFC3339Nano))
		}
		r.note("the daemon's own store records the end of launch %d of %s's stopped attempt %s %s after the stop request; no outbox sweep stands between the stop and that record",
			stop.launch, stop.issue.key, stop.attempt, at.Sub(stop.asked).Round(time.Millisecond))
	}
}

func (r *stepModelsLive) localStopEnd(stop stepModelsStop) (time.Time, bool) {
	r.t.Helper()
	var ended *time.Time
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select execution_ended_at from task_agent_launches
			where issue = $1 and attempt = $2::uuid and launch = $3 and session = $4`,
			stop.issue.key, stop.attempt, int64(stop.launch), stop.session).Scan(&ended)
	}); err != nil {
		r.fails("the stop's local end", "read the daemon's own record of launch %d of %s's attempt %s bound to session %s: %v",
			stop.launch, stop.issue.key, stop.attempt, stop.session, err)
	}
	if ended == nil {
		return time.Time{}, false
	}
	return *ended, true
}

func (r *stepModelsLive) awaitStopEnded() {
	r.t.Helper()
	if r.watchFailure(true) == nil {
		for _, stop := range r.stops {
			for _, note := range r.watches[stop.issue.name].notes {
				r.note("%s", note)
			}
		}
	}
	r.reportWatches(true)
	r.watching = false
	left := map[string]string{}
	for _, stop := range r.stops {
		watch := r.watches[stop.issue.name]
		left[stop.issue.name] = watch.state
		switch {
		case !watch.counted:
			r.note("no read of the launch of %s's stopped task %s answered inside the bound of %s, so none was counted",
				stop.issue.key, stop.task, stepModelsWait)
		case !stepModelsStopRecorded(watch.state):
			r.note("the last counted read of the launch of %s's stopped task %s started %s after the stop request, inside the bound of %s",
				stop.issue.key, stop.task, watch.last.Round(time.Millisecond), stepModelsWait)
		}
		r.observations = append(r.observations, stepModelsStopReads(watch.reads)...)
		var snapshot json.RawMessage
		if err := r.readWorkflow(context.Background(), stop.issue, &snapshot); err != nil {
			r.note("the workflow of %s after the stop is not kept as evidence: %v", stop.issue.key, err)
			continue
		}
		r.writeEvidence("workflow-after-stop-"+stop.issue.name+".json", snapshot)
	}
	if slices.ContainsFunc(r.stops, func(stop stepModelsStop) bool { return !stepModelsStopRecorded(left[stop.issue.name]) }) {
		r.fails("the stopped launch's record", "within %s of each stop request, the launches the stops named stand %v; want each ended after its stop request with its record stopped, and an outside launch's scope ended too; the workflows are in workflow-after-stop-A.json and workflow-after-stop-B.json",
			stepModelsWait, left)
	}
}

func stepModelsStopHolds(stop stepModelsStop, snapshot stepModelsTaskLaunches) (*stepModelsTaskAttempt, int, string) {
	var held *stepModelsTaskAttempt
	ordinal := 0
	for i, attempt := range snapshot.Attempts {
		if attempt.Task != stop.task || len(attempt.Launches) == 0 {
			continue
		}
		ordinal++
		if attempt.ID == stop.attempt {
			held = &snapshot.Attempts[i]
			break
		}
	}
	if held == nil {
		return nil, 0, fmt.Sprintf("%s's workflow holds no launch of the stopped attempt %s", stop.issue.key, stop.attempt)
	}
	if len(held.Launches) != 1 || held.Launches[0].Number != stop.launch || held.Launches[0].Session != stop.session ||
		held.Launches[0].BindingID != stop.binding {
		return held, ordinal, fmt.Sprintf("the stopped attempt %s of %s holds %s; want only launch %d bound to session %s (binding %q), the launch the stop named",
			stop.attempt, stop.issue.key, stepModelsLaunchList(held.Launches), stop.launch, stop.session, stop.binding)
	}
	return held, ordinal, ""
}

func stepModelsStoppedLaunch(stop stepModelsStop, snapshot stepModelsTaskLaunches) (stepModelsObservation, string, string, string) {
	seen := stepModelsObservation{Kind: "launch", Issue: stop.issue.key, Task: stop.task}
	held, ordinal, lost := stepModelsStopHolds(stop, snapshot)
	seen.Ordinal = ordinal
	if lost != "" {
		return seen, "", "the stopped launch's identity", "after the stop, " + lost
	}
	launch := held.Launches[0]
	if launch.EndedAt != nil && launch.EndedAt.Before(stop.asked) {
		return seen, "", "the stopped launch's end", fmt.Sprintf("launch %d of the stopped attempt %s of %s ended at %s, before the stop request at %s, so that end is not the stop's",
			launch.Number, stop.attempt, stop.issue.key, launch.EndedAt.UTC().Format(time.RFC3339Nano), stop.asked.Format(time.RFC3339Nano))
	}
	if launch.Retired && launch.EndedAt == nil {
		return seen, "", stepModelsStopOrder, fmt.Sprintf("Dispatch shows launch %d of the stopped attempt %s of %s retired with no recorded end; a stopped launch is retired only with its matched end",
			launch.Number, stop.attempt, stop.issue.key)
	}
	if launch.Retired && stop.outside && launch.ScopeEndedAt == nil {
		return seen, "", stepModelsStopOrder, fmt.Sprintf("Dispatch shows launch %d of the stopped attempt %s of %s, outside work, retired with no scope end; outside work is retired only with its scope end",
			launch.Number, stop.attempt, stop.issue.key)
	}
	recorded := held.Step != nil && held.Step.Result == "stopped"
	if recorded && launch.EndedAt == nil {
		return seen, "", stepModelsStopOrder, fmt.Sprintf("Dispatch shows the record of the stopped attempt %s of %s stopped while its launch %d has no recorded end; a stopped record needs its launch's matched end",
			stop.attempt, stop.issue.key, launch.Number)
	}
	if recorded && stop.outside && launch.ScopeEndedAt == nil {
		return seen, "", stepModelsStopOrder, fmt.Sprintf("Dispatch shows the record of the stopped attempt %s of %s, outside work, stopped with no scope end; outside work is recorded stopped only with its scope end",
			stop.attempt, stop.issue.key)
	}
	seen.Attempt, seen.Launch, seen.Session = held.ID, launch.Number, launch.Session
	seen.Ended, seen.Retired = launch.EndedAt != nil, launch.Retired
	state := stepModelsLaunchState(seen)
	if state == "ended" && recorded {
		state = "stopped"
	}
	seen.Why = "after the stop: " + state
	return seen, state, "", ""
}

func TestStepModelsStopJudgesSyntheticOutsideWork(t *testing.T) {
	asked := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ended, early := asked.Add(time.Second), asked.Add(-time.Second)
	issue := &stepModelsIssue{key: "SRC-1"}
	workflow := func(team string, launches ...stepModelsLaunchRead) stepModelsTaskLaunches {
		return stepModelsTaskLaunches{Attempts: []stepModelsTaskAttempt{{ID: "attempt-1", Task: stepModelsTask, TeamIssue: team, Launches: launches}}}
	}
	before := stepModelsObservation{Attempt: "attempt-1", Launch: 1, Session: "session-1"}
	live := stepModelsLaunchRead{Number: 1, Session: "session-1", BindingID: "binding-1"}
	stopping, binding, outside, why := stepModelsStopNamed(issue.key, before, workflow("TEAM-7", live))
	if why != "" || !outside || binding != "binding-1" || stopping.TeamIssue != "TEAM-7" {
		t.Errorf("the stop's read of a synthetic outside launch bound to binding-1 = team issue %q, binding %q, outside %t, refusal %q; want TEAM-7, binding-1, outside, no refusal",
			stopping.TeamIssue, binding, outside, why)
	}
	unbound := live
	unbound.BindingID = ""
	if _, _, _, why := stepModelsStopNamed(issue.key, before, workflow("TEAM-7", unbound)); why == "" {
		t.Error("the stop's read accepted a synthetic outside launch that Dispatch serves no binding for")
	}
	if _, binding, outside, why := stepModelsStopNamed(issue.key, before, workflow("", unbound)); why != "" || outside || binding != "" {
		t.Errorf("the stop's read of a synthetic same-issue launch = binding %q, outside %t, refusal %q; want no binding, not outside, no refusal", binding, outside, why)
	}
	if _, binding, outside, why := stepModelsStopNamed(issue.key, before, workflow(issue.key, unbound)); why != "" || outside || binding != "" {
		t.Errorf("the stop's read of a synthetic launch whose team issue is its own source issue = binding %q, outside %t, refusal %q; want no binding, not outside, no refusal", binding, outside, why)
	}
	away := stepModelsStop{issue: issue, task: stepModelsTask, attempt: "attempt-1", launch: 1, session: "session-1", binding: "binding-1", outside: true, asked: asked}
	home := away
	home.binding, home.outside = "", false
	stopped := func(stop stepModelsStop, change func(*stepModelsLaunchRead)) stepModelsLaunchRead {
		launch := stepModelsLaunchRead{Number: 1, Session: "session-1", BindingID: stop.binding, EndedAt: &ended, Retired: true}
		if stop.outside {
			launch.ScopeEndedAt = &ended
		}
		change(&launch)
		return launch
	}
	keep := func(*stepModelsLaunchRead) {}
	later := stepModelsLaunchRead{Number: 2, Session: "session-2", BindingID: "binding-2", EndedAt: &ended, ScopeEndedAt: &ended, Retired: true}
	unretired := func(l *stepModelsLaunchRead) { l.Retired = false }
	recorded, unrecorded := &stepModelsRecordRead{Result: "stopped"}, &stepModelsRecordRead{}
	for _, c := range []struct {
		name, team       string
		record           *stepModelsRecordRead
		stop             stepModelsStop
		launches         []stepModelsLaunchRead
		state, assertion string
	}{
		{name: "synthetic: the outside launch ended, scope ended and retired", team: "TEAM-7", stop: away,
			launches: []stepModelsLaunchRead{stopped(away, keep)}, state: "retired"},
		{name: "synthetic: the outside launch retired with no scope end", team: "TEAM-7", stop: away,
			launches: []stepModelsLaunchRead{stopped(away, func(l *stepModelsLaunchRead) { l.ScopeEndedAt = nil })}, assertion: stepModelsStopOrder},
		{name: "synthetic: the outside launch ended, not retired", team: "TEAM-7", stop: away,
			launches: []stepModelsLaunchRead{stopped(away, unretired)}, state: "ended"},
		{name: "synthetic: the outside launch retired, not ended", team: "TEAM-7", stop: away,
			launches: []stepModelsLaunchRead{stopped(away, func(l *stepModelsLaunchRead) { l.EndedAt = nil })}, assertion: stepModelsStopOrder},
		{name: "synthetic: the same-issue launch retired, not ended", stop: home,
			launches: []stepModelsLaunchRead{stopped(home, func(l *stepModelsLaunchRead) { l.EndedAt = nil })}, assertion: stepModelsStopOrder},
		{name: "synthetic: the same-issue launch ended, not yet retired", stop: home,
			launches: []stepModelsLaunchRead{stopped(home, unretired)}, state: "ended"},
		{name: "synthetic: the same-issue launch ended, not retired, its record stopped", stop: home, record: recorded,
			launches: []stepModelsLaunchRead{stopped(home, unretired)}, state: "stopped"},
		{name: "synthetic: the outside launch ended and scope ended, not retired, its record stopped", team: "TEAM-7", stop: away, record: recorded,
			launches: []stepModelsLaunchRead{stopped(away, unretired)}, state: "stopped"},
		{name: "synthetic: the same-issue launch ended, not retired, its record not yet stopped", stop: home, record: unrecorded,
			launches: []stepModelsLaunchRead{stopped(home, unretired)}, state: "ended"},
		{name: "synthetic: the same-issue record stopped while its launch has no end", stop: home, record: recorded,
			launches: []stepModelsLaunchRead{stopped(home, func(l *stepModelsLaunchRead) { l.Retired, l.EndedAt = false, nil })}, assertion: stepModelsStopOrder},
		{name: "synthetic: the outside record stopped with no scope end", team: "TEAM-7", stop: away, record: recorded,
			launches: []stepModelsLaunchRead{stopped(away, func(l *stepModelsLaunchRead) { l.Retired, l.ScopeEndedAt = false, nil })}, assertion: stepModelsStopOrder},
		{name: "synthetic: the same-issue record stopped with an end before the stop request", stop: home, record: recorded,
			launches: []stepModelsLaunchRead{stopped(home, func(l *stepModelsLaunchRead) { l.Retired, l.EndedAt = false, &early })}, assertion: "the stopped launch's end"},
		{name: "synthetic: the stopped attempt's one launch under another number", stop: home,
			launches: []stepModelsLaunchRead{stopped(home, func(l *stepModelsLaunchRead) { l.Number = 2 })}, assertion: "the stopped launch's identity"},
		{name: "synthetic: the stopped attempt's one launch under another session", stop: home,
			launches: []stepModelsLaunchRead{stopped(home, func(l *stepModelsLaunchRead) { l.Session = "session-2" })}, assertion: "the stopped launch's identity"},
		{name: "synthetic: the stopped attempt with its launch gone", stop: home, launches: nil, assertion: "the stopped launch's identity"},
		{name: "synthetic: the outside launch under another binding", team: "TEAM-7", stop: away,
			launches: []stepModelsLaunchRead{stopped(away, func(l *stepModelsLaunchRead) { l.BindingID = "binding-2" })}, assertion: "the stopped launch's identity"},
		{name: "synthetic: the outside launch with its binding no longer served", team: "TEAM-7", stop: away,
			launches: []stepModelsLaunchRead{stopped(away, func(l *stepModelsLaunchRead) { l.BindingID = "" })}, assertion: "the stopped launch's identity"},
		{name: "synthetic: a later launch on the stopped attempt", team: "TEAM-7", stop: away,
			launches: []stepModelsLaunchRead{stopped(away, keep), later}, assertion: "the stopped launch's identity"},
		{name: "synthetic: an outside end before the stop request", team: "TEAM-7", stop: away,
			launches: []stepModelsLaunchRead{stopped(away, func(l *stepModelsLaunchRead) { l.EndedAt = &early })}, assertion: "the stopped launch's end"},
		{name: "synthetic: the same-issue launch ended and retired, with no scope end", stop: home,
			launches: []stepModelsLaunchRead{stopped(home, keep)}, state: "retired"},
		{name: "synthetic: the same-issue launch with a binding it did not have at the stop", stop: home,
			launches: []stepModelsLaunchRead{stopped(home, func(l *stepModelsLaunchRead) { l.BindingID = "binding-2" })}, assertion: "the stopped launch's identity"},
	} {
		snapshot := workflow(c.team, c.launches...)
		snapshot.Attempts[0].Step = c.record
		_, state, assertion, why := stepModelsStoppedLaunch(c.stop, snapshot)
		if state != c.state || assertion != c.assertion {
			t.Errorf("%s: state %q, refused at %q (%s); want state %q, refused at %q", c.name, state, assertion, why, c.state, c.assertion)
		}
	}
	read := func(ended, retired bool, at int) stepModelsObservation {
		return stepModelsObservation{Kind: "launch", Ended: ended, Retired: retired, AskedAt: asked.Add(time.Duration(at) * time.Second)}
	}
	for _, c := range []struct {
		name   string
		polled []stepModelsObservation
		kept   []int
	}{
		{name: "synthetic: reads that show only the end keep the first", polled: []stepModelsObservation{read(true, false, 1), read(true, false, 2)}, kept: []int{0}},
		{name: "synthetic: a retirement after the end keeps both", polled: []stepModelsObservation{read(true, false, 1), read(true, true, 2)}, kept: []int{0, 1}},
		{name: "synthetic: a retirement with no end before the end keeps both, in order", polled: []stepModelsObservation{read(false, true, 1), read(true, false, 2), read(true, false, 3)}, kept: []int{0, 1}},
		{name: "synthetic: no read after the stop keeps none", polled: nil, kept: nil},
	} {
		var want []stepModelsObservation
		for _, i := range c.kept {
			want = append(want, c.polled[i])
		}
		if kept := stepModelsStopReads(c.polled); !slices.Equal(kept, want) {
			t.Errorf("%s: kept %+v, want %+v", c.name, kept, want)
		}
	}
}

func TestStepModelsStopBoundCountsElapsedTime(t *testing.T) {
	asked := time.Now()
	for _, c := range []struct {
		name  string
		bound time.Duration
		at    time.Time
		past  bool
	}{
		{name: "an answer 30.3s after the stop request", bound: stepModelsWait, at: asked.Add(30300 * time.Millisecond), past: true},
		{name: "an answer at the bound", bound: stepModelsWait, at: asked.Add(stepModelsWait), past: true},
		{name: "an answer 1ms inside the bound", bound: stepModelsWait, at: asked.Add(stepModelsWait - time.Millisecond), past: false},
		{name: "an answer at the stop request", bound: stepModelsWait, at: asked, past: false},
		{name: "a local end read 10.3s after the stop request", bound: stepModelsLocalStopBound, at: asked.Add(10300 * time.Millisecond), past: true},
		{name: "a local end read at its bound", bound: stepModelsLocalStopBound, at: asked.Add(stepModelsLocalStopBound), past: true},
		{name: "a local end read 1ms inside its bound", bound: stepModelsLocalStopBound, at: asked.Add(stepModelsLocalStopBound - time.Millisecond), past: false},
	} {
		if past := stepModelsPastBound(asked, c.bound, c.at); past != c.past {
			t.Errorf("%s: past the bound %t, want %t", c.name, past, c.past)
		}
	}
}

func stepModelsLaunchList(launches []stepModelsLaunchRead) string {
	if len(launches) == 0 {
		return "no launch"
	}
	var listed []string
	for _, launch := range launches {
		ended := "no end"
		if launch.EndedAt != nil {
			ended = "ended " + launch.EndedAt.UTC().Format(time.RFC3339Nano)
		}
		listed = append(listed, fmt.Sprintf("launch %d bound to session %s (binding %q, %s, retired %t)", launch.Number, launch.Session, launch.BindingID, ended, launch.Retired))
	}
	return strings.Join(listed, "; ")
}

// stepModelsStopReads keeps, in their order, the first read after a stop that shows the launch
// ended and every read that shows it retired: the comparator needs a read of the end, and checks
// each retirement against the stop and the end.
func stepModelsStopReads(polled []stepModelsObservation) []stepModelsObservation {
	var kept []stepModelsObservation
	endSeen := false
	for _, seen := range polled {
		first := seen.Ended && !endSeen
		endSeen = endSeen || seen.Ended
		if first || seen.Retired {
			kept = append(kept, seen)
		}
	}
	return kept
}

type stepModelsLaunchRead struct {
	Number       uint64     `json:"number"`
	Session      string     `json:"session"`
	BindingID    string     `json:"binding_id"`
	EndedAt      *time.Time `json:"ended_at"`
	ScopeEndedAt *time.Time `json:"scope_ended_at"`
	Retired      bool       `json:"retired"`
}

type stepModelsRecordRead struct {
	Result string `json:"result"`
}

type stepModelsTaskAttempt struct {
	ID        string                 `json:"id"`
	Task      string                 `json:"task"`
	TeamIssue string                 `json:"team_issue"`
	Launches  []stepModelsLaunchRead `json:"launches"`
	Step      *stepModelsRecordRead  `json:"step"`
}

type stepModelsTaskLaunches struct {
	Attempts []stepModelsTaskAttempt `json:"attempts"`
}

func (s stepModelsTaskLaunches) attempt(id string) (stepModelsTaskAttempt, bool) {
	for _, attempt := range s.Attempts {
		if attempt.ID == id {
			return attempt, true
		}
	}
	return stepModelsTaskAttempt{}, false
}

func (s stepModelsTaskLaunches) keys(task string) []stepModelsLaunchKey {
	var keys []stepModelsLaunchKey
	for _, attempt := range s.Attempts {
		if attempt.Task != task {
			continue
		}
		for _, launch := range attempt.Launches {
			keys = append(keys, stepModelsLaunchKey{attempt: attempt.ID, number: launch.Number})
		}
	}
	return keys
}

const stepModelsLaunchWindow = 2*stepModelsProbeInterval + 2*launchBackoffFirst

func (r *stepModelsLive) stopLeftNoLaunch() {
	r.t.Helper()
	began := time.Now()
	until := began.Add(stepModelsLaunchWindow)
	for {
		last := !time.Now().Before(until)
		for _, stop := range r.stops {
			var snapshot stepModelsTaskLaunches
			r.workflowOf(stop.issue, &snapshot)
			r.stopLaunchesHeld(stop, snapshot, fmt.Sprintf("over %s after the wait for the retirement (two probes and two launch backoffs), ", time.Since(began).Round(time.Second)), last)
		}
		if last {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (r *stepModelsLive) stopLaunchesHeld(stop stepModelsStop, snapshot stepModelsTaskLaunches, where string, note bool) {
	r.t.Helper()
	if _, _, lost := stepModelsStopHolds(stop, snapshot); lost != "" {
		r.fails("the stopped task's launches", "%safter the stop of %s's task %s, %s", where, stop.issue.key, stop.task, lost)
	}
	attempts := 0
	for _, attempt := range snapshot.Attempts {
		if attempt.Task == stop.task {
			attempts++
		}
	}
	want := r.steps[stop.issue.name][0]
	if stop.task == stepModelsCheckTask {
		want = r.steps[stop.issue.name][1]
	}
	held := snapshot.keys(stop.task)
	var added []string
	for _, key := range held {
		if !slices.Contains(stop.launches, key) {
			added = append(added, fmt.Sprintf("launch %d of attempt %s", key.number, key.attempt))
		}
	}
	if attempts != want || len(added) != 0 {
		r.fails("the stopped task's launches", "%safter the stop of %s's task %s, Dispatch holds %d attempts of it and %d launches, %d of them started since the stop (%s); want %d attempts and the %d launches the stop read, no launch after the stop",
			where, stop.issue.key, stop.task, attempts, len(held), len(added), strings.Join(added, "; "), want, len(stop.launches))
	}
	if note {
		r.note("%sthe stop of %s's task %s left %d attempts and the %d launches the stop read, launch %d of attempt %s among them: the stop started no launch",
			where, stop.issue.key, stop.task, attempts, len(held), stop.launch, stop.attempt)
	}
}

func (r *stepModelsLive) stopOf(issue *stepModelsIssue, token claim.Token) (stepModelsStop, bool) {
	for _, stop := range r.stops {
		if stop.issue == issue && stop.token == token {
			return stop, true
		}
	}
	return stepModelsStop{}, false
}

func (r *stepModelsLive) readSteps(issue *stepModelsIssue) {
	r.t.Helper()
	want := stepModelsRuns[issue.name]
	read := func() bool {
		out, code := r.personsShell().bun(nil, dispatchCLI(r.root), "steps", "--issue", issue.key)
		issue.printed = string(out.stdout)
		if code != 0 {
			issue.readErr = fmt.Errorf("exit %d: %s%s", code, out.stdout, out.stderr)
			return false
		}
		printed, err := parseSteps(issue.key, issue.printed)
		if err != nil {
			issue.readErr = err
			return false
		}
		issue.lines, issue.readErr = printed.lines, nil
		if len(printed.lines) != want {
			issue.readErr = fmt.Errorf("it holds %d records, want %d", len(printed.lines), want)
			return false
		}
		for _, line := range printed.lines {
			if line.ended == "running" {
				issue.readErr = fmt.Errorf("the record %q is still running", line.text)
				return false
			}
		}
		return true
	}
	if !testwait.Holds(stepModelsWait, 2*time.Second, read) {
		r.fails("the read of the records", "`dispatch steps --issue %s` did not hold its %d records, each ended, within %s: %v\n%s",
			issue.key, want, stepModelsWait, issue.readErr, issue.printed)
	}
	r.note("`dispatch steps --issue %s` as the person:\n%s", issue.key, indentOutput(strings.TrimSpace(issue.printed)))
}

func (r *stepModelsLive) keepEvidence() {
	var served []servedResponse
	for _, issue := range r.issues {
		served = append(served, r.panes[issue.implementer].servedList()...)
		served = append(served, r.panes[issue.tester].servedList()...)
	}
	r.writeEvidenceJSON("standin-served.json", served)
	for _, issue := range r.issues {
		r.writeEvidence("dispatch-steps-"+issue.name+".txt", []byte(issue.printed))
	}
	for _, listed := range r.d.claims() {
		if _, driven := r.panes[listed.Token]; driven && listed.SessionFile != "" {
			r.seen[listed.Token] = listed
			r.keepSession(listed.Token, listed)
		}
	}
	agents := map[string]stepModelsAgent{}
	for _, issue := range r.issues {
		for n, token := range []claim.Token{issue.implementer, issue.tester} {
			pane := r.panes[token]
			agentKey := []claim.Role{claim.RoleImplementer, claim.RoleTester}[n]
			kept := r.sessions[token]
			if len(kept) == 0 {
				r.t.Errorf("the run saw no session file of %s, so the evidence holds no transcript of it", token)
			}
			var transcripts, sessions []string
			for i, held := range kept {
				name := fmt.Sprintf("transcript-%s-%d.jsonl", token, i+1)
				if err := copyEvidenceFile(held.File, r.evidenceFileAt(name)); err != nil {
					r.t.Errorf("keep the transcript of %s's session %s: %v", token, held.Session, err)
				}
				transcripts, sessions = append(transcripts, name), append(sessions, held.Session)
			}
			var responseWindows [][2]time.Time
			for _, response := range pane.servedList() {
				if response.main() {
					responseWindows = append(responseWindows, [2]time.Time{response.StartedAt, response.EndedAt})
				}
			}
			first := ""
			if len(transcripts) > 0 {
				first = transcripts[0]
			}
			agents[string(token)] = stepModelsAgent{Harness: pane.harness, Transcript: first, Transcripts: transcripts,
				Sessions: sessions, SetModel: r.setModelOf(pane), ResponseWindows: responseWindows, Issue: issue.key, AgentKey: string(agentKey)}
		}
	}
	r.writeEvidenceJSON("agents.json", agents)
	r.writeEvidenceJSON("observations.json", r.observations)
}

type stepModelsAgent struct {
	Harness         runtime.Backend `json:"harness"`
	Transcript      string          `json:"transcript"`
	Transcripts     []string        `json:"transcripts,omitempty"`
	Sessions        []string        `json:"sessions,omitempty"`
	SetModel        string          `json:"setModel"`
	ResponseWindows [][2]time.Time  `json:"responseWindows,omitempty"`
	Issue           string          `json:"issue,omitempty"`
	AgentKey        string          `json:"agentKey,omitempty"`
}

func copyEvidenceFile(from, to string) error {
	body, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	return os.WriteFile(to, body, 0o600)
}

func (r *stepModelsLive) claudePaneRegisters() {
	for _, issue := range r.issues {
		held, ok := r.seen[issue.tester]
		if !ok {
			r.fails("the tester's registration", "%s's tester %s registered no session the chain saw: no step of it reached its completion or its stop",
				issue.key, issue.tester)
		}
		session, isTranscript := claudelaunch.Transcript(held.SessionFile)
		if !claudelaunch.IsSessionID(held.Session) || !isTranscript || session != held.Session {
			r.fails("a Claude Code session", "%s registered session %q with the file %q; want a Claude Code session and its own transcript",
				issue.tester, held.Session, held.SessionFile)
		}
		launches := r.rt.LaunchesOf(issue.tester)
		for _, launch := range launches {
			if runtime.Of(launch.Backend) != runtime.BackendClaude {
				r.fails("a Claude Code launch", "a launch of %s ran on %s, want claude", issue.tester, launch.Backend)
			}
		}
		r.note("%s registered the Claude Code session %s, transcript %s, over %d launches on claude", issue.tester, held.Session, held.SessionFile, len(launches))
	}
}

func (r *stepModelsLive) recordHolds(issueName string, role claim.Role, attempt int, endedBy string) {
	issue := r.issueNamed(issueName)
	token := r.token(issue.key, role)
	pane := r.panes[token]
	model := r.setModelOf(pane)
	task := stepModelsTask
	if role == claim.RoleTester {
		task = stepModelsCheckTask
	}
	if issue.lines == nil {
		r.fails("the read of the records", "`dispatch steps --issue %s` holds no record this check can read: %v\n%s", issue.key, issue.readErr, issue.printed)
	}
	line, found := stepModelsLineOf(issue.lines, role, attempt)
	if !found {
		r.fails("the record", "`dispatch steps --issue %s` holds no record of the %s's attempt %d:\n%s", issue.key, role, attempt, issue.printed)
	}
	r.note("dispatch steps: %s", line.text)
	if line.ended == "running" {
		r.fails("the record's end", "the record of %s's %s attempt %d is still running", issue.key, role, attempt)
	}
	if line.task != task || line.kind != "step" || line.step != 1 {
		r.fails("the task identity", "the record of %s's %s attempt %d names task %s, kind %s and place %d, want task %s, kind step and place 1",
			issue.key, role, attempt, line.task, line.kind, line.step, task)
	}
	named, err := claim.AgentToken(r.project, issue.key, claim.Agent(line.agent))
	if line.agent != string(role) || err != nil || named != token {
		r.fails("the record's agent", "the record of %s's %s attempt %d names the agent %s, the claim %s (%v), want the plan's agent %s, the claim %s",
			issue.key, role, attempt, line.agent, named, err, role, token)
	}
	wantResult := stepModelsResultOf(endedBy, role)
	if line.ended == "" || line.result != wantResult {
		r.fails("the record's result", "the record of %s's %s attempt %d ends %s with the result %q, want %q",
			issue.key, role, attempt, line.ended, line.result, wantResult)
	}
	if endedBy == stepModelsEndedByStop {
		stop, found := r.stopOf(issue, token)
		if !found {
			r.fails("the stop of the record", "the chain stopped no task of %s's %s, so its record of attempt %d proves no stop", issue.key, role, attempt)
		}
		ended, err := time.Parse(time.RFC3339Nano, line.ended)
		if err != nil || ended.Before(stop.asked) {
			r.fails("the stopped record's end", "the record of %s's %s attempt %d ends at %q (%v), want an end at or after the stop asked at %s",
				issue.key, role, attempt, line.ended, err, stop.asked.Format(time.RFC3339Nano))
		}
	}
	served := r.servedInRecord(pane, line)
	if len(served) < 3 {
		r.fails("the served count", "%s's stand-in served %d responses of its own conversation while its %s attempt %d ran, want at least 3",
			token, len(served), role, attempt)
	}
	answered := map[string]int{}
	for _, response := range served {
		answered[response.Model]++
	}
	if len(answered) != 1 || answered[pane.served] != len(served) {
		r.fails("the served models", "%s's stand-in served %v while its %s attempt %d ran, want %d responses of %s alone",
			token, answered, role, attempt, len(served), pane.served)
	}
	if line.setModel != model {
		r.fails("the record's set model", "the record of %s's %s attempt %d says set %s, want the plan's choice %s",
			issue.key, role, attempt, line.setModel, model)
	}
	if !stepModelsNamesModel(line.model, pane.served) {
		r.fails("the record's model", "the record of %s's %s attempt %d names the model %s, want the model its stand-in served, %s",
			issue.key, role, attempt, line.model, pane.served)
	}
	r.note("the record of %s's %s attempt %d holds task %s, set %s, model %s and the result %s; its stand-in served %d responses of %s while it ran",
		issue.key, role, attempt, line.task, line.setModel, line.model, line.result, len(served), pane.served)
}

func stepModelsResultOf(endedBy string, role claim.Role) string {
	switch {
	case endedBy == stepModelsEndedByStop:
		return "stopped"
	case role == claim.RoleTester:
		return "failed"
	}
	return "passed"
}

func stepModelsNamesModel(named, served string) bool {
	return named == served || strings.HasSuffix(named, "/"+served)
}

func (r *stepModelsLive) servedInRecord(pane *stepModelsStandin, line stepLine) []servedResponse {
	r.t.Helper()
	started, err := time.Parse(time.RFC3339Nano, line.started)
	if err != nil {
		r.fails("the record's start", "the record's start %q: %v", line.started, err)
	}
	ended, err := time.Parse(time.RFC3339Nano, line.ended)
	if err != nil {
		r.fails("the record's end", "the record's end %q: %v", line.ended, err)
	}
	var served []servedResponse
	for _, response := range pane.servedList() {
		if response.main() && !response.StartedAt.Before(started) && !response.EndedAt.After(ended) {
			served = append(served, response)
		}
	}
	return served
}

func stepModelsLineOf(lines []stepLine, role claim.Role, attempt int) (stepLine, bool) {
	for _, line := range lines {
		if line.kind == "step" && line.role == string(role) && line.attempt == attempt {
			return line, true
		}
	}
	return stepLine{}, false
}

type stepModelsJSONLine struct {
	number int
	text   []byte
}

func readStepModelsJSONLines(path string) ([]stepModelsJSONLine, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	var lines []stepModelsJSONLine
	for number := 1; scanner.Scan(); number++ {
		text := bytes.TrimSpace(scanner.Bytes())
		if len(text) > 0 && text[0] == '{' && json.Valid(text) {
			lines = append(lines, stepModelsJSONLine{number: number, text: bytes.Clone(text)})
		}
	}
	return lines, scanner.Err()
}

type stepModelsCompared struct {
	out      string
	code     int
	verdicts stepModelsVerdicts
}

type stepModelsVerdicts struct {
	Refused   *stepModelsRefusal         `json:"refused"`
	Verdicts  map[string]string          `json:"verdicts"`
	Records   []stepModelsRecordVerdict  `json:"records"`
	Harnesses []stepModelsHarnessVerdict `json:"harnesses"`
}

type stepModelsRefusal struct {
	Code    string   `json:"code"`
	Claim   string   `json:"claim,omitempty"`
	Issue   string   `json:"issue,omitempty"`
	File    string   `json:"file,omitempty"`
	Record  string   `json:"record,omitempty"`
	Reasons []string `json:"reasons,omitempty"`
}

type stepModelsRecordVerdict struct {
	Comparison string   `json:"comparison"`
	Claim      string   `json:"claim"`
	Issue      string   `json:"issue"`
	Task       string   `json:"task"`
	Ordinal    string   `json:"ordinal"`
	Attempt    string   `json:"attempt"`
	Verdict    string   `json:"verdict"`
	Codes      []string `json:"codes"`
}

func (v stepModelsRecordVerdict) key() string {
	return fmt.Sprintf("%s of %s %s attempt %s (%s)", v.Comparison, v.Issue, v.Task, v.Ordinal, v.Attempt)
}

func (v stepModelsRecordVerdict) judged() string {
	return v.Verdict + " [" + strings.Join(v.Codes, " ") + "]"
}

type stepModelsHarnessVerdict struct {
	Comparison string `json:"comparison"`
	Harness    string `json:"harness"`
	Verdict    string `json:"verdict"`
	Code       string `json:"code"`
}

type stepModelsWant struct {
	comparison, issue, task, ordinal, attempt string
	codes                                     []string
}

func (w stepModelsWant) matches(record stepModelsRecordVerdict) bool {
	return record.Comparison == w.comparison && record.Issue == w.issue && record.Task == w.task &&
		(w.ordinal == "" || record.Ordinal == w.ordinal) && (w.attempt == "" || record.Attempt == w.attempt)
}

func (r *stepModelsLive) compareWorkflowFiles() [][2]string {
	r.t.Helper()
	if r.compareWorkflows == nil {
		var workflows, logs [][2]string
		for _, issue := range r.issues {
			var snapshot json.RawMessage
			r.workflowOf(issue, &snapshot)
			name := "workflow-at-compare-" + issue.name + ".json"
			r.writeEvidence(name, snapshot)
			workflows = append(workflows, [2]string{issue.key, r.evidenceFileAt(name)})
			logged := "events-at-compare-" + issue.name + ".json"
			r.writeEvidenceJSON(logged, r.eventsOf(issue))
			logs = append(logs, [2]string{issue.key, r.evidenceFileAt(logged)})
			for _, stop := range r.stops {
				if !r.chained || stop.issue != issue {
					continue
				}
				var launches stepModelsTaskLaunches
				if err := json.Unmarshal(snapshot, &launches); err != nil {
					r.fails("the workflow", "decode the workflow of %s in %s: %v", issue.key, name, err)
				}
				r.stopLaunchesHeld(stop, launches, "in "+name+", the workflow the comparator reads, ", true)
			}
		}
		r.compareWorkflows, r.compareEvents = workflows, logs
	}
	return slices.Clone(r.compareWorkflows)
}

func (r *stepModelsLive) compareEventFiles() [][2]string {
	r.t.Helper()
	r.compareWorkflowFiles()
	return slices.Clone(r.compareEvents)
}

func (r *stepModelsLive) comparedWorkflow(issue *stepModelsIssue, into any) {
	r.t.Helper()
	files := r.compareWorkflowFiles()
	at := slices.IndexFunc(files, func(file [2]string) bool { return file[0] == issue.key })
	if at == -1 {
		r.fails("the workflow", "the comparison was given no workflow of %s", issue.key)
	}
	body, err := os.ReadFile(files[at][1])
	if err != nil {
		r.fails("the workflow", "read the workflow of %s: %v", issue.key, err)
	}
	if err := json.Unmarshal(body, into); err != nil {
		r.fails("the workflow", "decode the workflow of %s: %v", issue.key, err)
	}
}

const stepModelsEventPage = 200

func (r *stepModelsLive) eventsOf(issue *stepModelsIssue) []json.RawMessage {
	r.t.Helper()
	var events []json.RawMessage
	for offset := 0; ; offset += stepModelsEventPage {
		request, err := http.NewRequest(http.MethodGet,
			fmt.Sprintf("%s/api/v2/issues/%s/events?limit=%d&offset=%d", r.dispatch.base, issue.key, stepModelsEventPage, offset), nil)
		if err != nil {
			r.t.Fatal(err)
		}
		request.Header.Set("X-Dispatch-User", handoffRecordsUser)
		status, answer := r.dispatch.do(request)
		if status != http.StatusOK {
			r.t.Fatalf("Dispatch GET the events of %s = %d %s, want 200", issue.key, status, answer)
		}
		var page struct {
			Items []json.RawMessage `json:"items"`
			Total int               `json:"total"`
		}
		if err := json.Unmarshal(answer, &page); err != nil {
			r.t.Fatalf("decode the events of %s: %v", issue.key, err)
		}
		events = append(events, page.Items...)
		if offset+stepModelsEventPage >= page.Total {
			return events
		}
	}
}

func (r *stepModelsLive) compare(name, agents string, extra ...string) stepModelsCompared {
	r.t.Helper()
	return r.compareWith(name, r.compareWorkflowFiles(), agents, extra...)
}

func (r *stepModelsLive) compareWith(name string, workflows [][2]string, agents string, extra ...string) stepModelsCompared {
	r.t.Helper()
	return r.compareWithEvents(name, workflows, nil, agents, extra...)
}

func (r *stepModelsLive) compareWithEvents(name string, workflows, logs [][2]string, agents string, extra ...string) stepModelsCompared {
	r.t.Helper()
	verdicts := r.compareVerdictsFile(name)
	args := []string{filepath.Join(r.root, "scripts", "e2e", "step-models-check.sh")}
	for _, issue := range r.issues {
		args = append(args, "--issue", issue.key)
	}
	args = append(append(args, r.compareInputs(verdicts, workflows, logs, agents)...), extra...)
	out, code := r.personsShell().run([]string{r.personsPath}, "bash", args...)
	return r.compareRead(name, verdicts, out, code)
}

func (r *stepModelsLive) compareSteps(name string, steps, workflows, logs [][2]string) stepModelsCompared {
	r.t.Helper()
	verdicts := r.compareVerdictsFile(name)
	var args []string
	for _, step := range steps {
		args = append(args, "--steps", step[0], step[1])
	}
	args = append(args, r.compareInputs(verdicts, workflows, logs, r.evidenceFileAt("agents.json"))...)
	out, code := r.personsShell().bun(nil, filepath.Join(r.root, "scripts", "e2e", "lib", "step-models-check.ts"), args...)
	return r.compareRead(name, verdicts, out, code)
}

func (r *stepModelsLive) compareVerdictsFile(name string) string {
	r.t.Helper()
	if !r.chained {
		r.fails("the chain", "the chain's turns did not reach both stops and each issue's records, so there is nothing to compare")
	}
	suffix := ""
	if name != "" {
		suffix = "-" + name
	}
	verdicts := r.evidenceFileAt("verdicts" + suffix + ".json")
	_ = os.Remove(verdicts)
	return verdicts
}

func (r *stepModelsLive) compareInputs(verdicts string, workflows, logs [][2]string, agents string) []string {
	r.t.Helper()
	args := []string{"--daemon-log", r.evidenceFileAt("daemon.jsonl"), "--agents", agents,
		"--observations", r.evidenceFileAt("observations.json"), "--receipts", r.evidenceFileAt("standin-served.json"),
		"--verdicts", verdicts}
	for _, workflow := range workflows {
		args = append(args, "--workflow", workflow[0], workflow[1])
	}
	if logs == nil {
		logs = r.compareEventFiles()
	}
	for _, logged := range logs {
		args = append(args, "--events", logged[0], logged[1])
	}
	return args
}

func (r *stepModelsLive) compareRead(name, verdicts string, out cliOutput, code int) stepModelsCompared {
	r.t.Helper()
	suffix := ""
	if name != "" {
		suffix = "-" + name
	}
	compared := stepModelsCompared{out: string(out.stdout) + string(out.stderr), code: code}
	r.writeEvidence("compare"+suffix+".txt", []byte(compared.out))
	body, err := os.ReadFile(verdicts)
	if err != nil {
		r.fails("the verdicts file", "the comparator exited %d and wrote no verdicts file %s: %v\n%s", code, verdicts, err, compared.out)
	}
	if err := json.Unmarshal(body, &compared.verdicts); err != nil {
		r.fails("the verdicts file", "decode the comparator's verdicts file %s: %v", verdicts, err)
	}
	return compared
}

func (r *stepModelsLive) stepsFiles(name string, change func(issue *stepModelsIssue, lines []string) []string) [][2]string {
	r.t.Helper()
	var files [][2]string
	for _, issue := range r.issues {
		lines := strings.Split(strings.TrimRight(issue.printed, "\n"), "\n")
		if change != nil {
			lines = change(issue, lines)
		}
		file := "steps-" + name + "-" + issue.name + ".txt"
		r.writeEvidence(file, []byte(strings.Join(lines, "\n")+"\n"))
		files = append(files, [2]string{issue.key, r.evidenceFileAt(file)})
	}
	return files
}

func stepModelsRunAt(lines []string, task string, attempt int) int {
	for i, line := range lines {
		words := strings.Split(line, " ")
		if len(words) > 11 && words[0] == task && words[2] == "step" && words[5] == "attempt" && words[6] == strconv.Itoa(attempt) {
			return i
		}
	}
	return -1
}

func stepModelsRecount(lines []string, delta int) []string {
	key, rest, found := strings.Cut(lines[0], ": ")
	count, tail, counted := strings.Cut(rest, " ")
	if number, err := strconv.Atoi(count); found && counted && err == nil {
		lines[0] = fmt.Sprintf("%s: %d %s", key, number+delta, tail)
	}
	return lines
}

func (r *stepModelsLive) honestVerdicts(control string) stepModelsVerdicts {
	r.t.Helper()
	honest := r.comparison().verdicts
	if honest.Refused != nil {
		r.fails(control, "the comparator refused the run's own evidence (%s: %s), so no record verdict stands for the control to change",
			honest.Refused.Code, strings.Join(honest.Refused.Reasons, "; "))
	}
	return honest
}

func (r *stepModelsLive) requireVerdicts(control string, compared stepModelsCompared, wants []stepModelsWant) {
	r.t.Helper()
	honest := r.honestVerdicts(control)
	if refused := compared.verdicts.Refused; refused != nil {
		r.fails(control, "the comparator refused the control's input (%s: %s), want each record judged:\n%s",
			refused.Code, strings.Join(refused.Reasons, "; "), compared.out)
	}
	want := map[string]string{}
	for _, record := range honest.Records {
		want[record.key()] = record.judged()
	}
	changed := map[string]bool{}
	for _, w := range wants {
		found := false
		for _, record := range honest.Records {
			if !w.matches(record) {
				continue
			}
			found = true
			if record.Verdict != "PASS" || len(record.Codes) != 0 {
				r.fails(control, "the comparator judged %s %s on the run's own evidence, want PASS before the control changes it:\n%s",
					record.key(), record.judged(), r.comparison().out)
			}
			changed[record.key()] = true
			want[record.key()] = "FAIL [" + strings.Join(slices.Sorted(slices.Values(w.codes)), " ") + "]"
		}
		if !found {
			r.fails(control, "the comparator judged no %s record of %s's task %s attempt %s%s on the run's own evidence, so the control cannot show that record failing:\n%s",
				w.comparison, w.issue, w.task, w.ordinal, w.attempt, r.comparison().out)
		}
	}
	got := map[string]string{}
	for _, record := range compared.verdicts.Records {
		got[record.key()] = record.judged()
	}
	keys := slices.Collect(maps.Keys(want))
	for key := range got {
		if _, held := want[key]; !held {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var differs []string
	for _, key := range keys {
		if want[key] != got[key] {
			differs = append(differs, fmt.Sprintf("%s: want %q, got %q", key, want[key], got[key]))
		}
	}
	if !slices.Equal(honest.Harnesses, compared.verdicts.Harnesses) {
		differs = append(differs, fmt.Sprintf("harness verdicts: want %+v, got %+v", honest.Harnesses, compared.verdicts.Harnesses))
	}
	if len(differs) > 0 {
		r.fails(control, "the comparator's record verdicts are not the run's own with only the control's change:\n%s\n%s", strings.Join(differs, "\n"), compared.out)
	}
	r.note("the comparator failed %d records with exactly the control's reasons and kept the run's own verdict on the other %d", len(changed), len(want)-len(changed))
}

func (r *stepModelsLive) refusalProblem(compared stepModelsCompared, want stepModelsRefusal) string {
	got := compared.verdicts.Refused
	if compared.code == 2 && got != nil && got.Code == want.Code && got.Claim == want.Claim && got.Issue == want.Issue &&
		(want.File == "" || filepath.Base(got.File) == filepath.Base(want.File)) && (want.Record == "" || got.Record == want.Record) &&
		len(compared.verdicts.Records) == 0 && compared.verdicts.Verdicts["c-real"] == "UNKNOWN" &&
		compared.verdicts.Verdicts["live-at-both-reads"] == "UNKNOWN" {
		return ""
	}
	return fmt.Sprintf("want exit 2 and the refusal %+v with no record judged; the comparator exited %d with the refusal %+v and %d records:\n%s",
		want, compared.code, got, len(compared.verdicts.Records), compared.out)
}

func (r *stepModelsLive) requireRefused(control string, compared stepModelsCompared, want stepModelsRefusal) {
	r.t.Helper()
	r.honestVerdicts(control)
	if problem := r.refusalProblem(compared, want); problem != "" {
		r.fails(control, "%s", problem)
	}
	r.note("the comparator refused the input with %s, naming %s%s", want.Code, want.Claim, want.Issue)
}

func (r *stepModelsLive) comparison() stepModelsCompared {
	r.t.Helper()
	if r.compared == nil {
		compared := r.compare("", r.evidenceFileAt("agents.json"))
		r.compared = &compared
		r.note("scripts/e2e/step-models-check.sh exited %d:\n%s", compared.code, indentOutput(strings.TrimRight(compared.out, "\n")))
	}
	return *r.compared
}

func (r *stepModelsLive) liveAtBothReadsVerdict() {
	compared := r.comparison()
	lines := stepModelsOutputLines(compared.out)
	if !slices.Contains(lines, "live-at-both-reads: PASS") {
		r.fails("the verdict", "the comparator did not print `live-at-both-reads: PASS`:\n%s", compared.out)
	}
	for _, stopped := range []struct {
		issue   string
		role    claim.Role
		attempt int
	}{{"A", claim.RoleImplementer, 3}, {"B", claim.RoleTester, 2}} {
		issue := r.issueNamed(stopped.issue)
		token := r.token(issue.key, stopped.role)
		line, found := stepModelsLineOf(issue.lines, stopped.role, stopped.attempt)
		if !found {
			r.fails("the stopped step", "`dispatch steps --issue %s` holds no record of the %s's attempt %d", issue.key, stopped.role, stopped.attempt)
		}
		prefix := fmt.Sprintf("PASS: live-at-both-reads: harness %s: %s %s %d %s attempt %d: ",
			r.panes[token].harness, issue.key, line.task, line.step, line.kind, line.attempt)
		if !slices.ContainsFunc(lines, func(out string) bool { return strings.HasPrefix(out, prefix) }) {
			r.fails("the PASS line", "the comparator printed no line starting %q, the step of %s's %s attempt %d", prefix, issue.key, stopped.role, stopped.attempt)
		}
		r.note("the comparator passed %s's stopped %s step: %q", issue.key, stopped.role, prefix)
	}
	honest := r.honestVerdicts("the verdict")
	for _, stop := range r.stops {
		if !slices.ContainsFunc(honest.Records, func(record stepModelsRecordVerdict) bool {
			return record.Comparison == "live-at-both-reads" && record.Issue == stop.issue.key && record.Task == stop.task &&
				record.Attempt == stop.attempt && record.Verdict == "PASS"
		}) {
			r.fails("the verdict", "the comparator's verdicts hold no PASS of live-at-both-reads for %s's stopped attempt %s:\n%s", stop.issue.key, stop.attempt, r.comparison().out)
		}
	}
	for _, record := range honest.Records {
		if record.Comparison == "live-at-both-reads" && record.Verdict != "PASS" {
			r.fails("the verdict", "the comparator judged %s %s", record.key(), record.judged())
		}
	}
}

func (r *stepModelsLive) cRealVerdict() {
	compared := r.comparison()
	verdict := ""
	for _, line := range stepModelsOutputLines(compared.out) {
		switch {
		case strings.HasPrefix(line, "GAP:"):
			fmt.Println(line)
		case strings.HasPrefix(line, "c-real: "):
			verdict = line
		}
	}
	fmt.Println(verdict)
	if strings.HasPrefix(verdict, "c-real: UNKNOWN") {
		r.fails("c-real", "the comparator answered %q, exit %d: the stop rule applies, with the GAP lines above", verdict, compared.code)
	}
	if compared.code != 0 || verdict != "c-real: PASS" {
		r.fails("c-real", "the comparator answered %q, exit %d, want `c-real: PASS` and exit 0", verdict, compared.code)
	}
	honest := r.honestVerdicts("c-real")
	for _, issue := range r.issues {
		scripted := 0
		for at, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
			task := stepModelsTask
			if role == claim.RoleTester {
				task = stepModelsCheckTask
			}
			for index, want := range r.scripted[issue.name][at] {
				attempt := index + 1
				scripted++
				var held []stepLine
				for _, line := range issue.lines {
					if line.kind == "step" && line.role == string(role) && line.attempt == attempt {
						held = append(held, line)
					}
				}
				if len(held) != 1 {
					r.fails("the scripted records", "`dispatch steps --issue %s` holds %d records of the %s's attempt %d, want exactly one:\n%s", issue.key, len(held), role, attempt, issue.printed)
				}
				if want == "stopped" {
					continue
				}
				if held[0].task != task || held[0].result != want {
					r.fails("the scripted records", "the record of %s's %s attempt %d names task %s and the result %q, want task %s and %q, as the script ended it",
						issue.key, role, attempt, held[0].task, held[0].result, task, want)
				}
				ordinal := strconv.Itoa(attempt)
				judged := 0
				for _, record := range honest.Records {
					if record.Comparison != "c-real" || record.Issue != issue.key || record.Task != task || record.Ordinal != ordinal {
						continue
					}
					if record.Verdict != "PASS" {
						r.fails("c-real", "the comparator judged %s %s:\n%s", record.key(), record.judged(), compared.out)
					}
					judged++
				}
				if judged != 1 {
					r.fails("c-real", "the comparator's verdicts hold %d c-real records of %s's task %s attempt %d, want one PASS:\n%s", judged, issue.key, task, attempt, compared.out)
				}
			}
		}
		if len(issue.lines) != scripted {
			r.fails("the scripted records", "`dispatch steps --issue %s` holds %d records, want %d, one for each scripted attempt:\n%s", issue.key, len(issue.lines), scripted, issue.printed)
		}
	}
}

func (r *stepModelsLive) recordWants(issue *stepModelsIssue, task string, codes ...string) []stepModelsWant {
	var wants []stepModelsWant
	for _, line := range issue.lines {
		if line.kind != "step" || line.task != task {
			continue
		}
		comparison := "c-real"
		switch line.result {
		case "passed", "failed":
		case "stopped":
			comparison = "live-at-both-reads"
		default:
			continue
		}
		wants = append(wants, stepModelsWant{comparison: comparison, issue: issue.key, task: task, ordinal: strconv.Itoa(line.attempt), codes: codes})
	}
	for _, stop := range r.stops {
		if stop.issue == issue && stop.task == task {
			wants = append(wants, stepModelsWant{comparison: "live-at-both-reads", issue: issue.key, task: task, attempt: stop.attempt, codes: codes})
		}
	}
	return wants
}

func (r *stepModelsLive) controlLowerOne() {
	compared := r.compare("lower-one", r.evidenceFileAt("agents.json"), "--lower-one")
	lines := stepModelsOutputLines(compared.out)
	r.note("with --lower-one the comparator exited %d, printing %q and %q", compared.code,
		stepModelsLineWith(lines, "c-real: "), stepModelsLineWith(lines, "live-at-both-reads: "))
	var wants []stepModelsWant
	for _, issue := range r.issues {
		wants = append(wants, r.recordWants(issue, stepModelsTask, "count-mismatch")...)
		wants = append(wants, r.recordWants(issue, stepModelsCheckTask, "count-mismatch")...)
	}
	r.requireVerdicts("the negative control", compared, wants)
	if compared.code != 1 || compared.verdicts.Verdicts["c-real"] != "FAIL" || compared.verdicts.Verdicts["live-at-both-reads"] != "FAIL" {
		r.fails("the negative control", "with --lower-one the comparator exited %d with the verdicts %v, want 1 with both FAIL:\n%s", compared.code, compared.verdicts.Verdicts, compared.out)
	}
}

func (r *stepModelsLive) controlWrongSettings() {
	body, err := os.ReadFile(r.evidenceFileAt("agents.json"))
	if err != nil {
		r.fails("the agents file", "read the run's agents file: %v", err)
	}
	var agents map[string]stepModelsAgent
	if err := json.Unmarshal(body, &agents); err != nil {
		r.fails("the agents file", "decode the run's agents file: %v", err)
	}
	implementer := string(r.issueNamed("A").implementer)
	settings := agents[implementer]
	wrong := "another-provider/another-model"
	if settings.SetModel == wrong {
		r.fails("the other model", "the settings already give %s the model %s", implementer, wrong)
	}
	settings.SetModel = wrong
	agents[implementer] = settings
	r.writeEvidenceJSON("agents-wrong-settings.json", agents)
	compared := r.compare("wrong-settings", r.evidenceFileAt("agents-wrong-settings.json"))
	r.note("with %s's setModel %s in a copy of agents.json the comparator exited %d", implementer, wrong, compared.code)
	r.requireVerdicts("the second control", compared, r.recordWants(r.issueNamed("A"), stepModelsTask, "set-model-mismatch"))
}

func (r *stepModelsLive) controlWrongSession() {
	issue := r.issueNamed("B")
	token := issue.tester
	kept := r.sessions[token]
	if len(kept) < 2 {
		r.fails("the other session", "%s registered %d sessions, so the control cannot name another session of the same claim", token, len(kept))
	}
	stop, found := r.stopOf(issue, token)
	if !found {
		r.fails("the stop", "the chain stopped no task of %s, so the control has no stopped launch to relabel", token)
	}
	other := kept[0].Session
	relabelled := append([]stepModelsObservation(nil), r.observations...)
	changed := 0
	for i := range relabelled {
		seen := &relabelled[i]
		if seen.Kind != "launch" || seen.Claim != string(token) || seen.Attempt != stop.attempt || seen.Session == other {
			continue
		}
		seen.Session = other
		changed++
	}
	if changed < 3 {
		r.fails("the relabelled reads", "the control relabelled %d reads of %s's stopped attempt %s to session %s, want its two live reads and the read after the stop", changed, token, stop.attempt, other)
	}
	r.writeEvidenceJSON("observations-wrong-session.json", relabelled)
	compared := r.compare("wrong-session", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-wrong-session.json"))
	r.note("with all three reads of %s's stopped attempt relabelled to its earlier session %s the comparator exited %d, printing %q", token, other, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "live-at-both-reads: "))
	r.requireVerdicts("the third control", compared, []stepModelsWant{
		{comparison: "live-at-both-reads", issue: issue.key, task: stop.task, attempt: stop.attempt, codes: []string{"session-mismatch"}},
	})
}

func (r *stepModelsLive) agentsCopy() map[string]stepModelsAgent {
	r.t.Helper()
	body, err := os.ReadFile(r.evidenceFileAt("agents.json"))
	if err != nil {
		r.fails("the agents file", "read the run's agents file: %v", err)
	}
	var agents map[string]stepModelsAgent
	if err := json.Unmarshal(body, &agents); err != nil {
		r.fails("the agents file", "decode the run's agents file: %v", err)
	}
	return agents
}

func (r *stepModelsLive) controlSessionLabels() {
	token := string(r.issueNamed("B").tester)
	agents := r.agentsCopy()
	settings := agents[token]
	if len(settings.Sessions) < 2 {
		r.fails("the sessions", "%s registered %d sessions, so the control cannot swap two labels", token, len(settings.Sessions))
	}
	slices.Reverse(settings.Sessions)
	agents[token] = settings
	r.writeEvidenceJSON("agents-session-labels.json", agents)
	compared := r.compare("session-labels", r.evidenceFileAt("agents-session-labels.json"))
	r.note("with %s's session labels in the other order the comparator exited %d, printing %q", token, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the labels control", compared, stepModelsRefusal{Code: "session-label-mismatch", Claim: token, File: settings.Transcripts[0]})
}

func (r *stepModelsLive) controlSameSessionTwice() {
	token := string(r.issueNamed("B").tester)
	agents := r.agentsCopy()
	settings := agents[token]
	if len(settings.Sessions) < 2 {
		r.fails("the sessions", "%s registered %d sessions, so the control cannot name one twice", token, len(settings.Sessions))
	}
	settings.Sessions = append([]string{settings.Sessions[0]}, settings.Sessions[0])
	agents[token] = settings
	r.writeEvidenceJSON("agents-same-session.json", agents)
	compared := r.compare("same-session", r.evidenceFileAt("agents-same-session.json"))
	r.note("with %s's two transcripts under one session the comparator exited %d, printing %q", token, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the duplicate control", compared, stepModelsRefusal{Code: "session-label-twice", Claim: token, File: "agents-same-session.json"})
}

func (r *stepModelsLive) controlNoLaunchIdentity() {
	token := string(r.issueNamed("B").tester)
	stripped := append([]stepModelsObservation(nil), r.observations...)
	changed := 0
	for i := range stripped {
		seen := &stripped[i]
		if seen.Kind != "launch" || seen.Claim != token {
			continue
		}
		seen.Attempt, seen.Launch = "", 0
		changed++
	}
	if changed == 0 {
		r.fails("the stripped reads", "the control found no launch read of %s to strip", token)
	}
	r.writeEvidenceJSON("observations-no-identity.json", stripped)
	compared := r.compare("no-identity", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-no-identity.json"))
	r.note("with the attempt and launch of %s's %d launch reads removed the comparator exited %d, printing %q", token, changed, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the identity control", compared, stepModelsRefusal{Code: "observation-identity", Claim: token, File: "observations-no-identity.json"})
}

func (r *stepModelsLive) controlOtherAttempt() {
	issue := r.issueNamed("B")
	token := issue.tester
	stop, found := r.stopOf(issue, token)
	if !found {
		r.fails("the stop", "the chain stopped no task of %s, so the control has no stopped attempt to stand in for", token)
	}
	var snapshot struct {
		Attempts []struct {
			ID       string `json:"id"`
			Task     string `json:"task"`
			Launches []struct {
				Number  uint64 `json:"number"`
				Session string `json:"session"`
			} `json:"launches"`
		} `json:"attempts"`
	}
	r.comparedWorkflow(issue, &snapshot)
	var attempt string
	var launch, stoppedLaunch uint64
	var session string
	for _, held := range snapshot.Attempts {
		if held.ID == stop.attempt && len(held.Launches) > 0 {
			stoppedLaunch = held.Launches[len(held.Launches)-1].Number
		}
		if attempt == "" && held.Task == stop.task && held.ID != stop.attempt && len(held.Launches) > 0 {
			attempt, launch, session = held.ID, held.Launches[0].Number, held.Launches[0].Session
		}
	}
	line, found := stepModelsLineOf(issue.lines, claim.RoleTester, 1)
	if attempt == "" || session == "" || !found {
		r.fails("the other attempt", "%s's task %s holds no earlier attempt with a launch and a record for the control to stand in for its stopped attempt", issue.key, stop.task)
	}
	began, errBegan := time.Parse(time.RFC3339Nano, line.started)
	ended, errEnded := time.Parse(time.RFC3339Nano, line.ended)
	if errBegan != nil || errEnded != nil || !ended.After(began) {
		r.fails("the other attempt", "the record of %s's tester attempt 1 runs from %q to %q", issue.key, line.started, line.ended)
	}
	tenth := ended.Sub(began) / 10
	standing := append([]stepModelsObservation(nil), r.observations...)
	moved, live := 0, 0
	for i := range standing {
		seen := &standing[i]
		if seen.Kind != "launch" || seen.Claim != string(token) || seen.Attempt != stop.attempt {
			continue
		}
		seen.Attempt, seen.Launch, seen.Session = attempt, launch, session
		moved++
		if seen.Ended || seen.Retired {
			continue
		}
		at := began.Add(tenth)
		if live > 0 {
			at = ended.Add(-tenth)
		}
		seen.AskedAt, seen.AnsweredAt = at, at
		live++
	}
	if moved < 3 || live != 2 {
		r.fails("the other attempt", "the control moved %d reads of %s's stopped attempt, %d of them live, want three with two live", moved, token, live)
	}
	r.writeEvidenceJSON("observations-other-attempt.json", standing)
	compared := r.compare("other-attempt", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-other-attempt.json"))
	r.note("with %s's earlier attempt %s, its session %s and its run standing in for its stopped attempt the comparator exited %d, printing %q",
		token, attempt, session, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "live-at-both-reads: "))
	codes := []string{"attempt-mismatch", "session-mismatch"}
	if launch != stoppedLaunch {
		codes = append(codes, "launch-mismatch")
	}
	r.requireVerdicts("the attempt control", compared, []stepModelsWant{
		{comparison: "live-at-both-reads", issue: issue.key, task: stop.task, attempt: stop.attempt, codes: codes},
	})
}

func (r *stepModelsLive) controlStrayAttempt() {
	issue := r.issueNamed("B")
	token := issue.tester
	stop, found := r.stopOf(issue, token)
	if !found {
		r.fails("the stop", "the chain stopped no task of %s, so the control has no stopped attempt to misname", token)
	}
	var snapshot struct {
		Attempts []struct {
			ID   string `json:"id"`
			Task string `json:"task"`
		} `json:"attempts"`
	}
	r.comparedWorkflow(issue, &snapshot)
	var other string
	for _, held := range snapshot.Attempts {
		if held.Task == stop.task && held.ID != stop.attempt {
			other = held.ID
			break
		}
	}
	if other == "" {
		r.fails("the other attempt", "%s's task %s holds no earlier attempt, so the control cannot misname its stopped one", issue.key, stop.task)
	}
	strayed := append([]stepModelsObservation(nil), r.observations...)
	changed := 0
	for i := range strayed {
		seen := &strayed[i]
		if seen.Kind != "launch" || seen.Claim != string(token) || seen.Attempt != stop.attempt {
			continue
		}
		seen.Attempt = other
		changed++
	}
	if changed < 3 {
		r.fails("the strayed reads", "the control misnamed %d reads of %s's stopped attempt as %s, want its three reads", changed, token, other)
	}
	r.writeEvidenceJSON("observations-stray-attempt.json", strayed)
	compared := r.compare("stray-attempt", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-stray-attempt.json"))
	r.note("with all three reads of %s's stopped attempt naming the earlier attempt %s, its session and times kept, the comparator exited %d, printing %q",
		token, other, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "live-at-both-reads: "))
	r.requireVerdicts("the stray control", compared, []stepModelsWant{
		{comparison: "live-at-both-reads", issue: issue.key, task: stop.task, attempt: stop.attempt, codes: []string{"attempt-mismatch"}},
	})
}

func (r *stepModelsLive) rewriteTranscript(name, into string, change func(n int, entry map[string]any) bool) int {
	r.t.Helper()
	body, err := os.ReadFile(r.evidenceFileAt(name))
	if err != nil {
		r.fails("the transcript", "read %s: %v", name, err)
	}
	var out []string
	changed := 0
	for n, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			out = append(out, line)
			continue
		}
		if change(n, entry) {
			changed++
			rewritten, err := json.Marshal(entry)
			if err != nil {
				r.fails("the transcript", "encode line %d of %s: %v", n+1, name, err)
			}
			line = string(rewritten)
		}
		out = append(out, line)
	}
	r.writeEvidence(into, []byte(strings.Join(out, "\n")+"\n"))
	return changed
}

func (r *stepModelsLive) controlMixedSessionIDs() {
	token := string(r.issueNamed("B").tester)
	agents := r.agentsCopy()
	settings := agents[token]
	if len(settings.Sessions) < 2 || len(settings.Transcripts) != len(settings.Sessions) {
		r.fails("the sessions", "%s holds %d sessions and %d transcripts, want two of each", token, len(settings.Sessions), len(settings.Transcripts))
	}
	mixed := "mixed-" + settings.Transcripts[1]
	relabelled := false
	changed := r.rewriteTranscript(settings.Transcripts[1], mixed, func(_ int, entry map[string]any) bool {
		if relabelled || entry["type"] != "assistant" {
			return false
		}
		relabelled = true
		entry["sessionId"] = settings.Sessions[0]
		return true
	})
	if changed != 1 {
		r.fails("the mixed transcript", "the control relabelled %d assistant lines of %s, want one", changed, settings.Transcripts[1])
	}
	settings.Transcripts[1] = mixed
	agents[token] = settings
	r.writeEvidenceJSON("agents-mixed-session.json", agents)
	compared := r.compare("mixed-session", r.evidenceFileAt("agents-mixed-session.json"))
	r.note("with one assistant line of %s's later transcript naming its earlier session the comparator exited %d, printing %q", token, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the mixed control", compared, stepModelsRefusal{Code: "transcript-sessions", Claim: token, File: mixed})
}

func (r *stepModelsLive) controlNoSessionIDs() {
	issue := r.issueNamed("B")
	token := issue.tester
	stop, found := r.stopOf(issue, token)
	if !found {
		r.fails("the stop", "the chain stopped no task of %s, so the control has no stopped attempt to relabel", token)
	}
	agents := r.agentsCopy()
	settings := agents[string(token)]
	if len(settings.Sessions) < 2 || len(settings.Transcripts) != len(settings.Sessions) {
		r.fails("the sessions", "%s holds %d sessions and %d transcripts, want two of each", token, len(settings.Sessions), len(settings.Transcripts))
	}
	for i, name := range settings.Transcripts {
		bare := "bare-" + name
		r.rewriteTranscript(name, bare, func(_ int, entry map[string]any) bool {
			if _, held := entry["sessionId"]; !held {
				return false
			}
			delete(entry, "sessionId")
			return true
		})
		settings.Transcripts[i] = bare
	}
	earlier := settings.Sessions[0]
	slices.Reverse(settings.Sessions)
	agents[string(token)] = settings
	r.writeEvidenceJSON("agents-no-session-ids.json", agents)
	relabelled := append([]stepModelsObservation(nil), r.observations...)
	for i := range relabelled {
		seen := &relabelled[i]
		if seen.Kind == "launch" && seen.Claim == string(token) && seen.Attempt == stop.attempt {
			seen.Session = earlier
		}
	}
	r.writeEvidenceJSON("observations-no-session-ids.json", relabelled)
	compared := r.compare("no-session-ids", r.evidenceFileAt("agents-no-session-ids.json"), "--observations", r.evidenceFileAt("observations-no-session-ids.json"))
	r.note("with no session id in %s's transcripts, its labels swapped and its three reads relabelled the comparator exited %d, printing %q", token, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the bare control", compared, stepModelsRefusal{Code: "transcript-no-session", Claim: string(token), File: settings.Transcripts[0]})
}

func (r *stepModelsLive) controlNoSessionLabel() {
	issue := r.issueNamed("A")
	token := string(issue.tester)
	agents := r.agentsCopy()
	settings := agents[token]
	foreign := r.agentsCopy()[string(r.issueNamed("B").tester)].Sessions[0]
	named := "foreign-" + settings.Transcripts[0]
	changed := r.rewriteTranscript(settings.Transcripts[0], named, func(_ int, entry map[string]any) bool {
		if _, held := entry["sessionId"]; !held {
			return false
		}
		entry["sessionId"] = foreign
		return true
	})
	if changed == 0 {
		r.fails("the foreign transcript", "no line of %s names a session for the control to change", settings.Transcripts[0])
	}
	settings.Transcripts[0], settings.Sessions = named, nil
	agents[token] = settings
	r.writeEvidenceJSON("agents-no-session-label.json", agents)
	compared := r.compare("no-session-label", r.evidenceFileAt("agents-no-session-label.json"))
	r.note("with no sessions for %s and %d lines of its first transcript naming %s's session the comparator exited %d, printing %q",
		token, changed, r.issueNamed("B").tester, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the label control", compared, stepModelsRefusal{Code: "session-labels-missing", Claim: token})
}

func (r *stepModelsLive) controlWorkflowDisagrees() {
	issue := r.issueNamed("B")
	stop, found := r.stopOf(issue, issue.tester)
	if !found {
		r.fails("the stop", "the chain stopped no task of %s, so the control has no record to misname", issue.tester)
	}
	files := r.compareWorkflowFiles()
	at := slices.IndexFunc(files, func(file [2]string) bool { return file[0] == issue.key })
	if at == -1 {
		r.fails("the workflow", "the comparison was given no workflow of %s", issue.key)
	}
	body, err := os.ReadFile(files[at][1])
	if err != nil {
		r.fails("the workflow", "read the workflow of %s: %v", issue.key, err)
	}
	keyOf := func(ordinal int) string {
		line, found := stepModelsLineOf(issue.lines, claim.RoleTester, ordinal)
		if !found {
			r.fails("the tester's step", "`dispatch steps --issue %s` holds no record of the tester's attempt %d", issue.key, ordinal)
		}
		return fmt.Sprintf("%s %s %d %s attempt %d", issue.key, line.task, line.step, line.kind, line.attempt)
	}
	stoppedKey, reportedKey := keyOf(2), keyOf(1)
	other := r.agentsCopy()[string(issue.tester)].Sessions[0]
	type attempt = map[string]any
	// unstop takes the launch's retirement away and changes the slot that holds the attempt, so the
	// record's stop rests on that slot alone.
	unstop := func(snapshot map[string]any, stopped attempt, change func(slot map[string]any)) {
		stepModelsLastLaunch(stopped)["retired"] = false
		tasks, _ := snapshot["tasks"].([]any)
		for _, value := range tasks {
			if slot, _ := value.(map[string]any); slot != nil && slot["attempt"] == stopped["id"] {
				change(slot)
			}
		}
	}
	for _, change := range []struct {
		name, code, record string
		make               func(snapshot map[string]any, stopped, reported attempt)
	}{
		{"outer-id", "workflow-inconsistent", stoppedKey, func(_ map[string]any, stopped, _ attempt) {
			stopped["id"] = "00000000-0000-4000-8000-000000000000"
		}},
		{"launch-session", "workflow-inconsistent", stoppedKey, func(_ map[string]any, stopped, _ attempt) {
			stepModelsLastLaunch(stopped)["session"] = other
		}},
		// The stopped record stands on the launch's retirement or on the release that still holds its
		// attempt; with both taken away the record cannot read stopped.
		{"launch-unstopped", "workflow-inconsistent", stoppedKey, func(snapshot map[string]any, stopped, _ attempt) {
			unstop(snapshot, stopped, func(slot map[string]any) { delete(slot, "closed_at") })
		}},
		// A closed slot with no release is no committed stop.
		{"slot-unreleased", "workflow-inconsistent", stoppedKey, func(snapshot map[string]any, stopped, _ attempt) {
			unstop(snapshot, stopped, func(slot map[string]any) { delete(slot, "release_id") })
		}},
		{"launch-ended", "workflow-inconsistent", stoppedKey, func(_ map[string]any, stopped, _ attempt) {
			stepModelsLastLaunch(stopped)["ended_at"] = "2000-01-01T00:00:00Z"
		}},
		{"report-session", "workflow-inconsistent", reportedKey, func(_ map[string]any, _, reported attempt) {
			if report, ok := reported["report"].(map[string]any); ok {
				report["session"] = "00000000-0000-4000-8000-000000000002"
			}
		}},
		{"report-run", "workflow-inconsistent", reportedKey, func(_ map[string]any, _, reported attempt) {
			if report, ok := reported["report"].(map[string]any); ok {
				report["run"] = stop.attempt
			}
		}},
		{"record-result", "workflow-inconsistent", stoppedKey, func(_ map[string]any, stopped, _ attempt) {
			if record, ok := stopped["step"].(map[string]any); ok {
				record["result"] = "passed"
			}
		}},
		{"attempt-start", "workflow-inconsistent", stoppedKey, func(_ map[string]any, stopped, _ attempt) {
			stopped["started_at"] = "2000-01-01T00:00:00Z"
		}},
		{"report-decision", "workflow-inconsistent", reportedKey, func(_ map[string]any, _, reported attempt) {
			if record, _ := reported["step"].(map[string]any); record != nil && record["result"] == "passed" {
				reported["decision"] = "fail"
			} else {
				reported["decision"] = "pass"
			}
		}},
		{"record-start", "workflow-records", stoppedKey, func(_ map[string]any, stopped, _ attempt) {
			stopped["started_at"] = "2000-01-01T00:00:00Z"
			if record, ok := stopped["step"].(map[string]any); ok {
				record["started_at"] = "2000-01-01T00:00:00Z"
			}
		}},
		{"no-record", "workflow-inconsistent", stop.attempt, func(_ map[string]any, stopped, _ attempt) {
			delete(stopped, "step")
		}},
		{"extra-record", "workflow-records", strings.TrimSuffix(stoppedKey, " attempt 2") + " attempt 3", func(snapshot map[string]any, stopped, _ attempt) {
			encoded, err := json.Marshal(stopped)
			var copied map[string]any
			if err != nil || json.Unmarshal(encoded, &copied) != nil {
				return
			}
			copied["id"] = "00000000-0000-4000-8000-000000000001"
			if record, ok := copied["step"].(map[string]any); ok {
				// The slot holds the stopped attempt, so a copy under another id has no stop bound to it and
				// reads no result; only its presence then differs from the steps answer.
				record["id"], record["attempt"] = copied["id"], 3
				delete(record, "result")
			}
			attempts, _ := snapshot["attempts"].([]any)
			snapshot["attempts"] = append(attempts, copied)
		}},
	} {
		r.parallel(r.t, "workflow-"+change.name, func(c *stepModelsLive) {
			var snapshot map[string]any
			if err := json.Unmarshal(body, &snapshot); err != nil {
				c.fails("the workflow", "decode the workflow of %s: %v", issue.key, err)
			}
			var stopped, reported attempt
			attempts, _ := snapshot["attempts"].([]any)
			for _, value := range attempts {
				held, _ := value.(map[string]any)
				if held == nil || held["task"] != stop.task {
					continue
				}
				if held["id"] == stop.attempt {
					stopped = held
				} else if _, ok := held["report"].(map[string]any); ok && reported == nil {
					reported = held
				}
			}
			if stopped == nil || reported == nil || stepModelsLastLaunch(stopped) == nil {
				c.fails("the workflow", "the workflow of %s holds no stopped attempt %s with a launch and no reported attempt of task %s", issue.key, stop.attempt, stop.task)
			}
			change.make(snapshot, stopped, reported)
			changed, err := json.Marshal(snapshot)
			if err != nil {
				c.fails("the workflow", "encode the workflow of %s: %v", issue.key, err)
			}
			name := "workflow-" + change.name + ".json"
			c.writeEvidence(name, changed)
			given := slices.Clone(files)
			given[at][1] = c.evidenceFileAt(name)
			compared := c.compareWith("workflow-"+change.name, given, c.evidenceFileAt("agents.json"))
			c.note("with the %s of %s's workflow changed the comparator exited %d, printing %q",
				change.name, issue.key, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
			c.requireRefused("the workflow control", compared, stepModelsRefusal{Code: change.code, Issue: issue.key, File: given[at][1], Record: change.record})
		})
	}
}

func stepModelsLastLaunch(held map[string]any) map[string]any {
	launches, _ := held["launches"].([]any)
	if len(launches) == 0 {
		return nil
	}
	last, _ := launches[len(launches)-1].(map[string]any)
	return last
}

func (r *stepModelsLive) controlReadOrder() {
	issue := r.issueNamed("B")
	token := string(issue.tester)
	stop, found := r.stopOf(issue, issue.tester)
	if !found {
		r.fails("the stop", "the chain stopped no task of %s, so the control has no read to reorder", token)
	}
	reordered := append([]stepModelsObservation(nil), r.observations...)
	at := slices.IndexFunc(reordered, func(seen stepModelsObservation) bool {
		return seen.Kind == "launch" && seen.Claim == token && seen.Attempt == stop.attempt && !seen.Ended && !seen.Retired
	})
	if at == -1 {
		r.fails("the live read", "%s holds no live read of its stopped attempt", token)
	}
	reordered[at].AskedAt = reordered[at].AnsweredAt.Add(time.Second)
	r.writeEvidenceJSON("observations-read-order.json", reordered)
	compared := r.compare("read-order", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-read-order.json"))
	r.note("with one live read of %s asked a second after its answer the comparator exited %d, printing %q", token, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the order control", compared, stepModelsRefusal{Code: "observation-order", Claim: token, File: "observations-read-order.json"})
}

func (r *stepModelsLive) controlDuplicateReceipt() {
	token := string(r.issueNamed("B").tester)
	body, err := os.ReadFile(r.evidenceFileAt("standin-served.json"))
	if err != nil {
		r.fails("the receipts", "read the run's receipts: %v", err)
	}
	var receipts []map[string]any
	if err := json.Unmarshal(body, &receipts); err != nil {
		r.fails("the receipts", "decode the run's receipts: %v", err)
	}
	var own []int
	for i, receipt := range receipts {
		if receipt["claim"] == token && receipt["subagent"] != true && receipt["side"] != true {
			own = append(own, i)
		}
	}
	if len(own) < 2 {
		r.fails("the receipts", "%s holds %d conversation receipts, want two to make one a copy of the other", token, len(own))
	}
	receipts[own[1]]["id"] = receipts[own[0]]["id"]
	r.writeEvidenceJSON("receipts-duplicate.json", receipts)
	compared := r.compare("duplicate-receipt", r.evidenceFileAt("agents.json"), "--receipts", r.evidenceFileAt("receipts-duplicate.json"))
	r.note("with %s's second receipt given the id of its first the comparator exited %d, printing %q", token, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the receipt control", compared, stepModelsRefusal{Code: "receipt-duplicate", Claim: token, File: "receipts-duplicate.json"})
}

func (r *stepModelsLive) stoppedTesterReads() (*stepModelsIssue, stepModelsStop, []stepModelsObservation, []int, int, int) {
	issue := r.issueNamed("B")
	token := string(issue.tester)
	stop, found := r.stopOf(issue, issue.tester)
	if !found {
		r.fails("the stop", "the chain stopped no task of %s, so the control has no reads of a stopped attempt to change", token)
	}
	reads := append([]stepModelsObservation(nil), r.observations...)
	var live []int
	asked, retired := -1, -1
	for i, seen := range reads {
		switch {
		case seen.Kind == "stop" && seen.Claim == token:
			asked = i
		case seen.Kind != "launch" || seen.Claim != token || seen.Attempt != stop.attempt:
		case seen.Ended || seen.Retired:
			retired = i
		default:
			live = append(live, i)
		}
	}
	if len(live) != 2 || asked == -1 || retired == -1 {
		r.fails("the reads", "%s holds %d live reads of its stopped attempt, a stop read %t and a read after the stop %t, want two, one and one", token, len(live), asked != -1, retired != -1)
	}
	slices.SortFunc(live, func(a, b int) int { return reads[a].AskedAt.Compare(reads[b].AskedAt) })
	return issue, stop, reads, live, asked, retired
}

func (r *stepModelsLive) controlRetiredBeforeEnd() {
	issue, stop, reads, live, asked, retired := r.stoppedTesterReads()
	line, found := stepModelsLineOf(issue.lines, claim.RoleTester, 2)
	if !found {
		r.fails("the stopped step", "`dispatch steps --issue %s` holds no record of the tester's attempt 2", issue.key)
	}
	end, err := time.Parse(time.RFC3339Nano, line.ended)
	from := reads[live[1]].AnsweredAt
	if err != nil || !end.After(from.Add(4*time.Microsecond)) {
		r.fails("the stopped step", "the record of %s's tester attempt 2 ends at %q, which leaves no time after its second live read at %s", issue.key, line.ended, from)
	}
	reads[asked].AskedAt, reads[asked].AnsweredAt = from.Add(time.Microsecond), from.Add(2*time.Microsecond)
	// The honest read after the stop shows the launch ended under its release, not retired, so the
	// control makes the moved read a retirement for the comparator to place against the end.
	reads[retired].AskedAt, reads[retired].AnsweredAt, reads[retired].Retired = from.Add(3*time.Microsecond), from.Add(4*time.Microsecond), true
	r.writeEvidenceJSON("observations-retired-before-end.json", reads)
	compared := r.compare("retired-before-end", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-retired-before-end.json"))
	r.note("with %s's stop answered and its launch read retired just after its second live read, before the record's end at %s, the comparator exited %d, printing %q",
		issue.tester, line.ended, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "live-at-both-reads: "))
	r.requireVerdicts("the end control", compared, []stepModelsWant{
		{comparison: "live-at-both-reads", issue: issue.key, task: stop.task, attempt: stop.attempt, codes: []string{"retired-read-before-end"}},
	})
}

func (r *stepModelsLive) controlLiveReadsOverlap() {
	issue, stop, reads, live, _, _ := r.stoppedTesterReads()
	reads[live[1]].AskedAt = reads[live[0]].AskedAt
	r.writeEvidenceJSON("observations-live-overlap.json", reads)
	compared := r.compare("live-overlap", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-live-overlap.json"))
	r.note("with %s's two live reads asked at one time the comparator exited %d, printing %q", issue.tester, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "live-at-both-reads: "))
	r.requireVerdicts("the overlap control", compared, []stepModelsWant{
		{comparison: "live-at-both-reads", issue: issue.key, task: stop.task, attempt: stop.attempt, codes: []string{"live-reads-overlap"}},
	})
}

func (r *stepModelsLive) controlObservationOrder() {
	reversed := slices.Clone(r.observations)
	slices.Reverse(reversed)
	r.writeEvidenceJSON("observations-reversed.json", reversed)
	compared := r.compare("observations-reversed", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-reversed.json"))
	r.note("with the observations in the reverse order the comparator exited %d, printing %q", compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "live-at-both-reads: "))
	r.requireVerdicts("the order control", compared, nil)
}

func (r *stepModelsLive) workflowChanged(issue *stepModelsIssue, name string, change func(attempt map[string]any) bool) ([][2]string, int) {
	r.t.Helper()
	files := r.compareWorkflowFiles()
	at := slices.IndexFunc(files, func(file [2]string) bool { return file[0] == issue.key })
	if at == -1 {
		r.fails("the workflow", "the comparison was given no workflow of %s", issue.key)
	}
	body, err := os.ReadFile(files[at][1])
	if err != nil {
		r.fails("the workflow", "read the workflow of %s: %v", issue.key, err)
	}
	var snapshot map[string]any
	if err := json.Unmarshal(body, &snapshot); err != nil {
		r.fails("the workflow", "decode the workflow of %s: %v", issue.key, err)
	}
	attempts, _ := snapshot["attempts"].([]any)
	changed := 0
	for _, value := range attempts {
		if held, _ := value.(map[string]any); held != nil && change(held) {
			changed++
		}
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		r.fails("the workflow", "encode the workflow of %s: %v", issue.key, err)
	}
	r.writeEvidence(name, encoded)
	given := slices.Clone(files)
	given[at][1] = r.evidenceFileAt(name)
	return given, changed
}

func (r *stepModelsLive) controlWorkflowWaiting() {
	issue := r.issueNamed("B")
	given, shown := r.workflowChanged(issue, "workflow-waiting.json", func(held map[string]any) bool {
		if _, reported := held["report"].(map[string]any); !reported || held["task"] != stepModelsCheckTask {
			return false
		}
		held["decision"] = "waiting"
		return true
	})
	if shown == 0 {
		r.fails("the workflow", "the workflow of %s holds no reported attempt of task %s to show waiting", issue.key, stepModelsCheckTask)
	}
	compared := r.compareWith("workflow-waiting", given, r.evidenceFileAt("agents.json"))
	r.note("with %d reported attempts of %s's task %s shown waiting, as Dispatch shows a test whose pass no longer stands, the comparator exited %d", shown, issue.key, stepModelsCheckTask, compared.code)
	r.requireVerdicts("the waiting control", compared, nil)
}

func (r *stepModelsLive) controlReportApplied() {
	issue := r.issueNamed("B")
	given, applied := r.workflowChanged(issue, "workflow-applied.json", func(held map[string]any) bool {
		report, _ := held["report"].(map[string]any)
		if report == nil {
			return false
		}
		report["status"] = "applied"
		return true
	})
	if applied == 0 {
		r.fails("the workflow", "the workflow of %s holds no report to show applied", issue.key)
	}
	compared := r.compareWith("report-applied", given, r.evidenceFileAt("agents.json"))
	r.note("with %d reports of %s shown applied, as Dispatch shows a report the daemon applied, the comparator exited %d", applied, issue.key, compared.code)
	r.requireVerdicts("the applied control", compared, nil)
}

func (r *stepModelsLive) controlAcceptanceTime() {
	issue := r.issueNamed("B")
	workflows := r.compareWorkflowFiles()
	logs := r.compareEventFiles()
	from := slices.IndexFunc(workflows, func(file [2]string) bool { return file[0] == issue.key })
	at := slices.IndexFunc(logs, func(file [2]string) bool { return file[0] == issue.key })
	if from == -1 || at == -1 {
		r.fails("the events", "the comparison was given no workflow or no events of %s", issue.key)
	}
	var snapshot struct {
		Attempts []struct {
			ID     string `json:"id"`
			Task   string `json:"task"`
			Report *struct {
				ID string `json:"id"`
			} `json:"report"`
			Step *struct {
				Task    string `json:"task"`
				Step    int    `json:"step"`
				Kind    string `json:"kind"`
				Attempt int    `json:"attempt"`
			} `json:"step"`
		} `json:"attempts"`
	}
	body, err := os.ReadFile(workflows[from][1])
	if err == nil {
		err = json.Unmarshal(body, &snapshot)
	}
	if err != nil {
		r.fails("the workflow", "read the workflow of %s: %v", issue.key, err)
	}
	run, receipt, record := "", "", ""
	for _, attempt := range snapshot.Attempts {
		if attempt.Task == stepModelsCheckTask && attempt.Report != nil && attempt.Step != nil {
			run, receipt = attempt.ID, attempt.Report.ID
			record = fmt.Sprintf("%s %s %d %s attempt %d", issue.key, attempt.Step.Task, attempt.Step.Step, attempt.Step.Kind, attempt.Step.Attempt)
			break
		}
	}
	if receipt == "" {
		r.fails("the workflow", "the workflow of %s holds no reported attempt of task %s with a record", issue.key, stepModelsCheckTask)
	}
	var events []map[string]any
	logged, err := os.ReadFile(logs[at][1])
	if err == nil {
		err = json.Unmarshal(logged, &events)
	}
	if err != nil {
		r.fails("the events", "read the events of %s: %v", issue.key, err)
	}
	moved := 0
	for _, event := range events {
		payload, _ := event["payload"].(map[string]any)
		if event["type"] != "workflow.report.accepted" || payload == nil || payload["receipt"] != receipt || payload["run"] != run {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, fmt.Sprint(event["created_at"]))
		if err != nil {
			r.fails("the events", "the acceptance of %s's report %s holds the time %v: %v", issue.key, receipt, event["created_at"], err)
		}
		event["created_at"] = created.Add(time.Second).Format(time.RFC3339Nano)
		moved++
	}
	if moved == 0 {
		r.fails("the events", "the events of %s hold no acceptance of the report %s of run %s", issue.key, receipt, run)
	}
	r.writeEvidenceJSON("events-acceptance-moved.json", events)
	given := slices.Clone(logs)
	given[at][1] = r.evidenceFileAt("events-acceptance-moved.json")
	compared := r.compareWithEvents("acceptance-moved", workflows, given, r.evidenceFileAt("agents.json"))
	r.note("with the acceptance of %s's report %s moved one second later in its events the comparator exited %d, printing %q", issue.key, receipt, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the acceptance control", compared, stepModelsRefusal{Code: "workflow-inconsistent", Issue: issue.key, File: workflows[from][1], Record: record})
	r.acceptanceDropped()
}

func (r *stepModelsLive) acceptanceDropped() {
	r.t.Helper()
	workflows, logs := r.compareWorkflowFiles(), r.compareEventFiles()
	for _, issue := range r.issues {
		from := slices.IndexFunc(workflows, func(file [2]string) bool { return file[0] == issue.key })
		at := slices.IndexFunc(logs, func(file [2]string) bool { return file[0] == issue.key })
		if from == -1 || at == -1 {
			r.fails("the events", "the comparison was given no workflow or no events of %s", issue.key)
		}
		run, receipt, ended, record, task, attempt := "", "", "", "", "", 0
		given, changed := r.workflowChanged(issue, "workflow-acceptance-dropped-"+issue.name+".json", func(held map[string]any) bool {
			report, _ := held["report"].(map[string]any)
			step, _ := held["step"].(map[string]any)
			if receipt != "" || report == nil || step == nil || report["status"] == "historical" {
				return false
			}
			launches, _ := held["launches"].([]any)
			for _, value := range launches {
				launch, _ := value.(map[string]any)
				end, _ := launch["ended_at"].(string)
				if launch == nil || launch["number"] != report["launch"] || launch["session"] != report["session"] || end == "" {
					continue
				}
				run, _ = held["id"].(string)
				receipt, _ = report["id"].(string)
				task, _ = step["task"].(string)
				number, _ := step["attempt"].(float64)
				attempt, ended = int(number), end
				record = fmt.Sprintf("%s %v %v %v attempt %v", issue.key, step["task"], step["step"], step["kind"], step["attempt"])
				step["ended_at"] = end
				return true
			}
			return false
		})
		if changed == 0 {
			continue
		}
		var events []map[string]any
		logged, err := os.ReadFile(logs[at][1])
		if err == nil {
			err = json.Unmarshal(logged, &events)
		}
		if err != nil {
			r.fails("the events", "read the events of %s: %v", issue.key, err)
		}
		dropped := slices.DeleteFunc(events, func(event map[string]any) bool {
			payload, _ := event["payload"].(map[string]any)
			return event["type"] == "workflow.report.accepted" && payload != nil && payload["receipt"] == receipt && payload["run"] == run
		})
		if len(dropped) == len(events) {
			r.fails("the events", "the events of %s hold no acceptance of the report %s of run %s", issue.key, receipt, run)
		}
		r.writeEvidenceJSON("events-acceptance-dropped.json", dropped)
		eventsGiven := slices.Clone(logs)
		eventsGiven[at][1] = r.evidenceFileAt("events-acceptance-dropped.json")
		steps := r.stepsFiles("acceptance-dropped", func(held *stepModelsIssue, lines []string) []string {
			if held != issue {
				return lines
			}
			line := stepModelsRunAt(lines, task, attempt)
			if line == -1 {
				r.fails("the steps answer", "the steps answer of %s holds no record of task %s attempt %d", issue.key, task, attempt)
			}
			words := strings.Split(lines[line], " ")
			words[10] = ended
			lines[line] = strings.Join(words, " ")
			return lines
		})
		compared := r.compareSteps("acceptance-dropped", steps, given, eventsGiven)
		r.note("with the acceptance of %s's report %s dropped from its events and the launch's end %s put in both views of %s, the comparator exited %d, printing %q",
			issue.key, receipt, ended, record, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
		r.requireRefused("the dropped acceptance control", compared, stepModelsRefusal{Code: "workflow-inconsistent", Issue: issue.key, File: given[from][1], Record: record})
		return
	}
	r.fails("the events", "no report of either issue names a launch that ended, so the control has no launch end to put in place of an acceptance")
}

func (r *stepModelsLive) controlScriptedRecords() {
	issue := r.issueNamed("A")
	workflows, logs := r.compareWorkflowFiles(), r.compareEventFiles()
	from := slices.IndexFunc(workflows, func(file [2]string) bool { return file[0] == issue.key })
	if from == -1 {
		r.fails("the workflow", "the comparison was given no workflow of %s", issue.key)
	}
	compared := r.compareSteps("steps-baseline", r.stepsFiles("baseline", nil), workflows, logs)
	r.note("with the steps answers the fixture read given to the comparator directly, it exited %d", compared.code)
	r.requireVerdicts("the scripted control's baseline", compared, nil)
	removed := ""
	given, changed := r.workflowChanged(issue, "workflow-unrecorded.json", func(held map[string]any) bool {
		record, _ := held["step"].(map[string]any)
		if record == nil || record["task"] != stepModelsTask || record["attempt"] != float64(1) {
			return false
		}
		removed, _ = held["id"].(string)
		delete(held, "step")
		return true
	})
	if changed != 1 {
		r.fails("the workflow", "the workflow of %s holds %d records of task %s attempt 1, want one", issue.key, changed, stepModelsTask)
	}
	key := fmt.Sprintf("%s %s 1 step attempt 1", issue.key, stepModelsTask)
	edit := func(name string, change func(lines []string, line int) []string) [][2]string {
		return r.stepsFiles(name, func(held *stepModelsIssue, lines []string) []string {
			if held != issue {
				return lines
			}
			line := stepModelsRunAt(lines, stepModelsTask, 1)
			if line == -1 {
				r.fails("the steps answer", "the steps answer of %s holds no record of task %s attempt 1", issue.key, stepModelsTask)
			}
			return change(lines, line)
		})
	}
	unrecorded := edit("unrecorded", func(lines []string, line int) []string {
		return stepModelsRecount(slices.Delete(lines, line, line+1), -1)
	})
	compared = r.compareSteps("unrecorded", unrecorded, given, logs)
	r.note("with %s's first implementer record removed from both its workflow and its steps answer, its attempt %s and report kept, the comparator exited %d, printing %q",
		issue.key, removed, compared.code, stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the unrecorded control", compared, stepModelsRefusal{Code: "workflow-inconsistent", Issue: issue.key, File: given[from][1], Record: removed})
	twice := edit("twice", func(lines []string, line int) []string {
		return stepModelsRecount(slices.Insert(lines, line+1, lines[line]), 1)
	})
	compared = r.compareSteps("twice", twice, workflows, logs)
	r.note("with the row of %s printed twice in the steps answer the comparator exited %d, printing %q", key, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the twice control", compared, stepModelsRefusal{Code: "workflow-records", Issue: issue.key, File: workflows[from][1], Record: key})
}

func (r *stepModelsLive) controlRetiredUnended() {
	issue, stop, reads, _, _, retired := r.stoppedTesterReads()
	premature, later := reads[retired], stepModelsLaunchState(reads[retired])
	premature.Retired, premature.Ended = true, false
	kept := stepModelsStopReads([]stepModelsObservation{premature, reads[retired]})
	if len(kept) == 0 || kept[0] != premature {
		r.fails("the kept reads", "of a read after %s's stop showing its launch retired with no end and the run's own later read, the poll kept %d reads, and the first is not the premature one", issue.tester, len(kept))
	}
	r.note("of the premature read and the run's own later read, the poll kept %d: a read that shows the launch retired reaches the comparator", len(kept))
	reads = append(slices.Delete(reads, retired, retired+1), kept...)
	r.writeEvidenceJSON("observations-retired-unended.json", reads)
	compared := r.compare("retired-unended", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-retired-unended.json"))
	r.note("with the poll after %s's stop seeing its launch retired with no end before the run's own later read, which saw it %s, the comparator exited %d, printing %q", issue.tester, later, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "live-at-both-reads: "))
	r.requireVerdicts("the unended control", compared, []stepModelsWant{
		{comparison: "live-at-both-reads", issue: issue.key, task: stop.task, attempt: stop.attempt, codes: []string{"retired-read-unended"}},
	})
}

func (r *stepModelsLive) controlEarlyRetirement() {
	issue := r.issueNamed("B")
	token := string(issue.tester)
	stop, found := r.stopOf(issue, issue.tester)
	if !found {
		r.fails("the stop", "the chain stopped no task of %s, so the control has no retirement read to move", token)
	}
	moved := append([]stepModelsObservation(nil), r.observations...)
	asked := slices.IndexFunc(moved, func(seen stepModelsObservation) bool { return seen.Kind == "stop" && seen.Claim == token })
	after := slices.IndexFunc(moved, func(seen stepModelsObservation) bool {
		return seen.Kind == "launch" && seen.Claim == token && seen.Attempt == stop.attempt && (seen.Ended || seen.Retired)
	})
	if asked == -1 || after == -1 {
		r.fails("the reads", "%s holds no stop read or no read of its stopped attempt after the stop", token)
	}
	// The honest read after the stop shows the launch ended under its release, not retired, so the
	// control makes the moved read a retirement asked when the stop was. That read was the run's only
	// ended read after the stop, so moving it also leaves the launch not observed ended.
	moved[after].AskedAt, moved[after].Retired = moved[asked].AskedAt, true
	r.writeEvidenceJSON("observations-early-retirement.json", moved)
	compared := r.compare("early-retirement", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-early-retirement.json"))
	r.note("with the read after %s's stop asked when the stop was asked the comparator exited %d, printing %q", token, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "live-at-both-reads: "))
	r.requireVerdicts("the retirement control", compared, []stepModelsWant{
		{comparison: "live-at-both-reads", issue: issue.key, task: stop.task, attempt: stop.attempt, codes: []string{"not-ended", "retired-read-before-stop"}},
	})
}

func (r *stepModelsLive) controlNotEnded() {
	issue, stop, reads, _, _, _ := r.stoppedTesterReads()
	token := string(issue.tester)
	before := len(reads)
	reads = slices.DeleteFunc(reads, func(seen stepModelsObservation) bool {
		return seen.Kind == "launch" && seen.Claim == token && seen.Attempt == stop.attempt && (seen.Ended || seen.Retired)
	})
	r.writeEvidenceJSON("observations-not-ended.json", reads)
	compared := r.compare("not-ended", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-not-ended.json"))
	r.note("with the %d reads after %s's stop that showed its launch ended removed, the comparator exited %d, printing %q", before-len(reads), token, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "live-at-both-reads: "))
	r.requireVerdicts("the not-ended control", compared, []stepModelsWant{
		{comparison: "live-at-both-reads", issue: issue.key, task: stop.task, attempt: stop.attempt, codes: []string{"not-ended"}},
	})
	// An ended read must be asked after the stop's answer: the same reads, asked at the moment the
	// stop was answered, do not show that the stop ended the launch. The answer, not the request, is
	// the boundary, so a checker that compared with the stop's request would pass these reads.
	moved := append([]stepModelsObservation(nil), r.observations...)
	asked := slices.IndexFunc(moved, func(seen stepModelsObservation) bool { return seen.Kind == "stop" && seen.Claim == token })
	if asked == -1 {
		r.fails("the reads", "%s holds no stop read, so the control has no ended read to move", token)
	}
	movedReads := 0
	for i, seen := range moved {
		if seen.Kind == "launch" && seen.Claim == token && seen.Attempt == stop.attempt && seen.Ended {
			moved[i].AskedAt, movedReads = moved[asked].AnsweredAt, movedReads+1
		}
	}
	if movedReads == 0 {
		r.fails("the reads", "%s holds no read of its stopped attempt that shows the launch ended", token)
	}
	r.writeEvidenceJSON("observations-ended-at-stop.json", moved)
	compared = r.compare("ended-at-stop", r.evidenceFileAt("agents.json"), "--observations", r.evidenceFileAt("observations-ended-at-stop.json"))
	r.note("with the %d reads after %s's stop that showed its launch ended asked when the stop was answered, the comparator exited %d, printing %q", movedReads, token, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "live-at-both-reads: "))
	r.requireVerdicts("the not-ended control", compared, []stepModelsWant{
		{comparison: "live-at-both-reads", issue: issue.key, task: stop.task, attempt: stop.attempt, codes: []string{"not-ended"}},
	})
}

func (r *stepModelsLive) controlWorkflowTwice() {
	issue := r.issueNamed("B")
	files := r.compareWorkflowFiles()
	at := slices.IndexFunc(files, func(file [2]string) bool { return file[0] == issue.key })
	if at == -1 {
		r.fails("the workflow", "the comparison was given no workflow of %s", issue.key)
	}
	compared := r.compareWith("workflow-twice", append(files, files[at]), r.evidenceFileAt("agents.json"))
	r.note("with the workflow of %s given twice the comparator exited %d, printing %q", issue.key, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the twice control", compared, stepModelsRefusal{Code: "workflow-twice", Issue: issue.key, File: files[at][1]})
	without := slices.Delete(slices.Clone(files), at, at+1)
	compared = r.compareWith("workflow-missing", without, r.evidenceFileAt("agents.json"))
	r.note("with no workflow of %s the comparator exited %d, printing %q", issue.key, compared.code,
		stepModelsLineWith(stepModelsOutputLines(compared.out), "UNKNOWN: "))
	r.requireRefused("the twice control", compared, stepModelsRefusal{Code: "workflow-missing", Issue: issue.key})
}

func stepModelsOutputLines(out string) []string {
	return strings.Split(strings.TrimRight(out, "\n"), "\n")
}

func stepModelsLineWith(lines []string, prefix string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], prefix) {
			return lines[i]
		}
	}
	return ""
}

type stepModelsCapture struct {
	name             string
	result           bool
	stream, projects string
	served           []servedResponse
	exit             string
}

func (r *stepModelsLive) runCaptures() {
	r.captures = map[string]*stepModelsCapture{}
	differ := r.captureClaude("capture-differ", stepModelsCaptureServed)
	r.captures[differ.name] = differ
	if differ.result {
		r.note("capture-differ wrote its result line, so capture-same does not run")
		return
	}
	same := r.captureClaude("capture-same", stepModelsClaudeModel)
	r.captures[same.name] = same
}

func (r *stepModelsLive) captureClaude(name, served string) *stepModelsCapture {
	t := r.t
	t.Helper()
	dir := t.TempDir()
	home, configDir, cwd := filepath.Join(dir, "home"), filepath.Join(dir, "claude"), filepath.Join(dir, "work")
	for _, made := range []string{home, configDir, cwd} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	standin := newStepModelsStandin(t, name, runtime.BackendClaude, served, stepModelsClaudeModel, stepModelsCaptureMarker,
		claim.Token(name), []stepModelsStep{{}}, nil, r.done, r.evidenceFileAt(name+"-requests.jsonl"))
	capture := &stepModelsCapture{name: name, stream: r.evidenceFileAt(name + "-stream.jsonl"), projects: r.evidenceFileAt(name + "-projects")}
	stdout, err := os.Create(capture.stream)
	if err != nil {
		t.Fatalf("create %s: %v", capture.stream, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.claude, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--permission-mode", "bypassPermissions", "--session-id", claudelaunch.NewSessionID())
	cmd.Dir = cwd
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}, claudelaunch.Environment(configDir)...)
	cmd.Env = append(cmd.Env, claudeStandinEnvironment(standin.url)...)
	cmd.Stdin = strings.NewReader(`{"type":"user","message":{"role":"user","content":"` + stepModelsCaptureMarker + `"}}` + "\n")
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = stdout, &stderr
	ran := cmd.Run()
	_ = stdout.Close()
	code := 0
	if ran != nil {
		var exit *exec.ExitError
		if !errors.As(ran, &exit) {
			code = -1
			stderr.WriteString("\n" + ran.Error() + "\n")
		} else {
			code = exit.ExitCode()
		}
	}
	capture.exit = fmt.Sprintf("exit %d\n%s\n", code, strings.Join(stepModelsLastLines(stderr.String(), 50), "\n"))
	r.writeEvidence(name+"-exit.txt", []byte(capture.exit))
	capture.served = standin.servedList()
	r.writeEvidenceJSON(name+"-served.json", capture.served)
	copied := r.keepProjects(filepath.Join(configDir, "projects"), capture.projects)
	lines, err := readStepModelsJSONLines(capture.stream)
	if err != nil {
		t.Errorf("read %s: %v", capture.stream, err)
	}
	capture.result = slices.ContainsFunc(lines, func(line stepModelsJSONLine) bool {
		var typed struct {
			Type string `json:"type"`
		}
		return json.Unmarshal(line.text, &typed) == nil && typed.Type == "result"
	})
	r.note("%s: Claude Code exited %d, its stream holds %d lines (result line %t), its stand-in served %d responses, %d transcripts kept under %s",
		name, code, len(lines), capture.result, len(capture.served), copied, capture.projects)
	for _, answered := range capture.served {
		r.note("  %s answered place %d of step %d (subagent %t, side %t, asked %q) for %s",
			answered.ID, answered.Place, answered.Step, answered.Subagent, answered.Side, answered.Asked, answered.Turn)
	}
	return capture
}

func (r *stepModelsLive) keepProjects(from, to string) int {
	copied := 0
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipAll
			}
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		copied++
		return copyEvidenceFile(path, filepath.Join(to, relative))
	})
	if err != nil {
		r.t.Errorf("keep the transcripts under %s: %v", from, err)
	}
	return copied
}

func stepModelsLastLines(text string, n int) []string {
	lines := stepModelsOutputLines(text)
	return lines[max(0, len(lines)-n):]
}

func (r *stepModelsLive) claudeCapture() {
	var capture *stepModelsCapture
	for _, name := range []string{"capture-differ", "capture-same"} {
		if attempt := r.captures[name]; attempt != nil && attempt.result {
			capture = attempt
			break
		}
	}
	if capture == nil {
		exit := ""
		if differ := r.captures["capture-differ"]; differ != nil {
			exit = differ.exit
		}
		r.fails("a capture's result", "no capture attempt wrote its result line, so no capture supplies the shapes; capture-differ-exit.txt:\n%s", exit)
	}
	lines, err := readStepModelsJSONLines(capture.stream)
	if err != nil {
		r.fails("the capture's stream", "read %s: %v", capture.stream, err)
	}
	hasInit, subagent := false, false
	ids := map[string]int{}
	for _, line := range lines {
		var shaped struct {
			Type            string `json:"type"`
			Subtype         string `json:"subtype"`
			ParentToolUseID any    `json:"parent_tool_use_id"`
			Message         struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		if json.Unmarshal(line.text, &shaped) != nil {
			continue
		}
		switch shaped.Type {
		case "system":
			hasInit = hasInit || shaped.Subtype == "init"
		case "assistant":
			if _, isString := shaped.ParentToolUseID.(string); isString {
				subagent = true
			}
			if shaped.Message.ID != "" {
				ids[shaped.Message.ID]++
			}
		}
	}
	var shared []string
	for id, count := range ids {
		if count >= 2 {
			shared = append(shared, fmt.Sprintf("%s on %d lines", id, count))
		}
	}
	slices.Sort(shared)
	r.note("%s supplies the shapes: a system init line %t, an assistant line of a subagent %t, response ids on two or more assistant lines %v",
		capture.name, hasInit, subagent, shared)
	if !hasInit || !subagent || len(shared) == 0 {
		r.fails("the capture's shapes", "%s's stream %s holds a system init line %t, an assistant line whose parent_tool_use_id is a string %t, "+
			"and %d response ids on two or more assistant lines; want all three", capture.name, capture.stream, hasInit, subagent, len(shared))
	}
}

func (r *stepModelsLive) setModelHeld() {
	differ := r.captures["capture-differ"]
	if differ == nil {
		r.fails("capture-differ", "capture-differ did not run")
	}
	if !differ.result {
		fmt.Println("set-model-held: unknown")
		r.note("capture-differ-exit.txt:\n%s", indentOutput(strings.TrimRight(differ.exit, "\n")))
		r.fails("set-model-held", "capture-differ wrote no result line, so no capture shows whether a transcript holds a set model that never answered: the stop rule applies")
	}
	answered := 0
	for _, served := range differ.served {
		if !served.main() {
			continue
		}
		answered++
		if served.Model != stepModelsCaptureServed {
			r.fails("the served list", "capture-differ's stand-in served %s for response %s, want %s for each", served.Model, served.ID, stepModelsCaptureServed)
		}
	}
	if answered == 0 {
		r.fails("the served list", "capture-differ's stand-in served no response of the conversation")
	}
	r.note("capture-differ's stand-in served %s for each of its %d responses of the conversation, so %s never answered",
		stepModelsCaptureServed, answered, stepModelsClaudeModel)
	if lines, err := readStepModelsJSONLines(differ.stream); err == nil {
		for _, line := range lines {
			var initLine struct {
				Type, Subtype, Model string
			}
			if json.Unmarshal(line.text, &initLine) == nil && initLine.Type == "system" && initLine.Subtype == "init" {
				fmt.Printf("init model: %s\n", initLine.Model)
			}
		}
	}
	var held []string
	err := filepath.WalkDir(differ.projects, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		lines, err := readStepModelsJSONLines(path)
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(r.evidence, path)
		for _, line := range lines {
			var value any
			if json.Unmarshal(line.text, &value) != nil {
				continue
			}
			for _, at := range stepModelsPathsHolding(value, stepModelsClaudeModel, "$") {
				held = append(held, fmt.Sprintf("%s:%d %s", relative, line.number, at))
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.fails("capture-differ's transcripts", "read the transcripts under %s: %v", differ.projects, err)
	}
	if len(held) == 0 {
		fmt.Println("set-model-held: none")
		r.fails("set-model-held", "no transcript of capture-differ holds %s at any path: the stop rule applies", stepModelsClaudeModel)
	}
	for _, at := range held {
		fmt.Printf("set-model-held: %s\n", at)
	}
}

func stepModelsPathsHolding(value any, want, at string) []string {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		var found []string
		for _, key := range keys {
			found = append(found, stepModelsPathsHolding(v[key], want, at+"."+key)...)
		}
		return found
	case []any:
		var found []string
		for i, item := range v {
			found = append(found, stepModelsPathsHolding(item, want, fmt.Sprintf("%s[%d]", at, i))...)
		}
		return found
	case string:
		if v == want {
			return []string{at}
		}
	}
	return nil
}

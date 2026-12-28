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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const stepModelsReply = "Standing by for the daemon's next task."

const stepModelsSubagentMarker = "STEP-MODELS-SUBAGENT"

const stepModelsSubagentReport = "The subagent ran the scratch check and reports that it printed nothing."

const stepModelsCaptureMarker = "STEP-MODELS-CAPTURE"

type servedResponse struct {
	Sequence  uint64    `json:"sequence,omitempty"`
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

type stepModelsStep struct {
	ended   bool
	verdict string
}

type stepModelsEvent struct {
	token    claim.Token
	step     int
	report   chan string
	decision stepModelsDecision
}

func (e stepModelsEvent) name() string {
	if e.report != nil {
		return "completion_report"
	}
	return "stopped_turn"
}

type stepModelsDecision struct {
	Request        uint64    `json:"request"`
	Classification string    `json:"classification"`
	PhaseMatch     bool      `json:"phaseMatch"`
	Continues      bool      `json:"continues"`
	Subagent       bool      `json:"subagent"`
	Side           bool      `json:"side"`
	SideQuestion   bool      `json:"sideQuestion"`
	HasTools       bool      `json:"hasTools"`
	ModelMatch     bool      `json:"modelMatch"`
	Step           int       `json:"step"`
	Place          int       `json:"place"`
	ScriptEnded    bool      `json:"scriptEnded"`
	ResponseID     string    `json:"responseID,omitempty"`
	StartedAt      time.Time `json:"startedAt"`
	EndedAt        time.Time `json:"endedAt"`
}

type stepModelsScriptState struct {
	Next    int  `json:"next"`
	Steps   int  `json:"steps"`
	Step    int  `json:"step"`
	Place   int  `json:"place"`
	InTurn  bool `json:"inTurn"`
	Asking  int  `json:"asking"`
	Running int  `json:"running"`
	Served  int  `json:"served"`
}

type stepModelsObservation struct {
	Sequence uint64                `json:"sequence"`
	At       time.Time             `json:"at"`
	Stage    string                `json:"stage"`
	Event    string                `json:"event,omitempty"`
	Decision stepModelsDecision    `json:"decision"`
	Script   stepModelsScriptState `json:"script"`
}

const stepModelsObservationLimit = 128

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

	mu                 sync.Mutex
	next, step, inStep int
	inTurn             bool
	list               []servedResponse
	asking             int
	running            int
	changed            chan struct{}
	requestSequence    uint64

	observationT        *testing.T
	observationPath     string
	observationMu       sync.Mutex
	observationSequence uint64
	observations        []stepModelsObservation
}

func newStepModelsStandin(t *testing.T, name string, harness runtime.Backend, served, asked, marker string, token claim.Token, steps []stepModelsStep,
	events chan<- stepModelsEvent, stopped <-chan struct{}, evidence string,
) *stepModelsStandin {
	t.Helper()
	s := &stepModelsStandin{
		modelStandin: &modelStandin{name: name}, token: token, harness: harness, served: served, asked: asked, marker: marker,
		steps: steps, events: events, stopped: stopped,
		observationT: t, observationPath: filepath.Join(evidence, "standin-observations-"+name+".json"),
	}
	s.observe("ready", "", stepModelsDecision{})
	s.serve(t, s)
	return s
}

func (s *stepModelsStandin) observe(stage, event string, decision stepModelsDecision) {
	s.observationMu.Lock()
	defer s.observationMu.Unlock()
	s.mu.Lock()
	script := stepModelsScriptState{
		Next: s.next, Steps: len(s.steps), Step: s.step + 1, Place: s.inStep,
		InTurn: s.inTurn, Asking: s.asking, Running: s.running, Served: len(s.list),
	}
	s.mu.Unlock()
	s.observationSequence++
	row := stepModelsObservation{Sequence: s.observationSequence, At: time.Now(), Stage: stage, Event: event, Decision: decision, Script: script}
	if s.observationSequence <= stepModelsObservationLimit {
		body, err := json.Marshal(struct {
			Claim  claim.Token           `json:"claim"`
			Record stepModelsObservation `json:"record"`
		}{Claim: s.token, Record: row})
		if err != nil {
			s.observationT.Errorf("encode the stand-in observation for %s: %v", s.token, err)
		} else {
			fmt.Fprintf(os.Stderr, "STEP_MODELS_OBSERVATION %s\n", body)
		}
	} else if s.observationSequence == stepModelsObservationLimit+1 {
		fmt.Fprintf(os.Stderr, "STEP_MODELS_OBSERVATION_LIMIT claim=%s limit=%d later_log_observations_omitted=true\n", s.token, stepModelsObservationLimit)
	}
	if len(s.observations) < stepModelsObservationLimit {
		s.observations = append(s.observations, row)
	} else {
		s.observations[(s.observationSequence-1)%stepModelsObservationLimit] = row
	}
	snapshot := struct {
		Claim     claim.Token             `json:"claim"`
		Sequence  uint64                  `json:"sequence"`
		Discarded uint64                  `json:"discarded"`
		Records   []stepModelsObservation `json:"records"`
	}{
		Claim: s.token, Sequence: s.observationSequence,
		Discarded: s.observationSequence - uint64(len(s.observations)), Records: s.observations,
	}
	body, err := json.Marshal(snapshot)
	if err == nil {
		err = os.WriteFile(s.observationPath+".tmp", append(body, '\n'), 0o600)
	}
	if err == nil {
		err = os.Rename(s.observationPath+".tmp", s.observationPath)
	}
	if err != nil {
		s.observationT.Errorf("write the stand-in observations for %s: %v", s.token, err)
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
	s.requestSequence++
	sequence := s.requestSequence
	partner := s.partner
	s.mu.Unlock()
	decision := stepModelsDecision{Request: sequence, StartedAt: requestedAt}
	defer func() {
		s.mu.Lock()
		s.asking--
		if s.changed != nil {
			close(s.changed)
			s.changed = nil
		}
		s.mu.Unlock()
		s.observe("request_finished", "", decision)
	}()
	turn := readStepModelsTurn([]byte(body))
	served := servedResponse{Sequence: sequence, Claim: string(s.token), Asked: turn.model, Model: s.served, Turn: turn.shape}
	if s.harness == runtime.BackendClaude {
		served.Subagent = strings.Contains(turn.firstUser, stepModelsSubagentMarker)
	} else {
		served.Subagent = strings.Contains(turn.system, subagentContext(stepModelsSubagentMarker))
	}
	served.Side = !served.Subagent && (turn.side || len(turn.tools) == 0 || (turn.model != "" && turn.model != s.asked))
	decision.PhaseMatch, decision.Continues = strings.Contains(turn.text, s.marker), turn.continues
	decision.Subagent, decision.Side = served.Subagent, served.Side
	decision.SideQuestion, decision.HasTools = turn.side, len(turn.tools) > 0
	decision.ModelMatch = turn.model == "" || turn.model == s.asked
	if served.main() {
		s.reported(turn.reports)
	}

	var answer stepModelsAnswer
	var turnEnded, completes, startsSubagent bool
	step := -1
	switch {
	case served.Subagent:
		decision.Classification = "subagent"
		s.observe("classified", "", decision)
		answer = s.text(stepModelsSubagentReport)
	case served.Side:
		decision.Classification = "side"
		s.observe("classified", "", decision)
		answer = s.text("PROCEEDING")
	default:
		var script stepModelsStep
		var place int
		step, script, place = s.place(turn)
		if place > 0 {
			served.Step, served.Place = step+1, place
		}
		decision.Classification = "main"
		decision.Step, decision.Place, decision.ScriptEnded = served.Step, served.Place, script.ended
		s.observe("classified", "", decision)
		completes = place == 3 && script.ended
		startsSubagent = place == 2
		report := ""
		if completes && s.events != nil {
			var told bool
			if report, told = s.reportOf(req.Context(), step, decision); !told {
				return
			}
		}
		answer, turnEnded = s.answerAt(turn.tools, script, place, report)
	}

	if completes && partner != nil {
		s.observe("partner_wait", "", decision)
		if !s.awaitQuiet(req.Context(), partner) {
			s.observe("partner_cancelled", "", decision)
			return
		}
		s.observe("partner_quiet", "", decision)
	}
	if startsSubagent {
		s.startedSubagent()
	}
	served.StartedAt = requestedAt
	s.observe("response_started", "", decision)
	served.ID = answer(w)
	served.EndedAt = time.Now()
	s.mu.Lock()
	s.list = append(s.list, served)
	s.mu.Unlock()
	decision.ResponseID, decision.EndedAt = served.ID, served.EndedAt
	s.observe("response_served", "", decision)
	if turnEnded && s.events != nil {
		s.tell(req.Context(), stepModelsEvent{token: s.token, step: step, decision: decision})
	}
}

func (s *stepModelsStandin) tell(asked context.Context, event stepModelsEvent) bool {
	s.observe("event_pending", event.name(), event.decision)
	select {
	case s.events <- event:
		s.observe("event_sent", event.name(), event.decision)
		return true
	case <-s.stopped:
		s.observe("event_stopped", event.name(), event.decision)
		return false
	case <-asked.Done():
		s.observe("event_cancelled", event.name(), event.decision)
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

func (s *stepModelsStandin) reportOf(asked context.Context, step int, decision stepModelsDecision) (string, bool) {
	report := make(chan string, 1)
	if !s.tell(asked, stepModelsEvent{token: s.token, step: step, report: report, decision: decision}) {
		return "", asked.Err() == nil
	}
	select {
	case told := <-report:
		s.observe("report_received", "completion_report", decision)
		return told, true
	case <-s.stopped:
		s.observe("report_stopped", "completion_report", decision)
		return "", true
	case <-asked.Done():
		s.observe("report_cancelled", "completion_report", decision)
		return "", false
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

func (s *stepModelsStandin) answerAt(offered []string, script stepModelsStep, place int, report string) (answer stepModelsAnswer, stoppedTurnEnded bool) {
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
		return s.blocks("tool_use", stepModelsToolUse(s.name+"-legion", s.toolName(offered, 2), s.input(completion))), false
	case place == 3:
		wait := map[string]any{"op": "declare_wait", "waiting_on": "the architect's stop of this step",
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
				standinIdentityPhase, "", []stepModelsStep{{ended: true}}, nil, nil, t.TempDir())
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
		standinIdentityPhase, "", []stepModelsStep{{ended: true}}, nil, nil, t.TempDir())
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
				standinIdentityPhase, "", []stepModelsStep{{ended: true}}, nil, nil, t.TempDir())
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
			standinIdentityPhase, "", []stepModelsStep{{ended: true}}, nil, nil, t.TempDir())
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
	stepModelsClaudeModel    = "claude-model"
	stepModelsClaudeSetModel = "anthropic/" + stepModelsClaudeModel
	stepModelsCaptureServed  = "claude-served-model"
)

const stepModelsEvidenceEnv = "LEGION_E2E_STEP_MODELS_EVIDENCE"

const (
	stepModelsEndedByAgent = "agent"
	stepModelsEndedByStop  = "TaskStopped"
)

const stepModelsTask = "a"

const stepModelsChainBound = 25 * time.Minute

const stepModelsStall = 8 * time.Minute

const stepModelsWait = 3 * time.Minute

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
	compared                                        *stepModelsCompared
	captures                                        map[string]*stepModelsCapture
	failedAt                                        string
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
	r.run("control-lower-one", r.controlLowerOne)
	r.run("control-wrong-settings", r.controlWrongSettings)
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
			r.t, r.d.t, r.dispatch.t = parent, parent, parent
			if t.Failed() {
				at := r.failedAt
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

func (r *stepModelsLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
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
		return stepModelsClaudeSetModel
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
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Project = "SM" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 4
	proof.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleTester: runtime.BackendClaude}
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
		architects:     map[claim.Token]*stepModelsArchitect{},
		seen:           map[claim.Token]api.OperatorClaim{},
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
	for _, binary := range []string{omp, claudeCode} {
		version, err := exec.Command(binary, "--version").Output()
		if err != nil {
			t.Fatalf("read the version of %s: %v", binary, err)
		}
		r.note("%s at %s", strings.TrimSpace(string(version)), binary)
	}

	r.dispatch = startHandoffDispatch(t, r.root)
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
	r.seed()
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
			map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &created)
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
	for _, issue := range r.issues {
		script := scripts[issue.name]
		lower := strings.ToLower(issue.name)
		implementer := "smimplementer" + lower
		implementerPane := newStepModelsStandin(t, implementer, runtime.BackendOmp, implementer+standinModelID, implementer+standinModelID,
			"Phase: "+string(phase.Implementing)+".", issue.implementer, script[0], r.events, r.done, r.evidence)
		testerPane := newStepModelsStandin(t, "smtester"+lower, runtime.BackendClaude, stepModelsClaudeModel, stepModelsClaudeModel,
			"Phase: "+string(phase.Testing)+".", issue.tester, script[1], r.events, r.done, r.evidence)
		implementerPane.pairWith(testerPane)
		testerPane.pairWith(implementerPane)
		r.panes[issue.implementer], r.panes[issue.tester] = implementerPane, testerPane
	}
	r.spare = newPaneStandin(t, stepModelsSpareProvider)
	t.Cleanup(func() { close(r.done) })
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
	r.rt.dispatchURL, r.rt.dispatchTokenFile = r.cfg.DispatchURL, r.cfg.DispatchTokenFile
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

func (r *stepModelsLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	for _, issue := range r.issues {
		if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return recordtest.WriteIssue(ctx, tx, r.records, record.Issue{
				Key: issue.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: issue.key, Project: r.cfg.Project,
				Title: issue.title, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: issue.rank, LastDispatchSeq: issue.lastSeq, HandedOver: true,
			})

		}); err != nil {
			t.Fatalf("seed %s: %v", issue.key, err)
		}
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, issue.key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", issue.key, err)
		}
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: issue.architect, Project: r.project, Tree: issue.key, Issue: issue.key, Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		}); err != nil {
			t.Fatalf("record the architect's unfinished launch on %s: %v", issue.key, err)
		}
		for _, token := range []claim.Token{issue.architect, issue.implementer, issue.tester} {
			writePrompt(t, r.cfg, token)
		}
	}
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
	o.workflowTokens, o.githubAPI = r.tokens, r.githubAPI
	o.environ = append(os.Environ(),
		toolEnv("claude")+"="+r.claude, toolEnv("bun")+"="+r.bun, claudePluginDirEnv+"="+r.pluginDir)
	o.environ = append(o.environ, tmuxBootEnviron(r.cfg.StateDir)...)
	return o
}

type stepModelsArchitect struct {
	session, secret string
	sh              *shim
}

func (r *stepModelsLive) meetArchitect(issue *stepModelsIssue) *stepModelsArchitect {
	t := r.top
	t.Helper()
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
	for _, issue := range r.issues {
		r.await(issue.key+" held for its stopped task", stepModelsWait, func() bool {
			got := r.d.state().Issues[issue.key]
			return string(got.Phase) == string(phase.Held) && got.HoldReason == string(record.HoldTaskStopped)
		})
		r.note("read back: %s stands held for its stopped task", issue.key)
	}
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
		map[string]string{"name": "plan.md", "content": planOf("implementer", "tester")}, http.StatusCreated, &created)
	if created.Artifact.ID == "" {
		r.fails("the plan's upload", "Dispatch answered the upload of %s's plan.md with no artifact id", issue.key)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: r.architectGrant(issue), Issue: issue.key, ArtifactID: created.Artifact.ID, Version: 1}, false)
	if status != http.StatusOK {
		r.fails("the plan's registration", "register_plan of %s's plan = %d %s, want 200", issue.key, status, body)
	}
	r.note("%s's architect gave version 1 of plan.md %s: task %s, steps implementer and tester", issue.key, created.Artifact.ID, stepModelsTask)
}

func (r *stepModelsLive) openGate(issue *stepModelsIssue) {
	r.t.Helper()
	r.dispatch.user(http.MethodPost, "/api/v1/artifacts/"+issue.spec+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: r.architectGrant(issue), Issue: issue.key, ArtifactID: issue.spec, Version: 1}, false)
	if status != http.StatusOK {
		r.fails("the gate's registration", "register_gate of %s = %d %s, want 200", issue.key, status, body)
	}
	var stands string
	r.await(issue.key+" to leave admitted once its gate opened", stepModelsWait, func() bool {
		stands = string(r.d.state().Issues[issue.key].Phase)
		return stands != "" && stands != string(phase.Admitted)
	})
	if stands != string(phase.Implementing) {
		r.fails("the first step", "%s's gate opened and it stands in %s, want implementing, its plan's first step", issue.key, stands)
	}
	r.note("%s's gate opened: %s stands in %s", issue.key, issue.key, stands)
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
		select {
		case event := <-r.events:
			stall.Reset(stepModelsStall)
			r.panes[event.token].observe("event_received", event.name(), event.decision)
			issue := r.issueOf(event.token)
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
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop",
		api.TaskStopRequest{GrantID: r.architectGrant(issue), Issue: issue.key, Task: stepModelsTask}, false)
	if status != http.StatusOK {
		r.fails("the stop of the task", "stop_task of %s's task %s = %d %s, want 200", issue.key, stepModelsTask, status, body)
	}
	r.note("%s's step %d ended its turn, and the claim sat idle with its stand-in settled: the architect stopped %s's task %s",
		event.token, event.step+1, issue.key, stepModelsTask)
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
		}
	}
	agents := map[string]stepModelsAgent{}
	for _, issue := range r.issues {
		for _, token := range []claim.Token{issue.implementer, issue.tester} {
			pane := r.panes[token]
			name := "transcript-" + string(token) + ".jsonl"
			if held, ok := r.seen[token]; !ok || held.SessionFile == "" {
				r.t.Errorf("the run saw no session file of %s, so the evidence holds no transcript of it", token)
			} else if err := copyEvidenceFile(held.SessionFile, r.evidenceFileAt(name)); err != nil {
				r.t.Errorf("keep the transcript of %s: %v", token, err)
			}
			var responseWindows [][2]time.Time
			for _, response := range pane.servedList() {
				if response.main() {
					responseWindows = append(responseWindows, [2]time.Time{response.StartedAt, response.EndedAt})
				}
			}
			agents[string(token)] = stepModelsAgent{Harness: pane.harness, Transcript: name, SetModel: r.setModelOf(pane), ResponseWindows: responseWindows}
		}
	}
	r.writeEvidenceJSON("agents.json", agents)
}

type stepModelsAgent struct {
	Harness         runtime.Backend `json:"harness"`
	Transcript      string          `json:"transcript"`
	SetModel        string          `json:"setModel"`
	ResponseWindows [][2]time.Time  `json:"responseWindows,omitempty"`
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
	start, end, err := r.readsOf(issue, line)
	if err != nil {
		r.fails("the step's two reads", "%v", err)
	}
	r.note("the daemon's log: the start read at %s (read %d of generation %d), the end read at %s (read %d), endedBy %q",
		start.ReadAt.Format(time.RFC3339Nano), start.Read, start.Generation, end.ReadAt.Format(time.RFC3339Nano), end.Read, end.EndedBy)
	if end.EndedBy != endedBy {
		r.fails("endedBy", "the end line of %s's %s attempt %d says endedBy %q, want %q", issue.key, role, attempt, end.EndedBy, endedBy)
	}
	n := pane.mainResponsesBetween(start.ReadAt, end.ReadAt)
	r.note("%s's stand-in served %d responses of its own conversation between the two reads", token, n)
	if n < 3 {
		r.fails("the served count", "%s's stand-in served %d responses of its own conversation between the step's reads, want at least 3", token, n)
	}
	want := fmt.Sprintf("%s=%d(100%%)", model, n)
	if line.setModel != model || line.answered != want {
		r.fails("the record's models", "the record of %s's %s attempt %d says set %s answered %s, want set %s answered %s",
			issue.key, role, attempt, line.setModel, line.answered, model, want)
	}
}

func stepModelsLineOf(lines []stepLine, role claim.Role, attempt int) (stepLine, bool) {
	for _, line := range lines {
		if line.kind == "step" && line.role == string(role) && line.attempt == attempt {
			return line, true
		}
	}
	return stepLine{}, false
}

type stepModelsRead struct {
	Msg        string    `json:"msg"`
	Issue      string    `json:"issue"`
	Task       string    `json:"task"`
	Kind       string    `json:"kind"`
	Place      int       `json:"place"`
	StartedAt  time.Time `json:"startedAt"`
	Side       string    `json:"side"`
	Generation uint64    `json:"generation"`
	Read       int64     `json:"read"`
	ReadAt     time.Time `json:"readAt"`
	EndedBy    string    `json:"endedBy"`
}

func (r *stepModelsLive) readsOf(issue *stepModelsIssue, line stepLine) (start, end stepModelsRead, err error) {
	started, err := time.Parse(time.RFC3339Nano, line.started)
	if err != nil {
		return start, end, fmt.Errorf("the record's start %q: %v", line.started, err)
	}
	reads, err := readStepModelsReads(r.evidenceFileAt("daemon.jsonl"))
	if err != nil {
		return start, end, err
	}
	var starts, ends []stepModelsRead
	for _, read := range reads {
		apart := read.StartedAt.Sub(started)
		if read.Issue != issue.key || read.Task != line.task || read.Kind != line.kind || read.Place != line.step ||
			apart <= -time.Microsecond || apart >= time.Microsecond {
			continue
		}
		switch read.Side {
		case "start":
			starts = append(starts, read)
		case "end":
			ends = append(ends, read)
		}
	}
	if len(starts) != 1 || len(ends) != 1 {
		return start, end, fmt.Errorf("the daemon's log holds %d start and %d end lines %q of %s's record %q, want one of each",
			len(starts), len(ends), usedReadMessage, issue.key, line.text)
	}
	return starts[0], ends[0], nil
}

func readStepModelsReads(path string) ([]stepModelsRead, error) {
	lines, err := readStepModelsJSONLines(path)
	if err != nil {
		return nil, err
	}
	var reads []stepModelsRead
	for _, raw := range lines {
		var read stepModelsRead
		if json.Unmarshal(raw.text, &read) == nil && read.Msg == usedReadMessage {
			reads = append(reads, read)
		}
	}
	if len(reads) == 0 {
		return nil, fmt.Errorf("the daemon's log %s holds no line %q among its %d lines", path, usedReadMessage, len(lines))
	}
	return reads, nil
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
	out  string
	code int
}

func (r *stepModelsLive) compare(agents string, extra ...string) stepModelsCompared {
	r.t.Helper()
	if !r.chained {
		r.fails("the chain", "the chain's turns did not reach both stops and each issue's records, so there is nothing to compare")
	}
	args := []string{filepath.Join(r.root, "scripts", "e2e", "step-models-check.sh")}
	for _, issue := range r.issues {
		args = append(args, "--issue", issue.key)
	}
	args = append(args, "--daemon-log", r.evidenceFileAt("daemon.jsonl"), "--agents", agents)
	out, code := r.personsShell().run([]string{r.personsPath}, "bash", append(args, extra...)...)
	return stepModelsCompared{out: string(out.stdout) + string(out.stderr), code: code}
}

func (r *stepModelsLive) comparison() stepModelsCompared {
	r.t.Helper()
	if r.compared == nil {
		compared := r.compare(r.evidenceFileAt("agents.json"))
		r.compared = &compared
		r.writeEvidence("compare.txt", []byte(compared.out))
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
}

func (r *stepModelsLive) controlLowerOne() {
	compared := r.compare(r.evidenceFileAt("agents.json"), "--lower-one")
	r.writeEvidence("compare-lower-one.txt", []byte(compared.out))
	lines := stepModelsOutputLines(compared.out)
	r.note("with --lower-one the comparator exited %d, printing %q and %q", compared.code,
		stepModelsLineWith(lines, "c-real: "), stepModelsLineWith(lines, "live-at-both-reads: "))
	if compared.code != 1 || !slices.Contains(lines, "c-real: FAIL") || !slices.Contains(lines, "live-at-both-reads: FAIL") {
		r.fails("the negative control", "with --lower-one the comparator exited %d, want 1 with both verdicts FAIL:\n%s", compared.code, compared.out)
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
	recorded, wrong := settings.SetModel, "another-provider/another-model"
	if strings.Contains(recorded, wrong) || strings.Contains(wrong, recorded) {
		r.fails("the other model", "the recorded model %s and the other model %s share their text", recorded, wrong)
	}
	settings.SetModel = wrong
	agents[implementer] = settings
	r.writeEvidenceJSON("agents-wrong-settings.json", agents)
	compared := r.compare(r.evidenceFileAt("agents-wrong-settings.json"))
	r.writeEvidence("compare-wrong-settings.txt", []byte(compared.out))
	r.note("with %s's setModel %s in a copy of agents.json the comparator exited %d", implementer, wrong, compared.code)
	namesBoth := slices.ContainsFunc(stepModelsOutputLines(compared.out), func(line string) bool {
		return strings.HasPrefix(line, "FAIL: ") && strings.Contains(line, recorded) && strings.Contains(line, wrong)
	})
	if compared.code != 1 || !namesBoth {
		r.fails("the second control", "with %s's setModel %s the comparator exited %d, want 1 with a FAIL line naming %s and %s:\n%s",
			implementer, wrong, compared.code, recorded, wrong, compared.out)
	}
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
		claim.Token(name), []stepModelsStep{{}}, nil, r.done, r.evidence)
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

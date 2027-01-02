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
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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
	token   claim.Token
	step    int
	report  chan string
	refused string
}

type stepModelsCopyRun struct {
	command, branch, shell, identity, output string
	isError, ran                             bool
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

	mu                    sync.Mutex
	next, step, inStep    int
	inTurn                bool
	identity, workingCopy string
	pullCopy              string
	copies                []stepModelsCopyRun
	list                  []servedResponse
	asking                int
	running               int
	changed               chan struct{}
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
		if place == 2 {
			s.keepCopyResult(step, turn.result)
		}
		if place == 4 && script.ended && turn.result != nil && turn.result.IsError && s.events != nil {
			refused := stepModelsEvent{token: s.token, step: step, refused: fmt.Sprintf("%q", blocksText(contentBlocks(turn.result.Content)))}
			if !s.tell(req.Context(), refused, &evidence) {
				return
			}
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
	case event.refused != "":
		kind = "report-refused"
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

func (s *stepModelsStandin) shellOf() (said, command string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.workingCopy != "":
		return "I will open this task's working copy, as the brief says.", s.workingCopy
	case s.step < len(s.copies) && s.copies[s.step].shell != "":
		return "I will move the issue's working copy to the head branch of the pull request, as the brief says.", s.copies[s.step].shell
	}
	return "I will run the scratch check of this step.", "true"
}

func (s *stepModelsStandin) setPullCopy(command string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pullCopy = command
}

func (s *stepModelsStandin) keepCopyResult(step int, result *requestBlock) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if result == nil || step < 0 || step >= len(s.copies) {
		return
	}
	s.copies[step].output, s.copies[step].isError, s.copies[step].ran = blocksText(contentBlocks(result.Content)), result.IsError, true
}

func (s *stepModelsStandin) copyRunOf(step int) (stepModelsCopyRun, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if step < 0 || step >= len(s.copies) {
		return stepModelsCopyRun{}, false
	}
	return s.copies[step], true
}

func stepModelsWorkingCopyIn(text string) string {
	at := strings.Index(text, " working-copy --branch ")
	if at < 0 {
		return ""
	}
	open, end := strings.LastIndex(text[:at], "`"), strings.Index(text[at:], "`")
	if open < 0 || end < 0 {
		return ""
	}
	return text[open+1 : at+end]
}

const (
	stepModelsBranchLine = "Your task's branch is "
	stepModelsPullBranch = "the head branch of "
)

func stepModelsBranchIn(text string) string {
	_, rest, found := strings.Cut(text, stepModelsBranchLine)
	if !found {
		return ""
	}
	for at := strings.IndexByte(rest, '.'); at >= 0; {
		if at+1 == len(rest) || rest[at+1] == ' ' || rest[at+1] == '\n' {
			return rest[:at]
		}
		next := strings.IndexByte(rest[at+1:], '.')
		if next < 0 {
			break
		}
		at += next + 1
	}
	return rest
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
		said, command := s.shellOf()
		return s.blocks("tool_use", anthropicText(said),
			stepModelsToolUse(s.name+"-shell", s.toolName(offered, 0), s.input(map[string]any{"command": command}))), false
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
		s.identity, s.workingCopy = stepModelsIdentityIn(turn.text), stepModelsWorkingCopyIn(turn.text)
		run := stepModelsCopyRun{command: s.workingCopy, branch: stepModelsBranchIn(turn.text), shell: s.workingCopy, identity: s.identity}
		if run.shell == "" && strings.HasPrefix(run.branch, stepModelsPullBranch) {
			run.shell = s.pullCopy
		}
		s.copies = append(s.copies, run)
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

type stepModelsTurn struct {
	model, system, firstUser, text string
	tools                          []string
	continues, side                bool
	reports                        int
	shape                          string
	result                         *requestBlock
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
	if at := slices.IndexFunc(blocks, func(block requestBlock) bool { return block.Type == "tool_result" }); at >= 0 {
		turn.result = &blocks[at]
	}
	for _, block := range blocks {
		turn.reports += strings.Count(block.Text, stepModelsSubagentReport) + strings.Count(string(block.Content), stepModelsSubagentReport)
	}
	turn.shape = stepModelsShape(request, blocks, turn.text)
	return turn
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

const stepModelsVerification = "implementation-proof"

const stepModelsCheckTask = "t"

const stepModelsChainBound = 75 * time.Second

const stepModelsStall = 30 * time.Second

const stepModelsWait = 30 * time.Second

const stepModelsBudget = 55 * time.Second

const stepModelsCaptureNeed = 10 * time.Second

func (r *stepModelsLive) bound(wait time.Duration) time.Duration {
	if left := time.Until(r.deadline); left < wait {
		return max(left, 0)
	}
	return wait
}

type stepModelsBudgetTransport struct {
	deadline time.Time
	next     http.RoundTripper
}

func (b stepModelsBudgetTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithDeadline(request.Context(), b.deadline)
	response, err := b.next.RoundTrip(request.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	response.Body = stepModelsBudgetBody{ReadCloser: response.Body, cancel: cancel}
	return response, nil
}

type stepModelsBudgetBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b stepModelsBudgetBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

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
	base, head, workspace          string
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
	sessions                                        map[claim.Token][]stepModelsSession
	captures                                        map[string]*stepModelsCapture
	failedAt                                        string
	apply                                           func(context.Context, string, string, intake.Fact) (intake.Result, error)
	stops                                           []stepModelsStop
	steps                                           map[string][2]int
	scripted                                        map[string][2][]string
	notes                                           *bytes.Buffer
	deadline                                        time.Time
	reported                                        map[claim.Token][]time.Time
	captureSkip                                     string
	budget                                          context.Context
}

func TestStepModelsLive(t *testing.T) {
	t.Parallel()
	r := newStepModelsLive(t)
	r.run("the-chain", r.driveChain)
	r.run("the-captures", r.runCaptures)
	r.run("scripted-records", r.scriptedRecords)
	r.run("omp-agent-ended-recorded", func() { r.recordHolds("A", claim.RoleImplementer, 2, stepModelsEndedByAgent) })
	r.run("claude-agent-ended-recorded", func() { r.recordHolds("A", claim.RoleTester, 2, stepModelsEndedByAgent) })
	r.run("omp-stopped-recorded", func() { r.recordHolds("A", claim.RoleImplementer, 3, stepModelsEndedByStop) })
	r.run("claude-stopped-recorded", func() { r.recordHolds("B", claim.RoleTester, 2, stepModelsEndedByStop) })
	r.run("claude-capture", r.claudeCapture)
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

func (r *stepModelsLive) note(format string, args ...any) {
	if r.notes == nil {
		r.liveProof.note(format, args...)
		return
	}
	fmt.Fprintf(r.notes, "   "+format+"\n", args...)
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
	started := time.Now()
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
		deadline:       started.Add(stepModelsBudget),
		reported:       map[claim.Token][]time.Time{},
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
	budget, spent := context.WithDeadline(context.Background(), r.deadline)
	t.Cleanup(spent)
	r.budget = budget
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
	}), client: &http.Client{Timeout: 10 * time.Second, Transport: stepModelsBudgetTransport{deadline: r.deadline, next: http.DefaultTransport}}}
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
	seed := r.initOrigin()
	for _, issue := range r.issues {
		r.initWorkspace(issue, seed)
	}
	r.serveGitHub()
	laidOut := time.Now()
	r.boot()
	booted := time.Now()
	for _, issue := range r.issues {
		r.architects[issue.architect] = r.meetArchitect(issue)
	}
	fmt.Printf("setup took %s of the test's budget of %s: the layout %s, the daemon's boot %s, the two architects %s\n",
		time.Since(started).Round(100*time.Millisecond), stepModelsBudget, laidOut.Sub(started).Round(100*time.Millisecond),
		booted.Sub(laidOut).Round(100*time.Millisecond), time.Since(booted).Round(100*time.Millisecond))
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
	r.dispatch.user(http.MethodPost, "/api/v2/projects",
		map[string]string{"key": r.cfg.Project, "name": "Step models chain"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPatch, "/api/v2/projects/"+r.cfg.Project,
		map[string]any{"default_repository": liveRepo}, http.StatusOK, nil)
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
		r.dispatch.approveTesterCheck(issue.key, stepModelsVerification)
		r.issues = append(r.issues, issue)
		r.note("issue %s: %s, %q, spec %s, pull request #%d", name, issue.key, issue.title, issue.spec, issue.number)
	}
}

func (r *stepModelsLive) mintReader() {
	r.t.Helper()
	var minted struct {
		Token string `json:"token"`
	}
	r.dispatch.user(http.MethodPost, "/api/v2/me/agent-tokens", map[string]string{"name": "step-models-reader"}, http.StatusCreated, &minted)
	if minted.Token == "" {
		r.t.Fatal("Dispatch minted the person a personal token with no plaintext")
	}
	r.reader = minted.Token
}

func (r *stepModelsLive) personsShell() cliShell {
	return cliShell{t: r.t, dir: r.cliHome, session: "ses_step_models_reader", base: r.dispatch.base, token: r.reader, bound: r.budget}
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
	fileGit := filepath.Join(r.work, "file-git")
	if err := os.MkdirAll(fileGit, 0o700); err != nil {
		r.t.Fatalf("make the directory of the panes' git %s: %v", fileGit, err)
	}
	wrapper := "#!/bin/sh\nif [ -n \"${GIT_ALLOW_PROTOCOL+set}\" ]; then GIT_ALLOW_PROTOCOL=\"$GIT_ALLOW_PROTOCOL:file\"; export GIT_ALLOW_PROTOCOL; fi\n" +
		"exec " + shellprefix.Word(fixturegit.CompiledGit(r.t)) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fileGit, "git"), []byte(wrapper), 0o700); err != nil {
		r.t.Fatalf("write the panes' git %s: %v", fileGit, err)
	}
	r.rt.environment = append(r.rt.environment, "PATH="+workerbin.Path(fileGit+string(filepath.ListSeparator)+os.Getenv("PATH"), r.cfg.StateDir))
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

func (r *stepModelsLive) initOrigin() string {
	t := r.t
	t.Helper()
	origin, seed := filepath.Join(r.work, "origin.git"), filepath.Join(r.work, "seed")
	r.gitRunner.Run(r.work, fixturegit.InitBare(origin, "main")...)
	r.gitRunner.Run(r.work, fixturegit.InitWorkTree(seed, "main")...)
	r.gitRunner.Run(seed, "git", "remote", "add", "origin", origin)
	r.gitRunner.Run(seed, "git", "commit", "--quiet", "--allow-empty", "-m", "base")
	r.gitRunner.Run(seed, "git", "push", "--quiet", "origin", "HEAD:refs/heads/main")
	clone := r.located(r.issues[0].key).Clone
	if err := os.MkdirAll(filepath.Dir(clone), 0o700); err != nil {
		t.Fatalf("make the parent of the shared clone %s: %v", clone, err)
	}
	r.gitRunner.Run(r.work, "jj", "git", "clone", "--colocate", origin, clone)
	r.gitRunner.Run(clone, "jj", "sparse", "set", "--clear", "-R", clone)
	r.gitRunner.Run(clone, "jj", "config", "set", "--repo", "git.abandon-unreachable-commits", "false", "-R", clone)
	return seed
}

func (r *stepModelsLive) located(key string) workspace.Workspace {
	r.t.Helper()
	located, err := workspace.Location(r.cfg.StateDir, ghrepo.MustParse(liveRepo), key)
	if err != nil {
		r.t.Fatalf("the daemon's layout of %s's working copy: %v", key, err)
	}
	return located
}

func (r *stepModelsLive) initWorkspace(issue *stepModelsIssue, seed string) {
	t := r.t
	t.Helper()
	located := r.located(issue.key)
	issue.workspace = r.rt.workDir(liveRepo, issue.key)
	if issue.workspace != located.Dir {
		t.Fatalf("%s's panes work in %s, and the daemon's layout puts its working copy at %s", issue.key, issue.workspace, located.Dir)
	}
	r.gitRunner.Run(seed, "git", "checkout", "--quiet", "--detach", "main")
	writeProofFile(t, filepath.Join(seed, "issue.txt"), "The change "+issue.key+" asks for.\n")
	r.gitRunner.Run(seed, "git", "add", "issue.txt")
	r.gitRunner.Run(seed, "git", "commit", "--quiet", "-m", "describe "+issue.key)
	issue.base = r.gitRunner.Run(seed, "git", "rev-parse", "HEAD")
	writeProofFile(t, filepath.Join(seed, "implementation.txt"), "The implementation of "+issue.key+".\n")
	r.gitRunner.Run(seed, "git", "add", "implementation.txt")
	r.gitRunner.Run(seed, "git", "commit", "--quiet", "-m", "implement "+issue.key)
	issue.head = r.gitRunner.Run(seed, "git", "rev-parse", "HEAD")
	branch, own := claim.IssueBranch(issue.key), claim.TaskBranch(issue.key, stepModelsTask)
	r.gitRunner.Run(seed, "git", "push", "--quiet", "origin", issue.base+":refs/heads/"+branch, issue.head+":refs/heads/"+own)
	clone := located.Clone
	r.gitRunner.Run(clone, "jj", "git", "fetch", "--branch", branch, "-R", clone)
	r.gitRunner.Run(clone, "jj", "bookmark", "track", branch+"@origin", "--ignore-working-copy", "-R", clone)
	held := strings.TrimSpace(r.gitRunner.Out(clone, "jj", "log", "-r", fmt.Sprintf("bookmarks(exact:%q) | remote_bookmarks(exact:%q) | present(%s)", own, own, issue.head),
		"--no-graph", "-T", `commit_id ++ "\n"`, "--ignore-working-copy", "-R", clone))
	if held != "" {
		t.Fatalf("before %s's brief runs its working-copy command, the shared clone %s already holds %s or its commit %s: %q", issue.key, clone, own, issue.head, held)
	}
	if err := os.MkdirAll(filepath.Dir(issue.workspace), 0o700); err != nil {
		t.Fatalf("make the parent of %s's working copy %s: %v", issue.key, issue.workspace, err)
	}
	r.gitRunner.Run(clone, "jj", "workspace", "add", issue.workspace, "--name", filepath.Base(issue.workspace), "-r", branch, "--sparse-patterns", "empty", "-R", clone)
	r.gitRunner.Run(issue.workspace, "jj", "sparse", "reset", "-R", issue.workspace)
	if stands := r.workspaceJJ(issue, "log", "-r", "@-", "--no-graph", "-T", "commit_id"); stands != issue.base {
		t.Fatalf("%s's working copy %s stands on %q, want %s, the commit %s holds", issue.key, issue.workspace, stands, issue.base, branch)
	}
	r.note("%s's working copy %s is a workspace of the shared clone %s on %s, the commit %s holds; %s on origin holds the implementer's commit %s, a child of it, which the shared clone does not hold until the brief's working-copy command fetches it",
		issue.key, issue.workspace, clone, issue.base, branch, own, issue.head)
	issueCopy := shellprefix.Word(issue.workspace)
	r.panes[issue.implementer].setPullCopy(fmt.Sprintf("jj -R %[1]s git fetch --branch %[2]s && jj -R %[1]s new %[3]s && jj -R %[1]s log -r @- --no-graph -T commit_id",
		issueCopy, shellprefix.Word(branch), shellprefix.Word(branch+"@origin")))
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
	base := r.workspaceJJ(r.issues[0], "log", "-r", "main@origin", "--no-graph", "-T", "commit_id")
	for _, issue := range r.issues {
		branch := claim.IssueBranch(issue.key)
		g.pulls = append(g.pulls, stepModelsPull{number: issue.number, branch: branch, head: issue.head})
		r.dispatch.seedCheckPull(r.budget, r.cfg.Project, issue.key, handoffRecordsPull{
			number: issue.number, branch: branch, head: issue.head, base: base,
		})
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
	ctx := r.budget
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
	next := r.d.client.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	r.d.client = &http.Client{Timeout: r.d.client.Timeout, Transport: stepModelsBudgetTransport{deadline: r.deadline, next: next}}
	r.note("Dispatch %s (database of its own), project %s with default repository %s, issues %s and %s; daemon at dispatch_url %s",
		r.dispatch.base, r.cfg.Project, liveRepo, r.issues[0].key, r.issues[1].key, r.cfg.DispatchURL)
}

func (r *stepModelsLive) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	o.workflowTokens, o.githubAPI, o.outboxSweep = r.tokens, r.githubAPI, stepModelsOutboxSweep
	o.environ = append(os.Environ(),
		toolEnv("claude")+"="+r.claude, toolEnv("bun")+"="+r.bun, claudePluginDirEnv+"="+r.pluginDir)
	o.environ = append(o.environ, tmuxBootEnviron(r.cfg.StateDir)...)
	o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.apply = apply
	}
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
	admitted := testwait.Holds(r.bound(stepModelsWait), 200*time.Millisecond, func() bool {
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
	r.await("the daemon's launch of "+string(issue.architect), r.bound(stepModelsWait), func() bool {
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
	r.checkLocalEnds()
	r.awaitStopRecorded()
	retired := time.Now()
	for _, issue := range r.issues {
		r.readSteps(issue, func() { r.stopsLeftNoLaunch(retired, false) })
	}
	r.stopLeftNoLaunch(retired)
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
	launched := testwait.Holds(r.bound(stepModelsWait), 100*time.Millisecond, func() bool {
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
	chainBound := r.bound(stepModelsChainBound)
	deadline := time.NewTimer(chainBound)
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
			issue := r.issueOf(event.token)
			if event.refused != "" {
				r.fails("the step's report", "the Legion tool refused the handoff_complete of %s's step %d: %s", event.token, event.step+1, event.refused)
			}
			if event.report != nil {
				r.settleIssue(issue, event.token)
				report := r.stepReport(issue, event)
				if event.token == issue.tester {
					shell := r.personsShell()
					shell.session, shell.token = r.seen[event.token].Session, r.dispatch.token
					verdict := r.panes[event.token].steps[event.step].verdict
					if verdict == "" {
						verdict = "pass"
					}
					shell.recordTesterCheck(r.root, issue.key, stepModelsVerification, issue.head, verdict)
				}
				r.reported[event.token] = append(r.reported[event.token], time.Now())
				event.report <- report
				continue
			}
			r.stopTask(issue, event)
			stopped[issue.name] = true
		case <-stall.C:
			ended(fmt.Sprintf("no stand-in told the driver anything for %s", stepModelsStall))
		case <-deadline.C:
			ended(fmt.Sprintf("the chain's bound of %s ran out (the test's budget is %s)", chainBound, stepModelsBudget))
		}
	}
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

func (r *stepModelsLive) settleIssue(issue *stepModelsIssue, token claim.Token) {
	r.t.Helper()
	other := issue.implementer
	if token == issue.implementer {
		other = issue.tester
	}
	pane := r.panes[other]
	ctx, cancel := context.WithTimeout(context.Background(), r.bound(stepModelsWait))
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
	} else {
		r.checkTaskCopy(issue, event.step)
		if event.step == 0 {
			r.pushPullHead(issue)
		}
	}
	r.keepSession(event.token, held)
	r.note("%s's step %d calls handoff_complete next, as session %s, with a %s report naming head %s",
		event.token, event.step+1, held.Session, word, issue.head)
	body := headBody(issue.key, word, issue.head)
	if event.token == issue.implementer {
		var withPull map[string]any
		if err := json.Unmarshal(body, &withPull); err != nil {
			r.fails("the implementation report", "decode %s's report: %v", issue.key, err)
		}
		withPull["pull_request"] = map[string]any{"repository": liveRepo, "number": issue.number}
		var err error
		body, err = json.Marshal(withPull)
		if err != nil {
			r.fails("the implementation report", "encode %s's report: %v", issue.key, err)
		}
	}
	return string(body)
}

func (r *stepModelsLive) pushPullHead(issue *stepModelsIssue) {
	r.t.Helper()
	head, seed := claim.IssueBranch(issue.key), filepath.Join(r.work, "seed")
	if _, err := r.within("the step's report", seed, "git", "push", "--quiet", "origin", issue.head+":refs/heads/"+head); err != nil {
		r.fails("the step's report", "push %s to %s on origin from %s: %v%s", issue.head, head, seed, err, stepModelsStderr(err))
	}
	r.note("%s's implementer report links pull request #%d, whose head branch %s now holds %s on origin, the commit the report names",
		issue.key, issue.number, head, issue.head)
}

func (r *stepModelsLive) checkTaskCopy(issue *stepModelsIssue, step int) {
	r.t.Helper()
	branch := claim.TaskBranch(issue.key, stepModelsTask)
	dir, err := workspace.TaskDir(issue.workspace, branch)
	if err != nil {
		r.fails("the brief's working copy", "the daemon's layout names no working copy of %s: %v", branch, err)
	}
	run, found := r.panes[issue.implementer].copyRunOf(step)
	if !found {
		r.fails("the brief's working copy", "the stand-in of %s's implementer saw no brief of step %d", issue.key, step+1)
	}
	if step > 0 {
		r.checkPullCopy(issue, step, run, dir, branch)
		return
	}
	switch {
	case run.command == "" || run.branch != "`"+branch+"`":
		r.fails("the brief's working copy", "the brief of %s's implementer step %d names the branch %q and the working-copy command %q; want `%s` and its working-copy command",
			issue.key, step+1, run.branch, run.command, branch)
	case !run.ran:
		r.fails("the brief's working copy", "%s's implementer step %d ran `%s`, and its stand-in saw no result of that shell call", issue.key, step+1, run.command)
	case run.isError || !slices.ContainsFunc(stepModelsOutputLines(run.output), func(line string) bool { return strings.TrimSpace(line) == dir }):
		r.fails("the brief's working copy", "%s's implementer step %d ran `%s`, which returned error %t and printed %q; want a line that is the directory %s",
			issue.key, step+1, run.command, run.isError, run.output, dir)
	}
	pushed := r.copyRead(dir, "jj", "log", "-r", stepModelsPushed(branch), "--no-graph", "-T", "commit_id", "--ignore-working-copy")
	stands := r.copyRead(dir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy")
	issueStands := r.copyRead(issue.workspace, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy")
	if stands != pushed || pushed != issue.head || issueStands != issue.base {
		r.fails("the brief's working copy", "%s's working copy %s stands on %s, and its %s@origin is %s; want both at %s, the commit the implementer's report names. The issue's working copy %s stands on %s; want %s. Before its report the implementer runs the working-copy command of its brief, which fetches %s and makes its own copy on it",
			issue.key, dir, stands, branch, pushed, issue.head, issue.workspace, issueStands, issue.base, branch)
	}
	r.note("%s's implementer step %d ran its brief's `%s`, which printed %s; that copy stands on %s, the commit %s@origin holds, and the issue's working copy stands on %s",
		issue.key, step+1, run.command, dir, stands, branch, issueStands)
}

func (r *stepModelsLive) checkPullCopy(issue *stepModelsIssue, step int, run stepModelsCopyRun, dir, own string) {
	r.t.Helper()
	pull, head := stepModelsPullBranch+fmt.Sprintf("%s#%d", liveRepo, issue.number), claim.IssueBranch(issue.key)
	switch {
	case run.branch != pull || run.command != "":
		r.fails("the brief's working copy", "the brief of %s's implementer step %d names the branch %q and the working-copy command %q; want %q and no command: each implementer report links the open pull request #%d, and a retry keeps the head branch of the pull request an earlier attempt reported",
			issue.key, step+1, run.branch, run.command, pull, issue.number)
	case !run.ran:
		r.fails("the brief's working copy", "%s's implementer step %d ran `%s`, and its stand-in saw no result of that shell call", issue.key, step+1, run.shell)
	case run.isError || !slices.ContainsFunc(stepModelsOutputLines(run.output), func(line string) bool { return strings.TrimSpace(line) == issue.head }):
		r.fails("the brief's working copy", "%s's implementer step %d ran `%s`, which returned error %t and printed %q; want a line that is %s, the commit %s, the head branch of pull request #%d, holds",
			issue.key, step+1, run.shell, run.isError, run.output, issue.head, head, issue.number)
	}
	var carried struct {
		Branch *string `json:"branch"`
	}
	if err := json.Unmarshal([]byte(run.identity), &carried); err != nil || carried.Branch != nil {
		r.fails("the brief's working copy", "the brief of %s's implementer step %d carries the report identity %q; want one with no branch: the retry reports from the issue's working copy on the head branch of pull request #%d, and a branch in the identity sends the Legion tool to that branch's own copy",
			issue.key, step+1, run.identity, issue.number)
	}
	issuePushed := r.copyRead(issue.workspace, "jj", "log", "-r", stepModelsPushed(head), "--no-graph", "-T", "commit_id", "--ignore-working-copy")
	issueStands := r.copyRead(issue.workspace, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy")
	pushed := r.copyRead(dir, "jj", "log", "-r", stepModelsPushed(own), "--no-graph", "-T", "commit_id", "--ignore-working-copy")
	stands := r.copyRead(dir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy")
	if issueStands != issuePushed || issuePushed != issue.head || stands != pushed || pushed != issue.head {
		r.fails("the brief's working copy", "%s's working copy %s stands on %s, and its %s@origin is %s; want both at %s, the commit the implementer's report names and the head of pull request #%d. The copy %s that step 1 made stands on %s, and its %s@origin is %s; want both at %s. Before its report a retry moves the issue's working copy onto the head branch of the pull request its brief names",
			issue.key, issue.workspace, issueStands, head, issuePushed, issue.head, issue.number, dir, stands, own, pushed, issue.head)
	}
	r.note("the brief of %s's implementer step %d names %s and no working-copy command; its stand-in ran `%s`, and the issue's working copy %s then stands on %s, the commit %s@origin holds; the copy %s that step 1 made stands on %s, the commit %s@origin holds",
		issue.key, step+1, pull, run.shell, issue.workspace, issueStands, head, dir, stands, own)
}

func (r *stepModelsLive) within(stage, in string, argv ...string) (string, error) {
	r.t.Helper()
	call, cancel := context.WithTimeout(r.budget, stepModelsRead)
	defer cancel()
	command := exec.CommandContext(call, argv[0], argv[1:]...)
	command.Dir, command.Env, command.WaitDelay = in, r.gitRunner.Env, time.Second
	out, err := command.Output()
	if call.Err() != nil {
		r.fails(stage, "run %s in %s: gave up waiting for it to exit when its bound ended: %v; one read has %s, inside the test's budget of %s",
			strings.Join(argv, " "), in, err, stepModelsRead, stepModelsBudget)
	}
	return strings.TrimSpace(string(out)), err
}

func (r *stepModelsLive) copyRead(in string, argv ...string) string {
	r.t.Helper()
	out, err := r.within("the brief's working copy", in, argv...)
	if err != nil {
		return fmt.Sprintf("<%s: %v%s>", strings.Join(argv, " "), err, stepModelsStderr(err))
	}
	return out
}

func stepModelsStderr(err error) string {
	var exited *exec.ExitError
	if errors.As(err, &exited) && len(exited.Stderr) > 0 {
		return ": " + strings.TrimSpace(string(exited.Stderr))
	}
	return ""
}

func stepModelsPushed(branch string) string {
	return fmt.Sprintf("remote_bookmarks(exact:%q, exact:\"origin\")", branch)
}

func (r *stepModelsLive) stopTask(issue *stepModelsIssue, event stepModelsEvent) {
	r.t.Helper()
	pane := r.panes[event.token]
	var state string
	settled := testwait.Holds(r.bound(stepModelsWait), 50*time.Millisecond, func() bool {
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
	if event.token == issue.implementer {
		r.checkTaskCopy(issue, event.step)
	}
	task, role := stepModelsTask, claim.RoleImplementer
	if event.token == issue.tester {
		task, role = stepModelsCheckTask, claim.RoleTester
	}
	var launches stepModelsTaskLaunches
	r.workflowOf(issue, &launches)
	current, found := launches.current(task, role)
	if !found {
		r.fails("the stop of the task", "before the stop, %s's workflow holds no current %s attempt of task %s with a launch", issue.key, role, task)
	}
	before := current.Launches[len(current.Launches)-1]
	if before.EndedAt != nil || before.Retired {
		r.fails("the stop of the task", "before the stop, launch %d of %s's current %s attempt %s has an end %t and is retired %t, want neither",
			before.Number, issue.key, role, current.ID, before.EndedAt != nil, before.Retired)
	}
	clock := time.Now()
	asked := clock.UTC()
	status, body := r.moveToBacklog(issue)
	if status != http.StatusOK {
		r.fails("the stop of the task", "the person's move of %s to Backlog = %d %s, want 200", issue.key, status, body)
	}
	r.note("%s's step %d ended its turn, and the claim sat idle with its stand-in settled: a person moved %s to Backlog, which stops its task %s",
		event.token, event.step+1, issue.key, task)
	stop := stepModelsStop{issue: issue, token: event.token, task: task, attempt: current.ID, launch: before.Number,
		session: before.Session, binding: before.BindingID, launches: launches.keys(), asked: asked, clock: clock}
	stop.localEnd, stop.record = r.watchLocalEnd(stop), r.watchStopRecord(stop)
	r.stops = append(r.stops, stop)
	r.note("the stop names launch %d of attempt %s, bound to session %s (binding %q)", before.Number, current.ID, before.Session, before.BindingID)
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

type stepModelsStop struct {
	issue         *stepModelsIssue
	token         claim.Token
	task, attempt string
	launch        uint64
	session       string
	binding       string
	launches      []stepModelsLaunchKey
	asked         time.Time
	clock         time.Time
	localEnd      <-chan stepModelsLocalEnd
	record        <-chan stepModelsStopRecord
}

type stepModelsLaunchKey struct {
	attempt string
	number  uint64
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

type stepModelsLocalEnd struct {
	ended *time.Time
	read  time.Time
	err   error
}

func (r *stepModelsLive) watchLocalEnd(stop stepModelsStop) <-chan stepModelsLocalEnd {
	until := stop.clock.Add(stepModelsLocalStopBound)
	if r.deadline.Before(until) {
		until = r.deadline
	}
	found := make(chan stepModelsLocalEnd, 1)
	go func() {
		bound, cancel := context.WithDeadline(r.budget, until)
		defer cancel()
		for {
			var ended *time.Time
			err := store.TransactWith(bound, r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `select execution_ended_at from task_agent_launches
					where issue = $1 and attempt = $2::uuid and launch = $3 and session = $4`,
					stop.issue.key, stop.attempt, int64(stop.launch), stop.session).Scan(&ended)
			})
			switch {
			case err == nil && ended != nil:
				found <- stepModelsLocalEnd{ended: ended, read: time.Now()}
				return
			case bound.Err() != nil:
				found <- stepModelsLocalEnd{}
				return
			case err != nil:
				found <- stepModelsLocalEnd{err: err}
				return
			}
			select {
			case <-bound.Done():
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	return found
}

func (r *stepModelsLive) checkLocalEnds() {
	r.t.Helper()
	for _, stop := range r.stops {
		local := <-stop.localEnd
		switch {
		case local.err != nil:
			r.fails("the stop's local end", "read the daemon's own record of launch %d of %s's attempt %s bound to session %s: %v",
				stop.launch, stop.issue.key, stop.attempt, stop.session, local.err)
		case local.ended == nil:
			r.fails("the stop's local end", "within %s of the stop request at %s, reads of the daemon's own store from the stop on found no end of launch %d of %s's attempt %s bound to session %s",
				stepModelsLocalStopBound, stop.asked.Format(time.RFC3339Nano), stop.launch, stop.issue.key, stop.attempt, stop.session)
		case local.ended.Before(stop.asked) || local.ended.After(stop.asked.Add(stepModelsLocalStopBound)):
			r.fails("the stop's local end", "the daemon's own store records the end of launch %d of %s's attempt %s at %s; want an end within %s after the stop request at %s",
				stop.launch, stop.issue.key, stop.attempt, local.ended.UTC().Format(time.RFC3339Nano), stepModelsLocalStopBound, stop.asked.Format(time.RFC3339Nano))
		}
		r.note("the daemon's own store records the end of launch %d of %s's stopped attempt %s %s after the stop request, and a read %s after the stop request found it",
			stop.launch, stop.issue.key, stop.attempt, local.ended.Sub(stop.asked).Round(time.Millisecond), local.read.Sub(stop.clock).Round(time.Millisecond))
	}
}

type stepModelsStopRecord struct {
	state, assertion, why string
	read                  time.Time
	err                   error
}

func (r *stepModelsLive) watchStopRecord(stop stepModelsStop) <-chan stepModelsStopRecord {
	until := stop.clock.Add(stepModelsWait)
	if r.deadline.Before(until) {
		until = r.deadline
	}
	found := make(chan stepModelsStopRecord, 1)
	go func() {
		seen := stepModelsStopRecord{state: "unread"}
		for {
			var snapshot stepModelsTaskLaunches
			read, cancel := context.WithDeadline(r.budget, until)
			err := r.readWorkflow(read, stop.issue, &snapshot)
			cancel()
			late := !time.Now().Before(until)
			switch {
			case err != nil && !late:
				found <- stepModelsStopRecord{err: err}
				return
			case err == nil:
				seen.state, seen.assertion, seen.why = stepModelsStoppedLaunch(stop, snapshot)
				seen.read = time.Now()
				if seen.assertion != "" || seen.state == "stopped" {
					found <- seen
					return
				}
			}
			if late {
				found <- seen
				return
			}
			time.Sleep(min(200*time.Millisecond, time.Until(until)))
		}
	}()
	return found
}

func (r *stepModelsLive) awaitStopRecorded() {
	r.t.Helper()
	for _, stop := range r.stops {
		record := <-stop.record
		switch {
		case record.err != nil:
			r.fails("the stopped launch's read", "%v", record.err)
		case record.assertion != "":
			r.fails(record.assertion, "%s", record.why)
		case record.state != "stopped":
			r.fails("the stopped launch's record", "within %s of the stop request at %s, reads of Dispatch from the stop on found launch %d of %s's stopped attempt %s %s; want it ended after the stop request, retired, and its record stopped",
				stepModelsWait, stop.asked.Format(time.RFC3339Nano), stop.launch, stop.issue.key, stop.attempt, record.state)
		}
		r.note("Dispatch records launch %d of %s's stopped attempt %s ended, retired and stopped %s after the stop request, in reads from the stop on",
			stop.launch, stop.issue.key, stop.attempt, record.read.Sub(stop.clock).Round(100*time.Millisecond))
	}
}

func stepModelsStoppedLaunch(stop stepModelsStop, snapshot stepModelsTaskLaunches) (state, assertion, why string) {
	held, lost := stepModelsStopHolds(stop, snapshot)
	if lost != "" {
		return "", "the stopped launch's identity", "after the stop, " + lost
	}
	launch := held.Launches[0]
	recorded := held.Step != nil && held.Step.Result == "stopped"
	switch {
	case launch.EndedAt != nil && launch.EndedAt.Before(stop.asked):
		return "", "the stopped launch's end", fmt.Sprintf("launch %d of the stopped attempt %s of %s ended at %s, before the stop request at %s, so that end is not the stop's",
			launch.Number, stop.attempt, stop.issue.key, launch.EndedAt.UTC().Format(time.RFC3339Nano), stop.asked.Format(time.RFC3339Nano))
	case (launch.Retired || recorded) && launch.EndedAt == nil:
		return "", "the stopped launch's end order", fmt.Sprintf("Dispatch shows launch %d of the stopped attempt %s of %s retired %t and its record stopped %t with no recorded end; a stopped launch is retired and recorded only with its matched end",
			launch.Number, stop.attempt, stop.issue.key, launch.Retired, recorded)
	case launch.Retired && held.Step != nil && !recorded:
		return "", "the stopped launch's record", fmt.Sprintf("Dispatch shows launch %d of the stopped attempt %s of %s retired at its end %s, and the same read shows that attempt's record %q; want stopped: Dispatch records a retired launch with no report stopped in the read that shows it retired",
			launch.Number, stop.attempt, stop.issue.key, launch.EndedAt.UTC().Format(time.RFC3339Nano), held.Step.Result)
	case recorded && !launch.Retired:
		return "", "the stopped launch's record", fmt.Sprintf("Dispatch shows the record of the stopped attempt %s of %s stopped, and the same read shows its launch %d not retired; want both: Dispatch records a launch with no report stopped only when it is retired, in the read that shows it retired",
			stop.attempt, stop.issue.key, launch.Number)
	case recorded:
		return "stopped", "", ""
	case launch.Retired:
		return "retired", "", ""
	case launch.EndedAt != nil:
		return "ended", "", ""
	}
	return "live", "", ""
}

func stepModelsStopHolds(stop stepModelsStop, snapshot stepModelsTaskLaunches) (*stepModelsTaskAttempt, string) {
	held, found := snapshot.attempt(stop.attempt)
	if !found || held.Task != stop.task || len(held.Launches) == 0 {
		return nil, fmt.Sprintf("%s's workflow holds no launch of the stopped attempt %s", stop.issue.key, stop.attempt)
	}
	if len(held.Launches) != 1 || held.Launches[0].Number != stop.launch || held.Launches[0].Session != stop.session ||
		held.Launches[0].BindingID != stop.binding {
		return &held, fmt.Sprintf("the stopped attempt %s of %s holds %s; want only launch %d bound to session %s (binding %q), the launch the stop named",
			stop.attempt, stop.issue.key, stepModelsLaunchList(held.Launches), stop.launch, stop.session, stop.binding)
	}
	return &held, ""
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

type stepModelsLaunchRead struct {
	Number    uint64     `json:"number"`
	Session   string     `json:"session"`
	BindingID string     `json:"binding_id"`
	EndedAt   *time.Time `json:"ended_at"`
	Retired   bool       `json:"retired"`
}

type stepModelsRecordRead struct {
	Result string `json:"result"`
}

type stepModelsTaskAttempt struct {
	ID         string `json:"id"`
	Task       string `json:"task"`
	Current    bool   `json:"current"`
	Definition struct {
		Role string `json:"role"`
	} `json:"definition"`
	Launches []stepModelsLaunchRead `json:"launches"`
	Step     *stepModelsRecordRead  `json:"step"`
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

func (s stepModelsTaskLaunches) current(task string, role claim.Role) (stepModelsTaskAttempt, bool) {
	for _, attempt := range s.Attempts {
		if attempt.Task == task && attempt.Current && attempt.Definition.Role == string(role) && len(attempt.Launches) > 0 {
			return attempt, true
		}
	}
	return stepModelsTaskAttempt{}, false
}

func (s stepModelsTaskLaunches) keys() []stepModelsLaunchKey {
	var keys []stepModelsLaunchKey
	for _, attempt := range s.Attempts {
		if attempt.Task != stepModelsTask && attempt.Task != stepModelsCheckTask {
			continue
		}
		for _, launch := range attempt.Launches {
			keys = append(keys, stepModelsLaunchKey{attempt: attempt.ID, number: launch.Number})
		}
	}
	return keys
}

const stepModelsLaunchWindow = 2*stepModelsProbeInterval + 2*launchBackoffFirst

func (r *stepModelsLive) stopLeftNoLaunch(retired time.Time) {
	r.t.Helper()
	until := retired.Add(stepModelsLaunchWindow)
	for {
		last := !time.Now().Before(until)
		r.stopsLeftNoLaunch(retired, last)
		if last {
			return
		}
		time.Sleep(min(200*time.Millisecond, time.Until(until)))
	}
}

func (r *stepModelsLive) stopsLeftNoLaunch(retired time.Time, note bool) {
	r.t.Helper()
	for _, stop := range r.stops {
		var snapshot stepModelsTaskLaunches
		r.workflowOf(stop.issue, &snapshot)
		r.stopLaunchesHeld(stop, snapshot, fmt.Sprintf("over %s after the wait for the retirement (two probes and two launch backoffs), ", time.Since(retired).Round(time.Second)), note)
	}
}

func (r *stepModelsLive) stopLaunchesHeld(stop stepModelsStop, snapshot stepModelsTaskLaunches, where string, note bool) {
	r.t.Helper()
	if _, lost := stepModelsStopHolds(stop, snapshot); lost != "" {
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
	held := snapshot.keys()
	var added []string
	for _, key := range held {
		if !slices.Contains(stop.launches, key) {
			added = append(added, fmt.Sprintf("launch %d of attempt %s", key.number, key.attempt))
		}
	}
	if attempts != want || len(added) != 0 {
		r.fails("the stopped task's launches", "%safter the stop of %s's task %s, Dispatch holds %d attempts of it and %d launches of the issue's two tasks, %d of them started since the stop (%s); want %d attempts and the %d launches the stop read, no launch after the stop",
			where, stop.issue.key, stop.task, attempts, len(held), len(added), strings.Join(added, "; "), want, len(stop.launches))
	}
	if note {
		r.note("%sthe stop of %s's task %s left %d attempts of it and the %d launches of the issue's two tasks the stop read, launch %d of attempt %s among them: the stop started no launch",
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

const stepModelsRead = 10 * time.Second

// stepModelsReadSpare is the part of the test's budget that the reads of the records leave for their last
// read: one read is two workflow requests and one run of the dispatch CLI, under two seconds on a loaded runner.
const stepModelsReadSpare = 3 * time.Second

func (r *stepModelsLive) readSteps(issue *stepModelsIssue, before func()) {
	r.t.Helper()
	want := stepModelsRuns[issue.name]
	// The last read starts while one read still fits the test's budget: a read that the budget cuts fails
	// the test at its own HTTP error and hides what the reads before it found. Each read that does not
	// hold is printed when it differs from the one before, so a cut read hides none of them.
	until := time.Now().Add(stepModelsWait)
	if last := r.deadline.Add(-stepModelsReadSpare); last.Before(until) {
		until = last
	}
	issue.readErr = fmt.Errorf("no read started: the test's budget of %s had less than %s left", stepModelsBudget, stepModelsReadSpare)
	var shown string
	read := func() bool {
		if !time.Now().Before(until) {
			return false
		}
		if r.readStepsOnce(issue, want, before) {
			return true
		}
		if seen := fmt.Sprintf("%v\n%s", issue.readErr, issue.printed); seen != shown {
			shown = seen
			fmt.Printf("   a read of `dispatch steps --issue %s` at %s did not hold:\n%s\n", issue.key, time.Now().UTC().Format(time.RFC3339Nano), indentOutput(strings.TrimSpace(seen)))
		}
		return false
	}
	if !testwait.Holds(time.Until(until), 2*time.Second, read) {
		r.fails("the read of the records", "`dispatch steps --issue %s` did not hold its %d records, each ended, by %s: %v\n%s",
			issue.key, want, until.UTC().Format(time.RFC3339Nano), issue.readErr, issue.printed)
	}
	r.note("`dispatch steps --issue %s` as the person:\n%s", issue.key, indentOutput(strings.TrimSpace(issue.printed)))
}

func (r *stepModelsLive) readStepsOnce(issue *stepModelsIssue, want int, before func()) bool {
	r.t.Helper()
	before()
	call, cancel := context.WithTimeout(r.budget, stepModelsRead)
	defer cancel()
	shell := r.personsShell()
	shell.bound = call
	shell.cut = func(why string) {
		r.fails("the read of the records", "%s; one read has %s, inside the test's budget of %s; the read before it: %v\n%s",
			why, stepModelsRead, stepModelsBudget, issue.readErr, issue.printed)
	}
	out, code := shell.bun(nil, dispatchCLI(r.root), "steps", "--issue", issue.key)
	issue.printed = string(out.stdout)
	if code != 0 {
		issue.readErr = fmt.Errorf("exit %d: %s%s", code, out.stdout, out.stderr)
		return false
	}
	issue.lines, issue.readErr = stepModelsRecords(issue.key, issue.printed, want)
	return issue.readErr == nil
}

// stepModelsRecords reads the records of the plan's tasks from one print of `dispatch steps --issue key`,
// and says why they do not hold: want of them, each ended. The planner's record is not one of them. The
// architect gives the plan, so the planner that Dispatch starts for the issue registers in some runs and not
// in others. A planner that never registered leaves a run whose launch has no session, and Dispatch lists
// that run with no end: the daemon binds its claim's next process to that same launch.
func stepModelsRecords(key, printed string, want int) ([]stepLine, error) {
	steps, err := parseSteps(key, printed)
	if err != nil {
		return nil, err
	}
	lines := slices.DeleteFunc(slices.Clone(steps.lines), func(line stepLine) bool {
		return line.role == string(claim.RolePlanner)
	})
	if len(lines) != want {
		return lines, fmt.Errorf("it holds %d records of the plan's tasks, want %d", len(lines), want)
	}
	for _, line := range lines {
		if line.ended == "running" {
			return lines, fmt.Errorf("the record %q is still running", line.text)
		}
	}
	return lines, nil
}

// stepModelsPrintedA is what `dispatch steps --issue SM33DABC-1` printed in a run of the chain whose
// planner never registered: the records of the plan's tasks had ended, and the planner's run had not.
const stepModelsPrintedA = `SM33DABC-1: 6 steps in 3 tasks
a 1 step implementer implementation attempt 1 implementer smimplementera/smimplementera-model 2027-01-02T06:11:20.676147Z 2027-01-02T06:11:27.702985Z passed set smimplementera/smimplementera-model answered unknown pr acme/widgets#13738045 at -..7d20fb0069
a 1 step implementer implementation attempt 2 implementer smimplementera/smimplementera-model 2027-01-02T06:11:31.939997Z 2027-01-02T06:11:33.633892Z passed set smimplementera/smimplementera-model answered unknown pr acme/widgets#13738045 at -..7d20fb0069
a 1 step implementer implementation attempt 3 implementer smimplementera/smimplementera-model 2027-01-02T06:11:37.744284Z 2027-01-02T06:11:40.435449Z stopped set smimplementera/smimplementera-model answered unknown
t 1 step tester testing attempt 1 tester anthropic/claude-model 2027-01-02T06:11:28.017036Z 2027-01-02T06:11:31.597368Z failed set claude-model answered unknown at 7d20fb0069..7d20fb0069
t 1 step tester testing attempt 2 tester anthropic/claude-model 2027-01-02T06:11:33.915825Z 2027-01-02T06:11:37.367484Z failed set claude-model answered unknown at 7d20fb0069..7d20fb0069
planner 1 step planner planning attempt 1 task-7f569b224f5a3668621f69bf - 2027-01-02T06:11:18.876Z running running set - answered running
`

func TestTheChainsRecordsLeaveOutAPlannerThatNeverRegistered(t *testing.T) {
	t.Parallel()
	const stoppedEnd = "2027-01-02T06:11:40.435449Z stopped"
	const testerAttempt2 = "t 1 step tester testing attempt 2 "
	var withoutTester2 []string
	for _, line := range strings.SplitAfter(stepModelsPrintedA, "\n") {
		if !strings.HasPrefix(line, testerAttempt2) {
			withoutTester2 = append(withoutTester2, line)
		}
	}
	for _, tc := range []struct {
		name, printed, fault string
	}{
		{"the print of a run whose planner never registered holds", stepModelsPrintedA, ""},
		{"a record of the plan's tasks that is still running fails",
			strings.Replace(stepModelsPrintedA, stoppedEnd, "running running", 1), "is still running"},
		{"a record of the plan's tasks that is missing fails",
			strings.Replace(strings.Join(withoutTester2, ""), "6 steps", "5 steps", 1), "it holds 4 records of the plan's tasks, want 5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.printed == stepModelsPrintedA && tc.fault != "" {
				t.Fatal("the case changes nothing of the print it starts from")
			}
			lines, err := stepModelsRecords("SM33DABC-1", tc.printed, stepModelsRuns["A"])
			switch {
			case tc.fault == "" && err != nil:
				t.Fatalf("the records do not hold: %v", err)
			case tc.fault == "" && len(lines) != stepModelsRuns["A"]:
				t.Fatalf("the read gives %d records, want %d", len(lines), stepModelsRuns["A"])
			case tc.fault != "" && (err == nil || !strings.Contains(err.Error(), tc.fault)):
				t.Fatalf("the read answers %v, want an error that says %q", err, tc.fault)
			}
		})
	}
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
	for _, issue := range r.issues {
		for _, token := range []claim.Token{issue.implementer, issue.tester} {
			kept := r.sessions[token]
			if len(kept) == 0 {
				r.t.Errorf("the run saw no session file of %s, so the evidence holds no transcript of it", token)
			}
			for i, held := range kept {
				name := fmt.Sprintf("transcript-%s-%d.jsonl", token, i+1)
				if err := copyEvidenceFile(held.File, r.evidenceFileAt(name)); err != nil {
					r.t.Errorf("keep the transcript of %s's session %s: %v", token, held.Session, err)
				}
			}
		}
	}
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

func (r *stepModelsLive) recordHolds(issueName string, role claim.Role, attempt int, endedBy string) {
	r.reachedRecords()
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
	if want := stepModelsRecordedModel(pane); line.model != want {
		r.fails("the record's model", "the record of %s's %s attempt %d names the model %s, want the model its stand-in served, %s",
			issue.key, role, attempt, line.model, want)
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

func stepModelsRecordedModel(pane *stepModelsStandin) string {
	provider := pane.name
	if pane.harness == runtime.BackendClaude {
		provider = "anthropic"
	}
	return provider + "/" + pane.served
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

func (r *stepModelsLive) scriptedRecords() {
	r.reachedRecords()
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
			}
		}
		if why := stepModelsTesterGate(issue.lines, r.reported[issue.implementer]); why != "" {
			r.fails("the gate of each tester attempt", "%s: %s", issue.key, why)
		}
		if len(issue.lines) != scripted {
			r.fails("the scripted records", "`dispatch steps --issue %s` holds %d records, want %d, one for each scripted attempt:\n%s", issue.key, len(issue.lines), scripted, issue.printed)
		}
	}
}

func stepModelsTesterGate(lines []stepLine, released []time.Time) string {
	accepted := map[int]string{}
	for _, line := range lines {
		if line.kind == "step" && line.role == string(claim.RoleImplementer) && (line.result == "passed" || line.result == "failed") {
			accepted[line.attempt] = line.ended
		}
	}
	held := 0
	for _, line := range lines {
		if line.kind != "step" || line.role != string(claim.RoleTester) {
			continue
		}
		if line.attempt < 1 || line.attempt > len(released) {
			return fmt.Sprintf("the tester's attempt %d has no implementer report before it: the driver released %d", line.attempt, len(released))
		}
		ended, reported := accepted[line.attempt]
		if !reported {
			return fmt.Sprintf("the tester's attempt %d has no implementer report that Dispatch accepted before it", line.attempt)
		}
		acceptance, err := time.Parse(time.RFC3339Nano, ended)
		if err != nil {
			return fmt.Sprintf("Dispatch accepted the implementer's report %d at %q: %v", line.attempt, ended, err)
		}
		started, err := time.Parse(time.RFC3339Nano, line.started)
		if err != nil {
			return fmt.Sprintf("the tester's attempt %d starts at %q: %v", line.attempt, line.started, err)
		}
		release := released[line.attempt-1]
		if !acceptance.After(release) {
			return fmt.Sprintf("Dispatch accepted the implementer's report %d at %s, before the driver released it at %s",
				line.attempt, acceptance.UTC().Format(time.RFC3339Nano), release.UTC().Format(time.RFC3339Nano))
		}
		if !started.After(acceptance) {
			return fmt.Sprintf("the tester's attempt %d started at %s, before Dispatch accepted the implementer's report %d at %s",
				line.attempt, started.UTC().Format(time.RFC3339Nano), line.attempt, acceptance.UTC().Format(time.RFC3339Nano))
		}
		held++
	}
	if held == 0 {
		return "the records hold no tester attempt, so no gate was held"
	}
	return ""
}

func stepModelsCaptureSkip(chained bool, left time.Duration) string {
	if chained || left >= stepModelsCaptureNeed {
		return ""
	}
	return fmt.Sprintf("skipped: the-chain failed and spent the test's budget of %s (%s left, a capture needs %s)",
		stepModelsBudget, max(left, 0).Round(time.Millisecond), stepModelsCaptureNeed)
}

func stepModelsRecordsReached(chained, chainFailed bool) (skip, fault string) {
	switch {
	case chained:
		return "", ""
	case chainFailed:
		return "not reached: the-chain failed before it read the records", ""
	}
	return "", "the-chain neither failed nor read the records"
}

func (r *stepModelsLive) reachedRecords() {
	r.t.Helper()
	skip, fault := stepModelsRecordsReached(r.chained, r.top.Failed())
	if fault != "" {
		r.fails("the chain's end", "%s", fault)
	}
	if skip != "" {
		r.t.Skip(skip)
	}
}

func stepModelsOutputLines(out string) []string {
	return strings.Split(strings.TrimRight(out, "\n"), "\n")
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
	if r.captureSkip = stepModelsCaptureSkip(r.chained, time.Until(r.deadline)); r.captureSkip != "" {
		r.t.Skip(r.captureSkip)
	}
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
	ctx, cancel := context.WithDeadline(context.Background(), r.deadline)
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
	if r.captureSkip != "" {
		r.t.Skip(r.captureSkip)
	}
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

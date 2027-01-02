//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const relaunchReportWithin = time.Minute

type busyRelaunchLive struct {
	liveAgentProof
	panes                         []*busyPane
	late, own, worker, root, task string
	home, profile, held           string
	overlays                      map[claim.Token][]string
	hindsight                     *hindsightStandin
	failedAt                      string
}

type busyPane struct {
	issue    string
	title    string
	at       phase.Phase
	role     claim.Role
	provider string
	recalls  bool
	token    claim.Token
	stand    *scriptedStandin
}

func (r *busyRelaunchLive) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	o.workflowTokens = &workflowTokenRecorder{}
	return o
}

func (r *busyRelaunchLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	for _, pane := range r.panes {
		r.board.show(pane.issue, "in_progress")
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		keys := make([]string, 0, len(r.panes))
		for _, pane := range r.panes {
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: pane.issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: pane.issue,
				Project: r.cfg.Project, Title: pane.title, Phase: pane.at, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			}, pane.at); err != nil {
				return err
			}
			keys = append(keys, pane.issue)
		}
		return r.admit(ctx, tx, keys...)
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, pane := range r.panes {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, pane.issue, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", pane.issue, err)
		}
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: pane.token, Project: r.project, Tree: pane.issue, Issue: pane.issue, Role: pane.role,
			Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("seeded-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record the claim %s: %v", pane.token, err)
		}
		if pane.role == claim.RoleArchitect {
			continue
		}
		if err := r.st.PutDelivery(ctx, pane.token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: startTask(pane.role), Generation: 1,
			Phase: pane.at, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the task %s's start left pending: %v", pane.token, err)
		}
	}
	for _, pane := range r.panes {
		r.note("seeded %s (%s, %s) with its claim %s mid-launch", pane.issue, pane.at, pane.role, pane.token)
	}
}

func (r *busyRelaunchLive) run(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.failedAt = t, ""
		started := time.Now()
		defer func() {
			r.t = parent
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

func (r *busyRelaunchLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

func (r *busyRelaunchLive) pane(issue string) *busyPane {
	r.t.Helper()
	for _, pane := range r.panes {
		if pane.issue == issue {
			return pane
		}
	}
	r.t.Fatalf("this proof drives no pane for %s", issue)
	return nil
}

func (r *busyRelaunchLive) deliver(token claim.Token, task string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		r.t.Fatalf("deliver %q to %s = %d %s, want 200", task, token, status, body)
	}
}

func (r *busyRelaunchLive) awaitQuiet(token claim.Token, within time.Duration) {
	r.t.Helper()
	if !r.quietWithin(token, within) {
		r.t.Fatalf("timed out after %s waiting for %s to hold no task and run no turn", within, token)
	}
}

func (r *busyRelaunchLive) quietWithin(token claim.Token, within time.Duration) bool {
	r.t.Helper()
	var since time.Time
	return testwait.Holds(within, 50*time.Millisecond, func() bool {
		held := r.claim(token)
		if claimHeldIn(held, supervise.StateFailed, nil) {
			r.t.Fatalf("%s failed; its workers' output is under %s", token, r.rt.paneLogs)
		}
		switch {
		case held.Pending != nil || !(claimHeldIn(held, supervise.StateReady, nil) || claimHeldIn(held, supervise.StateIdle, nil)):
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		case time.Since(since) >= liveSettle:
			return true
		}
		return false
	})
}

func (r *busyRelaunchLive) awaitReported(token claim.Token, kind string) {
	r.t.Helper()
	var kinds string
	r.await(fmt.Sprintf("%s's activity report to name %s", token, kind), relaunchReportWithin, func() bool {
		if err := r.st.Pool().QueryRow(context.Background(),
			"select activity_kinds from claims where token = $1", string(token)).Scan(&kinds); err != nil {
			r.t.Fatalf("read %s's activity report: %v", token, err)
		}
		return slices.Contains(strings.Split(kinds, ","), kind)
	})
	r.note("the claim row's activity report of this launch names %q", kinds)
}

func (r *busyRelaunchLive) writeOmpProfile() {
	t := r.t
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	var models, enabled strings.Builder
	models.WriteString("# Written by packages/daemon/internal/daemon/busy_relaunch_live_test.go.\nproviders:\n")
	for _, pane := range r.panes {
		fmt.Fprintf(&models, "  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n",
			pane.provider, pane.stand.url, pane.provider+standinModelID, pane.provider)
		fmt.Fprintf(&enabled, "  - %s\n", standinModel(pane.provider))
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), models.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/busy_relaunch_live_test.go.\n"+
			"enabledModels:\n"+enabled.String()+
			"startup:\n  setupWizard: false\n")
}

func (r *busyRelaunchLive) writeOverlays(work string) map[claim.Token][]string {
	t := r.t
	t.Helper()
	dir := filepath.Join(work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator,
		"# The operator's pane overlay (runtime.tmux.pi_config_files), which every pane names first.\nretry:\n  enabled: false\n")
	overlays := map[claim.Token][]string{}
	for _, pane := range r.panes {
		role := filepath.Join(dir, pane.provider+".yml")
		writeRoleOverlay(t, role, standinModel(pane.provider))
		overlays[pane.token] = []string{operator, role}
		if !pane.recalls {
			continue
		}
		memory := filepath.Join(dir, pane.provider+"-memory.yml")
		writeProofFile(t, memory, fmt.Sprintf("# The pane's memory overlay: Hindsight, at the run's own stand-in.\n"+
			"memory:\n  backend: hindsight\nhindsight:\n  apiUrl: %s\n  mentalModelsEnabled: false\n  autoRetain: false\n  recallCooldownMs: 0\n", r.hindsight.url))
		overlays[pane.token] = append(overlays[pane.token], memory)
	}
	return overlays
}

func subagentCall(marker string) map[string]any {
	return map[string]any{
		"context": subagentContext(marker),
		"tasks": []map[string]any{{
			"name": "DeepWorker", "agent": "deep-worker",
			"task":          "Run the scratch check in the workspace and report what it printed.",
			"solutionSpace": "one check: the command is given",
		}},
	}
}

func subagentContext(marker string) string {
	return "The scratch check of this proof, " + marker + "."
}

type scriptedStandin struct {
	*paneStandin

	mu               sync.Mutex
	subagentContexts []string
	rules            []*standinRule
	seen             []seenRequest
	stopped          chan struct{}
}

type standinRule struct {
	match func(seenRequest) bool
	spent bool
	call  *toolCall
	hold  *heldRequest
}

type toolCall struct {
	name  string
	input map[string]any
}

type seenRequest struct {
	at             time.Time
	last           string
	prompt         bool
	conversation   string
	side, subagent bool
}

func newScriptedStandin(t *testing.T, name string) *scriptedStandin {
	t.Helper()
	s := &scriptedStandin{paneStandin: &paneStandin{modelStandin: &modelStandin{name: name}}, stopped: make(chan struct{})}
	s.serve(t, s)
	t.Cleanup(func() { close(s.stopped) })
	return s
}

func (s *scriptedStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		s.paneStandin.ServeHTTP(w, req)
		return
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	at := time.Now()
	s.mu.Lock()
	seen := readStandinRequest(body, at, s.subagentContexts)
	rule := s.ruleFor(seen)
	seen.conversation = ""
	s.seen = append(s.seen, seen)
	id := fmt.Sprintf("toolu_%s_%d", s.name, len(s.seen))
	s.mu.Unlock()
	if rule != nil && rule.hold != nil && !rule.hold.take(req.Context(), s.stopped) {
		return
	}
	if rule != nil && rule.call != nil {
		streamAnthropicToolUse(w, s.name, id, rule.call.name, rule.call.input)
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	s.paneStandin.ServeHTTP(w, req)
}

func (s *scriptedStandin) ruleFor(seen seenRequest) *standinRule {
	if seen.side {
		return nil
	}
	for _, rule := range s.rules {
		if rule.spent || !rule.match(seen) {
			continue
		}
		rule.spent = true
		return rule
	}
	return nil
}

func (s *scriptedStandin) callTool(match func(seenRequest) bool, name string, input map[string]any) {
	called := map[string]any{"i": "Running the proof's step"}
	maps.Copy(called, input)
	s.mu.Lock()
	defer s.mu.Unlock()
	if context, ok := input["context"].(string); name == "task" && ok {
		s.subagentContexts = append(s.subagentContexts, context)
	}
	s.rules = append(s.rules, &standinRule{match: match, call: &toolCall{name: name, input: called}})
}

func (s *scriptedStandin) hold(match func(seenRequest) bool) *heldRequest {
	held := &heldRequest{arrived: make(chan struct{}), release: make(chan struct{})}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = append(s.rules, &standinRule{match: match, hold: held})
	return held
}

func promptCarrying(marker string) func(seenRequest) bool {
	return func(seen seenRequest) bool {
		return seen.prompt && !seen.side && !seen.subagent && strings.Contains(seen.last, marker)
	}
}

type heldRequest struct {
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
	at      time.Time
}

func (h *heldRequest) take(asked context.Context, stopped <-chan struct{}) bool {
	h.at = time.Now()
	close(h.arrived)
	select {
	case <-h.release:
		return true
	case <-stopped:
		return true
	case <-asked.Done():
		return false
	}
}

func (h *heldRequest) await(r *busyRelaunchLive, what string, within time.Duration) time.Time {
	r.t.Helper()
	select {
	case <-h.arrived:
		return h.at
	case <-time.After(within):
		r.t.Fatalf("timed out after %s waiting for %s", within, what)
		return time.Time{}
	}
}

func (h *heldRequest) let() {
	h.once.Do(func() { close(h.release) })
}

func readStandinRequest(body []byte, at time.Time, subagentContexts []string) seenRequest {
	seen := seenRequest{at: at, side: isSideQuestion(string(body))}
	var request struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &request) != nil || len(request.Messages) == 0 {
		return seen
	}
	system, _ := contentText(request.System)
	seen.subagent = slices.ContainsFunc(subagentContexts, func(context string) bool { return strings.Contains(system, context) })
	var conversation strings.Builder
	for _, message := range request.Messages {
		text, _ := contentText(message.Content)
		conversation.WriteString(text)
	}
	seen.conversation = conversation.String()
	newest := len(request.Messages) - 1
	for newest > 0 && isDateCwdReminder(request.Messages[newest].Content) {
		newest--
	}
	last := request.Messages[newest]
	text, prompted := contentText(last.Content)
	seen.last, seen.prompt = text, prompted && last.Role == "user"
	return seen
}

func contentText(content json.RawMessage) (string, bool) {
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return plain, true
	}
	var blocks []struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return "", false
	}
	var text strings.Builder
	prompted := false
	for _, block := range blocks {
		switch block.Type {
		case "text":
			text.WriteString(block.Text)
			prompted = true
		case "tool_result":
			result, _ := contentText(block.Content)
			text.WriteString(result)
		}
		text.WriteString("\n")
	}
	return text.String(), prompted
}

type standinIdentityCase struct {
	name     string
	system   json.RawMessage
	messages []map[string]any
	child    bool
}

const standinIdentityPhase = "Phase: implementing."

func standinIdentityCases(t *testing.T, marker string) []standinIdentityCase {
	t.Helper()
	context := subagentCall(marker)["context"].(string)
	parent := "⁂ Role\n## Principles\nWork on the assigned step.\n⁂ Tools\nUse the offered tools.\n"
	user := func(text string) map[string]any { return map[string]any{"role": "user", "content": text} }
	var cases []standinIdentityCase
	for _, shape := range []string{"string", "text-blocks"} {
		system := func(text string) json.RawMessage {
			t.Helper()
			var content any = text
			if shape == "text-blocks" {
				content = []map[string]any{
					{"type": "text", "text": "A preceding system block."},
					{"type": "text", "text": text},
					{"type": "text", "text": "A following system block."},
				}
			}
			encoded, err := json.Marshal(content)
			if err != nil {
				t.Fatal(err)
			}
			return bytes.ReplaceAll(encoded, []byte("T"), []byte(`\u0054`))
		}
		for _, row := range []struct {
			name     string
			system   string
			messages []map[string]any
			child    bool
		}{
			{name: "parent-principles", system: parent, messages: []map[string]any{user(standinIdentityPhase)}},
			{name: "parent-user-marker", system: parent, messages: []map[string]any{user(standinIdentityPhase + " " + marker)}},
			{name: "parent-user-context", system: parent, messages: []map[string]any{user(standinIdentityPhase + " " + context)}},
			{name: "parent-tool-history", system: parent, messages: []map[string]any{
				user(standinIdentityPhase),
				{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": "spawn", "name": "task", "input": subagentCall(marker)}}},
				{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": "spawn", "content": context}}},
				{"role": "assistant", "content": "The scratch check was reported."},
				user(standinIdentityPhase),
			}},
			{name: "system-marker-only", system: parent + marker, messages: []map[string]any{user(standinIdentityPhase)}},
			{name: "system-other-context", system: parent + subagentCall(marker + "-other")["context"].(string), messages: []map[string]any{user(standinIdentityPhase)}},
			{name: "child-context", system: parent + context + "\n\"quoted\" \\ path\n", messages: []map[string]any{user("Run the scratch check and report what it printed.")}, child: true},
		} {
			cases = append(cases, standinIdentityCase{
				name: shape + "/" + row.name, system: system(row.system), messages: row.messages, child: row.child,
			})
		}
	}
	return cases
}

func standinIdentityBody(t *testing.T, system any, messages []map[string]any) []byte {
	t.Helper()
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(map[string]any{
		"model": "identity-model", "system": system, "messages": messages, "stream": true, "max_tokens": 1024,
		"tools": []map[string]any{{"name": "bash"}, {"name": "task"}, {"name": "legion"}},
	}); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func TestScriptedStandinIdentifiesOnlyIssuedSystemContexts(t *testing.T) {
	t.Parallel()
	marker := `SUBAGENT-WORKER-"quoted"\path`
	for _, row := range standinIdentityCases(t, marker) {
		t.Run(row.name, func(t *testing.T) {
			stand := newScriptedStandin(t, "identity")
			stand.callTool(promptCarrying("IDENTITY-START"), "task", subagentCall(marker))
			stand.callTool(func(seen seenRequest) bool { return seen.subagent }, "child-check", map[string]any{"command": "true"})
			stand.callTool(promptCarrying(standinIdentityPhase), "bash", map[string]any{"command": "true"})
			response := httptest.NewRecorder()
			stand.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages",
				bytes.NewReader(standinIdentityBody(t, row.system, row.messages))))
			want := `"name":"bash"`
			if row.child {
				want = `"name":"child-check"`
			}
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), want) {
				t.Fatalf("child %t: got HTTP %d %s, want %s", row.child, response.Code, response.Body.String(), want)
			}
		})
	}
}

func TestScriptedStandinRetainsEachIssuedSubagentContext(t *testing.T) {
	t.Parallel()
	stand := newScriptedStandin(t, "identity")
	markers := []string{"SUBAGENT-WORKER-one", "SUBAGENT-ROOT-two", "SUBAGENT-AGAIN-two"}
	for _, marker := range markers {
		stand.callTool(promptCarrying(marker), "task", subagentCall(marker))
		response := httptest.NewRecorder()
		stand.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(standinIdentityBody(t,
			"⁂ Role\n## Principles\nWork on the assigned step.", []map[string]any{{"role": "user", "content": marker}}))))
		if !strings.Contains(response.Body.String(), `"name":"task"`) {
			t.Fatalf("%s did not emit its task call: %s", marker, response.Body.String())
		}
	}
	for _, marker := range markers {
		stand.callTool(func(seen seenRequest) bool { return seen.subagent }, "child-check", map[string]any{"command": "true"})
		response := httptest.NewRecorder()
		stand.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(standinIdentityBody(t,
			subagentCall(marker)["context"], []map[string]any{{"role": "user", "content": "Run the scratch check."}}))))
		if !strings.Contains(response.Body.String(), `"name":"child-check"`) {
			t.Fatalf("%s lost its issued context: %s", marker, response.Body.String())
		}
	}
}

type hindsightStandin struct {
	url string

	mu      sync.Mutex
	hold    time.Duration
	holdFor string
	recalls []hindsightRecall
}

type hindsightRecall struct {
	query    string
	at       time.Time
	held     time.Duration
	answered time.Time
	ended    time.Time
}

func (h hindsightRecall) describe(asked bool) string {
	switch {
	case !asked:
		return "no recall carrying the task"
	case h.answered.IsZero() && h.ended.IsZero():
		return fmt.Sprintf("a recall armed to be held %s, still held", h.held)
	case h.answered.IsZero():
		return fmt.Sprintf("a recall armed to be held %s, which the client gave up on %s after it came, at %s",
			h.held, h.ended.Sub(h.at).Round(100*time.Millisecond), h.ended.Format(time.RFC3339Nano))
	}
	return fmt.Sprintf("a recall armed to be held %s, answered %s after it came, at %s",
		h.held, h.answered.Sub(h.at).Round(100*time.Millisecond), h.answered.Format(time.RFC3339Nano))
}

func (h *hindsightStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/memories/recall") {
		_, _ = io.WriteString(w, `{"items":[],"results":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	var asked struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal(body, &asked)
	h.mu.Lock()
	var held time.Duration
	if h.holdFor != "" && strings.Contains(asked.Query, h.holdFor) {
		held, h.hold, h.holdFor = h.hold, 0, ""
	}
	index := len(h.recalls)
	h.recalls = append(h.recalls, hindsightRecall{query: asked.Query, at: time.Now(), held: held})
	h.mu.Unlock()
	if held > 0 {
		select {
		case <-time.After(held):
		case <-req.Context().Done():
			h.mu.Lock()
			h.recalls[index].ended = time.Now()
			h.mu.Unlock()
			return
		}
	}
	h.mu.Lock()
	h.recalls[index].answered = time.Now()
	h.recalls[index].ended = h.recalls[index].answered
	h.mu.Unlock()
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"detail":"this stand-in keeps no memories"}`)
}

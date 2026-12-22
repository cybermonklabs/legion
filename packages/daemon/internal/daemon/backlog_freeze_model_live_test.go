//go:build e2e

// The model stand-in of the backlog freeze proof (TestBacklogFreezeInIssuePod,
// backlog_freeze_kind_live_test.go): the scripted model every pod's Oh My Pi reaches
// (freezeModel). It answers the implementer's task with the in-turn writer's foreground `bash`
// call, once the driver lets that turn take it, and the tester's message with the background
// writer's `async: true` call, and holds each turn open until the driver releases it.
// scripts/e2e/backlog-freeze-kind.sh lays this file over the candidate's tree with the driver.
package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/modelfake"
)

// freezeHoldBound is the longest the stand-in holds a turn open for the driver.
const freezeHoldBound = 30 * time.Minute

// freezeAgent is one agent the stand-in scripts, and what it has done.
type freezeAgent struct {
	// name is the writer it plays: "in-turn" or "background".
	name string
	// token is its claim, which its system prompt names as its own role topic (ownTopic).
	token string
	// marker is in the message that opens the turn the stand-in answers with the writer's call.
	marker string
	// command is the writer's shell command; async makes the call an Oh My Pi background job.
	command string
	async   bool
	// gated holds the turn's call until the driver lets it go (let).
	gated bool

	mu sync.Mutex
	// gate is closed by let; opened is when a turn holding the marker reached the stand-in.
	gate   chan struct{}
	opened time.Time
	// callID is the writer's call, issued at issued; resultAt is when its result came back.
	callID   string
	issued   time.Time
	resultAt time.Time
	result   string
	// held is when the stand-in began holding the turn open after the call's result, and
	// heldEnded when that hold ended; release ends every hold.
	held      time.Time
	heldEnded time.Time
}

// waiting is whether a turn holding the agent's marker is at the stand-in.
func (a *freezeAgent) waiting() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.opened.IsZero()
}

// heldSince is when the stand-in began holding the agent's turn open after its call, zero where
// it holds none.
func (a *freezeAgent) heldSince() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.held.IsZero() || !a.heldEnded.IsZero() {
		return time.Time{}
	}
	return a.held
}

// openAt is whether the agent's writer was its open turn's at move: for a foreground call, its
// result had not come back; for a background job, its turn was held open across the move.
func (a *freezeAgent) openAt(move time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.issued.IsZero() || a.issued.After(move) {
		return false
	}
	if !a.async {
		return a.resultAt.IsZero() || a.resultAt.After(move)
	}
	return !a.held.IsZero() && a.held.Before(move) && (a.heldEnded.IsZero() || a.heldEnded.After(move))
}

// freezeModel is the stand-in every pod's Oh My Pi reaches.
type freezeModel struct {
	t       *testing.T
	url     string
	dir     string
	agents  []*freezeAgent
	release chan struct{}
	once    sync.Once

	mu  sync.Mutex
	seq int
}

// serveFreezeModel starts the stand-in on host, which the pods reach, and records every request
// it takes under dir.
func serveFreezeModel(t *testing.T, host, dir string, agents []*freezeAgent) *freezeModel {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, a := range agents {
		a.gate = make(chan struct{})
		if !a.gated {
			close(a.gate)
		}
	}
	m := &freezeModel{t: t, dir: dir, agents: agents, release: make(chan struct{})}
	m.url = serveRoleProfileHTTP(t, host, host, m)
	return m
}

// agent is the agent that plays the writer name.
func (m *freezeModel) agent(name string) *freezeAgent {
	for _, a := range m.agents {
		if a.name == name {
			return a
		}
	}
	m.t.Fatalf("the stand-in scripts no %s agent", name)
	return nil
}

// let lets the gated agent's turn take its call.
func (m *freezeModel) let(name string) {
	a := m.agent(name)
	a.mu.Lock()
	defer a.mu.Unlock()
	select {
	case <-a.gate:
	default:
		close(a.gate)
	}
}

// releaseAll ends every hold, so each held turn ends.
func (m *freezeModel) releaseAll() {
	m.once.Do(func() { close(m.release) })
	for _, a := range m.agents {
		m.let(a.name)
	}
}

func (m *freezeModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	var messages roleProfileMessages
	kind := "turn"
	switch {
	case !strings.HasSuffix(req.URL.Path, "/v1/messages"):
		kind = "count"
	case json.Unmarshal(body, &messages) != nil:
		kind = "unreadable"
	case bytes.Contains(body, []byte(compactHandoffMarker)) || bytes.Contains(body, []byte(compactSummaryMarker)):
		kind = "summary"
	case bytes.Contains(body, []byte(roleProfileSkillHintMarker)):
		kind = "hint"
	case isSideQuestion(string(body)):
		kind = "side"
	}
	var a *freezeAgent
	if kind == "turn" {
		own := ownTopic(messages.systemText(), func(token string) bool {
			return slices.ContainsFunc(m.agents, func(a *freezeAgent) bool { return a.token == token })
		})
		for _, candidate := range m.agents {
			if candidate.token == own {
				a = candidate
			}
		}
	}
	m.mu.Lock()
	m.seq++
	seq := m.seq
	m.mu.Unlock()
	who := "other"
	if a != nil {
		who = a.name
	}
	_ = os.WriteFile(filepath.Join(m.dir, fmt.Sprintf("%04d-%s-%s.json", seq, kind, who)), body, 0o644)
	served := cmp.Or(messages.Model, "backlog-freeze-model")
	switch {
	case kind == "count":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
	case kind == "summary":
		streamAnthropicBlocks(w, served, "end_turn", anthropicText("The session so far: a backlog freeze proof's writer."))
	case kind == "hint":
		streamAnthropicBlocks(w, served, "max_tokens", anthropicText(""))
	case kind == "side":
		streamAnthropicBlocks(w, served, "end_turn", anthropicText("PROCEEDING"))
	case a == nil:
		streamAnthropicBlocks(w, served, "end_turn", anthropicText("Backlog freeze proof: nothing to do for this session."))
	default:
		m.answer(w, req, a, messages, served)
	}
}

// answer answers one turn request of a scripted agent. A turn its marker opens takes the writer's
// call once, after the agent's gate; the call's result is held open until the driver releases
// it, so the agent stays in its turn; every other request ends its turn.
func (m *freezeModel) answer(w http.ResponseWriter, req *http.Request, a *freezeAgent, messages roleProfileMessages, served string) {
	results := lastToolResults(messages)
	a.mu.Lock()
	callID := a.callID
	a.mu.Unlock()
	if callID != "" {
		if text, ours := results[callID]; ours {
			a.mu.Lock()
			if a.resultAt.IsZero() {
				a.resultAt, a.result = time.Now(), text
			}
			a.held = time.Now()
			a.mu.Unlock()
			event := anthropicHead(w, served)
			freezeHold(req.Context(), event, m.release)
			a.mu.Lock()
			a.heldEnded = time.Now()
			a.mu.Unlock()
			anthropicTail(event, "end_turn", anthropicText("Backlog freeze proof: the writer ran, and the turn ends here."))
			return
		}
		streamAnthropicBlocks(w, served, "end_turn", anthropicText("Backlog freeze proof: the writer is started already."))
		return
	}
	if len(results) > 0 || !strings.Contains(messages.userText(), a.marker) {
		streamAnthropicBlocks(w, served, "end_turn", anthropicText("Backlog freeze proof: no act is due in this turn."))
		return
	}
	a.mu.Lock()
	if a.opened.IsZero() {
		a.opened = time.Now()
	}
	a.mu.Unlock()
	event := anthropicHead(w, served)
	select {
	case <-a.gate:
	case <-req.Context().Done():
		return
	case <-m.release:
		anthropicTail(event, "end_turn", anthropicText("Backlog freeze proof: the run ended before this turn's act."))
		return
	}
	id := fmt.Sprintf("freeze_%s_%d", strings.ReplaceAll(a.name, "-", "_"), time.Now().UnixNano())
	input := map[string]any{"command": a.command, "timeout": int(freezeHoldBound / time.Second)}
	if a.async {
		input["async"] = true
	}
	a.mu.Lock()
	a.callID, a.issued = id, time.Now()
	a.mu.Unlock()
	anthropicTail(event, "tool_use", anthropicToolUse(id, "bash", input))
}

// freezeHold writes a ping every fifteen seconds until release closes, the request ends or
// freezeHoldBound passes.
func freezeHold(ctx context.Context, stream *modelfake.Stream, release <-chan struct{}) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	bound := time.NewTimer(freezeHoldBound)
	defer bound.Stop()
	for {
		select {
		case <-release:
			return
		case <-ctx.Done():
			return
		case <-bound.C:
			return
		case <-ticker.C:
			stream.Ping()
		}
	}
}

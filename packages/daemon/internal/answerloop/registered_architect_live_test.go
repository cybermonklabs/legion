//go:build e2e

package answerloop

import (
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// TestRegisteredArchitectProcess runs as the child of TestStoppedArchitectAtTheBroker.
// Only the parent has the fixture's signing keys. The pipe supplies its loopback proxy
// and the identifiers from the actual Dispatch thread after the native process exits.
func TestRegisteredArchitectProcess(t *testing.T) {
	if os.Getenv("LEGION_E2E_ANSWER_PROOF_CHILD") != "1" {
		t.Skip("run with TestStoppedArchitectAtTheBroker")
	}
	parent := os.NewFile(3, "native-session")
	defer parent.Close()
	input := json.NewDecoder(os.Stdin)
	var seed struct{ Project, Issue, Store string }
	if err := input.Decode(&seed); err != nil {
		t.Fatal(err)
	}
	const text = "It was FACT-architect."
	noted := anthropicEvents("end_turn", 10, 5, map[string]any{"type": "text", "text": "Noted."})
	e := newEngineRig(t, noted, replyCall("toolu_answer", "answered", text))
	e.cfg.Project = strings.ToLower(seed.Project)
	if seed.Store == "postgres" {
		_, e.cfg.Answers.ConversationStore.DSNFile = testdb.DSNFile(t, "legion_registered_architect")
	}
	token, err := claim.NewToken(e.cfg.Project, seed.Issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	session, _ := e.agentSessionFor("architect", e.cfg.Project, seed.Issue, claim.RoleArchitect, token)
	// The observer must see this boundary before the parent can submit the
	// question. Native setup above launches its own RPC processes.
	if err := exec.CommandContext(t.Context(), "/bin/true", "begin-architect-delivery", seed.Issue).Run(); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(parent).Encode(session); err != nil {
		t.Fatal(err)
	}
	var turn struct{ Address, Ask, Comment, Person, Body string }
	if err := input.Decode(&turn); err != nil || !strings.HasPrefix(turn.Address, "http://127.0.0.1:") {
		t.Fatalf("expected the local fixture's address: %v", err)
	}
	e.cfg.Issues = issuesFunc(func(string) IssueFacts {
		return IssueFacts{Recorded: true, DispatchStatus: "done", Phase: "done", Repository: ghrepo.MustParse("acme/widgets")}
	})
	e.cfg.Dispatch = dispatch.New(turn.Address, dispatchtest.Contract, dispatch.BearerTransport("fixture-reads", nil))
	e.cfg.ReplyDispatch = func(id string) Dispatch {
		return dispatch.New(turn.Address, dispatchtest.Contract, dispatch.BearerTransport("fixture-write-"+id, nil))
	}
	e.restart()
	caller := person
	caller.ID = turn.Person
	h := dispatchHandoff(session, bare("comment.created", caller, &seed.Issue,
		map[string]any{"id": turn.Comment, "issue_key": seed.Issue, "body": turn.Body, "ask_id": turn.Ask}))
	h.RoleToken, h.Project = string(token), e.cfg.Project
	h.Envelope.Payload = strings.Replace(h.Envelope.Payload, `"project":"LEGION"`, `"project":"`+seed.Project+`"`, 1)
	h.Envelope.EventID, h.Envelope.DedupeKey = turn.Comment, turn.Comment
	var child *exec.Cmd
	e.beforeStart = func(cmd *exec.Cmd) { child = cmd }
	before := len(e.endpoint.requestBodies())
	e.receive(h)
	e.drain()
	e.restart()
	e.receive(h)
	e.drain()
	if child == nil || child.ProcessState == nil {
		t.Fatal("the answer did not leave child exit evidence")
	}
	t.Logf("A04 %s answer child pid=%d exit=%s", seed.Issue, child.ProcessState.Pid(), child.ProcessState.String())
	if err := exec.CommandContext(t.Context(), "/bin/true", "completed-architect-answer", strconv.Itoa(child.ProcessState.Pid())).Run(); err != nil {
		t.Fatal(err)
	}
	calls, q := e.endpoint.requestBodies()[before:], e.only()
	if q.State != "posted" || q.Session != session || e.starts.Load() != 1 || len(e.rec.wakes) != 0 || len(calls) != 1 ||
		!strings.Contains(calls[0], "The release answer belongs only to this architect: FACT-architect.") || !strings.Contains(calls[0], turn.Body) {
		t.Fatalf("registered architect: state=%s, reason=%s, actor=%s, starts=%d, wakes=%d, calls=%d", q.State, q.PassReason, q.Session, e.starts.Load(), len(e.rec.wakes), len(calls))
	}
}

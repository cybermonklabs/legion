//go:build e2e

package answerloop

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answerrunner"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestRegisteredPausedArchitectProcess exercises a stopped architect across the supervisor upgrade.
// Only the parent has the fixture's signing keys. The pipe supplies its loopback proxy
// and the identifiers from the actual Dispatch thread after the native process exits.
func TestRegisteredPausedArchitectProcess(t *testing.T) {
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
	session, file := e.agentSessionFor("architect", e.cfg.Project, seed.Issue, claim.RoleArchitect, token)
	// Have the pre-witness supervisor end this exact native session with a
	// pause already pending. Only this test's scratch database crosses over.
	writer := exec.CommandContext(t.Context(), os.Getenv("LEGION_TEST_PREVIOUS_SUPERVISOR"), "-test.v", "-test.run=^TestPauseAcrossSupervisorUpgrade$")
	writer.Dir = "../daemon"
	writer.Env = append(os.Environ(), "LEGION_TEST_PAUSE_WRITER=1")
	seedData, err := json.Marshal(map[string]string{"Project": seed.Project, "Database": e.st.Pool().Config().ConnString(), "Issue": seed.Issue, "Session": session, "SessionFile": file})
	if err != nil {
		t.Fatal(err)
	}
	writer.Stdin = strings.NewReader(string(seedData))
	writer.Stdout, writer.Stderr = os.Stdout, os.Stderr
	if err := writer.Run(); err != nil {
		t.Fatal(err)
	}
	if on, err := e.st.PauseStoppedSession(t.Context(), token, session+"-other"); on || err != nil {
		t.Fatalf("unselected session marked paused: %v %v", on, err)
	}
	pauseState := func(ctx context.Context, who claim.Token, id string) (bool, error) {
		on, err := e.st.PauseStoppedSession(ctx, who, id)
		if id != session || who != token || on || !errors.Is(err, store.ErrPauseCauseUnknown) {
			t.Fatalf("expected unresolved legacy cause for %s session %s: %v %v", who, id, on, err)
		}
		return on, err
	}
	pauseState(t.Context(), token, session)
	reads := 0
	e.cfg.Paused = func() bool { return true }
	e.cfg.PauseStopped = func(ctx context.Context, who claim.Token, id string) (bool, error) {
		reads++
		return pauseState(ctx, who, id)
	}
	t.Logf("verified unselected control and ambiguous legacy SQL row before submission: %s %s", seed.Issue, session)
	// Start the production outbox under the new daemon before submission.
	bridge := exec.CommandContext(t.Context(), os.Getenv("LEGION_TEST_CURRENT_PAUSE"), "-test.v", "-test.run=^TestRegisteredPauseBridge$", "-test.timeout=80s")
	bridge.Env = append(os.Environ(), "LEGION_TEST_PAUSE_BRIDGE=1")
	bridge.Dir = "../daemon"
	bridge.Stdout, bridge.Stderr = os.Stdout, os.Stderr
	replies, sendReplies, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer replies.Close()
	defer sendReplies.Close()
	bridge.ExtraFiles = []*os.File{sendReplies}
	requestPipe, err := bridge.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.Start(); err != nil {
		t.Fatal(err)
	}
	sendReplies.Close()
	defer func() {
		requestPipe.Close()
		if bridge.ProcessState == nil {
			_ = bridge.Wait()
		}
	}()
	requests, responses := json.NewEncoder(requestPipe), json.NewDecoder(replies)
	if err := requests.Encode(json.RawMessage(seedData)); err != nil {
		t.Fatal(err)
	}
	var response string
	if err := responses.Decode(&response); err != nil || response != "paused" {
		t.Fatalf("no paused daemon: %v", err)
	}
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
	forward := &bridgeWakes{requests: requests, responses: responses, comment: turn.Comment, body: turn.Body, person: turn.Person}
	e.cfg.Wakes = forward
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
	beforeRestart := e.only()
	if beforeRestart.State != store.QuestionReceived || !beforeRestart.Wake || beforeRestart.Session != session || e.starts.Load() != 0 {
		t.Fatal("the legacy question did not persist before the worker ran")
	}
	if !beforeRestart.HoldsDecision {
		t.Fatal("the person's reply was not held")
	}
	forward.question = beforeRestart.ID
	e.restart()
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
	pauseState(t.Context(), token, session)
	if reads != 2 || beforeRestart.ID != q.ID {
		t.Fatalf("legacy replay mismatch reads=%d", reads)
	}
	t.Logf("legacy completion store=%s issue=%s session=%s question=%s state=%s pause reads=%d answer starts=%d held requests=%d", seed.Store, seed.Issue, session, q.ID, q.State, reads, e.starts.Load(), forward.calls)
	if forward.calls != 1 || !q.HoldsDecision || len(e.rec.passed) != 0 || len(e.rec.decisions) != 0 {
		t.Fatalf("wrong held decision count=%d, passes=%d decisions=%d", forward.calls, len(e.rec.passed), len(e.rec.decisions))
	}
	if q.State != "posted" || q.Session != session || e.starts.Load() != 1 || len(e.rec.wakes) != 0 || len(calls) != 1 ||
		!strings.Contains(calls[0], "The release answer belongs only to this architect: FACT-architect.") || !strings.Contains(calls[0], turn.Body) {
		t.Fatalf("registered architect: state=%s, reason=%s, actor=%s, starts=%d, wakes=%d, calls=%d", q.State, q.PassReason, q.Session, e.starts.Load(), len(e.rec.wakes), len(calls))
	}
	if err := requests.Encode("posted"); err != nil {
		t.Fatal(err)
	}
	if err := responses.Decode(&response); err != nil || response != "delivered" {
		t.Fatalf("no delivery proof: %v", err)
	}
	if err := bridge.Wait(); err != nil {
		t.Fatal(err)
	}
	t.Logf("A25 %s completion ask=%s person-comment=%s session=%s bridge requests=%d", seed.Issue, turn.Ask, turn.Comment, session, forward.calls)
}

type bridgeWakes struct {
	requests                        *json.Encoder
	responses                       *json.Decoder
	comment, body, person, question string
	calls                           int
}

func (b *bridgeWakes) Wake(_ context.Context, w Wake) error {
	b.calls++
	if b.calls != 1 {
		return errors.New("duplicate native wake")
	}
	if err := b.requests.Encode(struct {
		Question, Comment, Body, Person string
		Wake                            Wake
	}{b.question, b.comment, b.body, b.person, w}); err != nil {
		return err
	}
	var got string
	if err := b.responses.Decode(&got); err != nil {
		return err
	}
	if got != "recorded" {
		return errors.New("wake was not durably held")
	}
	return nil
}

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
	var logs testlog.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	e := newEngineRigWithProcess(t, nil, func(cfg *config.Answers) (procgroup.Starter, *slog.Logger) {
		if seed.Store == "postgres" {
			_, cfg.ConversationStore.DSNFile = testdb.DSNFile(t, "legion_registered_architect")
			legion, socket := startArchitectAnswerRunner(t)
			cfg.RunnerSocket = socket
			return answerrunner.Starter(legion, socket), log
		}
		return procgroup.NoReaper, log
	}, noted, replyCall("toolu_answer", "answered", text))
	e.cfg.Log = log
	e.cfg.Project = strings.ToLower(seed.Project)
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
	pid := child.ProcessState.Pid()
	if seed.Store == "postgres" {
		pid = observedAnswerRunnerPID(t, logs.String(), session, pid)
	}
	t.Logf("A04 %s answer child pid=%d exit=%s", seed.Issue, pid, child.ProcessState.String())
	if err := exec.CommandContext(t.Context(), "/bin/true", "completed-architect-answer", strconv.Itoa(pid)).Run(); err != nil {
		t.Fatal(err)
	}
	calls, q := e.endpoint.requestBodies()[before:], e.only()
	if q.State != "posted" || q.Session != session || e.starts.Load() != 1 || len(e.rec.wakes) != 0 || len(calls) != 1 ||
		!strings.Contains(calls[0], "The release answer belongs only to this architect: FACT-architect.") || !strings.Contains(calls[0], turn.Body) {
		t.Fatalf("registered architect: state=%s, reason=%s, actor=%s, starts=%d, wakes=%d, calls=%d", q.State, q.PassReason, q.Session, e.starts.Load(), len(e.rec.wakes), len(calls))
	}
	if err := json.NewEncoder(parent).Encode(len(calls)); err != nil {
		t.Fatal(err)
	}
}

func startArchitectAnswerRunner(t *testing.T) (legion, socket string) {
	t.Helper()
	legion = os.Getenv("LEGION_TEST_ANSWER_CLI")
	if legion == "" {
		t.Fatal("the PostgreSQL proof needs the built Legion answer runner and relay")
	}
	if !filepath.IsAbs(legion) {
		legion = filepath.Join(os.Getenv("TEST_SRCDIR"), legion)
	}
	socket = filepath.Join(testtmp.Dir(t, "runner.sock"), "runner.sock")
	cmd := exec.Command(legion, "answer-runner", "--socket", socket)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("answer runner exit: %v", err)
			}
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("answer runner did not exit after SIGTERM")
		}
	})
	testwait.WithinPolling(t, 5*time.Second, 50*time.Millisecond, "the answer runner socket", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		return answerrunner.Probe(ctx, socket) == nil
	})
	return legion, socket
}

func observedAnswerRunnerPID(t *testing.T, log, session string, relayPID int) int {
	t.Helper()
	pid := 0
	for line := range strings.SplitSeq(log, "\n") {
		var row struct {
			Message    string          `json:"msg"`
			Session    string          `json:"session"`
			PID        int             `json:"pid"`
			Status     int             `json:"exit_status"`
			Invocation json.RawMessage `json:"runner_invocation"`
		}
		if json.Unmarshal([]byte(line), &row) != nil || row.Message != "answers: RPC child exited" || row.Session != session {
			continue
		}
		if pid != 0 || row.PID <= 0 || row.PID == relayPID || row.Status != 0 || len(row.Invocation) == 0 {
			t.Fatalf("invalid runner exit for %s: %s", session, line)
		}
		pid = row.PID
	}
	if pid == 0 {
		t.Fatalf("no reaped runner child for %s in %s", session, log)
	}
	t.Logf("runner reaped answer pid=%d, relay pid=%d", pid, relayPID)
	return pid
}

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAWorkerRecoversATaskReadAndAReportWhoseRepliesWereLost(t *testing.T) {
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		var err error
		root, err = filepath.Abs(filepath.Join("..", "..", "..", ".."))
		if err != nil {
			t.Fatal(err)
		}
	}
	r := newKeepsRig(t, "Worker command reply loss")
	issue := r.issue("Recover both worker commands")
	r.plan(issue, dispatch.WorkflowTask{ID: "plan", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)})
	r.status(issue, "in_progress")
	ctx := t.Context()
	snapshot := readTypedPlan(t, r.client, issue)
	slot := typedPlanSlot(t, snapshot, "plan")
	grant, err := r.client.TakeTask(ctx, issue, slot.Key, dispatch.TaskTake{TeamRun: uuid.NewString(), RequestID: uuid.NewString(),
		ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs})
	if err != nil {
		t.Fatal(err)
	}
	const text = "Read the task once and prepare the plan."
	session := uuid.NewString()
	snapshot = readTypedPlan(t, r.client, issue)
	slot = typedPlanSlot(t, snapshot, "plan")
	binding := report.Binding{TeamRun: grant.TeamRun, BindingID: uuid.NewString(), Session: session, AgentKey: "planner",
		ReadinessRevision: slot.ReadinessRevision, RoleType: "planner"}
	confirmed, err := r.client.ConfirmTaskLaunch(ctx, issue, grant.Attempt, 1, binding)
	if err != nil {
		t.Fatalf("confirm the worker launch: %v", err)
	}
	binding.TaskText = &report.TaskText{Text: text, PlanID: snapshot.Plan.ID, ReviewBase: confirmed.ReviewBase, ReviewComparison: confirmed.ReviewComparison}
	if snapshot.Plan.Version != nil {
		binding.TaskText.PlanVersion = *snapshot.Plan.Version
	}
	if confirmed, err := r.client.ConfirmTaskLaunch(ctx, issue, grant.Attempt, 1, binding); err != nil ||
		confirmed.TaskText == nil || confirmed.TaskText.Text != text {
		t.Fatalf("bind the task text: %+v, %v", confirmed.TaskText, err)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	credential := sharedScratchBroker().mint(session, r.cfg.Project, false, keyThumbprint(t, key))
	transport := &signedNoticeTransport{token: credential, next: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	sent := &commandReportRetries{to: dispatch.New(r.board.base, 1, transport), tried: make(chan commandReply, 16)}
	launcher := newKeepsLauncher(t, issue, mustClaimToken(t, issue, claim.RoleImplementer), sent)
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keyBytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile, keyFile := filepath.Join(launcher.dir, "token"), filepath.Join(launcher.dir, "key.pem")
	write(tokenFile, []byte(credential))
	write(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyBytes}))
	configDir := filepath.Join(launcher.dir, "config")
	transcript := filepath.Join(configDir, "projects", "-scripted", session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	write(transcript, nil)
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + launcher.dir, "DISPATCH_URL=" + r.board.base,
		"DISPATCH_BROKER_TOKEN_FILE=" + tokenFile, "DISPATCH_BROKER_DPOP_KEY_FILE=" + keyFile,
		launcherwire.SocketVariable + "=" + filepath.Join(launcher.dir, "agent.sock"),
		"LEGION_TEST_WORKER_SAVED=" + filepath.Join(launcher.dir, "saved")}
	prompts := make(chan string, 8)
	finish := make(chan struct{}, 1)
	agent := &agentruntest.Agent{ConfigDir: configDir, Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		select {
		case prompts <- turn.Text():
		case <-turn.Done():
		}
		turn.Until(finish)
		return agentruntest.Outcome{}
	}}
	stop := launcher.startSession(session, agent)
	attach := sendComposedTaskNotice(t, launcher.dir, issue, grant.Attempt, session)
	startNotice := testwait.ReceiveWithin(t, 10*time.Second, "the assignment prompt", "the worker is already attached", prompts)
	if startNotice != "A task waits for you." {
		t.Fatalf("first prompt = %q, want the assignment notice", startNotice)
	}
	first := runComposedWorkerCommand(t, root, env, "task", true)
	var opened report.AgentTask
	if err := json.Unmarshal([]byte(first.Body), &opened); first.Status != http.StatusOK || err != nil || opened.Attempt != grant.Attempt ||
		opened.Launch != 1 || opened.BindingID != binding.BindingID || opened.Text != text || opened.ReadAt.IsZero() {
		t.Fatalf("first committed task read = %d %+v (%v)", first.Status, opened, err)
	}
	taskFile := filepath.Join(launcher.dir, "saved", "task.json")
	if _, err := os.Stat(taskFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("task.json after the killed command: %v", err)
	}
	finish <- struct{}{}
	if prompt := testwait.ReceiveWithin(t, 10*time.Second, "the launcher's next prompt", "the first turn has ended", prompts); !strings.Contains(prompt, "dispatch task start") {
		t.Fatalf("second prompt = %q, want the launcher to ask the worker to start its task", prompt)
	}
	second := runComposedWorkerCommand(t, root, env, "task", false)
	if second.Status != http.StatusOK || second.Body != first.Body || !strings.Contains(second.Text, text) {
		t.Fatalf("second task read = %+v, want the exact first task and read time", second)
	}
	data, err := os.ReadFile(taskFile)
	var started launcherwire.TaskStarted
	if err != nil || json.Unmarshal(data, &started) != nil || started.Attempt != opened.Attempt ||
		started.Launch != opened.Launch || started.BindingID != opened.BindingID || started.Session != session {
		t.Fatalf("saved task after retry: %s (%v)", data, err)
	}

	sent.lose.Store(true)
	direct := runComposedWorkerCommand(t, root, env, "report", true)
	if direct.Status != http.StatusOK || direct.Key == "" || direct.Request == "" {
		t.Fatalf("first report send = %+v, want a keyed report accepted by Dispatch", direct)
	}
	if _, err := os.Stat(launcher.answerPath(direct.Key)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("answer file after the report command lost its reply: %v", err)
	}
	finish <- struct{}{}
	wantReplay := func() {
		t.Helper()
		if replay := testwait.ReceiveWithin(t, 10*time.Second, "the launcher to replay the report", "the turn ended or the launcher reopened its saved directory", sent.tried); replay.Status != direct.Status ||
			replay.Request != direct.Request || replay.Body != direct.Body || replay.Key != direct.Key {
			t.Fatalf("launcher replay = %+v, want the worker's original request and receipt %+v", replay, direct)
		}
	}
	wantReplay()
	attach.Close()
	stop()
	for len(sent.tried) != 0 {
		wantReplay()
	}
	sent.lose.Store(false)
	stop = launcher.startSession(session, agent)
	wantReplay()
	answer := launcher.answer(t, direct.Key, "the answer to the report after launcher restart")
	stop()
	if answer.Body != direct.Body || answer.receipt.ID == "" {
		t.Fatalf("saved answer = %+v, want the first receipt", answer)
	}
	if current := keepsAttempt(t, r.client, issue, grant.Attempt); current.Report == nil || current.Report.ID != answer.receipt.ID {
		t.Fatalf("Dispatch has report %+v, want the original receipt %s", current.Report, answer.receipt.ID)
	}
	if got := agent.Prompts(); len(got) != 2 {
		t.Fatalf("worker received %q, want just the notice and the start-task question", got)
	}
	accepted := 0
	for _, event := range postEvents(t, r.board.base, r.board.token, issue) {
		if event.Type != "workflow.report.accepted" {
			continue
		}
		if event.Actor.Kind != "session" || event.Actor.ID != session {
			t.Fatalf("Dispatch attributed the report to %+v, want session %s", event.Actor, session)
		}
		accepted++
	}
	if accepted != 1 {
		t.Fatalf("accepted events for worker session %s = %d, want one", session, accepted)
	}
}

type commandReply struct {
	Status  int    `json:"status"`
	Key     string `json:"key"`
	Request string `json:"request"`
	Body    string `json:"body"`
	Text    string `json:"text"`
}

type commandReportRetries struct {
	to    *dispatch.HTTPClient
	tried chan commandReply
	lose  atomic.Bool
}

func (s *commandReportRetries) SubmitRunReportBody(ctx context.Context, issue, run, key string, body []byte) (dispatch.ReportAnswer, error) {
	answer, err := s.to.SubmitRunReportBody(ctx, issue, run, key, body)
	if err != nil {
		return answer, err
	}
	select {
	case s.tried <- commandReply{Status: answer.Status, Key: key, Body: string(answer.Body), Request: string(body)}:
	case <-ctx.Done():
		return answer, ctx.Err()
	}
	if s.lose.Load() {
		return dispatch.ReportAnswer{}, errors.New("the launcher also lost its first reply")
	}
	return answer, nil
}

func sendComposedTaskNotice(t *testing.T, dir, issue, attempt, session string) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "unix", filepath.Join(dir, "acp.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(testwait.Bounded(t, 10*time.Second, testwait.Margin()))); err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(conn)
	if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "method": legionacp.MethodAttach, "params": map[string]any{
		"_meta": map[string]string{legionacp.KeyAccess: "write"},
	}}); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(conn)
	for {
		var attached struct {
			ID    int
			Error json.RawMessage
		}
		if err := decoder.Decode(&attached); err != nil || len(attached.Error) != 0 {
			t.Fatalf("attach to the launcher: %s (%v)", attached.Error, err)
		}
		if attached.ID == 1 {
			break
		}
	}
	meta := map[string]string{legionacp.KeyDeliveryID: "task-notice", legionacp.KeyActingFor: legionacp.ActorLegion,
		legionacp.KeyMessageKey: fmt.Sprintf("agent.%s.legion-task-waiting/%s/%s/1/%s", session, issue, attempt, session)}
	if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/prompt", "params": map[string]any{
		"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": "A task waits for you."}}, "_meta": meta,
	}}); err != nil {
		t.Fatal(err)
	}
	return conn
}

func runComposedWorkerCommand(t *testing.T, root string, env []string, command string, loseReply bool) commandReply {
	t.Helper()
	driver := filepath.Join(root, "packages", "daemon", "internal", "daemon", "testdata", "worker_command.ts")
	if bundled := os.Getenv("LEGION_TEST_WORKER_COMMAND_DRIVER"); bundled != "" {
		driver = filepath.Join(os.Getenv("TEST_SRCDIR"), bundled)
	}
	cmd := exec.CommandContext(testwait.Context(t), "bun", driver)
	cmd.Dir = root
	cmd.Env = append(append([]string(nil), env...), "LEGION_TEST_WORKER_COMMAND="+command, fmt.Sprintf("LEGION_TEST_LOSE_REPLY=%t", loseReply))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	line := make(chan []byte, 1)
	go func() {
		data, _ := bufio.NewReader(out).ReadBytes('\n')
		line <- data
	}()
	data := testwait.ReceiveWithin(t, 10*time.Second, "the Dispatch response to the worker command", "the command and Dispatch both run in this test", line)
	var reply commandReply
	if err := json.Unmarshal(data, &reply); err != nil || reply.Status == 0 {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("dispatch %s did not reach a successful response: %s (%s)", command, data, stderr.String())
	}
	if loseReply {
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err == nil {
			t.Fatalf("dispatch %s exited before its reply was lost", command)
		}
	} else if err := cmd.Wait(); err != nil {
		t.Fatalf("dispatch %s: %v (%s)", command, err, stderr.String())
	}
	return reply
}

package claudebridge

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func approvalBridge(t *testing.T) (*bridge, *inboxWatch) {
	t.Helper()
	b := identityBridge()
	b.cfg.SessionID = sessionID
	b.cfg.Env = []string{"CLAUDE_CONFIG_DIR=" + t.TempDir()}
	input, _ := identitySend(b, "prompt")
	identityStart(b, input)
	identityEcho(b, input)
	b.toClaude.pending = nil
	watch := newInboxWatch("viewer", inboxPending)
	b.approvals.watch = watch
	b.approvalControl(watch, approvalCommand{Kind: "surface", Until: time.Now().Add(20 * time.Second).UnixMilli()})
	return b, watch
}

func nativeRequest(b *bridge, id, tool, name, input string) {
	b.fromClaude([]byte(`{"type":"control_request","request_id":"` + id + `","request":{"subtype":"can_use_tool","tool_name":"` + name + `","tool_use_id":"` + tool + `","input":` + input + `,"permission_suggestions":[{"type":"setMode","mode":"bypassPermissions"}]}}`))
}

func approvalUpdate(t *testing.T, w *inboxWatch, id, state string) toolApproval {
	t.Helper()
	select {
	case next := <-w.updates:
		update, ok := next.(approvalReport)
		if !ok || update.ID != w.id || update.Approval.ID != id || update.Approval.State != state {
			t.Fatalf("approval update = %+v, want %s %s", next, id, state)
		}
		return update.Approval
	default:
		t.Fatalf("no %s report for %s", state, id)
		return toolApproval{}
	}
}

func decide(t *testing.T, b *bridge, w *inboxWatch, id, turn, decision, reason, want string) {
	t.Helper()
	b.approvalControl(w, approvalCommand{ID: "reply", Kind: "decision", TurnID: turn, RequestID: id,
		Decision: decision, Actor: approvalActor{Kind: "person", Name: "person@local"}, Reason: reason})
	select {
	case next := <-w.updates:
		ack, ok := next.(InboxAnswer)
		if !ok || ack.ID != "reply" || ack.Outcome != want {
			t.Fatalf("ack = %+v, want %s", next, want)
		}
	default:
		t.Fatal("no approval acknowledgement")
	}
}

func TestBridgePermissionResponseIsOnceForTheOriginalNativeInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, input string }{
		{"Bash", `{"command":"printf test"}`},
		{"Write", `{"file_path":"test","content":"one\ntwo"}`},
		{"Edit", `{"file_path":"test","old_string":"one","new_string":"two"}`},
		{"mcp__local__record", `{"nested":[true,null,{"n":12}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, w := approvalBridge(t)
			nativeRequest(b, "request", "call", tc.name, tc.input)
			p := approvalUpdate(t, w, "request", "pending")
			if p.ToolCallID != "call" || p.ToolName != tc.name || p.TurnID != b.turn || !p.AcceptsReason || string(p.Input) != tc.input || len(b.toClaude.pending) != 0 {
				t.Fatalf("wrong request or premature response: %+v, %+v", p, b.toClaude.pending)
			}
			decide(t, b, w, "request", "stale", "approve", "", "refused")
			decide(t, b, w, "other", b.turn, "approve", "", "refused")
			decide(t, b, w, "request", b.turn, "approve", "reason", "refused")
			decide(t, b, w, "request", b.turn, "approve", "", "submitted")
			decide(t, b, w, "request", b.turn, "deny", "", "refused")
			want := `{"type":"control_response","response":{"request_id":"request","subtype":"success","response":{"behavior":"allow","updatedInput":` + tc.input + `,"toolUseID":"call"}}}`
			if len(b.toClaude.pending) != 1 || !reflect.DeepEqual(decoded[any](b.toClaude.pending[0].data), decoded[any]([]byte(want))) {
				t.Fatalf("native responses = %+v, want only %s", b.toClaude.pending, want)
			}
			b.fromClaude([]byte(`{"type":"user","isReplay":true,"tool_result_meta":[{"id":"call","permission_decision":{"decision":"accept"}}]}`))
			b.fromClaude([]byte(`{"type":"user","tool_result_meta":[{"id":"other","permission_decision":{"decision":"accept"}}]}`))
			if len(w.updates) != 0 {
				t.Fatal("the write, replay, or another call was taken for native confirmation")
			}
			b.fromClaude([]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call","is_error":true,"content":"program exited 1"}]},"tool_result_meta":[{"id":"call","permission_decision":{"decision":"accept","source":"user"}}]}`))
			approved := approvalUpdate(t, w, "request", "approved")
			if approved.Decider == nil || approved.Decider.Name != "person@local" || approved.Reason != "" {
				t.Fatalf("missing confirmed identity: %+v", approved)
			}
			nativeRequest(b, "repeat", "second", tc.name, tc.input)
			approvalUpdate(t, w, "repeat", "pending")
			decide(t, b, w, "request", b.turn, "approve", "", "refused")
			if len(b.toClaude.pending) != 1 {
				t.Fatal("the first approval answered the repeated call")
			}
		})
	}
}

func TestBridgeDenialRequiresNativeConfirmationAndPersistsOnlyConfirmedReason(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"Denied: outside this folder", "permission denied"} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			b, w := approvalBridge(t)
			nativeRequest(b, "no", "write", "Write", `{"file_path":"test"}`)
			approvalUpdate(t, w, "no", "pending")
			decide(t, b, w, "no", b.turn, "deny", "outside this folder", "submitted")
			want := `{"type":"control_response","response":{"request_id":"no","subtype":"success","response":{"behavior":"deny","message":"outside this folder","toolUseID":"write"}}}`
			if len(b.toClaude.pending) != 1 || !reflect.DeepEqual(decoded[any](b.toClaude.pending[0].data), decoded[any]([]byte(want))) || len(w.updates) != 0 {
				t.Fatalf("wrong response or premature verdict: %+v", b.toClaude.pending)
			}
			b.fromClaude([]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"write","is_error":true,"content":"` + text + `"}]},"tool_result_meta":[{"id":"write","permission_decision":{"decision":"reject","source":"user"}}]}`))
			denied := approvalUpdate(t, w, "no", "denied")
			if denied.Decider == nil || denied.Decider.Name != "person@local" || (denied.Reason == "outside this folder") != strings.Contains(text, "outside this folder") {
				t.Fatalf("wrong denial: %+v", denied)
			}
			path := filepath.Join(envValue(b.cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "."+sessionID+".envoy-approvals.jsonl")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			var saved toolApproval
			if len(lines) != 2 || json.Unmarshal([]byte(lines[1]), &saved) != nil || !reflect.DeepEqual(saved, denied) || strings.Contains(lines[0], "person@local") {
				t.Fatalf("wrong native journal: %s", raw)
			}
		})
	}
}

func TestBridgeApprovalCancellationAndUnconfirmedOutcomeHaveNoDecider(t *testing.T) {
	t.Parallel()
	b, w := approvalBridge(t)
	nativeRequest(b, "expired", "call", "Bash", `{}`)
	approvalUpdate(t, w, "expired", "pending")
	b.fromClaude([]byte(`{"type":"control_cancel_request","request_id":"expired"}`))
	approvalUpdate(t, w, "expired", "cancelled")
	decide(t, b, w, "expired", b.turn, "approve", "", "refused")
	nativeRequest(b, "again", "call", "Bash", `{}`)
	approvalUpdate(t, w, "again", "pending")
	decide(t, b, w, "expired", b.turn, "deny", "", "refused")
	if len(b.toClaude.pending) != 0 {
		t.Fatal("a stale decision reached the second prompt")
	}
	decide(t, b, w, "again", b.turn, "approve", "", "submitted")
	identityOwnResult(b, b.native.uuid)
	if a := approvalUpdate(t, w, "again", "unknown"); a.Decider != nil {
		t.Fatal("an unconfirmed write has a decider")
	}
}

func TestBridgeStopsBeforeResponseAndRefusesUnavailableSurfaces(t *testing.T) {
	t.Parallel()
	b, w := approvalBridge(t)
	nativeRequest(b, "stop", "call", "Bash", `{}`)
	approvalUpdate(t, w, "stop", "pending")
	b.requestStop(stopRequest{id: "stop", turn: b.turn, answer: make(chan InboxAnswer, 1)}, false)
	decide(t, b, w, "stop", b.turn, "approve", "", "refused")
	b.fromClaude([]byte(`{"type":"result","user_message_uuid":"` + b.native.uuid + `","terminal_reason":"aborted_tools"}`))
	if a := approvalUpdate(t, w, "stop", "cancelled"); a.Decider != nil {
		t.Fatal("a stop has a decider")
	}
	if len(b.toClaude.pending) != 1 || !strings.Contains(string(b.toClaude.pending[0].data), `"subtype":"interrupt"`) {
		t.Fatal("stop did not win the race")
	}
	b, w = approvalBridge(t)
	nativeRequest(b, "gone", "call", "Bash", `{}`)
	approvalUpdate(t, w, "gone", "pending")
	b.approvalControl(w, approvalCommand{Kind: "surface"})
	decide(t, b, w, "gone", b.turn, "approve", "", "refused")
	b.closeWatch(w)
	nativeRequest(b, "old", "other", "Write", `{}`)
	nativeRequest(b, "ask", "question", "AskUserQuestion", `{}`)
	if len(b.toClaude.pending) != 3 {
		t.Fatalf("expected three immediate refusals, got %d", len(b.toClaude.pending))
	}
	for _, line := range b.toClaude.pending {
		if !strings.Contains(string(line.data), `"subtype":"error"`) {
			t.Fatalf("not a refusal: %s", line.data)
		}
	}
}

const approvalChildEnv = "LEGION_TEST_APPROVAL_CHILD"

func approvalChild() error {
	conn, err := net.Dial("unix", os.Getenv(inboxApprovalVariable))
	if err != nil {
		return err
	}
	defer conn.Close()
	in, out := json.NewDecoder(conn), json.NewEncoder(conn)
	if err := out.Encode(map[string]string{"id": "child", "kind": "approvals", "session": sessionID}); err != nil {
		return err
	}
	var answer InboxAnswer
	if err := in.Decode(&answer); err != nil || answer.ID != "child" || !answer.OK {
		return fmt.Errorf("approval watch: %+v (%v)", answer, err)
	}
	if err := out.Encode(approvalCommand{Kind: "surface", Until: time.Now().Add(20 * time.Second).UnixMilli()}); err != nil {
		return err
	}
	var update approvalReport
	if err := in.Decode(&update); err != nil || update.Approval.State != "pending" || update.Approval.ID != "native" {
		return fmt.Errorf("pending request: %+v (%v)", update, err)
	}
	if err := out.Encode(approvalCommand{ID: "submit", Kind: "decision", RequestID: update.Approval.ID, TurnID: update.Approval.TurnID,
		Decision: "deny", Actor: approvalActor{Kind: "person", Name: "tester"}}); err != nil {
		return err
	}
	if err := in.Decode(&answer); err != nil || answer.ID != "submit" || answer.Outcome != "submitted" {
		return fmt.Errorf("submission: %+v (%v)", answer, err)
	}
	if err := in.Decode(&update); err != nil || update.Approval.State != "denied" || update.Approval.Decider == nil || update.Approval.Decider.Name != "tester" {
		return fmt.Errorf("verdict: %+v (%v)", update, err)
	}
	return nil
}

func TestBridgeApprovalWatchBindsTheMCPProcessAndRejectsAnotherInboxClient(t *testing.T) {
	t.Parallel()
	b, _ := approvalBridge(t)
	b.approvals = approvalSession{peer: approvalPeer{
		parent: os.Getpid(),
		entry:  approvalEntry([]string{"claude", "--permission-prompt-tool", "stdio", "--plugin-dir", t.TempDir()}),
	}}
	events, stop := make(chan event), make(chan struct{})
	in, err := listenInbox(testtmp.Dir(t, InboxLongestPath), events, stop, b.cfg.clock(), b.log)
	if err != nil {
		t.Fatal(err)
	}
	defer in.close()
	defer close(stop)
	untrusted, err := net.Dial("unix", in.path)
	if err != nil {
		t.Fatal(err)
	}
	defer untrusted.Close()
	if err := json.NewEncoder(untrusted).Encode(map[string]string{"kind": "approvals", "id": "forged", "session": sessionID}); err != nil {
		t.Fatal(err)
	}
	forged := testwait.Receive(t, "the untrusted connection", events).approvalWatch
	b.openApprovalWatch(forged)
	testwait.Receive(t, "rejection even with the right session and socket", forged.dropped)
	b.closeWatch(testwait.Receive(t, "close the rejected connection", events).unwatch)

	child := exec.CommandContext(t.Context(), fakeClaudeCopy(t), b.approvals.peer.entry)
	child.Env = append(rigEnviron(), fakeClaudeEnv+"=1", approvalChildEnv+"=1", inboxApprovalVariable+"="+in.path)
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	wait := make(chan error, 1)
	go func() { wait <- child.Wait() }()
	b.openApprovalWatch(testwait.Receive(t, "the Envoy child", events).approvalWatch)
	for _, kind := range []string{"surface", "decision"} {
		ev := testwait.Receive(t, kind, events).approval
		if ev == nil || ev.command.Kind != kind {
			t.Fatalf("expected %s, got %+v", kind, ev)
		}
		b.approvalControl(ev.watch, ev.command)
		if kind == "surface" {
			nativeRequest(b, "native", "call", "Bash", `{}`)
		}
	}
	if len(b.toClaude.pending) != 1 || !strings.Contains(string(b.toClaude.pending[0].data), `"behavior":"deny"`) {
		t.Fatalf("the authenticated reply did not reach Claude: %+v", b.toClaude.pending)
	}
	identityLine(b, b.native.uuid, `{"type":"result","user_message_uuid":"`+recordedInput+`","permission_denials":[{"tool_use_id":"call","tool_name":"Bash","tool_input":{}}]}`)
	if err := testwait.Receive(t, "the child to receive the verdict", wait); err != nil {
		t.Fatal(err)
	}
	b.closeWatch(testwait.Receive(t, "the native approval watch to close", events).unwatch)
	if b.approvalReady() {
		t.Fatal("a disconnected viewer still holds its approval lease")
	}
}

func TestBridgeOnlyCreditsTheDecisionClaudeConfirmed(t *testing.T) {
	t.Parallel()
	b, w := approvalBridge(t)
	nativeRequest(b, "one", "call", "Bash", `{}`)
	approvalUpdate(t, w, "one", "pending")
	decide(t, b, w, "one", b.turn, "deny", "wrong person", "submitted")
	b.fromClaude([]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call","content":"done"}]},"tool_result_meta":[{"id":"call","permission_decision":{"decision":"accept","source":"terminal"}}]}`))
	winner := approvalUpdate(t, w, "one", "approved")
	if winner.Decider == nil || winner.Decider.Kind != "terminal" || winner.Decider.Name != "" || winner.Reason != "" {
		t.Fatalf("credited the losing browser submission: %+v", winner)
	}
	nativeRequest(b, "two", "next", "Bash", `{}`)
	approvalUpdate(t, w, "two", "pending")
	decide(t, b, w, "two", b.turn, "approve", "", "submitted")
	b.fromClaude([]byte(`{"type":"control_cancel_request","request_id":"two"}`))
	if cancelled := approvalUpdate(t, w, "two", "cancelled"); cancelled.Decider != nil {
		t.Fatal("credited a write after Claude cancelled the request")
	}
	b.fromClaude([]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"next","content":"ignored"}]},"tool_result_meta":[{"id":"next","permission_decision":{"decision":"accept","source":"user"}}]}`))
	if len(w.updates) != 0 {
		t.Fatal("a later result changed a cancelled request")
	}
}

func TestBridgeRejectsUnknownRequestsAndExpiredOrReplacedViewers(t *testing.T) {
	t.Parallel()
	b, w := approvalBridge(t)
	nativeRequest(b, "ask", "question", "AskUserQuestion", `{}`)
	b.fromClaude([]byte(`{"type":"control_request","request_id":"elicit","request":{"subtype":"elicitation","tool_name":"Bash","tool_use_id":"call","input":{}}}`))
	b.fromClaude([]byte(`{"type":"control_request","request_id":"other","session_id":"elsewhere","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"call","input":{}}}`))
	b.approvalControl(w, approvalCommand{Kind: "surface", Until: time.Now().Add(-time.Second).UnixMilli()})
	nativeRequest(b, "stale", "expired", "Bash", `{}`)
	if len(w.updates) != 0 || len(b.toClaude.pending) != 4 {
		t.Fatalf("unsupported controls: %d updates, %d replies", len(w.updates), len(b.toClaude.pending))
	}
	for _, line := range b.toClaude.pending {
		if !strings.Contains(string(line.data), `"subtype":"error"`) {
			t.Fatalf("not the existing refusal: %s", line.data)
		}
	}
	b.approvalControl(w, approvalCommand{Kind: "surface", Until: time.Now().Add(20 * time.Second).UnixMilli()})
	nativeRequest(b, "waiting", "real", "Bash", `{}`)
	approvalUpdate(t, w, "waiting", "pending")
	b.approvalControl(newInboxWatch("other", 1), approvalCommand{Kind: "decision", ID: "fake", TurnID: b.turn,
		RequestID: "waiting", Decision: "approve", Actor: approvalActor{Kind: "person", Name: "forged"}})
	if len(b.toClaude.pending) != 4 {
		t.Fatal("a decision from outside the authenticated watch was relayed")
	}
	b.closeWatch(w)
	if len(b.toClaude.pending) != 5 || !strings.Contains(string(b.toClaude.pending[4].data), `"subtype":"error"`) {
		t.Fatal("the pending call was left waiting after its surface disappeared")
	}
}

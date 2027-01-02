package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestForkAtCommittedEventRunPlain(t *testing.T) {
	runForkCase(t, together, false, checkForkAtCommittedEvent)
}

func TestForkAtCommittedEventRunKill(t *testing.T) {
	runForkCase(t, together, true, checkForkAtCommittedEvent)
}

func TestForkAtCommittedEventSplitPlain(t *testing.T) {
	runForkCase(t, apart, false, checkForkAtCommittedEvent)
}

func TestForkAtCommittedEventSplitKill(t *testing.T) {
	runForkCase(t, apart, true, checkForkAtCommittedEvent)
}

func checkForkAtCommittedEvent(r *rig, kill bool) {
	t := r.t
	c := r.dial()
	parent := r.session(c)
	first := promptDone(t, c, parent, "g10-first", "first")
	promptDone(t, c, parent, "g10-second", "second")
	source := r.auditHead(parent)
	if source.DefinitionDigest == "" || source.DefinitionOrigin != filepath.Join(r.agentsDir, "worker.md") {
		t.Fatalf("source recorded definition %q at %q, want a digest and the deployment agent path", source.DefinitionDigest, source.DefinitionOrigin)
	}
	recorded, err := os.ReadFile(source.DefinitionOrigin)
	if err != nil {
		t.Fatal(err)
	}
	r.file("agents/worker.md", string(recorded)+"The deployment changed this agent after the source recorded it.\n")
	fork, point := r.forkSession(c, parent, fmt.Sprintf("after:%d", first.Seq))
	if point != first.Seq {
		t.Fatalf("fork answered point %d, want the first turn end at %d", point, first.Seq)
	}
	forkHead := r.auditHead(fork)
	if forkHead.Spec.AgentDigest != source.DefinitionDigest || forkHead.DefinitionDigest != source.DefinitionDigest ||
		forkHead.DefinitionOrigin != source.DefinitionOrigin {
		t.Fatalf("fork pinned %q and recorded %q at %q, want source definition %q at %q",
			forkHead.Spec.AgentDigest, forkHead.DefinitionDigest, forkHead.DefinitionOrigin, source.DefinitionDigest, source.DefinitionOrigin)
	}

	forkPrompt := heldPrompt("g10-fork-reply", kill)
	release := r.denyReads(parent)
	func() {
		defer r.requireNoDeniedReads()
		defer release()
		requireForkReplay(r, fork, false)
		c = r.promptFork(c, fork, forkPrompt, kill)
		requireForkReplay(r, fork, true)
	}()
	promptDone(t, c, parent, "g10-parent-next", "parent-next")
	r.requireForkCheckpoint(fork, parent, first.Seq)

	firstWire := decodeProviderRequest(t, r.completedModelRequest("g10-first", 0))
	secondWire := decodeProviderRequest(t, r.completedModelRequest("g10-second", 0))
	forkWire := decodeProviderRequest(t, r.completedModelRequest(forkPrompt, 0))
	nextWire := decodeProviderRequest(t, r.completedModelRequest("g10-parent-next", 0))
	requireSameRequestHead(t, secondWire, forkWire)
	firstMessages := providerMessagesWithoutCache(t, firstWire["messages"])
	secondMessages := providerMessagesWithoutCache(t, secondWire["messages"])
	forkMessages := providerMessagesWithoutCache(t, forkWire["messages"])
	nextMessages := providerMessagesWithoutCache(t, nextWire["messages"])
	if len(secondMessages) != len(firstMessages)+2 {
		t.Fatalf("parent's second request must add its first reply and a new prompt: %v", secondMessages)
	}
	requireMessagePrefix(t, secondMessages, firstMessages)
	reply := secondMessages[len(firstMessages)]
	if reply["role"] != "assistant" || !slices.ContainsFunc(messageBlocks(reply), func(b map[string]any) bool {
		return b["type"] == "text" && b["text"] == "The first answer stays."
	}) {
		t.Fatalf("parent's first reply is missing before the second prompt: %v", reply)
	}
	requireLastPrompt(t, firstMessages, "g10-first")
	requireLastPrompt(t, secondMessages, "g10-second")
	requireMessagePrefix(t, forkMessages, secondMessages[:len(secondMessages)-1])
	if len(forkMessages) != len(secondMessages) {
		t.Fatalf("fork should add only its new prompt to the copy of turn 1: %v", forkMessages)
	}
	requireLastPrompt(t, forkMessages, forkPrompt)
	requireMessagePrefix(t, nextMessages, secondMessages)
	requireLastPrompt(t, nextMessages, "g10-parent-next")

	requireDeliveries(r, parent, "first", "second", "parent-next")
	requireDeliveries(r, fork, "fork-reply")
	requireUniqueStarts(r, parent)
	requireUniqueStarts(r, fork)
}

func requireForkReplay(r *rig, fork uuid.UUID, wantForkReply bool) {
	t := r.t
	t.Helper()
	reader := r.dial()
	reader.load(t, fork, r.workDir)
	text := reader.agentText(fork)
	if !strings.Contains(text, "The first answer stays.") || strings.Contains(text, "The second answer belongs to the parent.") {
		t.Fatalf("fork did not replay the retained answer without the abandoned source suffix: %q", text)
	}
	if gotForkReply := strings.Contains(text, "The fork can answer."); gotForkReply != wantForkReply {
		t.Fatalf("fork reload contains its own reply: %t, want %t; replay: %q", gotForkReply, wantForkReply, text)
	}
}

func TestForkRefusesUnrecordedDefinition(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		const agentFile = "agents/worker.md"
		valid, err := os.ReadFile(filepath.Join(r.dir, agentFile))
		if err != nil {
			t.Fatal(err)
		}
		r.file(agentFile, "This deployment agent has no front matter.\n")
		r.startAll()
		c := r.dial()
		source := r.session(c)
		if end := c.prompt(source, "agent setup must fail", "").wait(t, forkTestBound); end.Code != string(event.CodeProviderError) {
			t.Fatalf("source turn ended %+v, want provider_error from agent setup", end)
		}
		before := testwait.Until(t, "the driver to release the failed source session", func() (sessionlog.Head, bool) {
			head := r.auditHead(source)
			return head, head.LeaseOwner == ""
		})
		if before.Spec.AgentDigest != "" || before.DefinitionDigest != "" || before.DefinitionOrigin != "" {
			t.Fatalf("failed source has a pinned digest %q or a recorded definition %q at %q",
				before.Spec.AgentDigest, before.DefinitionDigest, before.DefinitionOrigin)
		}
		events := r.events(source)
		checkpoints := ofKind(events, event.KindCheckpoint)
		if len(checkpoints) != 1 || checkpoints[0].Seq != before.CheckpointSeq ||
			decode[event.Checkpoint](t, checkpoints[0]).Method != event.MethodOpen {
			t.Fatalf("failed source must have its real opening checkpoint; head checkpoint %d, events %+v", before.CheckpointSeq, checkpoints)
		}
		replies := ofKind(events, event.KindModelReply)
		if len(replies) != 1 {
			t.Fatalf("source recorded %d model replies, want the agent setup failure", len(replies))
		}
		if fault := decode[event.ModelReply](t, replies[0]).Fault; fault == nil || !strings.Contains(fault.Detail, `agent "worker": no front matter`) {
			t.Fatalf("source model reply fault %+v, want the deployment agent parse failure", fault)
		}
		r.requireSessionCount(t, 1)

		// The name can now be resolved, but the restored file was not the source's definition.
		r.file(agentFile, string(valid))
		req := acp.UnstableForkSessionRequest{SessionId: acp.SessionId(source.String()), Cwd: r.workDir, McpServers: []acp.McpServer{}}
		if err := req.Meta.Set(legionacp.KeyWorkspace, "shared"); err != nil {
			t.Fatal(err)
		}
		resp, err := c.conn.UnstableForkSession(c.ctx, req)
		var refusal *acp.RequestError
		var data legionacp.ErrorData
		if !errors.As(err, &refusal) || json.Unmarshal(refusal.Data, &data) != nil ||
			data.Code != legionacp.ErrNoAgentDefinition || data.SessionID != source.String() {
			t.Fatalf("fork without a recorded agent definition did not return no_agent_definition: session=%q error=%v data=%+v",
				resp.SessionId, err, data)
		}
		if after := r.auditHead(source); !reflect.DeepEqual(after, before) {
			t.Errorf("refused fork changed source head: before %+v, after %+v", before, after)
		}
		if after := r.events(source); !reflect.DeepEqual(after, events) {
			t.Errorf("refused fork changed source events: before %+v, after %+v", events, after)
		}
		r.requireSessionCount(t, 1)
	})
}

func TestForkAtOpenCallRunPlain(t *testing.T) {
	runForkCase(t, together, false, checkForkAtOpenCall)
}

func TestForkAtOpenCallRunKill(t *testing.T) {
	runForkCase(t, together, true, checkForkAtOpenCall)
}

func TestForkAtOpenCallSplitPlain(t *testing.T) {
	runForkCase(t, apart, false, checkForkAtOpenCall)
}

func TestForkAtOpenCallSplitKill(t *testing.T) {
	runForkCase(t, apart, true, checkForkAtOpenCall)
}

func checkForkAtOpenCall(r *rig, kill bool) {
	t := r.t
	c := r.dial()
	parent := r.session(c)
	c.submit(t, parent, "g10-open-call", "open-call")
	started := r.waitForkEvent(parent, event.KindToolStarted, nil)
	call := decode[event.ToolStarted](t, started).CallID
	marks := filepath.Join(r.workDir, "open-call.marks")
	testwait.Eventually(t, "the parent's tool to write its start mark", func() bool {
		return len(readLines(t, marks)) == 1
	})
	fork, point := r.forkSession(c, parent, "")
	if point < started.Seq {
		t.Fatalf("fork point %d precedes tool start %d", point, started.Seq)
	}
	cp := r.requireForkCheckpoint(fork, parent, point)
	want := fmt.Sprintf(reqctx.OpenCallText, point, parent)
	requireCopiedCall(t, cp, call, want)

	forkPrompt := heldPrompt("g10-fork-reply", kill)
	r.promptFork(c, fork, forkPrompt, kill)
	forkReq := r.completedModelRequest(forkPrompt, 0)
	requireWireCallAnswer(t, forkReq, call, want)
	requireLastPrompt(t, providerMessagesWithoutCache(t, decodeProviderRequest(t, forkReq)["messages"]), forkPrompt)
	if end := r.waitTurnEnd(parent, 1); end.Code != event.CodeDone {
		t.Fatalf("parent's turn ended %s, want done", end.Code)
	}
	parentEvents := r.events(parent)
	resultEvent, result, ok := resultOf(t, parentEvents, call)
	if !ok || resultEvent.Seq <= point || resultEvent.Author != event.AuthorExecutor || result.Status != event.StatusOK ||
		result.ExitCode == nil || *result.ExitCode != 0 || !strings.Contains(resultText(result), "open-call-finished") {
		t.Fatalf("parent's tool result at %d by %s: %+v; want a successful executor result after the fork point %d", resultEvent.Seq, resultEvent.Author, result, point)
	}
	if starts := ofKind(parentEvents, event.KindToolStarted); len(starts) != 1 {
		t.Fatalf("parent recorded %d tool starts, want one", len(starts))
	}
	if starts := ofKind(r.events(fork), event.KindToolStarted); len(starts) != 0 {
		t.Fatalf("fork started %d tools; the copied call must not run", len(starts))
	}
	if got := readLines(t, marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("real tool wrote %q to %s, want one start", got, marks)
	}
	requireDeliveries(r, parent, "open-call")
	requireDeliveries(r, fork, "fork-reply")
	requireUniqueStarts(r, parent)
	requireUniqueStarts(r, fork)
}

func TestSubagentForkRunPlain(t *testing.T) {
	runForkCase(t, together, false, checkSubagentFork)
}

func TestSubagentForkRunKill(t *testing.T) {
	runForkCase(t, together, true, checkSubagentFork)
}

func TestSubagentForkSplitPlain(t *testing.T) {
	runForkCase(t, apart, false, checkSubagentFork)
}

func TestSubagentForkSplitKill(t *testing.T) {
	runForkCase(t, apart, true, checkSubagentFork)
}

func checkSubagentFork(r *rig, kill bool) {
	t := r.t
	c := r.dial()
	// A session's own history and notes tools are inherited unless the parent lacks them.
	parent := r.session(c, "read", "write", "task")
	parentPrompt, childPrompt := heldPrompt("g10-subagent", kill), heldPrompt("g10-child-fork-task", kill)
	c.submit(t, parent, parentPrompt, "subagent")
	planned := r.waitForkEvent(parent, event.KindToolPlanned, func(ev event.Event) bool {
		return decode[event.ToolPlanned](t, ev).Name == "task"
	})
	call := decode[event.ToolPlanned](t, planned).CallID
	child := r.child(parent)
	r.trackSession(child)
	parentHead, childHead := r.auditHead(parent), r.auditHead(child)
	if want := filepath.Join(r.agentsDir, "worker.md"); parentHead.DefinitionDigest == "" || parentHead.DefinitionOrigin != want ||
		childHead.Spec.AgentDigest != parentHead.DefinitionDigest || childHead.DefinitionDigest != parentHead.DefinitionDigest ||
		childHead.DefinitionOrigin != want {
		t.Fatalf("child fork pinned %q and recorded %q at %q, want the parent's definition %q at %q",
			childHead.Spec.AgentDigest, childHead.DefinitionDigest, childHead.DefinitionOrigin, parentHead.DefinitionDigest, parentHead.DefinitionOrigin)
	}
	r.finishForkTurn(child, childPrompt, kill)
	if end := r.waitTurnEnd(parent, 1); end.Code != event.CodeDone {
		t.Fatalf("parent's task turn ended %s, want done", end.Code)
	}
	if got := r.child(parent); got != child {
		t.Fatalf("parent's child changed from %s to %s", child, got)
	}
	parentEvents := r.events(parent)
	starts := ofKind(parentEvents, event.KindToolStarted)
	if len(starts) != 1 || decode[event.ToolStarted](t, starts[0]).CallID != call {
		t.Fatalf("parent must start the task %s once, got %v", call, starts)
	}
	if _, result, ok := resultOf(t, parentEvents, call); !ok || result.Status != event.StatusOK {
		t.Fatalf("parent's task %s did not finish successfully: %+v", call, result)
	}

	cp := r.requireForkCheckpoint(child, parent, planned.Seq)
	want := fmt.Sprintf(reqctx.SelfCallText, child)
	requireCopiedCall(t, cp, call, want)
	// The child's end may join the parent's turn. Find the parent's own task
	// result instead of assuming its follow-up request kept the original prompt.
	var parentReq modelRequest
	testwait.WithinPolling(t, forkTestBound, testwait.Poll, "the parent to send its task result", func() bool {
		for _, req := range r.model.requests(t) {
			if slices.ContainsFunc(req.toolResults(), func(result toolResultBlock) bool {
				return result.call == call && !result.isError
			}) {
				parentReq = req
				return true
			}
		}
		return false
	})
	parentWire := decodeProviderRequest(t, parentReq)
	childReq := r.completedModelRequest(childPrompt, 0)
	childWire := decodeProviderRequest(t, childReq)
	requireSameRequestHead(t, parentWire, childWire)
	parentMessages := providerMessagesWithoutCache(t, parentWire["messages"])
	childMessages := providerMessagesWithoutCache(t, childWire["messages"])
	requireTaskPrefix(t, parentMessages, childMessages, call)
	requireWireCallAnswer(t, childReq, call, want)
	requireToolWithdrawals(t, childWire["tools"], childMessages, "read", childPrompt)

	requireDeliveries(r, parent, "subagent")
	requireDeliveries(r, child, "task:"+child.String())
	requireUniqueStarts(r, parent)
	requireUniqueStarts(r, child)
}

func runForkCase(t *testing.T, m mode, kill bool, run func(*rig, bool)) {
	t.Helper()
	r := newForkRig(t, m)
	r.startAll()
	run(r, kill)
}

func promptDone(t *testing.T, c *client, sid uuid.UUID, text, delivery string) legionacp.TurnEnded {
	t.Helper()
	end := c.prompt(sid, text, delivery).wait(t, forkTestBound)
	if end.Code != string(event.CodeDone) || end.SessionID != sid.String() {
		t.Fatalf("prompt %q to %s ended %+v, want done in that session", text, sid, end)
	}
	return end
}

func (r *rig) forkSession(c *client, parent uuid.UUID, cursor string) (uuid.UUID, int64) {
	t := r.t
	t.Helper()
	req := acp.UnstableForkSessionRequest{SessionId: acp.SessionId(parent.String()), Cwd: r.workDir, McpServers: []acp.McpServer{}}
	if err := req.Meta.Set(legionacp.KeyWorkspace, "shared"); err != nil {
		t.Fatal(err)
	}
	if cursor != "" {
		if err := req.Meta.Set(legionacp.KeyCursor, cursor); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := c.conn.UnstableForkSession(c.ctx, req)
	if err != nil {
		t.Fatalf("session/fork %s at %q: %v", parent, cursor, err)
	}
	fork, err := uuid.Parse(string(resp.SessionId))
	if err != nil || fork == uuid.Nil || fork == parent {
		t.Fatalf("session/fork %s answered %q, want a new session id", parent, resp.SessionId)
	}
	r.trackSession(fork)
	var point int64
	if err := resp.Meta.Get(legionacp.KeySeq, &point); err != nil || point <= 0 {
		t.Fatalf("session/fork %s answered invalid point %d: %v", parent, point, err)
	}
	return fork, point
}

func heldPrompt(text string, kill bool) string {
	if kill {
		return text + "-held"
	}
	return text
}

func (r *rig) promptFork(c *client, fork uuid.UUID, text string, kill bool) *client {
	t := r.t
	t.Helper()
	const delivery = "fork-reply"
	pending := c.prompt(fork, text, delivery)
	r.finishForkTurn(fork, text, kill)
	if kill && r.mode == together {
		// The crash also closed the gateway. The same delivery must return the committed turn.
		c = r.dial()
		pending = c.prompt(fork, text, delivery)
	}
	if end := pending.wait(t, forkTestBound); end.Code != string(event.CodeDone) || end.SessionID != fork.String() {
		t.Fatalf("fork prompt ended %+v, want done in %s", end, fork)
	}
	return c
}

func (r *rig) finishForkTurn(sid uuid.UUID, prompt string, kill bool) {
	t := r.t
	t.Helper()
	var started event.Event
	if kill {
		started = r.waitForkEvent(sid, event.KindTurnStarted, nil)
		req := r.waitModelStart(prompt)
		if req.Received.IsZero() || !req.Answered.IsZero() || time.Since(req.Received) >= 10*time.Second {
			t.Fatalf("kill did not reach %q during the provider's delayed reply: received %v, answered %v", prompt, req.Received, req.Answered)
		}
		role := r.driverRole()
		r.killForkProcess(role)
		if ended := ofKind(r.events(sid), event.KindTurnEnded); len(ended) != 0 {
			t.Fatalf("fork turn ended at %d before driver restart", ended[0].Seq)
		}
		r.start(role)
	}
	ended := r.waitForkEvent(sid, event.KindTurnEnded, nil)
	if end := decode[event.TurnEnded](t, ended); end.Code != event.CodeDone {
		t.Fatalf("fork %s turn ended %s, want done", sid, end.Code)
	}
	if kill && ended.Epoch <= started.Epoch {
		t.Fatalf("fork turn ended at epoch %d, want an epoch newer than %d after restart", ended.Epoch, started.Epoch)
	}
}

func (r *rig) requireNoDeniedReads() {
	t := r.t
	t.Helper()
	for n := 1; n <= r.started; n++ {
		paths, err := filepath.Glob(filepath.Join(r.dir, fmt.Sprintf("%02d-*.log", n)))
		if err != nil || len(paths) != 1 {
			t.Fatalf("harness process %d log: paths %v, error %v", n, paths, err)
		}
		data, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(deniedRead)) {
			t.Errorf("harness attempted a denied parent read in %s:\n%s", paths[0], data)
		}
	}
}

func (r *rig) requireForkCheckpoint(fork, parent uuid.UUID, point int64) event.Checkpoint {
	t := r.t
	t.Helper()
	evs := r.events(fork)
	if len(evs) == 0 || evs[0].Kind != event.KindCheckpoint || evs[0].Seq != point+1 {
		if len(evs) == 0 {
			t.Fatalf("fork %s has no events", fork)
		}
		t.Fatalf("fork %s begins with %s at %d, want checkpoint at %d", fork, evs[0].Kind, evs[0].Seq, point+1)
	}
	cp := decode[event.Checkpoint](t, evs[0])
	if cp.Method != event.MethodFork || cp.CoversToSeq != point || cp.Fork == nil || cp.Fork.Session != parent || cp.Fork.Seq != point {
		t.Fatalf("fork %s checkpoint: method %s, covers %d, source %+v, want fork of %s at %d", fork, cp.Method, cp.CoversToSeq, cp.Fork, parent, point)
	}
	return cp
}

func requireCopiedCall(t *testing.T, cp event.Checkpoint, call, want string) {
	t.Helper()
	var count int
	for _, group := range [][]event.Item{cp.WindowItems, cp.AfterItems} {
		for _, item := range group {
			if item.Type != event.ItemFunctionCallOutput || item.CallID != call {
				continue
			}
			count++
			// The checkpoint encodes may_have_run as an incomplete Open Responses output.
			if item.Status != "incomplete" || len(item.Output) != 1 || item.Output[0].Text != want {
				t.Fatalf("checkpoint output of %s = %+v, want an incomplete output with %q", call, item, want)
			}
		}
	}
	if count != 1 {
		t.Fatalf("checkpoint contains %d outputs for %s, want one", count, call)
	}
}

func requireWireCallAnswer(t *testing.T, req modelRequest, call, want string) {
	t.Helper()
	var count int
	for _, block := range req.toolResults() {
		if block.call == call {
			count++
			if block.text != want || !block.isError {
				t.Fatalf("provider saw output %+v for %s, want the error %q", block, call, want)
			}
		}
	}
	if count != 1 {
		t.Fatalf("provider saw %d results for call %s, want one in %s", count, call, req.Request)
	}
}

func (r *rig) completedModelRequest(prompt string, step int) modelRequest {
	r.t.Helper()
	return testwait.Until(r.t, fmt.Sprintf("record of the completed provider request for %q at step %d", prompt, step), func() (modelRequest, bool) {
		for _, req := range r.model.requests(r.t) {
			if req.Prompt == prompt && req.Step == step && !req.Answered.IsZero() {
				return req, true
			}
		}
		return modelRequest{}, false
	})
}

func decodeProviderRequest(t *testing.T, req modelRequest) map[string]json.RawMessage {
	t.Helper()
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(req.Request, &wire); err != nil || len(wire) == 0 {
		t.Fatalf("decode provider request for %q: %v (%s)", req.Prompt, err, req.Request)
	}
	return wire
}

// Strip only cache markers on provider messages and content blocks, not fields inside tool inputs.
func providerMessagesWithoutCache(t *testing.T, raw json.RawMessage) []map[string]any {
	t.Helper()
	var msgs []map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&msgs); err != nil || len(msgs) == 0 {
		t.Fatalf("decode provider messages: %v (%s)", err, raw)
	}
	for _, msg := range msgs {
		delete(msg, "cache_control")
		delete(msg, "prompt_cache_breakpoint")
		for _, block := range messageBlocks(msg) {
			delete(block, "cache_control")
			delete(block, "prompt_cache_breakpoint")
		}
	}
	return msgs
}

func messageBlocks(msg map[string]any) []map[string]any {
	parts, _ := msg["content"].([]any)
	var out []map[string]any
	for _, part := range parts {
		if block, ok := part.(map[string]any); ok {
			out = append(out, block)
		}
	}
	return out
}

func requireSameRequestHead(t *testing.T, parent, fork map[string]json.RawMessage) {
	t.Helper()
	for _, field := range []string{"system", "tools"} {
		if len(parent[field]) == 0 || bytes.Equal(parent[field], []byte("null")) || !bytes.Equal(parent[field], fork[field]) {
			t.Fatalf("fork's %s bytes differ: parent %s, fork %s", field, parent[field], fork[field])
		}
	}
}

func requireMessagePrefix(t *testing.T, got, want []map[string]any) {
	t.Helper()
	if len(want) == 0 || len(got) < len(want) || !reflect.DeepEqual(got[:len(want)], want) {
		t.Fatalf("messages %v do not begin with nonempty prefix %v", got, want)
	}
}

func requireLastPrompt(t *testing.T, msgs []map[string]any, want string) {
	t.Helper()
	last := msgs[len(msgs)-1]
	blocks := messageBlocks(last)
	if last["role"] != "user" || len(blocks) == 0 || blocks[len(blocks)-1]["type"] != "text" || blocks[len(blocks)-1]["text"] != want {
		t.Fatalf("last provider message = %v, want user prompt %q", last, want)
	}
}

// The child's reply to task replaces just the parent's task result. The task call itself (including
// arguments and any accompanying text) and every earlier message must remain unchanged.
func requireTaskPrefix(t *testing.T, parent, child []map[string]any, call string) {
	t.Helper()
	for i, msg := range parent {
		blocks := messageBlocks(msg)
		if msg["role"] != "user" || len(blocks) == 0 || blocks[0]["type"] != "tool_result" || blocks[0]["tool_use_id"] != call {
			continue
		}
		if i == 0 || i >= len(child) {
			t.Fatalf("task result has no shared prefix or is missing in the child: parent %v, child %v", parent, child)
		}
		requireMessagePrefix(t, child, parent[:i])
		if !slices.ContainsFunc(messageBlocks(parent[i-1]), func(b map[string]any) bool {
			return b["type"] == "tool_use" && b["id"] == call && b["name"] == "task"
		}) {
			t.Fatalf("parent's task result for %s did not follow the matching task call: %v", call, parent[i-1])
		}
		result := messageBlocks(child[i])
		if child[i]["role"] != "user" || len(result) == 0 || result[0]["type"] != "tool_result" || result[0]["tool_use_id"] != call {
			t.Fatalf("child did not replace the result of %s at message %d: %v", call, i, child[i])
		}
		return
	}
	t.Fatalf("parent request does not answer task call %s: %v", call, parent)
}

func requireToolWithdrawals(t *testing.T, tools json.RawMessage, msgs []map[string]any, keep, prompt string) {
	t.Helper()
	var declared []struct{ Name string }
	if err := json.Unmarshal(tools, &declared); err != nil {
		t.Fatalf("decode declared tools: %v", err)
	}
	var want, got []string
	var kept bool
	for _, tool := range declared {
		if tool.Name == keep {
			kept = true
		} else {
			want = append(want, tool.Name)
		}
	}
	if !kept || len(want) == 0 {
		t.Fatalf("tool withdrawal cannot be checked against declared tools %s with %q kept", tools, keep)
	}
	var systems int
	for i, msg := range msgs {
		if msg["role"] != "system" {
			continue
		}
		systems++
		if i != len(msgs)-1 || i == 0 || msgs[i-1]["role"] != "user" || !slices.ContainsFunc(messageBlocks(msgs[i-1]), func(b map[string]any) bool {
			return b["type"] == "text" && b["text"] == prompt
		}) {
			t.Fatalf("tool withdrawal must follow the child's task prompt: %v", msgs)
		}
		for _, b := range messageBlocks(msg) {
			tool, _ := b["tool"].(map[string]any)
			name, _ := tool["name"].(string)
			if b["type"] != "tool_removal" || name == "" {
				t.Fatalf("unexpected block in withdrawal message: %v", b)
			}
			got = append(got, name)
		}
	}
	slices.Sort(want)
	slices.Sort(got)
	if systems != 1 || !slices.Equal(got, want) {
		t.Fatalf("child has %d system messages withdrawing %v, want one withdrawing %v (keeping %s)", systems, got, want, keep)
	}
}

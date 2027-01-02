package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A client's prompt runs a turn through the real binary: the model calls bash, read and edit in
// the workspace, then starts a subagent, which runs a command of its own and ends; its end wakes
// the parent for a second turn.
func TestATurnWithBashReadEditAndASubagent(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		end := c.prompt(sid, "e2e-tools: write a file, read it, edit it, then hand a task to a subagent.", "").wait(t, 2*time.Minute)
		if end.Code != string(event.CodeDone) || end.Turn != 1 {
			t.Fatalf("the turn ended %+v, want turn 1 done", end)
		}

		evs := r.events(sid)
		results := map[string]event.ToolResult{}
		for _, ev := range ofKind(evs, event.KindToolPlanned) {
			plan := decode[event.ToolPlanned](t, ev)
			_, res, ok := resultOf(t, evs, plan.CallID)
			if !ok {
				t.Fatalf("the %s call %s has no result", plan.Name, plan.CallID)
			}
			if res.Status != event.StatusOK || res.Result.IsError {
				t.Fatalf("the %s call ended %s: %s", plan.Name, res.Status, resultText(res))
			}
			results[plan.Name] = res
		}
		for _, tool := range []string{"bash", "read", "edit", "task"} {
			if _, ok := results[tool]; !ok {
				t.Fatalf("the turn made no %s call; it made %v", tool, keys(results))
			}
		}
		if text := resultText(results["bash"]); !strings.Contains(text, "wrote-e2e-tools") {
			t.Errorf("bash's result is %q, want the command's output", text)
		}
		if text := resultText(results["read"]); !strings.Contains(text, "alpha") || !strings.Contains(text, "beta") {
			t.Errorf("read's result is %q, want the file bash wrote", text)
		}
		if data, err := os.ReadFile(filepath.Join(r.workDir, "e2e-tools.txt")); err != nil || string(data) != "alpha\ngamma\n" {
			t.Errorf("the workspace's file holds %q (%v), want edit's change", data, err)
		}
		testwait.Eventually(t, "the client to see each call complete and the turn's reply", func() bool {
			updates := c.toolUpdates(sid)
			for _, ev := range ofKind(evs, event.KindToolPlanned) {
				seen := updates[decode[event.ToolPlanned](t, ev).CallID]
				if len(seen) == 0 || seen[len(seen)-1] != "completed" {
					return false
				}
			}
			return strings.Contains(c.agentText(sid), "The parent's turn is done")
		})

		child := r.child(sid)
		if !strings.Contains(resultText(results["task"]), child.String()) {
			t.Errorf("the task call's result %q does not name the child %s", resultText(results["task"]), child)
		}
		r.waitEvent(child, "the child's end to be published", event.KindChildEndPublished, nil)
		childEvs := r.events(child)
		childEnd := decode[event.SessionEnded](t, ofKind(childEvs, event.KindSessionEnded)[0])
		if childEnd.Code != event.CodeDone {
			t.Errorf("the child ended %s, want done", childEnd.Code)
		}
		if plans := ofKind(childEvs, event.KindToolPlanned); len(plans) != 1 || decode[event.ToolPlanned](t, plans[0]).Name != "bash" {
			t.Fatalf("the child planned %d calls, want its one bash call", len(plans))
		}
		if data, err := os.ReadFile(filepath.Join(r.workDir, "e2e-child.txt")); err != nil || string(data) != "child-ran\n" {
			t.Errorf("the child's file holds %q (%v), want what its bash call wrote", data, err)
		}

		deliveryID := event.ChildEndDeliveryID(child)
		wake := r.waitEvent(sid, "the child's end in the parent's log", event.KindInput, func(ev event.Event) bool {
			return decode[event.Input](t, ev).DeliveryID == deliveryID
		})
		if in := decode[event.Input](t, wake); in.Source != event.SourceChildEnd || !in.Wake {
			t.Errorf("the child's end reached the parent as %+v, want a waking child_end input", in)
		}
		second := r.waitTurnEnd(sid, 2)
		if second.Code != event.CodeDone || !containsSeq(second.InputSeqs, wake.Seq) {
			t.Errorf("the parent's second turn %+v, want done and taking the child's end %d", second, wake.Seq)
		}
		testwait.Eventually(t, "the client to get the turn_ended notification of the turn no prompt waited for", func() bool {
			return c.gotTurnEnded(sid, 2)
		})
		if got := r.model.forRule(t, "child-end"); len(got) != 1 {
			t.Errorf("the model answered the child's end %d times, want once", len(got))
		}
	})
}

func TestNotesBelongToTheirSession(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		c := r.dial()
		parent := r.session(c)
		if end := c.prompt(parent, "e2e-notes-parent", "").wait(t, time.Minute); end.Code != string(event.CodeDone) {
			t.Fatalf("parent turn ended %+v", end)
		}
		child := r.child(parent)
		r.waitEvent(child, "the child to finish", event.KindSessionEnded, nil)
		r.waitTurnEnd(parent, 2)
		for _, tc := range []struct {
			sid        uuid.UUID
			rule       string
			own, other string
		}{
			{parent, "notes-parent", "N-P", "N-C"},
			{child, "notes-child", "N-C", "N-P"},
		} {
			revisions := ofKind(r.events(tc.sid), event.KindDocRevision)
			if len(revisions) != 1 {
				t.Fatalf("%s has %d document revisions, want one", tc.rule, len(revisions))
			}
			if doc := decode[event.DocRevision](t, revisions[0]); doc.Doc != event.DocNotes || doc.Text != tc.own {
				t.Fatalf("%s has notes %+v, want %q", tc.rule, doc, tc.own)
			}
			reqs := r.model.forRule(t, tc.rule)
			if len(reqs) < 2 || reqs[0].Step != 0 || reqs[1].Step != 1 {
				t.Fatalf("%s did not make a request after writing its notes", tc.rule)
			}
			for _, req := range reqs {
				if strings.Contains(string(req.Request), tc.other) {
					t.Errorf("a session read another session's notes: %s step %d contains %q", tc.rule, req.Step, tc.other)
				}
			}
			if !strings.Contains(string(reqs[1].Request), tc.own) {
				t.Errorf("%s's next request did not carry its notes %q", tc.rule, tc.own)
			}
		}
		reqs := r.model.forRule(t, "notes-child-end")
		if len(reqs) != 1 || !strings.Contains(string(reqs[0].Request), "N-P") || strings.Contains(string(reqs[0].Request), "N-C") {
			t.Error("the parent's request after the child ended did not carry only the parent's notes")
		}
	})
}

func TestEveryTurnEndCode(t *testing.T) {
	forEachMode(t, testEveryTurnEndCode)
}

func testEveryTurnEndCode(t *testing.T, m mode) {
	const modelStepLimit = 8
	r := newRig(t, m)
	r.driverArgs = []string{"--cost-limit", "0.01", "--max-model-steps", strconv.Itoa(modelStepLimit)}
	r.file("models.yaml", fmt.Sprintf(`providers:
  mock:
    api: anthropic-messages
    base_url: %s
    token_file: %s
    account: e2e
    api_version: "2023-06-01"
    models:
      mock-model:
        price: {input: 0.01, output: 0.01}
      fallback-model:
        price: {input: 0.01, output: 0.01}
      costly:
        price: {input: 1000000, output: 1}
      tiny:
        price: {input: 0.01, output: 0.01}
        context_window: 8192
`, r.model.url, filepath.Join(r.dir, "model-token")))
	for _, name := range []string{"costly", "tiny"} {
		r.file("agents/"+name+".md", fmt.Sprintf("---\nname: %s\nmodel: mock/%s\ncompaction: []\n---\nTest turn outcomes.\n", name, name))
	}
	r.file("agents/pair.md", "---\nname: pair\nmodel: mock/mock-model\nfallback_models: [mock/fallback-model]\n---\nTest turn outcomes.\n")
	r.startAll()
	c := r.dial()
	do := func(t *testing.T, agent, prompt string, want event.TurnCode, stop acp.StopReason) uuid.UUID {
		t.Helper()
		req := acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{}}
		if err := req.Meta.Set(legionacp.KeyAgent, agent); err != nil {
			t.Fatal(err)
		}
		res, err := c.conn.NewSession(c.ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		sid, err := uuid.Parse(string(res.SessionId))
		if err != nil {
			t.Fatal(err)
		}
		r.sessions = append(r.sessions, sid)
		pending := c.prompt(sid, prompt, "")
		if want == "cancelled" {
			r.waitEvent(sid, "the held tool to start", event.KindToolStarted, nil)
			if err := c.conn.Cancel(c.ctx, acp.CancelNotification{SessionId: res.SessionId}); err != nil {
				t.Fatal(err)
			}
		}
		clientEnd := pending.wait(t, time.Minute)
		committed := ofKind(r.events(sid), event.KindTurnEnded)
		if len(committed) != 1 {
			t.Fatalf("the %s case committed %d turn ends, want one", want, len(committed))
		}
		end := decode[event.TurnEnded](t, committed[0])
		if end.Code != want || clientEnd.Code != string(want) || end.Turn != 1 {
			t.Fatalf("turn code mismatch for %s: committed %+v, client code %s", want, end, clientEnd.Code)
		}
		got := pending.stopReason(t)
		if got != stop {
			t.Fatalf("stop reason mismatch for %s: got %s, want %s", want, got, stop)
		}
		return sid
	}

	checkRefusals := func(t *testing.T, results []event.Event, want int) {
		t.Helper()
		for _, ev := range results {
			result := decode[event.ToolResult](t, ev)
			if ev.Author != event.AuthorDriver || !result.Refused || result.Status != event.StatusError ||
				!result.Result.IsError || len(result.Result.Content) != 1 ||
				!strings.HasPrefix(result.Result.Content[0].Text, `apply_patch: a patch starts with "*** Begin Patch"`) {
				t.Fatalf("call %s did not get the driver's patch refusal: %+v (author %s)", result.CallID, result, ev.Author)
			}
		}
		if len(results) != want {
			t.Fatalf("committed %d patch refusals, want %d", len(results), want)
		}
	}
	sentTo := func(t *testing.T, model, rule string) []modelRequest {
		t.Helper()
		var out []modelRequest
		for _, req := range r.model.forModel(t, model) {
			if req.Rule == rule {
				out = append(out, req)
			}
		}
		return out
	}
	checkNoFallback := func(t *testing.T, code event.TurnCode) {
		t.Helper()
		if n := len(r.model.forModel(t, "fallback-model")); n != 0 {
			t.Fatalf("the %s case sent %d requests to fallback-model, want none", code, n)
		}
	}
	checkStoppedAfter := func(t *testing.T, evs []event.Event, rule string, want int) {
		t.Helper()
		if n := len(ofKind(evs, event.KindModelReply)); n != want {
			t.Fatalf("the refused turn committed %d model replies, want %d", n, want)
		}
		if n := len(r.model.forRule(t, rule)); n > want {
			t.Fatalf("the refused turn sent %d requests to the model, want no more than %d", n, want)
		}
	}

	cases := map[event.TurnCode]struct {
		agent, prompt string
		stop          acp.StopReason
	}{
		"done":             {"worker", "e2e-resume", acp.StopReasonEndTurn},
		"cancelled":        {"worker", "e2e-actors", acp.StopReasonCancelled},
		"cost_limit":       {"costly", "e2e-idle", acp.StopReasonMaxTurnRequests},
		"context_overflow": {"tiny", strings.Repeat("oversized context window ", 512), acp.StopReasonMaxTokens},
		"output_limit":     {"pair", "e2e-turn-output-limit", acp.StopReasonMaxTokens},
		"step_limit":       {"pair", "e2e-turn-step-limit", acp.StopReasonMaxTurnRequests},
		"model_refused":    {"worker", "e2e-turn-refusal", acp.StopReasonRefusal},
		"provider_error":   {"worker", "e2e-turn-provider-error", acp.StopReasonEndTurn},
		"history_refused":  {"pair", "e2e-turn-history-refused", acp.StopReasonEndTurn},
		"refused_loop":     {"worker", "e2e-turn-refused-loop", acp.StopReasonMaxTurnRequests},
	}
	if len(cases) != len(event.TurnCodes()) {
		t.Errorf("the exercised codes %v and event.TurnCodes() %v differ in count", keys(cases), event.TurnCodes())
	}
	for _, code := range event.TurnCodes() {
		t.Run(string(code), func(t *testing.T) {
			tc, ok := cases[code]
			if !ok {
				t.Fatalf("no fault drives committed turn code %s", code)
			}
			sid := do(t, tc.agent, tc.prompt, code, tc.stop)
			if code == event.CodeHistoryRefused {
				checkNoFallback(t, code)
				if n := len(ofKind(r.events(sid), event.KindModelReply)); n != 1 {
					t.Fatalf("the refused turn committed %d model replies, want 1", n)
				}
				sent, want := sentTo(t, "mock-model", "turn-history-refused"), 1
				if len(sent) > 0 && sent[0].carriesReasoning() {
					want = 2
				}
				if len(sent) != want {
					t.Fatalf("the history_refused case sent %d requests to mock-model, want %d", len(sent), want)
				}
			}
			if code == event.CodeOutputLimit {
				checkNoFallback(t, code)
				if n := len(sentTo(t, "mock-model", "turn-output-limit")); n != 1 {
					t.Fatalf("the output_limit case sent %d requests to mock-model, want 1", n)
				}
				evs := r.events(sid)
				replies := ofKind(evs, event.KindModelReply)
				if len(replies) != 1 {
					t.Fatalf("cut response recorded %d replies; want one without fallback", len(replies))
				}
				reply := decode[event.ModelReply](t, replies[0])
				if reply.Fault != nil || reply.Finish != string(event.CodeOutputLimit) ||
					!bytes.Contains(replies[0].Body, []byte("The saved partial answer.")) {
					t.Fatalf("cut response was not retained as a partial reply: %+v", reply)
				}
			}
			if code == event.CodeStepLimit {
				checkNoFallback(t, code)
				if n := len(sentTo(t, "mock-model", "turn-step-limit")); n != modelStepLimit {
					t.Fatalf("the step_limit case sent %d requests to mock-model, want %d", n, modelStepLimit)
				}
			}
			if code == "refused_loop" {
				evs := r.events(sid)
				results := ofKind(evs, event.KindToolResult)
				if len(results) != 3 {
					t.Fatalf("the turn did not stop at the third refusal: %d results", len(results))
				}
				if starts := ofKind(evs, event.KindToolStarted); len(starts) != 0 {
					t.Fatalf("a call started after three consecutive refusals: %+v", starts)
				}
				snapshot, err := r.log.Load(r.ctx, sid)
				if err != nil {
					t.Fatal(err)
				}
				if calls := snapshot.Head.OpenCalls; len(calls) != 0 {
					t.Fatalf("the stopped turn left pending calls: %v", calls)
				}
				checkRefusals(t, results, 3)
				checkStoppedAfter(t, evs, "turn-refused-loop", 3)
			}
		})
	}
	t.Run("changed_arguments", func(t *testing.T) {
		sid := do(t, "worker", "e2e-turn-changed-arguments", "done", acp.StopReasonEndTurn)
		results := ofKind(r.events(sid), event.KindToolResult)
		if n := len(results); n != 3 {
			t.Fatalf("the changed call did not run through the model: %d results, want 3", n)
		}
		checkRefusals(t, results, 3)
	})
	t.Run("changed_call_resets", func(t *testing.T) {
		sid := do(t, "worker", "e2e-turn-argument-reset", "refused_loop", acp.StopReasonMaxTurnRequests)
		evs := r.events(sid)
		checkRefusals(t, ofKind(evs, event.KindToolResult), 5)
		checkStoppedAfter(t, evs, "turn-argument-reset", 5)
	})
	t.Run("run_resets", func(t *testing.T) {
		sid := do(t, "worker", "e2e-turn-run-reset", "done", acp.StopReasonEndTurn)
		evs := r.events(sid)
		results := ofKind(evs, event.KindToolResult)
		if len(results) != 5 {
			t.Fatalf("the turn committed %d results, want two refusals on either side of a successful call", len(results))
		}
		checkRefusals(t, results[:2], 2)
		checkRefusals(t, results[3:], 2)
		if result := decode[event.ToolResult](t, results[2]); result.Status != event.StatusOK || result.Refused || result.Result.IsError {
			t.Fatalf("the middle call did not succeed: %+v", result)
		}
		docs := ofKind(evs, event.KindDocRevision)
		if len(docs) != 1 || decode[event.DocRevision](t, docs[0]).Text != "ran between refusals" {
			t.Fatalf("the middle call did not save its notes: %v", docs)
		}
	})
}

// The same input delivered twice while its turn runs, and once more through submit, is one log
// entry and one effect: one turn, one run of its tool, one model call per step.
func TestADuplicateDeliveryCommitsOnce(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		const text, id = "e2e-dup: one delivery, sent three times.", "e2e-dup-delivery"
		c := r.dial()
		sid := r.session(c)
		first := c.prompt(sid, text, id)
		r.waitEvent(sid, "the turn to start", event.KindTurnStarted, nil)
		c2 := r.dial()
		second := c2.prompt(sid, text, id)
		r.waitEvent(sid, "the turn's tool to start", event.KindToolStarted, nil)
		again := c.submit(t, sid, text, id)
		if n := len(ofKind(r.events(sid), event.KindToolResult)); n != 0 {
			t.Fatalf("the turn's tool had ended (%d results) when the repeats were in: they must land while the turn runs", n)
		}
		r.file("work/e2e-dup-go", "")
		one, two := first.wait(t, time.Minute), second.wait(t, time.Minute)
		if !c2.gotTurnEnded(sid, 1) {
			t.Fatal("the second connection did not stream the turn's end")
		}

		evs := r.events(sid)
		inputs := ofKind(evs, event.KindInput)
		if len(inputs) != 1 {
			t.Fatalf("the log holds %d inputs, want one", len(inputs))
		}
		if !again.Dup || again.Seq != inputs[0].Seq {
			t.Errorf("the submit answered %+v, want dup of seq %d", again, inputs[0].Seq)
		}
		if one.InputSeq != inputs[0].Seq || two.InputSeq != inputs[0].Seq || one.Turn != 1 || two.Turn != 1 {
			t.Errorf("the prompts answered %+v and %+v, want turn 1 of input %d for both", one, two, inputs[0].Seq)
		}
		if n := len(ofKind(evs, event.KindTurnStarted)); n != 1 {
			t.Errorf("the log holds %d turns, want one", n)
		}
		if marks := readLines(t, filepath.Join(r.workDir, "e2e-dup.marks")); len(marks) != 1 {
			t.Errorf("the tool ran %d times, want once", len(marks))
		}
		if got := r.model.forRule(t, "dup"); len(got) != 2 {
			t.Errorf("the model was called %d times for the delivery, want 2 (the call, then the answer)", len(got))
		}
	})
}

// A submit with the fields envoy/internal/beside/submit.go sends wakes a session opened with no
// workspace once. No Envoy adapter process runs here: the input is Envoy-shaped, written straight to
// the gateway. The turn's bash call is refused before it runs, since the session has no workspace.
func TestAnEnvoyShapedGatewayInputWakesTheWorkspaceFreeSessionOnce(t *testing.T) {
	r := newRig(t, apart)
	r.start("gateway")
	r.start("driver")
	first := r.dial()
	sid, err := first.openWithoutWorkspace(r.workDir)
	if err != nil {
		t.Fatal(err)
	}
	if end := first.prompt(sid, "e2e-resume: establish the session", "first-turn").wait(t, 30*time.Second); end.Code != string(event.CodeDone) {
		t.Fatalf("the original turn ended %+v, want it to finish before the Envoy input", end)
	}
	first.close()

	relay := r.dial()
	const delivery = "kept-architect-message"
	wake := true
	params := legionacp.SubmitParams{
		SessionID: sid.String(), DeliveryID: delivery, Wake: &wake, Source: string(event.SourceEnvoy),
		Prompt: []acp.ContentBlock{acp.TextBlock("legion-smoke-$((6*7)): the architect's kept message")},
	}
	sent := actorCall[legionacp.SubmitResult](t, relay, legionacp.MethodSubmit, params)
	if sent.Dup || sent.Seq == 0 {
		t.Fatalf("the kept message submission returned %+v, want a new input", sent)
	}
	ended := r.waitEvent(sid, "the Envoy input's turn to end", event.KindTurnEnded, func(e event.Event) bool {
		return decode[event.TurnEnded](t, e).Turn == 2
	})
	if end := decode[event.TurnEnded](t, ended); end.Code != event.CodeDone {
		t.Fatalf("the Envoy turn ended %+v, want done", end)
	}
	replay := actorCall[legionacp.SubmitResult](t, relay, legionacp.MethodSubmit, params)
	if !replay.Dup || replay.Seq != sent.Seq {
		t.Fatalf("replayed the kept message: %+v, want a repeat of input %d", replay, sent.Seq)
	}

	events := r.events(sid)
	inputs, turns := ofKind(events, event.KindInput), ofKind(events, event.KindTurnStarted)
	if len(inputs) != 2 || len(turns) != 2 {
		t.Fatalf("the session has %d inputs and %d turns, want the original and one Envoy turn", len(inputs), len(turns))
	}
	in, turn := decode[event.Input](t, inputs[1]), decode[event.TurnStarted](t, turns[1])
	if in.DeliveryID != delivery || in.Source != event.SourceEnvoy || !in.Wake ||
		len(turn.InputSeqs) != 1 || turn.InputSeqs[0] != inputs[1].Seq || inputs[1].Seq != sent.Seq {
		t.Fatalf("the Envoy input %d is %+v, second turn %+v, want the turn started by input %d with delivery %q", inputs[1].Seq, in, turn, sent.Seq, delivery)
	}
	var answer string
	for _, e := range ofKind(events, event.KindModelReply) {
		reply := decode[event.ModelReply](t, e)
		if reply.Turn == 2 {
			answer += text(reply.Items)
		}
	}
	if answer != "legion-smoke-42" {
		t.Fatalf("the Envoy turn's saved answer = %q, want the scripted model's reply", answer)
	}
	head, err := r.log.Head(r.ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if head.Spec.Workspace != nil || len(ofKind(events, event.KindWorkspaceSet)) != 0 || len(ofKind(events, event.KindToolStarted)) != 0 {
		t.Fatalf("the message attached a workspace or started a tool in the session: %+v", head.Spec.Workspace)
	}
	var opened *event.WindowHead
	for _, e := range ofKind(events, event.KindCheckpoint) {
		if cp := decode[event.Checkpoint](t, e); cp.Method == event.MethodOpen {
			opened = cp.WindowHead
		}
	}
	if opened == nil || opened.WorkspaceAtOpen {
		t.Fatalf("the session's open checkpoint has the window head %+v, want one with no workspace at open", opened)
	}
	planned := ofKind(events, event.KindToolPlanned)
	if len(planned) != 1 {
		t.Fatalf("the session planned %d tool calls, want the Envoy turn's one bash call", len(planned))
	}
	call := decode[event.ToolPlanned](t, planned[0])
	_, res, ok := resultOf(t, events, call.CallID)
	if call.Turn != 2 || call.Name != "bash" || !ok || !res.Refused || !res.Result.IsError || res.Status != event.StatusError {
		t.Fatalf("the Envoy turn's call %+v ended %+v (found %t), want bash in turn 2 refused as an error", call, res, ok)
	}
	if text := resultText(res); !strings.Contains(strings.ToLower(text), "workspace") {
		t.Errorf("the refusal reads %q, want it to name the missing workspace", text)
	}
	if got := r.model.forRule(t, "smoke-turn"); len(got) != 2 {
		t.Fatalf("the model was called %d times for the Envoy turn, want 2 (the call, then the answer)", len(got))
	}
}

func TestUnsupportedPromptContentLeavesSessionUsable(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		c := r.dial()
		uri := "https://example.invalid/image.png"
		const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
		broken := base64.StdEncoding.EncodeToString(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 1024)...))
		large := pngFixture(t, 64, 64)
		long := base64.StdEncoding.EncodeToString(large)
		still := gifFixture(t, 1)
		attach := func(block acp.ContentBlock) []acp.ContentBlock {
			return []acp.ContentBlock{acp.TextBlock("Consider this attachment."), block}
		}
		for _, tc := range []struct {
			name   string
			prompt []acp.ContentBlock
		}{
			{"embedded blob", attach(acp.ResourceBlock(acp.EmbeddedResourceResource{
				BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///sample.bin", Blob: "AAE="},
			}))},
			{"URI image", attach(acp.ContentBlock{Image: &acp.ContentBlockImage{
				Type: "image", Uri: &uri, MimeType: "image/png",
			}})},
			{"file media type", attach(acp.ImageBlock(png, "application/zip"))},
			{"unsupported image media type", attach(acp.ImageBlock(png, "image/heic"))},
			{"incorrect image media type", attach(acp.ImageBlock(png, "image/jpeg"))},
			{"invalid base64", attach(acp.ImageBlock("not base64!", "image/png"))},
			{"incomplete base64 after image prefix", attach(acp.ImageBlock(png+"A", "image/png"))},
			{"incomplete base64 beyond sniffed header", attach(acp.ImageBlock(long+"A", "image/png"))},
			{"PNG signature without image data", attach(acp.ImageBlock(broken, "image/png"))},
			{"PNG cut short", attach(acp.ImageBlock(base64.StdEncoding.EncodeToString(large[:len(large)-20]), "image/png"))},
			{"image wider than the provider limit", attach(acp.ImageBlock(base64.StdEncoding.EncodeToString(pngFixture(t, 8001, 1)), "image/png"))},
			{"animated GIF", attach(acp.ImageBlock(gifFixture(t, 2), "image/gif"))},
			{"blank prompt", []acp.ContentBlock{acp.TextBlock(""), acp.TextBlock(" \n\t")}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sid := r.session(c)
				_, err := c.conn.Prompt(r.ctx, acp.PromptRequest{
					SessionId: acp.SessionId(sid.String()),
					Prompt:    tc.prompt,
				})
				var refusal *acp.RequestError
				if !errors.As(err, &refusal) || refusal.Code != -32602 {
					t.Errorf("prompt answered %v, want an invalid params refusal", err)
				}
				if n := len(ofKind(r.events(sid), event.KindInput)); n != 0 {
					t.Errorf("unsupported prompt committed %d inputs, want none", n)
				}

				end := c.prompt(sid, "An ordinary follow-up prompt.", "").wait(t, time.Minute)
				if end.Code != string(event.CodeDone) || end.Turn != 1 {
					t.Errorf("follow-up prompt ended %s on turn %d, want done on turn 1", end.Code, end.Turn)
				}
			})
		}

		t.Run("supported content", func(t *testing.T) {
			const prompt = "Look at this image and this note."
			sid := r.session(c)
			note := acp.ResourceBlock(acp.EmbeddedResourceResource{
				TextResourceContents: &acp.TextResourceContents{Uri: "file:///notes.txt", Text: "The note says plum."},
			})
			req := acp.PromptRequest{
				SessionId: acp.SessionId(sid.String()),
				Prompt:    []acp.ContentBlock{acp.TextBlock(prompt), acp.TextBlock(" "), note, acp.ImageBlock(png, "image/png"), acp.ImageBlock(still, "image/gif")},
			}
			resp, err := c.conn.Prompt(r.ctx, req)
			if err != nil {
				t.Fatalf("prompt with supported content answered %v", err)
			}
			var end legionacp.TurnEnded
			if err := resp.Meta.Get(legionacp.KeyTurnEnded, &end); err != nil || end.Code != string(event.CodeDone) {
				t.Fatalf("prompt with supported content ended %+v (%v), want done", end, err)
			}
			inputs := ofKind(r.events(sid), event.KindInput)
			if len(inputs) != 1 {
				t.Fatalf("the log has %d inputs, want one", len(inputs))
			}
			in := decode[event.Input](t, inputs[0])
			if len(in.Items) != 1 || len(in.Items[0].Content) != len(req.Prompt) ||
				in.Items[0].Content[1].Type != "input_text" || in.Items[0].Content[1].Text != " " {
				t.Errorf("the log did not preserve the original blank text block")
			}

			record := testwait.Until(t, "the mock model to record the image prompt", func() (modelRequest, bool) {
				for _, request := range r.model.requests(t) {
					if strings.HasPrefix(request.Prompt, prompt) {
						return request, true
					}
				}
				return modelRequest{}, false
			})
			var wire struct {
				Messages []struct {
					Role    string `json:"role"`
					Content []struct {
						Type   string `json:"type"`
						Text   string `json:"text"`
						Source struct {
							MediaType string `json:"media_type"`
							Data      string `json:"data"`
						} `json:"source"`
					} `json:"content"`
				} `json:"messages"`
			}
			if err := json.Unmarshal(record.Request, &wire); err != nil {
				t.Fatal(err)
			}
			pngSeen, gifSeen, noted := false, false, false
			for _, msg := range wire.Messages {
				for _, part := range msg.Content {
					switch {
					case part.Type == "text" && strings.TrimSpace(part.Text) == "":
						t.Errorf("the model request held a blank %s text block", msg.Role)
					case msg.Role == "user" && part.Type == "text" && part.Text == "file:///notes.txt:\nThe note says plum.":
						noted = true
					case msg.Role == "user" && part.Type == "image" && part.Source.MediaType == "image/png" && part.Source.Data == png:
						pngSeen = true
					case msg.Role == "user" && part.Type == "image" && part.Source.MediaType == "image/gif" && part.Source.Data == still:
						gifSeen = true
					}
				}
			}
			if !pngSeen {
				t.Error("the model request did not carry the prompt's PNG as a user image")
			}
			if !gifSeen {
				t.Error("the model request did not carry the prompt's GIF as a user image")
			}
			if !noted {
				t.Error("the model request did not carry the note with its URI")
			}
		})
	})
}

type inputsRig struct {
	*rig
	client *client
}

func newInputsRig(t *testing.T, m mode) *inputsRig {
	t.Helper()
	r := newConfiguredRig(t, m, rigOptions{untilTeardown: true})
	r.startAll()
	return &inputsRig{rig: r, client: r.dial()}
}

func (r *inputsRig) openSession(t *testing.T, model, frontmatter string) uuid.UUID {
	t.Helper()
	req := acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{}}
	definition := legionacp.AgentDefinition{Name: "replay", Body: "---\nname: replay\nmodel: " + model + "\n" + frontmatter + "---\nAnswer briefly.\n"}
	if err := req.Meta.Set(legionacp.KeyAgentDefinition, definition); err != nil {
		t.Fatal(err)
	}
	resp, err := r.client.conn.NewSession(r.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	sid := uuid.MustParse(string(resp.SessionId))
	r.sessions = append(r.sessions, sid)
	return sid
}

func (r *inputsRig) send(t *testing.T, sid uuid.UUID, content ...acp.ContentBlock) (legionacp.TurnEnded, error) {
	t.Helper()
	resp, err := r.client.conn.Prompt(r.ctx, acp.PromptRequest{SessionId: acp.SessionId(sid.String()), Prompt: content})
	var end legionacp.TurnEnded
	if err == nil {
		if err := resp.Meta.Get(legionacp.KeyTurnEnded, &end); err != nil || end.Turn == 0 {
			t.Fatalf("prompt has no turn end: %+v (%v)", resp, err)
		}
	}
	return end, err
}

func (r *inputsRig) follow(t *testing.T, sid uuid.UUID, wantTurn int) {
	t.Helper()
	for i := range 2 {
		got, err := r.send(t, sid, acp.TextBlock("An ordinary follow-up prompt."))
		if err != nil || got.Code != string(event.CodeDone) || got.Turn != wantTurn+i {
			t.Errorf("follow-up %d ended %+v (%v), want done on turn %d", i+1, got, err, wantTurn+i)
		}
	}
}

func TestAcceptedInputsStaySendable(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		in := newInputsRig(t, m)
		r, c := in.rig, in.client
		openSession, send, follow := in.openSession, in.send, in.follow
		session := func(t *testing.T, model string, order ...string) uuid.UUID {
			t.Helper()
			compaction := "compaction: [shake]\n"
			if len(order) != 0 {
				compaction = order[0]
			}
			return openSession(t, model, "tools: []\n"+compaction)
		}
		smallPNG := base64.StdEncoding.EncodeToString(pngFixture(t, 2, 1))
		t.Run("unshrinkable text", func(t *testing.T) {
			sid := session(t, "[mock/small-window, mock/large-window]")
			huge := strings.Repeat("oversized body ", 2400)
			end, err := send(t, sid, acp.TextBlock(huge))
			refused := func(where string, err error) {
				t.Helper()
				var refusal *acp.RequestError
				var data legionacp.ErrorData
				if !errors.As(err, &refusal) || refusal.Code != -32602 ||
					json.Unmarshal(refusal.Data, &data) != nil || data.Code != "prompt_too_large" {
					t.Errorf("%s answered %v, want prompt_too_large (prompt turn: %+v)", where, err, end)
				}
			}
			refused("over-window prompt", err)
			blocks := []acp.ContentBlock{acp.TextBlock(huge)}
			_, err = c.conn.CallExtension(r.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
				SessionID: sid.String(), DeliveryID: "fresh-oversized-input",
				Prompt: []acp.ContentBlock{acp.TextBlock(strings.Repeat("text", 8190))},
			})
			refused("over-window submit", err)
			_, err = c.conn.CallExtension(r.ctx, legionacp.MethodSteering, legionacp.SteeringParams{
				SessionID: sid.String(), Prompt: blocks,
			})
			refused("over-window steering", err)
			if n := len(ofKind(r.events(sid), event.KindInput)); n != 0 {
				t.Errorf("refused prompt committed %d inputs, want zero", n)
			}
			follow(t, sid, 1)
			first := c.submit(t, sid, "A sendable prompt.", "repeated-input")
			raw, duplicateErr := c.conn.CallExtension(r.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
				SessionID: sid.String(), DeliveryID: "repeated-input",
				Prompt: blocks,
			})
			var duplicate legionacp.SubmitResult
			if duplicateErr != nil || json.Unmarshal(raw, &duplicate) != nil || !duplicate.Dup || duplicate.Seq != first.Seq {
				t.Errorf("repeated delivery answered %s (%v), want duplicate seq %d", raw, duplicateErr, first.Seq)
			}
			if n := len(ofKind(r.events(sid), event.KindInput)); n != 3 {
				t.Errorf("the duplicate appended an input: got %d, want the two follow-ups and one submit", n)
			}
		})
		t.Run("text fits the larger fallback", func(t *testing.T) {
			sid := session(t, "[mock/small-window, mock/large-window]")
			end, err := send(t, sid, acp.TextBlock(strings.Repeat("fits the larger fallback ", 200)))
			if err != nil || end.Code != string(event.CodeDone) || end.Model != "large-window" {
				t.Errorf("prompt ended %+v (%v), want done by the larger fallback", end, err)
			}
		})
		for _, tc := range []struct {
			model string
			want  int
		}{{"plain", 0}, {"limited", 1}} {
			t.Run(tc.model, func(t *testing.T) {
				sid := session(t, "mock/"+tc.model)
				label := "Read pictures on " + tc.model
				end, err := send(t, sid, acp.TextBlock(label), acp.ImageBlock(smallPNG, "image/png"), acp.ImageBlock(smallPNG, "image/png"))
				if err != nil || end.Code != string(event.CodeDone) {
					t.Errorf("image prompt ended %+v (%v), want done", end, err)
				}
				follow(t, sid, 2)
				request := inputModelRequest(t, r, tc.model, label)
				if got := bytes.Count(request, []byte(`"type":"image"`)); got != tc.want {
					t.Errorf("model received %d images, want %d", got, tc.want)
				}
				if got := bytes.Count(request, []byte("[Harness notice: Image not sent:")); got != 2-tc.want {
					t.Errorf("model received %d omission markers, want %d", got, 2-tc.want)
				}
				input := decode[event.Input](t, ofKind(r.events(sid), event.KindInput)[0])
				if len(input.Items) != 1 || len(input.Items[0].Content) != 3 {
					t.Fatalf("the log did not keep the prompt and both images: %+v", input.Items)
				}
				for _, block := range input.Items[0].Content[1:] {
					if block.ImageURL != "data:image/png;base64,"+smallPNG {
						t.Error("the log did not retain the client image")
					}
				}
			})
		}
		t.Run("text-only window counts an image marker as text", func(t *testing.T) {
			sid := session(t, "mock/tight-plain")
			var b bytes.Buffer
			if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 768, 768))); err != nil {
				t.Fatal(err)
			}
			data := base64.StdEncoding.EncodeToString(b.Bytes())
			label := "The image itself exceeds this model's context window."
			end, err := send(t, sid, acp.TextBlock(label), acp.ImageBlock(data, "image/png"))
			if err != nil || end.Code != string(event.CodeDone) {
				t.Errorf("prompt with an image marker ended %+v (%v), want done", end, err)
			}
			follow(t, sid, 2)
			for _, ev := range r.events(sid) {
				if ev.Kind == event.KindCompactionFailed ||
					(ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method != event.MethodOpen) {
					t.Fatalf("a prompt with a text marker triggered unnecessary compaction at seq %d", ev.Seq)
				}
			}
		})
		for _, tc := range []struct {
			name, model, order, first, second string
		}{
			{"shake leaves the request too large", "mock/large-window", "", strings.Repeat("alpha part ", 1640), strings.Repeat("bravo part ", 1640)},
			{"summary fits the larger fallback", "[mock/small-window, mock/large-window]", "compaction: [soft]\n", strings.Repeat("fallback text ", 450), "Trigger soft compaction."},
			{"summary leaves room for output", "[mock/small-window, mock/large-window]", "compaction: [soft]\n", strings.Repeat("short text ", 75), strings.Repeat("fallback text ", 220)},
			{"summary bounds the covered transcript", "mock/large-window", "compaction: [soft]\n", strings.Repeat("long supplied context ", 1380), "Trigger soft compaction."},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sid := session(t, tc.model, tc.order)
				start := len(r.model.requests(t))
				for i, text := range []string{tc.first, tc.second} {
					end, err := send(t, sid, acp.TextBlock(text))
					if err != nil || end.Code != string(event.CodeDone) {
						t.Errorf("prompt %d ended %s (%v), want done", i+1, end.Code, err)
					}
				}
				follow(t, sid, 3)
				if tc.name == "summary leaves room for output" || tc.name == "summary fits the larger fallback" {
					prompt := "The conversation to summarize:\n\nuser: " + strings.TrimSpace(tc.first)
					inputModelRequest(t, r, "large-window", prompt)
					assertNoProviderContextRefusals(t, r, start)
				}
				var summarized bool
				for _, ev := range ofKind(r.events(sid), event.KindCheckpoint) {
					summarized = summarized || decode[event.Checkpoint](t, ev).Method == event.MethodSoft
				}
				if !summarized {
					t.Error("no soft checkpoint kept the session sendable")
				}
			})
		}
		t.Run("tools count toward the model window", func(t *testing.T) {
			start := len(r.model.requests(t))
			defer assertNoProviderContextRefusals(t, r, start)
			for _, image := range []bool{false, true} {
				sid := openSession(t, "[mock/tool-narrow, mock/large-window]", "compaction: [shake]\n")
				label := fmt.Sprintf("A short request with the built-in tools (image=%t).", image)
				blocks := []acp.ContentBlock{acp.TextBlock(label)}
				if image {
					data := base64.StdEncoding.EncodeToString(pngFixture(t, 768, 768))
					blocks = append(blocks, acp.ImageBlock(data, "image/png"))
				}
				got, err := send(t, sid, blocks...)
				if err != nil || got.Code != string(event.CodeDone) || got.Model != "large-window" {
					t.Errorf("request with image=%t ended %s on %q (%v), want the larger fallback", image, got.Code, got.Model, err)
				}
				if image && got.Code == string(event.CodeDone) && got.Model == "large-window" {
					request := inputModelRequest(t, r, "large-window", label)
					if n := bytes.Count(request, []byte(`"type":"image"`)); n != 1 {
						t.Errorf("the vision fallback received %d images, want 1", n)
					}
				}
			}
		})
		t.Run("tools count toward compaction", func(t *testing.T) {
			start := len(r.model.requests(t))
			defer assertNoProviderContextRefusals(t, r, start)
			sid := openSession(t, "[mock/tool-compaction, mock/large-window]", "")
			for i, text := range []string{strings.Repeat("abcd", 1000), strings.Repeat("efgh", 900), strings.Repeat("ijkl", 1500)} {
				got, err := send(t, sid, acp.TextBlock(text))
				if err != nil || got.Code != string(event.CodeDone) {
					t.Errorf("prompt %d ended %s (%v), want done", i+1, got.Code, err)
				}
			}
			follow(t, sid, 4)
			for _, ev := range ofKind(r.events(sid), event.KindCheckpoint) {
				if cp := decode[event.Checkpoint](t, ev); cp.Method == event.MethodSoft {
					return
				}
			}
			t.Error("the tools-sized margin stopped compaction before soft")
		})
		t.Run("no compaction fits the first route", func(t *testing.T) {
			sid := session(t, "[mock/small-window, mock/large-window]", "")
			for i, text := range []string{strings.Repeat("Ordinary prompt. ", 40), strings.Repeat("fallback text ", 450)} {
				got, err := send(t, sid, acp.TextBlock(text))
				if err != nil || got.Code != string(event.CodeDone) || (i == 1 && got.Model != "large-window") {
					t.Errorf("prompt %d ended %s on %q (%v), want done, with the second on the larger fallback", i+1, got.Code, got.Model, err)
				}
			}
			checkpoints := ofKind(r.events(sid), event.KindCheckpoint)
			if len(checkpoints) < 2 {
				t.Fatalf("found %d checkpoints, want the opening and a compacted window", len(checkpoints))
			}
			last := decode[event.Checkpoint](t, checkpoints[len(checkpoints)-1])
			if last.Method != event.MethodSoft {
				t.Fatalf("kept %s checkpoint, want the shorter soft checkpoint", last.Method)
			}
			var ineffectiveShake bool
			for _, attempt := range last.Attempts {
				ineffectiveShake = ineffectiveShake || (attempt.Method == event.MethodShake &&
					(strings.Contains(attempt.Reason, "left the request") || strings.Contains(attempt.Reason, "nothing eligible")))
				if attempt.Method == event.MethodSoft {
					t.Error("the chosen soft method also appears as a rejected attempt")
				}
			}
			if !ineffectiveShake {
				t.Error("the checkpoint does not explain why shake was skipped")
			}
			follow(t, sid, 3)
		})
		t.Run("fallback uses its own image token cost", func(t *testing.T) {
			sid := session(t, "[mock/plain, mock/image-window, mock/large-window]")
			start := len(r.model.requests(t))
			const label = "Try the image fallback."
			data := base64.StdEncoding.EncodeToString(pngFixture(t, 768, 768))
			got, err := send(t, sid, acp.TextBlock(label), acp.ImageBlock(data, "image/png"))
			if err != nil || got.Code != string(event.CodeDone) || got.Model != "large-window" {
				t.Fatalf("image fallback ended %s on %q (%v), want done on large-window", got.Code, got.Model, err)
			}
			req := inputModelRequest(t, r, "large-window", label)
			assertNoProviderContextRefusals(t, r, start)
			if n := bytes.Count(req, []byte(`"type":"image"`)); n != 1 {
				t.Errorf("the larger fallback got %d images, want 1", n)
			}
		})
		t.Run("provider image count across turns", func(t *testing.T) {
			sid := session(t, "mock/provider-count")
			for i, count := range []int{50, 50, 1} {
				blocks := []acp.ContentBlock{acp.TextBlock(fmt.Sprintf("Count batch %d.", i+1))}
				for range count {
					blocks = append(blocks, acp.ImageBlock(smallPNG, "image/png"))
				}
				end, err := send(t, sid, blocks...)
				if err != nil || end.Code != string(event.CodeDone) {
					t.Errorf("batch %d ended %s (%v), want done", i+1, end.Code, err)
				}
			}
			follow(t, sid, 4)
			req := inputModelRequest(t, r, "provider-count", "Count batch 3.")
			if n := bytes.Count(req, []byte(`"type":"image"`)); n != 100 || !bytes.Contains(req, []byte("provider's image count")) {
				t.Errorf("third request had %d images; want 100 images and a provider count marker", n)
			}
		})
		t.Run("Anthropic many-image history", func(t *testing.T) {
			sid := session(t, "mock/mock-model")
			wide := base64.StdEncoding.EncodeToString(pngFixture(t, 3001, 1))
			for i := range 21 {
				data := smallPNG
				if i == 0 {
					data = wide
				}
				end, err := send(t, sid, acp.TextBlock(fmt.Sprintf("Read picture %02d.", i+1)), acp.ImageBlock(data, "image/png"))
				if err != nil || end.Code != string(event.CodeDone) {
					t.Errorf("image %d ended %+v (%v), want done", i+1, end, err)
				}
			}
			follow(t, sid, 22)
			req := inputModelRequest(t, r, "mock-model", "Read picture 21.")
			if count := bytes.Count(req, []byte(`"type":"image"`)); count != 20 || !bytes.Contains(req, []byte(wide)) ||
				!bytes.Contains(req, []byte("many-image")) {
				t.Errorf("the 21st request carried %d images; want the original wide image among 20 images, and an omission marker", count)
			}
			inputs := ofKind(r.events(sid), event.KindInput)
			if len(inputs) != 23 {
				t.Fatalf("the log has %d inputs, want 21 image prompts and two follow-ups", len(inputs))
			}
			input := decode[event.Input](t, inputs[0])
			if input.Items[0].Content[1].ImageURL != "data:image/png;base64,"+wide {
				t.Error("the log did not retain the original wide image")
			}
			lastImage := decode[event.Input](t, inputs[20])
			if lastImage.Items[0].Content[1].ImageURL != "data:image/png;base64,"+smallPNG {
				t.Error("the log did not retain the image that was replaced by a marker")
			}
		})
		t.Run("Anthropic small images past twenty", func(t *testing.T) {
			sid := session(t, "mock/mock-model")
			for i := range 21 {
				end, err := send(t, sid, acp.TextBlock(fmt.Sprintf("Small picture %02d.", i+1)), acp.ImageBlock(smallPNG, "image/png"))
				if err != nil || end.Code != string(event.CodeDone) {
					t.Errorf("small image %d ended %s (%v), want done", i+1, end.Code, err)
				}
			}
			req := inputModelRequest(t, r, "mock-model", "Small picture 21.")
			if n := bytes.Count(req, []byte(`"type":"image"`)); n != 21 || bytes.Contains(req, []byte("[Harness notice: Image not sent:")) {
				t.Errorf("the 21st small-image request carried %d images; want 21 images and no marker", n)
			}
		})
	})
}

// Sending these pictures takes longer than all the cases of TestAcceptedInputsStaySendable together,
// and the cases of one test share its deadline, so this test runs as a target of its own.
func TestProviderRequestBytesAcrossTurns(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newInputsRig(t, m)
		sid := r.openSession(t, "azure/claude-byte-budget", "tools: []\ncompaction: [shake]\n")
		data := base64.StdEncoding.EncodeToString(pngFixture(t, 2500, 2500))
		for i := range 4 {
			end, err := r.send(t, sid, acp.TextBlock(fmt.Sprintf("Read large picture %d.", i+1)), acp.ImageBlock(data, "image/png"))
			if err != nil || end.Code != string(event.CodeDone) {
				t.Errorf("large image %d ended %s (%v), want done", i+1, end.Code, err)
				if end.InputSeq > 0 {
					evs, readErr := r.log.Range(r.ctx, sid, end.InputSeq+1, end.Seq)
					if readErr == nil {
						for _, ev := range ofKind(evs, event.KindModelReply) {
							t.Logf("large image %d provider fault: %+v", i+1, decode[event.ModelReply](t, ev).Fault)
						}
					}
				}
			}
		}
		r.follow(t, sid, 5)
		marked := false
		for _, ev := range ofKind(r.events(sid), event.KindModelReply) {
			reply := decode[event.ModelReply](t, ev)
			for _, item := range reply.Items {
				for _, part := range item.Content {
					marked = marked || strings.Contains(part.Text, "provider's request size limit")
				}
			}
		}
		if !marked {
			t.Error("the provider did not read a request size marker")
		}
	})
}

func assertNoProviderContextRefusals(t *testing.T, r *rig, start int) {
	t.Helper()
	for _, req := range r.model.requests(t)[start:] {
		if strings.HasPrefix(req.Fail, "prompt is too long:") {
			t.Errorf("provider rejected an oversized request on %s: %s", req.Model, req.Fail)
		}
	}
}

func inputModelRequest(t *testing.T, r *rig, model, prompt string) json.RawMessage {
	t.Helper()
	var request json.RawMessage
	testwait.WithinPolling(t, testwait.Bounded(t, testwait.DefaultSpan, rigTeardown), testwait.Poll, "the model to record the prompt", func() bool {
		for _, req := range r.model.requests(t) {
			if req.Model == model && strings.HasPrefix(req.Prompt, prompt) {
				request = req.Request
				return true
			}
		}
		return false
	})
	return request
}

func pngFixture(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&buf, image.NewGray(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gifFixture(t *testing.T, frames int) string {
	t.Helper()
	g := gif.GIF{Image: make([]*image.Paletted, frames), Delay: make([]int, frames)}
	for i := range g.Image {
		g.Image[i] = image.NewPaletted(image.Rect(0, 0, 1, 1), color.Palette{color.Black})
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &g); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func (r *rig) child(parent uuid.UUID) uuid.UUID {
	r.t.Helper()
	return testwait.Until(r.t, "the parent's child session", func() (uuid.UUID, bool) {
		conn, err := pgxConnect(r.ctx, r.dsn)
		if err != nil {
			r.t.Fatal(err)
		}
		defer conn.Close(r.ctx)
		var ids []uuid.UUID
		rows, err := conn.Query(r.ctx, `select id from sessions where parent_id = $1`, parent)
		if err != nil {
			r.t.Fatal(err)
		}
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				r.t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			r.t.Fatal(err)
		}
		if len(ids) > 1 {
			r.t.Fatalf("the parent has %d children, want one", len(ids))
		}
		if len(ids) == 0 {
			return uuid.Nil, false
		}
		return ids[0], true
	})
}

func keys[K ~string, V any](m map[K]V) []K {
	var out []K
	for k := range m {
		out = append(out, k)
	}
	return out
}

func containsSeq(seqs []int64, seq int64) bool {
	for _, s := range seqs {
		if s == seq {
			return true
		}
	}
	return false
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func TestCancelStopsEveryRunningGroup(t *testing.T) {
	r := newRig(t, apart)
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	turn := c.prompt(sid, "audit-cancel-groups", "")
	starts := testwait.Until(t, "both fenced tool starts", func() ([]event.Event, bool) {
		got := ofKind(r.events(sid), event.KindToolStarted)
		return got, len(got) == 2
	})
	var members []struct {
		pid   int
		start uint64
	}
	for i, ev := range starts {
		started := decode[event.ToolStarted](t, ev)
		path := filepath.Join(r.workDir, fmt.Sprintf("audit-pids-%d", i+1))
		var shell, child int
		testwait.Eventually(t, "the shell and child to write their process ids", func() bool {
			lines := readLines(t, path)
			if len(lines) != 1 {
				return false
			}
			n, _ := fmt.Sscan(lines[0], &shell, &child)
			return n == 2
		})
		rec, ok := r.record(sid, started.CallID)
		if !ok || rec.State != toolwrap.StateRunning || rec.PGID != shell || shell == child {
			t.Fatalf("call %s has record %+v, shell %d and child %d", started.CallID, rec, shell, child)
		}
		for _, pid := range []int{shell, child} {
			_, group := auditProcessRelation(t, pid)
			since, live := toolwrap.StartTime(pid)
			if !live || group != rec.PGID {
				t.Fatalf("pid %d is not alive in group %d before the cancel (group %d)", pid, rec.PGID, group)
			}
			members = append(members, struct {
				pid   int
				start uint64
			}{pid, since})
		}
	}
	if err := c.conn.Cancel(c.ctx, acp.CancelNotification{SessionId: acp.SessionId(sid.String())}); err != nil {
		t.Fatal(err)
	}
	r.waitEvent(sid, "the cancel to be applied", event.KindCancelApplied, nil)
	testwait.WithinPolling(t, 8*time.Second, 25*time.Millisecond, "a running group survived the cancel", func() bool {
		for _, p := range members {
			if toolwrap.Alive(p.pid, p.start) {
				return false
			}
		}
		return true
	})
	if end := turn.wait(t, 10*time.Second); end.Code != string(event.CodeCancelled) {
		t.Fatalf("turn ended %s, want cancelled", end.Code)
	}
}

func auditProcessRelation(t *testing.T, pid int) (parent, group int) {
	t.Helper()
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	_, fields, ok := strings.Cut(string(stat[strings.LastIndexByte(string(stat), ')')+1:]), " ")
	if !ok {
		t.Fatalf("cannot parse /proc/%d/stat", pid)
	}
	var state string
	if _, err := fmt.Sscan(fields, &state, &parent, &group); err != nil {
		t.Fatalf("cannot read parent and group for pid %d: %v", pid, err)
	}
	return parent, group
}

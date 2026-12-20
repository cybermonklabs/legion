package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A driver takes a woken session, runs its turn's bash call through the executor and ends the
// turn, all under one lease, whose renewals outlast a tool that runs longer than the lease; with
// nothing left to do, it then releases the lease and forgets the session. Controls: a driver that
// does not renew loses the lease while the tool runs, and the turn ends under a second epoch; one
// that does not release leaves the lease held, and the test's Acquire is refused.
func TestATurnRunsAToolAndTheDriverLetsTheSessionGo(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if res := req.results(); len(res) > 0 {
			return say("the tool said " + res[0].text), nil
		}
		return calls(toolCall{"call_1", "bash", `{"command":"sleep 1.5; printf hello"}`}), nil
	}
	d, _ := r.start("driver-a", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "say hello")
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeDone || b.Model != "m1" {
		t.Fatalf("turn 1 ended %+v, want done by m1", b)
	}
	evs := r.events(sid)
	want := []event.Kind{event.KindInput, event.KindCheckpoint, event.KindTurnStarted, event.KindModelReply, event.KindToolPlanned,
		event.KindToolStarted, event.KindToolResult, event.KindModelReply, event.KindTurnEnded}
	if got := kinds(evs); !slices.Equal(got, want) {
		t.Fatalf("the log holds %v, want %v", got, want)
	}
	for _, ev := range evs {
		if ev.Author != event.AuthorGateway && ev.Epoch != end.Epoch {
			t.Errorf("seq %d (%s by %s) has epoch %d, want the one lease's %d", ev.Seq, ev.Kind, ev.Author, ev.Epoch, end.Epoch)
		}
	}
	if res := decode[event.ToolResult](t, evs[6]); res.Status != event.StatusOK || res.Result.Content[0].Text != "hello" {
		t.Fatalf("the result is %+v, want ok with hello", res)
	}
	seen := r.model.seen()
	if len(seen) != 2 || len(seen[1].results()) != 1 || seen[1].results()[0].text != "hello" {
		t.Fatalf("the model was asked %d times, the second with results %+v; want 2, the second with hello", len(seen), seen[len(seen)-1].results())
	}
	testwait.Eventually(t, "the driver to let the session go", func() bool { return d.Held() == 0 })
	if _, err := r.log.Acquire(testwait.Context(t), sid, "test"); err != nil {
		t.Fatalf("acquire the session the driver let go: %v", err)
	}
}

// A driver paused past its lease while its tool runs writes nothing once it wakes, and the driver
// that takes the session next attaches to the running tool rather than run it again, then ends the
// turn with its result. Control: a driver that ignores the executor's answer to Reconcile reports
// the running tool as one that may have run, and the test fails.
func TestAPausedDriverWritesNothingAndTheNextDriverAttachesItsTool(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	r.agent("coder", "You code.")
	runs := filepath.Join(t.TempDir(), "runs")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if res := req.results(); len(res) > 0 {
			return say("the tool said " + res[0].text), nil
		}
		return calls(toolCall{"call_1", "bash", fmt.Sprintf(`{"command":"echo run >> %s; sleep 2.5; printf finished"}`, runs)}), nil
	}
	r.start("paused", func(c *Config) { c.Renew, c.Stop = time.Hour, 2*time.Hour })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run it")
	started := r.await(sid, "the tool to start", kind(event.KindToolStarted))
	r.start("next", nil)
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	evs := r.events(sid)
	var result event.ToolResult
	firstNew := int64(0)
	for _, ev := range evs {
		switch {
		case ev.Kind == event.KindToolStarted && ev.Seq != started.Seq:
			t.Errorf("a second tool_started at seq %d", ev.Seq)
		case ev.Kind == event.KindToolResult:
			result = decode[event.ToolResult](t, ev)
			if ev.Author != event.AuthorExecutor {
				t.Errorf("the result was written by %s, want the executor", ev.Author)
			}
		}
		if ev.Author == event.AuthorDriver && ev.Epoch > started.Epoch && firstNew == 0 {
			firstNew = ev.Seq
		}
	}
	if result.Status != event.StatusOK || result.Result.Content[0].Text != "finished" {
		t.Fatalf("the result is %+v, want ok with the attached tool's output", result)
	}
	for _, ev := range evs {
		if ev.Author == event.AuthorDriver && ev.Epoch == started.Epoch && ev.Seq > firstNew {
			t.Errorf("the paused driver wrote seq %d (%s) after the next driver's first write at seq %d", ev.Seq, ev.Kind, firstNew)
		}
	}
	if end.Epoch <= started.Epoch || firstNew == 0 {
		t.Fatalf("turn 1 ended under epoch %d, the tool started under %d: want the next driver's", end.Epoch, started.Epoch)
	}
	data, err := os.ReadFile(runs)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "run\n"); n != 1 {
		t.Fatalf("the tool ran %d times, want once", n)
	}
}

// A call whose executor record is gone after a crash, with its toolwrap and its process, is shown
// to the model as one that may have run, and is not run again. Control: a driver that runs a
// missing call again starts a second tool_started, and the test fails.
func TestALostRecordShowsTheCallAsMayHaveRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second, poll: time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if res := req.results(); len(res) > 0 {
			return say("noted that it may have run"), nil
		}
		return calls(toolCall{"call_1", "bash", `{"command":"sleep 60"}`}), nil
	}
	r.start("paused", func(c *Config) { c.Renew, c.Stop = time.Hour, 2*time.Hour })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run it")
	started := r.await(sid, "the tool to start", kind(event.KindToolStarted))
	call := decode[event.ToolStarted](t, started).CallID
	path := filepath.Join(r.execDir, sid.String(), call+".json")
	rec := testwait.Until(t, "the record to say running", func() (executor.Record, bool) {
		var rec executor.Record
		data, err := os.ReadFile(path)
		return rec, err == nil && json.Unmarshal(data, &rec) == nil && rec.State == executor.StateRunning
	})
	// Freeze toolwrap so it records nothing, kill the tool, delete the record, then kill toolwrap:
	// the machine lost every trace of the call.
	if err := syscall.Kill(rec.Supervisor, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(-rec.PGID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(rec.Supervisor, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	r.start("next", nil)
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	var result event.Event
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindToolResult:
			result = ev
		case event.KindToolStarted:
			if ev.Seq != started.Seq {
				t.Errorf("the call started again at seq %d", ev.Seq)
			}
		}
	}
	b := decode[event.ToolResult](t, result)
	if b.Status != event.StatusMayHaveRun || result.Author != event.AuthorDriver || result.Epoch != end.Epoch || end.Epoch <= started.Epoch {
		t.Fatalf("the result is %+v by %s at epoch %d (turn ended at %d, started at %d), want may_have_run by the next driver",
			b, result.Author, result.Epoch, end.Epoch, started.Epoch)
	}
	seen := r.model.seen()
	last := seen[len(seen)-1].results()
	if len(last) != 1 || !last[0].isError || last[0].text != mayHaveRunText {
		t.Fatalf("the model read the call's result as %+v, want the may-have-run text as an error", last)
	}
}

// A turn whose first model fails falls back to the next and ends done; a turn whose every model
// fails ends provider_error. A driver that resumes the session afterwards replays both as ended:
// the next input starts turn 3, and nobody calls a model for turn 2 again. Control: a driver that
// treats every failed attempt in the log as one that ends nothing replays turn 2 as still calling
// its model, calls it again, and the test fails.
func TestAFailedTurnStaysEndedWhenAnotherDriverResumes(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.", "fake/m1", "fake/m2")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		switch {
		case req.lastUser() == "first" && req.model == "m2":
			return say("fell back"), nil
		case req.lastUser() == "third":
			return say("back again"), nil
		}
		return failed(req.model + " is down"), nil
	}
	live := &liveRecord{}
	_, stop := r.start("first", nil, WithLiveSink(live))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", "first")
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeDone || b.Model != "m2" {
		t.Fatalf("turn 1 ended %+v, want done by m2", b)
	}
	r.send(sid, "d2", "second")
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 2 to end", turnEnded(2))); b.Code != event.CodeProviderError {
		t.Fatalf("turn 2 ended %+v, want provider_error", b)
	}
	stop()
	live.mu.Lock()
	if len(live.failed) == 0 || !strings.HasPrefix(live.failed[0], "turn 1 step 1: fake/m1 failed") {
		t.Errorf("the attempt failures were %q, want first that turn 1's first model failed", live.failed)
	}
	var committed []event.Kind
	for _, ev := range live.committed {
		committed = append(committed, ev.Kind)
	}
	live.mu.Unlock()
	var written []event.Kind
	for _, ev := range r.events(sid) {
		if ev.Author == event.AuthorDriver {
			written = append(written, ev.Kind)
		}
	}
	if !slices.Equal(committed, written) {
		t.Errorf("the live sink was handed %v, want each event the driver wrote, %v", committed, written)
	}
	before := len(r.model.seen())
	r.start("second", nil)
	r.send(sid, "d3", "third")
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 3 to end", turnEnded(3))); b.Code != event.CodeDone {
		t.Fatalf("turn 3 ended %+v, want done", b)
	}
	if after := r.model.seen()[before:]; len(after) != 1 || after[0].lastUser() != "third" {
		t.Fatalf("the resumed driver made %d model calls, want the one for turn 3", len(after))
	}
	replies := map[int][]event.ModelReply{}
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindModelReply {
			b := decode[event.ModelReply](t, ev)
			replies[b.Turn] = append(replies[b.Turn], b)
		}
	}
	if len(replies[1]) != 2 || replies[1][0].Fault == nil || replies[1][1].Fault != nil || len(replies[2]) != 2 || len(replies[3]) != 1 {
		t.Fatalf("the replies per turn are %d, %d and %d, want 2 (one failed), 2 and 1", len(replies[1]), len(replies[2]), len(replies[3]))
	}
}

// A cancel request read while a model call runs stops the call: the driver records no reply, writes
// cancel_applied and ends the turn cancelled. Control: a driver that does not read the log during a
// model call waits for the model's late reply and ends the turn done.
func TestACancelStopsTheModelCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	stopped := make(chan struct{})
	r.model.script = func(ctx context.Context, _ request) (agentloop.CallResult, error) {
		select {
		case <-ctx.Done():
			close(stopped)
			return agentloop.CallResult{}, ctx.Err()
		case <-time.After(10 * time.Second):
			return say("too late"), nil
		}
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", "think hard")
	testwait.Eventually(t, "the model call to start", func() bool { return len(r.model.seen()) == 1 })
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel-1"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	if b := decode[event.TurnEnded](t, end); b.Code != event.CodeCancelled {
		t.Fatalf("turn 1 ended %+v, want cancelled", b)
	}
	testwait.Receive(t, "the model call's context to end", stopped)
	got := kinds(r.events(sid))
	if slices.Contains(got, event.KindModelReply) || !slices.Contains(got, event.KindCancelApplied) {
		t.Fatalf("the log holds %v, want a cancel_applied and no model_reply", got)
	}
}

// A model that gives every call the same id still has each call run once: the driver gives each a
// session-unique id before it writes the reply. Control: a driver that keeps the model's ids takes
// turn 2's call for turn 1's, plans nothing, and ends turn 2 with no tool run.
func TestARepeatedModelCallIDRunsEachCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "one" && len(req.results()) == 0 || req.lastUser() == "two" && len(req.results()) == 1 {
			return calls(toolCall{"call_1", "bash", fmt.Sprintf(`{"command":"printf %s"}`, req.lastUser())}), nil
		}
		return say("ran " + req.lastUser()), nil
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "one")
	r.await(sid, "turn 1 to end", turnEnded(1))
	r.send(sid, "d2", "two")
	r.await(sid, "turn 2 to end", turnEnded(2))
	var ids, outputs []string
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindToolPlanned:
			ids = append(ids, decode[event.ToolPlanned](t, ev).CallID)
		case event.KindToolResult:
			outputs = append(outputs, decode[event.ToolResult](t, ev).Result.Content[0].Text)
		}
	}
	if !slices.Equal(ids, []string{"t1s1_call_1", "t2s1_call_1"}) || !slices.Equal(outputs, []string{"one", "two"}) {
		t.Fatalf("the calls planned are %v with outputs %v, want t1s1_call_1 and t2s1_call_1 printing one and two", ids, outputs)
	}
}

// startedSubagent is the child id in a task call's result.
var startedSubagent = regexp.MustCompile(`Started the subagent ([0-9a-f-]{36})`)

// A task call gives the child only tools the parent holds, and the recursion limit one below the
// parent's. A call that asks for a tool the parent lacks is refused and makes no child. The child
// is offered only its tools and cannot call another, and its end reaches the parent's log once, as
// an input that wakes the parent, after the child's log marks it published. Control: a driver that
// gives the child a tool its parent lacks fails the test.
func TestChildAuthority(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system == "You work." {
			if len(req.results()) == 0 {
				return calls(toolCall{"w1", "bash", `{"command":"echo the child ran bash"}`}), nil
			}
			return say("the worker is done"), nil
		}
		if strings.Contains(req.userText(), "ended with code") {
			return say("all done"), nil
		}
		switch len(req.results()) {
		case 0:
			return calls(toolCall{"c1", "task", `{"agent":"worker","task":"look around","tools":["read","write"]}`}), nil
		case 1:
			return calls(toolCall{"c2", "task", `{"agent":"worker","task":"look around","tools":["read"]}`}), nil
		}
		return say("waiting for the worker"), nil
	}
	r.start("driver", nil)
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"bash", "read", "task"}, Depth: 2, Workspace: r.ws})
	r.send(parent, "d1", "go")
	childEnd := r.await(parent, "the child's end to reach the parent", func(ev event.Event) bool {
		return ev.Kind == event.KindInput && decode[event.Input](t, ev).Source == event.SourceChildEnd
	})
	r.await(parent, "the parent's turn that took the child's end to end", func(ev event.Event) bool {
		return ev.Kind == event.KindTurnEnded && slices.Contains(decode[event.TurnEnded](t, ev).InputSeqs, childEnd.Seq)
	})
	results := map[string]event.ToolResult{}
	for _, ev := range r.events(parent) {
		if ev.Kind == event.KindToolResult {
			b := decode[event.ToolResult](t, ev)
			results[b.CallID] = b
		}
		if ev.Kind == event.KindInput && ev.Seq != childEnd.Seq && decode[event.Input](t, ev).Source == event.SourceChildEnd {
			t.Errorf("a second child end at seq %d", ev.Seq)
		}
	}
	refused, granted := results["t1s1_c1"], results["t1s2_c2"]
	if refused.Status != event.StatusError || !strings.Contains(refused.Result.Content[0].Text, `"write"`) {
		t.Fatalf("the call asking for write got %+v, want an error naming write", refused)
	}
	m := startedSubagent.FindStringSubmatch(granted.Result.Content[0].Text)
	if granted.Status != event.StatusOK || m == nil {
		t.Fatalf("the call asking for read got %+v, want the child's id", granted)
	}
	child := uuid.MustParse(m[1])
	head := r.head(child)
	if head.Spec.Parent == nil || *head.Spec.Parent != parent || head.Spec.Root != r.head(parent).Spec.Root ||
		head.Spec.Depth != 1 || !slices.Equal(head.Spec.Tools, []string{"read"}) || head.Spec.Key != "t1s2_c2" {
		t.Fatalf("the child's row is %+v, want parent %s, the parent's root, depth 1, tools [read], key t1s2_c2", head.Spec, parent)
	}
	if de := decode[event.Input](t, childEnd); de.DeliveryID != event.ChildEndDeliveryID(child) || !de.Wake {
		t.Fatalf("the child's end is %+v, want delivery %s that wakes", de, event.ChildEndDeliveryID(child))
	}
	for _, req := range r.model.seen() {
		if req.system == "You work." && !slices.Equal(req.tools, []string{"read"}) {
			t.Fatalf("the child was offered %v, want [read]", req.tools)
		}
	}
	var childKinds []event.Kind
	for _, ev := range r.events(child) {
		childKinds = append(childKinds, ev.Kind)
		switch ev.Kind {
		case event.KindToolResult:
			if b := decode[event.ToolResult](t, ev); b.Status != event.StatusError || !strings.Contains(b.Result.Content[0].Text, `no tool "bash"`) {
				t.Errorf("the child's bash call got %+v, want an error: it holds no bash", b)
			}
		case event.KindSessionEnded:
			if b := decode[event.SessionEnded](t, ev); b.Code != event.CodeDone || text(b.FinalMessage) != "the worker is done" {
				t.Errorf("the child ended %+v, want done with its last reply", b)
			}
		case event.KindChildEndPublished:
			if b := decode[event.ChildEndPublished](t, ev); b.Parent != parent || b.DeliveryID != event.ChildEndDeliveryID(child) {
				t.Errorf("the child marked %+v published, want parent %s", b, parent)
			}
		}
	}
	if slices.Contains(childKinds, event.KindToolStarted) || !slices.Contains(childKinds, event.KindChildEndPublished) {
		t.Fatalf("the child's log holds %v, want no tool_started and a child_end_published", childKinds)
	}
}

// Closing a parent while two children run ends both: the parent's end asks each to close, which
// stops the model call each waits on, and each child marks its end published although its ended
// parent refuses the end as input. Nothing is owed afterwards, so no session is taken again.
// Control: a driver that keeps retrying the end's append on ErrEnded never marks it published, and
// the test fails.
func TestClosingAParentEndsItsRunningChildren(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	r.agent("lead", "You lead.")
	r.agent("worker", "You work.")
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.system == "You work." {
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		}
		if len(req.results()) == 0 {
			return calls(toolCall{"c1", "task", `{"agent":"worker","task":"wait"}`}, toolCall{"c2", "task", `{"agent":"worker","task":"wait"}`}), nil
		}
		return say("both started"), nil
	}
	d, _ := r.start("driver", nil)
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"task"}})
	r.send(parent, "d1", "start two")
	r.await(parent, "turn 1 to end", turnEnded(1))
	testwait.Eventually(t, "both children to call their model", func() bool {
		n := 0
		for _, req := range r.model.seen() {
			if req.system == "You work." {
				n++
			}
		}
		return n == 2
	})
	if _, _, err := r.log.AppendInput(testwait.Context(t), parent, mustEvent(t, event.KindCloseRequested, event.AuthorGateway,
		event.CloseRequested{DeliveryID: "close-1", Reason: "the test closes it"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.await(parent, "the parent to end", kind(event.KindSessionEnded))
	children, err := r.log.Children(testwait.Context(t), parent)
	if err != nil || len(children) != 2 {
		t.Fatalf("the parent has children %v, %v; want 2", children, err)
	}
	for _, child := range children {
		r.await(child, "child "+child.String()+" to mark its end published", kind(event.KindChildEndPublished))
		if b := decode[event.SessionEnded](t, r.await(child, "child "+child.String()+" to end", kind(event.KindSessionEnded))); b.Code != event.CodeClosed {
			t.Errorf("child %s ended %s, want closed", child, b.Code)
		}
	}
	for _, ev := range r.events(parent) {
		if ev.Kind == event.KindInput && decode[event.Input](t, ev).Source == event.SourceChildEnd {
			t.Errorf("the ended parent took a child's end at seq %d", ev.Seq)
		}
	}
	testwait.Eventually(t, "the driver to let every session go", func() bool { return d.Held() == 0 })
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if n := d.Held(); n != 0 {
			t.Fatalf("the driver took %d sessions again after every one ended: one still owes work", n)
		}
	}
}

// The notes tool writes a doc_revision fenced by the lease, and a soft compaction asked for by a
// client carries the latest revision and a summary into the next window: a driver that resumes the
// session from that checkpoint opens its next request with them, and with none of the covered
// exchange, and goes on with turn 2 from the checkpoint's core state. The session has no
// workspace, so it is offered only the driver's tools. Control: a driver that offers every tool of
// the session's authority without a workspace fails the test.
func TestTheNotesSurviveASoftCompaction(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("planner", "You plan.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system != "You plan." {
			return say("SUMMARY: the planner saved its plan"), nil
		}
		switch req.lastUser() {
		case "plan":
			if len(req.results()) == 0 {
				return calls(toolCall{"n1", "notes", `{"text":"the plan: A then B"}`}), nil
			}
			return say("noted"), nil
		}
		return say("continuing"), nil
	}
	_, stop := r.start("first", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "planner"})
	r.send(sid, "d1", "plan")
	ended := r.await(sid, "turn 1 to end", turnEnded(1))
	if offered := r.model.seen()[0].tools; !slices.Equal(offered, []string{"task", "notes", "history"}) {
		t.Fatalf("the session with no workspace was offered %v, want only the driver's task, notes and history", offered)
	}
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "c1", Method: event.MethodSoft}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	cpEvent := r.await(sid, "the soft checkpoint", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method == event.MethodSoft
	})
	stop()
	doc := r.await(sid, "the notes revision", kind(event.KindDocRevision))
	if b := decode[event.DocRevision](t, doc); b.Doc != event.DocNotes || b.Text != "the plan: A then B" || doc.Author != event.AuthorDriver || doc.Epoch != ended.Epoch {
		t.Fatalf("the revision is %+v by %s at epoch %d, want the notes by the driver at %d", b, doc.Author, doc.Epoch, ended.Epoch)
	}
	cp := decode[event.Checkpoint](t, cpEvent)
	var opening strings.Builder
	for _, item := range cp.WindowItems {
		for _, p := range item.Content {
			opening.WriteString(p.Text + "\n")
		}
	}
	if cp.CoversToSeq != ended.Seq || !strings.Contains(opening.String(), "SUMMARY: the planner saved its plan") ||
		!strings.Contains(opening.String(), "the plan: A then B") {
		t.Fatalf("the checkpoint covers seq %d with %q, want turn 1's end at %d, the summary and the notes", cp.CoversToSeq, opening.String(), ended.Seq)
	}
	state, err := core.Init(cp.CoreState)
	if err != nil || state.Turn != 1 || state.Phase != core.Idle {
		t.Fatalf("the checkpoint's core state is %+v, %v; want turn 1, idle", state, err)
	}
	r.start("second", nil)
	r.send(sid, "d2", "next")
	r.await(sid, "turn 2 to end", turnEnded(2))
	seen := r.model.seen()
	last := seen[len(seen)-1]
	if text := last.userText(); !strings.Contains(text, "the plan: A then B") || !strings.Contains(text, "SUMMARY") || !strings.Contains(text, "next") {
		t.Fatalf("turn 2's request holds the user text %q, want the summary, the notes and the new input", text)
	}
	if len(last.results()) != 0 {
		t.Fatalf("turn 2's request holds the covered results %+v", last.results())
	}
}

// stalledRenewals is a log whose renewals of epoch fail as an unreachable database does, once
// failing is set.
type stalledRenewals struct {
	*sessionlog.PG
	epoch   int64
	failing *atomic.Bool
}

func (l stalledRenewals) Renew(ctx context.Context, sid uuid.UUID, epoch int64) error {
	if epoch == l.epoch && l.failing.Load() {
		return errors.New("the database is out of reach")
	}
	return l.PG.Renew(ctx, sid, epoch)
}

// A driver whose renewals fail stops after Stop without one: it lets the session go while the tool
// still runs, writes nothing more under its epoch, and keeps the lease until it expires, so the
// turn goes on under a new epoch only after the lease's length. Control: a driver that ignores
// failed renewals goes on under the first epoch and writes the next model reply under it.
func TestADriverStopsAfterStopWithoutARenewal(t *testing.T) {
	t.Parallel()
	const lease = 3 * time.Second
	r := newRig(t, rigOptions{lease: lease})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) > 0 {
			return say("done"), nil
		}
		return calls(toolCall{"call_1", "bash", `{"command":"sleep 1.5; printf ok"}`}), nil
	}
	failing := &atomic.Bool{}
	d, _ := r.start("stalled", func(c *Config) {
		c.Log = stalledRenewals{PG: r.log, epoch: 1, failing: failing}
		c.Renew, c.Stop = 100*time.Millisecond, 400*time.Millisecond
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "go")
	started := r.await(sid, "the tool to start", kind(event.KindToolStarted))
	if started.Epoch != 1 {
		t.Fatalf("the tool started under epoch %d, want 1", started.Epoch)
	}
	failing.Store(true)
	testwait.Eventually(t, "the driver to stop", func() bool { return d.Held() == 0 })
	if slices.Contains(kinds(r.events(sid)), event.KindToolResult) {
		t.Fatal("the tool ended before the driver stopped: the test proves nothing")
	}
	end := r.await(sid, "turn 1 to end", turnEnded(1))
	result := r.await(sid, "the tool's result", kind(event.KindToolResult))
	for _, ev := range r.events(sid) {
		if ev.Author == event.AuthorDriver && ev.Epoch == 1 && ev.Seq > result.Seq {
			t.Errorf("the stopped driver wrote seq %d (%s) under epoch 1", ev.Seq, ev.Kind)
		}
	}
	if end.Epoch < 2 || end.At.Sub(started.At) < lease-time.Second {
		t.Fatalf("turn 1 ended under epoch %d, %s after the tool started; want a new epoch after the kept lease expired",
			end.Epoch, end.At.Sub(started.At))
	}
}

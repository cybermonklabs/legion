package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type toldOrders struct {
	toldGate
	told      []string
	cancelled bool
	compacted agentrun.Compaction
	err       error
}

type toldGate struct {
	ops    []string
	status agentrun.Admission
}

func (g *toldGate) note(op string, change func(*agentrun.Admission)) agentrun.Admission {
	g.ops = append(g.ops, op)
	change(&g.status)
	return g.status
}

func (g *toldGate) CloseAdmission() agentrun.Admission {
	return g.note("close", func(status *agentrun.Admission) { status.Closed = true })
}

func (g *toldGate) OpenAdmission() agentrun.Admission {
	return g.note("open", func(status *agentrun.Admission) { status.Closed, status.InputSinceClose = false, false })
}

func (g *toldGate) AdmissionStatus() agentrun.Admission {
	return g.note("status", func(*agentrun.Admission) {})
}

func (o *toldOrders) CancelTurn(_ context.Context, conversation, turn string) (bool, error) {
	o.told = append(o.told, "cancel "+conversation+" "+turn)
	return o.cancelled, o.err
}

func (*toldOrders) Taken(context.Context) bool { return true }

func (o *toldOrders) Compact(_ context.Context, conversation, instructions string) (agentrun.Compaction, error) {
	o.told = append(o.told, "compact "+conversation+" "+instructions)
	return o.compacted, o.err
}

func (o *toldOrders) TaskWaits(conversation string, launch journal.Launch) error {
	o.told = append(o.told, fmt.Sprintf("task-waits %s %+v", conversation, launch))
	return o.err
}

type slowStatus struct {
	toldOrders
	asked, answer chan struct{}
}

func (o *slowStatus) AdmissionStatus() agentrun.Admission {
	close(o.asked)
	<-o.answer
	return o.toldOrders.AdmissionStatus()
}

// The daemon gives a launcher no order that its hello does not name.
func TestTheHelloNamesEachOrderThatTheLauncherAnswers(t *testing.T) {
	t.Parallel()
	orders := map[string]shimwire.Frame{
		shimwire.LauncherOrderCancelTurn: shimwire.LauncherCancelTurn{ID: "o-1", Generation: 7, Session: "ses-1", Turn: "turn-1"},
		shimwire.LauncherOrderCompact:    shimwire.LauncherCompact{ID: "o-1", Generation: 7, Session: "ses-1", Instructions: "Keep the task."},
		shimwire.LauncherOrderAdmission:  shimwire.LauncherAdmission{ID: "o-1", Generation: 7, Op: shimwire.AdmissionOpStatus},
		shimwire.LauncherOrderTaskWaits: shimwire.LauncherTaskWaits{ID: "o-1", Generation: 7, Session: "ses-1", Launch: shimwire.LauncherTaskLaunch{
			TaskLaunch: claim.TaskLaunch{Issue: "LEG-7", Task: "check", Attempt: "a2", Launch: 1}, BindingID: "b-2"}},
	}
	r := newRig(t)
	for order, frame := range orders {
		if !slices.Contains(r.hello.Orders, order) {
			t.Errorf("the hello names the orders %q without %q, so the daemon never gives it", r.hello.Orders, order)
		}
		var refused *shimwire.LauncherOrderError
		switch answer := r.answer(frame).(type) {
		case shimwire.LauncherCancelTurnAnswer:
			refused = answer.Error
		case shimwire.LauncherCompactAnswer:
			refused = answer.Error
		case shimwire.LauncherAdmissionAnswer:
			refused = answer.Error
		case shimwire.LauncherTaskWaitsAnswer:
			refused = answer.Error
		}
		if refused == nil || refused.Code != shimwire.OrderStale {
			t.Errorf("the order %q without an agent was refused with %+v, want %q", order, refused, shimwire.OrderStale)
		}
	}
	for _, order := range r.hello.Orders {
		if orders[order] == nil {
			t.Errorf("the hello names the order %q, which this test does not give", order)
		}
	}
}

func TestAnOrderReachesTheAgentThatRunsAndNoOther(t *testing.T) {
	t.Parallel()
	const cancel, compact = `{"type":"launcher_cancel_turn","id":"o-1","generation":%d,"session":"ses-1","turn":"turn-1"}`,
		`{"type":"launcher_compact","id":"o-1","generation":%d,"session":"ses-1","instructions":"Keep the task."}`
	const cancelled, compacted = `{"type":"launcher_cancel_turn_answer","id":"o-1",%s}`, `{"type":"launcher_compact_answer","id":"o-1",%s}`
	const waits, heard = `{"type":"launcher_task_waits","id":"o-1","generation":%d,"session":"ses-1","launch":{"issue":"LEG-7","task":"LEG-7/plan-md#check@1","attempt":"a2","launch":1,"bindingId":"b-2","role":"acceptance"}}`,
		`{"type":"launcher_task_waits_answer","id":"o-1",%s}`
	const toldWaits = "task-waits ses-1 {Issue:LEG-7 Task:LEG-7/plan-md#check@1 Role:acceptance Attempt:a2 Number:1 BindingID:b-2}"
	refused := func(code string) string { return `"error":{"code":"` + code + `","message":` }
	for name, tc := range map[string]struct {
		line       string
		generation uint64
		agent      toldOrders
		told       string
		answer     string
		says       string
	}{
		"a cancel":                              {line: cancel, generation: 7, agent: toldOrders{cancelled: true}, told: "cancel ses-1 turn-1", answer: cancelled, says: `"cancelled":true`},
		"a cancel of a turn that ended":         {line: cancel, generation: 7, told: "cancel ses-1 turn-1", answer: cancelled, says: `"cancelled":false`},
		"a cancel that nobody confirmed":        {line: cancel, generation: 7, agent: toldOrders{err: agentrun.ErrNotKnown}, told: "cancel ses-1 turn-1", answer: cancelled, says: refused("not-known")},
		"a cancel for an older generation":      {line: cancel, generation: 6, answer: cancelled, says: refused("stale")},
		"a cancel for a newer generation":       {line: cancel, generation: 8, answer: cancelled, says: refused("stale")},
		"a compaction":                          {line: compact, generation: 7, agent: toldOrders{compacted: agentrun.Compaction{Done: true}}, told: "compact ses-1 Keep the task.", answer: compacted, says: `"compacted":true`},
		"a compaction that did nothing":         {line: compact, generation: 7, agent: toldOrders{compacted: agentrun.Compaction{Reason: "nothing there"}}, told: "compact ses-1 Keep the task.", answer: compacted, says: `"compacted":false,"reason":"nothing there"`},
		"a compaction while a turn runs":        {line: compact, generation: 7, agent: toldOrders{err: fmt.Errorf("%w: turn turn-9 runs", agentrun.ErrBusy)}, told: "compact ses-1 Keep the task.", answer: compacted, says: refused("busy")},
		"a compaction for another conversation": {line: compact, generation: 7, agent: toldOrders{err: agentrun.ErrStale}, told: "compact ses-1 Keep the task.", answer: compacted, says: refused("stale")},
		"a compaction that did not start":       {line: compact, generation: 7, agent: toldOrders{err: errors.New("the disk is full")}, told: "compact ses-1 Keep the task.", answer: compacted, says: `"compacted":false,"reason":"the disk is full"`},
		"a compaction for an older generation":  {line: compact, generation: 6, answer: compacted, says: refused("stale")},
		"a task that waits":                     {line: waits, generation: 7, told: toldWaits, answer: heard, says: `"heard":true`},
		"a task that waits, from a daemon that does not say its role": {line: strings.Replace(waits, `,"role":"acceptance"`, "", 1), generation: 7,
			told: strings.Replace(toldWaits, "Role:acceptance", "Role:", 1), answer: heard, says: `"heard":true`},
		"a task that waits for another session": {line: waits, generation: 7, agent: toldOrders{err: agentrun.ErrStale}, told: toldWaits, answer: heard, says: refused("stale")},
		"a task that waits, of an older run":    {line: waits, generation: 6, answer: heard, says: refused("stale")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := &lockedBuffer{}
			m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}}
			active := &child{generation: 7}
			(&agentDaemon{m: m, generation: 7, active: active}).Opened(&tc.agent)
			m.child = active
			frame, err := shimwire.Decode(fmt.Appendf(nil, tc.line, tc.generation))
			if err != nil {
				t.Fatal(err)
			}
			m.controllerOrder(t.Context(), shimwire.NewWriter(out), frame)
			if got := strings.Join(tc.agent.told, "; "); got != tc.told {
				t.Errorf("the agent was told %q, want %q", got, tc.told)
			}
			line := strings.TrimSpace(out.String())
			open, _, _ := strings.Cut(tc.answer, "%s")
			if !strings.HasPrefix(line, open) || !strings.Contains(line, tc.says) {
				t.Errorf("the launcher answered %s, want %s", line, fmt.Sprintf(tc.answer, tc.says))
			}
			answer, err := shimwire.Decode([]byte(line))
			if err != nil {
				t.Fatal(err)
			}
			if valid, ok := answer.(interface{ Validate() error }); !ok || valid.Validate() != nil {
				t.Errorf("the daemon refuses the answer %s", line)
			}
		})
	}
}

func TestAnOrderWithoutAnAgentIsStale(t *testing.T) {
	t.Parallel()
	for name, active := range map[string]*child{"no child": nil, "a child of the old way": {generation: 7}} {
		out := &lockedBuffer{}
		m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, child: active}
		m.controllerOrder(t.Context(), shimwire.NewWriter(out), shimwire.LauncherCompact{ID: "o-1", Generation: 7, Session: "ses-1", Instructions: "Keep the task."})
		if !strings.Contains(out.String(), `"code":"stale"`) {
			t.Errorf("%s: the launcher answered %s, want stale", name, out.String())
		}
	}
}

// TestACommandIsAnsweredWhileACompactionRuns holds a compaction on the connection and asks for
// something else on it: a compaction can take minutes, and a stop must not wait for it.
func TestACommandIsAnsweredWhileACompactionRuns(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	m.acknowledged = make(chan struct{})
	compacting := heldOrders{began: make(chan struct{}), finish: make(chan struct{})}
	m.child = &child{generation: 7, orders: compacting}
	fromLauncher, toLauncher := net.Pipe()
	defer func() { _, _ = fromLauncher.Close(), toLauncher.Close() }()
	go func() {
		_, _ = m.serve(t.Context(), "test", func(context.Context, string) (net.Conn, error) { return toLauncher, nil })
	}()
	reader, writer := shimwire.NewReader(fromLauncher), shimwire.NewWriter(fromLauncher)
	answers := make(chan shimwire.Frame, 8)
	go func() {
		for {
			frame, err := readFrame(reader)
			if err != nil {
				return
			}
			switch frame.(type) {
			case shimwire.AgentSecretsTokenResult, shimwire.LauncherCompactAnswer:
				answers <- frame
			}
		}
	}()
	for _, frame := range []shimwire.Frame{
		shimwire.LauncherHelloAck{AgentRuns: true},
		shimwire.LauncherCompact{ID: "o-1", Generation: 7, Session: "ses-1", Instructions: "Keep the task."},
	} {
		if err := writer.WriteFrame(frame); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Receive(t, "the compaction reaching the agent", compacting.began)
	if err := writer.WriteFrame(shimwire.AgentSecretsToken{ID: "t-1"}); err != nil {
		t.Fatal(err)
	}
	if answer := testwait.Receive(t, "the answer to the later command", answers); reflect.TypeOf(answer) != reflect.TypeFor[shimwire.AgentSecretsTokenResult]() {
		t.Fatalf("the launcher sent %#v, want the answer to the later command", answer)
	}
	close(compacting.finish)
	answer, ok := testwait.Receive(t, "the compaction's answer", answers).(shimwire.LauncherCompactAnswer)
	if !ok || answer.ID != "o-1" || answer.Compacted == nil || !*answer.Compacted {
		t.Fatalf("the launcher sent %#v, want the compaction's answer", answer)
	}
}

type heldOrders struct {
	*toldGate
	began, finish chan struct{}
}

func (heldOrders) CancelTurn(context.Context, string, string) (bool, error) { return false, nil }

func (heldOrders) Taken(context.Context) bool { return true }

func (heldOrders) TaskWaits(string, journal.Launch) error { return nil }

func (o heldOrders) Compact(context.Context, string, string) (agentrun.Compaction, error) {
	close(o.began)
	<-o.finish
	return agentrun.Compaction{Done: true}, nil
}

// TestAnAdmissionOrderReachesTheRunnerAndAnswersItsStatus sends a close, a status, an open and a status on the
// connection, behind a compaction that has not ended and an order without an ID: the launcher answers
// each order with an ID in its order, with each field of the runner's Admission in its own place, gives the
// order without an ID no answer, and says in its hello that it takes them.
func TestAnAdmissionOrderReachesTheRunnerAndAnswersItsStatus(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	m.acknowledged = make(chan struct{})
	gate := &toldGate{status: agentrun.Admission{TurnOpen: true}}
	compacting := heldOrders{toldGate: gate, began: make(chan struct{}), finish: make(chan struct{})}
	m.child = &child{generation: 7, runEnded: make(chan struct{}), orders: compacting}
	fromLauncher, toLauncher := net.Pipe()
	defer func() { _, _ = fromLauncher.Close(), toLauncher.Close() }()
	go func() {
		_, _ = m.serve(t.Context(), "test", func(context.Context, string) (net.Conn, error) { return toLauncher, nil })
	}()
	reader, writer := shimwire.NewReader(fromLauncher), shimwire.NewWriter(fromLauncher)
	hello, err := readFrame(reader)
	if err != nil {
		t.Fatal(err)
	}
	if hello, ok := hello.(shimwire.LauncherHello); !ok || !slices.Contains(hello.Orders, shimwire.LauncherOrderAdmission) {
		t.Fatalf("the launcher said %#v, want a hello that names the order %q", hello, shimwire.LauncherOrderAdmission)
	}
	answers := make(chan shimwire.LauncherAdmissionAnswer, 8)
	go func() {
		for {
			frame, err := readFrame(reader)
			if err != nil {
				return
			}
			if answer, ok := frame.(shimwire.LauncherAdmissionAnswer); ok {
				answers <- answer
			}
		}
	}()
	for _, frame := range []shimwire.Frame{
		shimwire.LauncherHelloAck{AgentRuns: true},
		shimwire.LauncherCompact{ID: "o-1", Generation: 7, Session: "ses-1", Instructions: "Keep the task."},
	} {
		if err := writer.WriteFrame(frame); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Receive(t, "the compaction reaching the agent", compacting.began)
	if err := writer.WriteFrame(shimwire.LauncherAdmission{Generation: 7, Op: shimwire.AdmissionOpStatus}); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		op     shimwire.AdmissionOp
		before func(*agentrun.Admission)
		want   shimwire.LauncherAdmissionStatus
	}{
		{shimwire.AdmissionOpClose, nil, shimwire.LauncherAdmissionStatus{Closed: true, TurnOpen: true}},
		{shimwire.AdmissionOpStatus, func(status *agentrun.Admission) {
			status.TurnOpen, status.JobsRunning, status.ResultWaiting, status.InputSinceClose = false, true, true, true
		}, shimwire.LauncherAdmissionStatus{Closed: true, JobsRunning: true, ResultWaiting: true, InputSinceClose: true}},
		{shimwire.AdmissionOpOpen, func(status *agentrun.Admission) { status.WorkOwed = true },
			shimwire.LauncherAdmissionStatus{JobsRunning: true, ResultWaiting: true, WorkOwed: true}},
		{shimwire.AdmissionOpStatus, func(status *agentrun.Admission) { status.ResultWaiting = false },
			shimwire.LauncherAdmissionStatus{JobsRunning: true, WorkOwed: true}},
	} {
		if tc.before != nil {
			tc.before(&gate.status)
		}
		id := fmt.Sprintf("a-%d", i)
		if err := writer.WriteFrame(shimwire.LauncherAdmission{ID: id, Generation: 7, Op: tc.op}); err != nil {
			t.Fatal(err)
		}
		answer := testwait.Receive(t, "the answer to "+string(tc.op), answers)
		if answer.ID != id || answer.Status == nil || *answer.Status != tc.want || answer.Validate() != nil {
			t.Fatalf("the launcher answered %s with %#v (status %+v), want the status %+v", tc.op, answer, answer.Status, tc.want)
		}
	}
	if got := gate.ops; !slices.Equal(got, []string{"close", "status", "open", "status"}) {
		t.Fatalf("the runner was told %q, want close, status, open and status in that order", got)
	}
	close(compacting.finish)
}

func TestAnAdmissionOrderThatNoRunnerTakesSaysWhy(t *testing.T) {
	t.Parallel()
	opened, over := &toldOrders{}, make(chan struct{})
	close(over)
	for name, tc := range map[string]struct {
		active *child
		order  shimwire.LauncherAdmission
		says   string
	}{
		"a child of the old way":          {active: &child{generation: 7}, order: shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpClose}, says: `"unsupported":true`},
		"a child of the old way, asked":   {active: &child{generation: 7}, order: shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpStatus}, says: `"unsupported":true`},
		"no child":                        {order: shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpClose}, says: `"code":"stale"`},
		"an older generation":             {active: &child{generation: 8, runEnded: make(chan struct{}), orders: opened}, order: shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpClose}, says: `"code":"stale"`},
		"a run that has not opened":       {active: &child{generation: 7, runEnded: make(chan struct{})}, order: shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpClose}, says: `"code":"not-known"`},
		"a run that has ended":            {active: &child{generation: 7, runEnded: over, orders: opened}, order: shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpClose}, says: `"code":"stale"`},
		"an order of an unknown op":       {active: &child{generation: 7, runEnded: make(chan struct{}), orders: opened}, order: shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: "pause"}, says: `"code":"malformed"`},
		"an order without a generation":   {active: &child{generation: 7, runEnded: make(chan struct{}), orders: opened}, order: shimwire.LauncherAdmission{ID: "a-1", Op: shimwire.AdmissionOpClose}, says: `"code":"malformed"`},
		"an order of a run that is known": {active: &child{generation: 7, runEnded: make(chan struct{}), orders: opened}, order: shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpStatus}, says: `"status":{"closed":false`},
	} {
		m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, child: tc.active}
		answer := m.admission(tc.order)
		line, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(line), tc.says) || answer.Validate() != nil {
			t.Errorf("%s: the launcher answered %s, want a valid answer with %s", name, line, tc.says)
		}
	}
	if got := opened.ops; !slices.Equal(got, []string{"status"}) {
		t.Errorf("the runner was told %q, want only the status of its own generation", got)
	}
}

// TestAStopIsNotHeldBackByAnAdmissionOrderThatWaits sends a stop behind a status that waits for the runner:
// the launcher answers the stop at once, and the status once the runner has answered it.
func TestAStopIsNotHeldBackByAnAdmissionOrderThatWaits(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	m.acknowledged = make(chan struct{})
	slow := &slowStatus{asked: make(chan struct{}), answer: make(chan struct{})}
	m.child = &child{generation: 7, runEnded: make(chan struct{}), orders: slow}
	fromLauncher, toLauncher := net.Pipe()
	defer func() { _, _ = fromLauncher.Close(), toLauncher.Close() }()
	go func() {
		_, _ = m.serve(t.Context(), "test", func(context.Context, string) (net.Conn, error) { return toLauncher, nil })
	}()
	reader, writer := shimwire.NewReader(fromLauncher), shimwire.NewWriter(fromLauncher)
	answers := make(chan shimwire.Frame, 8)
	go func() {
		for {
			frame, err := readFrame(reader)
			if err != nil {
				return
			}
			switch frame.(type) {
			case shimwire.LauncherStopResult, shimwire.LauncherAdmissionAnswer:
				answers <- frame
			}
		}
	}()
	for _, frame := range []shimwire.Frame{
		shimwire.LauncherHelloAck{AgentRuns: true},
		shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpStatus},
	} {
		if err := writer.WriteFrame(frame); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Receive(t, "the status reaching the runner", slow.asked)
	if err := writer.WriteFrame(shimwire.LauncherStop{ID: "s-1", Generation: 8, GraceMs: 1000}); err != nil {
		t.Fatal(err)
	}
	if stop, ok := testwait.Receive(t, "the answer to the stop", answers).(shimwire.LauncherStopResult); !ok || stop.ID != "s-1" {
		t.Fatalf("the launcher sent %#v, want the answer to the stop while the status waits for the runner", stop)
	}
	close(slow.answer)
	if status, ok := testwait.Receive(t, "the answer to the status", answers).(shimwire.LauncherAdmissionAnswer); !ok || status.ID != "a-1" || status.Status == nil {
		t.Fatalf("the launcher sent %#v, want the status once the runner answered it", status)
	}
}

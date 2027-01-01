package launcher

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type toldOrders struct {
	told      []string
	cancelled bool
	compacted agentrun.Compaction
	err       error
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

// The daemon gives a launcher no order that its hello does not name.
func TestTheHelloNamesEachOrderThatTheLauncherAnswers(t *testing.T) {
	t.Parallel()
	orders := map[string]shimwire.Frame{
		shimwire.LauncherOrderCancelTurn: shimwire.LauncherCancelTurn{ID: "o-1", Generation: 7, Session: "ses-1", Turn: "turn-1"},
		shimwire.LauncherOrderCompact:    shimwire.LauncherCompact{ID: "o-1", Generation: 7, Session: "ses-1", Instructions: "Keep the task."},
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

type heldOrders struct{ began, finish chan struct{} }

func (heldOrders) CancelTurn(context.Context, string, string) (bool, error) { return false, nil }

func (heldOrders) Taken(context.Context) bool { return true }

func (o heldOrders) Compact(context.Context, string, string) (agentrun.Compaction, error) {
	close(o.began)
	<-o.finish
	return agentrun.Compaction{Done: true}, nil
}

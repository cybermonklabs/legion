package launcherconn

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var (
	openAgent  = &shimwire.LauncherAgent{Session: "ses-1", Conversation: "conv-1", Turn: "turn-1"}
	bothOrders = shimwire.LauncherHello{AgentPrograms: []string{"claude-code"},
		Orders: []string{shimwire.LauncherOrderCancelTurn, shimwire.LauncherOrderCompact}}
)

type orderEnd struct {
	done   bool
	reason string
	err    error
}

func cancelTurn(t *testing.T, r Agents, pod string, generation uint64) <-chan orderEnd {
	t.Helper()
	ended := make(chan orderEnd, 1)
	go func() {
		cancelled, err := r.AgentCancelTurn(t.Context(), workerToken, pod, generation, "turn-1")
		ended <- orderEnd{done: cancelled, err: err}
	}()
	return ended
}

func compact(t *testing.T, r Agents, pod string, generation uint64) <-chan orderEnd {
	t.Helper()
	ended := make(chan orderEnd, 1)
	go func() {
		compacted, reason, err := r.AgentCompact(t.Context(), workerToken, pod, generation, "keep the task")
		ended <- orderEnd{done: compacted, reason: reason, err: err}
	}()
	return ended
}

func wantOrderEnd(t *testing.T, got, want orderEnd) {
	t.Helper()
	if got.done != want.done || got.reason != want.reason {
		t.Errorf("the order ended with %t and the reason %q, want %t and %q", got.done, got.reason, want.done, want.reason)
	}
	var refused, wanted *shimwire.LauncherOrderError
	if errors.As(want.err, &wanted) {
		if !errors.As(got.err, &refused) || *refused != *wanted {
			t.Errorf("the order ended with the error %v, want the launcher's own refusal %+v", got.err, *wanted)
		}
		return
	}
	if !errors.Is(got.err, want.err) {
		t.Errorf("the order ended with the error %v, want %v", got.err, want.err)
	}
}

func TestACancelNamesTheTurnAndEndsWithTheLaunchersAnswer(t *testing.T) {
	t.Parallel()
	stale := &shimwire.LauncherOrderError{Code: shimwire.OrderStale, Message: "another conversation is open"}
	for _, tc := range []struct {
		name   string
		answer shimwire.LauncherCancelTurnAnswer
		want   orderEnd
	}{
		{"it cancelled the turn", shimwire.LauncherCancelTurnAnswer{Cancelled: new(true)}, orderEnd{done: true}},
		{"the turn had ended", shimwire.LauncherCancelTurnAnswer{Cancelled: new(false)}, orderEnd{}},
		{"it refused", shimwire.LauncherCancelTurnAnswer{Error: stale}, orderEnd{err: stale}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, peer := serveAgentLogin(t, bothOrders, agentLoginState(7, openAgent))
			ended := cancelTurn(t, r, loginPod, 7)
			asked := answerOf[shimwire.LauncherCancelTurn](t, peer)
			if asked.ID == "" || asked.Generation != 7 || asked.Session != "ses-1" || asked.Turn != "turn-1" {
				t.Fatalf("the launcher got %+v, want turn-1 of ses-1 in generation 7 under an id", asked)
			}
			tc.answer.ID = asked.ID
			if err := peer.write.WriteFrame(tc.answer); err != nil {
				t.Fatal(err)
			}
			wantOrderEnd(t, <-ended, tc.want)
		})
	}
}

func TestACompactionCarriesItsInstructionsAndEndsWithTheLaunchersAnswer(t *testing.T) {
	t.Parallel()
	busy := &shimwire.LauncherOrderError{Code: shimwire.OrderBusy, Message: "turn-1 runs"}
	for _, tc := range []struct {
		name   string
		answer shimwire.LauncherCompactAnswer
		want   orderEnd
	}{
		{"it compacted the conversation", shimwire.LauncherCompactAnswer{Compacted: new(true)}, orderEnd{done: true}},
		{"it compacted nothing", shimwire.LauncherCompactAnswer{Compacted: new(false), Reason: "too short"}, orderEnd{reason: "too short"}},
		{"it refused", shimwire.LauncherCompactAnswer{Error: busy}, orderEnd{err: busy}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, peer := serveAgentLogin(t, bothOrders, agentLoginState(7, openAgent))
			ended := compact(t, r, loginPod, 7)
			asked := answerOf[shimwire.LauncherCompact](t, peer)
			if asked.ID == "" || asked.Generation != 7 || asked.Session != "ses-1" || asked.Instructions != "keep the task" {
				t.Fatalf("the launcher got %+v, want ses-1 in generation 7 with the instructions, under an id", asked)
			}
			tc.answer.ID = asked.ID
			if err := peer.write.WriteFrame(tc.answer); err != nil {
				t.Fatal(err)
			}
			wantOrderEnd(t, <-ended, tc.want)
		})
	}
}

// No launcher of these cases reads its connection, so an order that is sent does not end with the
// wanted error.
func TestAnOrderIsSentOnlyToTheLauncherThatHasTheAgentOpenAndTakesIt(t *testing.T) {
	t.Parallel()
	only := func(order string) shimwire.LauncherHello {
		return shimwire.LauncherHello{AgentPrograms: []string{"claude-code"}, Orders: []string{order}}
	}
	for _, tc := range []struct {
		name            string
		hello           shimwire.LauncherHello
		agent           *shimwire.LauncherAgent
		pod             string
		generation      uint64
		cancel, compact error
	}{
		{"a launcher that takes no order", shimwire.LauncherHello{AgentPrograms: []string{"claude-code"}}, openAgent, loginPod, 7,
			runtime.ErrOrderNotTaken, runtime.ErrOrderNotTaken},
		{"another generation", bothOrders, openAgent, loginPod, 6, runtime.ErrAgentNotOpen, runtime.ErrAgentNotOpen},
		{"another pod", bothOrders, openAgent, "pod-other", 7, runtime.ErrAgentNotOpen, runtime.ErrAgentNotOpen},
		{"no conversation open yet", bothOrders, nil, loginPod, 7, runtime.ErrAgentNotOpen, runtime.ErrAgentNotOpen},
		{"a launcher that only compacts, asked to cancel", only(shimwire.LauncherOrderCompact), nil, loginPod, 7,
			runtime.ErrOrderNotTaken, runtime.ErrAgentNotOpen},
		{"a launcher that only cancels, asked to compact", only(shimwire.LauncherOrderCancelTurn), nil, loginPod, 7,
			runtime.ErrAgentNotOpen, runtime.ErrOrderNotTaken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, _ := serveAgentLogin(t, tc.hello, agentLoginState(7, tc.agent))
			wantOrderEnd(t, <-cancelTurn(t, r, tc.pod, tc.generation), orderEnd{err: tc.cancel})
			wantOrderEnd(t, <-compact(t, r, tc.pod, tc.generation), orderEnd{err: tc.compact})
		})
	}
}

func TestAnOrderWhoseConnectionBreaksBeforeTheAnswerHasNoKnownEnd(t *testing.T) {
	t.Parallel()
	for name, give := range map[string]func(*testing.T, Agents, string, uint64) <-chan orderEnd{"cancel": cancelTurn, "compact": compact} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, peer := serveAgentLogin(t, bothOrders, agentLoginState(7, openAgent))
			session := r.launchers.agentSession(workerToken, loginPod, 7)
			ended := give(t, r, loginPod, 7)
			if _, err := peer.read.ReadLine(); err != nil {
				t.Fatal(err)
			}
			session.Close()
			wantOrderEnd(t, <-ended, orderEnd{err: runtime.ErrOrderUnanswered})
		})
	}
}

func startController(t *testing.T, r Agents, pod string, generation uint64) <-chan orderEnd {
	t.Helper()
	ended := make(chan orderEnd, 1)
	go func() { ended <- orderEnd{err: r.AgentControllerStart(t.Context(), workerToken, pod, generation)} }()
	return ended
}

func TestAControllerStartNamesTheConversationAndEndsWithTheLaunchersAnswer(t *testing.T) {
	t.Parallel()
	takesIt := shimwire.LauncherHello{AgentPrograms: []string{"claude-code"}, Orders: []string{shimwire.LauncherOrderControllerStart}}
	stale := &shimwire.LauncherOrderError{Code: shimwire.OrderStale, Message: "another conversation is open"}
	for _, tc := range []struct {
		name   string
		answer shimwire.LauncherControllerStartAnswer
		want   orderEnd
	}{
		{"it owes the start", shimwire.LauncherControllerStartAnswer{}, orderEnd{}},
		{"it refused", shimwire.LauncherControllerStartAnswer{Error: stale}, orderEnd{err: stale}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, peer := serveAgentLogin(t, takesIt, agentLoginState(7, openAgent))
			ended := startController(t, r, loginPod, 7)
			asked := answerOf[shimwire.LauncherControllerStart](t, peer)
			if asked.ID == "" || asked.Generation != 7 || asked.Session != "ses-1" {
				t.Fatalf("the launcher got %+v, want ses-1 in generation 7 under an id", asked)
			}
			tc.answer.ID = asked.ID
			if err := peer.write.WriteFrame(tc.answer); err != nil {
				t.Fatal(err)
			}
			wantOrderEnd(t, <-ended, tc.want)
		})
	}
}

// No launcher of these cases reads its connection, so a word that is sent does not end with the wanted error.
func TestAControllerStartGoesOnlyToTheLauncherThatHasTheConversationOpenAndTakesIt(t *testing.T) {
	t.Parallel()
	takesIt := shimwire.LauncherHello{AgentPrograms: []string{"claude-code"}, Orders: []string{shimwire.LauncherOrderControllerStart}}
	for _, tc := range []struct {
		name       string
		hello      shimwire.LauncherHello
		agent      *shimwire.LauncherAgent
		pod        string
		generation uint64
		want       error
	}{
		{"a launcher of an earlier release", bothOrders, openAgent, loginPod, 7, runtime.ErrOrderNotTaken},
		{"another generation", takesIt, openAgent, loginPod, 6, runtime.ErrAgentNotOpen},
		{"another pod", takesIt, openAgent, "pod-other", 7, runtime.ErrAgentNotOpen},
		{"no conversation open yet", takesIt, nil, loginPod, 7, runtime.ErrAgentNotOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, _ := serveAgentLogin(t, tc.hello, agentLoginState(7, tc.agent))
			wantOrderEnd(t, <-startController(t, r, tc.pod, tc.generation), orderEnd{err: tc.want})
		})
	}
}

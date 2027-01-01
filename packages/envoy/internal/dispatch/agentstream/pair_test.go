package agentstream_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	pairSession = "6aa5f170-2fe7-4444-a65a-01da43530be1"

	stoppedAnswer = `{"v":1,"outcome":"stopped","withdrawn":[]}`
	nothingAnswer = `{"v":1,"outcome":"nothing_to_stop"}`
)

const (
	onFirst = iota
	onSecond
)

var setNames = [2]string{onFirst: "the first set", onSecond: "the second set"}

type pairRig struct {
	sets  [2]*agentstreamtest.Set
	conns [2]*natsgo.Conn
	clock *clocktest.Fake
	pair  *agentstream.Pair
}

func newPairRig(t *testing.T, down ...int) *pairRig {
	t.Helper()
	rig := &pairRig{sets: agentstreamtest.StartSets(t, pairSession), clock: clocktest.New(time.Now())}
	for _, set := range down {
		rig.sets[set].Stop(t)
	}
	rig.dial(t, [2]string{rig.sets[0].URL(), rig.sets[1].URL()}, down...)
	return rig
}

func (r *pairRig) dial(t *testing.T, urls [2]string, down ...int) {
	t.Helper()
	for i, set := range r.sets {
		r.conns[i] = set.Dispatch(t, urls[i])
	}
	for i, conn := range r.conns {
		if len(down) == 0 || down[0] != i {
			agentstreamtest.AwaitConnected(t, conn)
		}
	}
	r.pair = agentstream.NewPair(r.clock, agentstream.NewNATS(r.conns[0]), agentstream.NewNATS(r.conns[1]))
}

func (r *pairRig) standIn(t *testing.T, set int, running string) {
	t.Helper()
	r.sets[set].StandIn(t, pairSession, running)
}

type pairView struct {
	frames chan agentstream.Frame
	lost   <-chan struct{}
	close  func()
}

func (r *pairRig) view(t *testing.T, sessionID string) *pairView {
	t.Helper()
	view := &pairView{frames: make(chan agentstream.Frame, 64)}
	stop, err := r.pair.Subscribe(sessionID, func(frame agentstream.Frame) { view.frames <- frame })
	if err != nil {
		t.Fatalf("subscribe to the session: %v", err)
	}
	t.Cleanup(stop)
	view.close, view.lost = stop, r.pair.Disconnected(sessionID)
	return view
}

func (r *pairRig) awaitSubscribed(t *testing.T) {
	t.Helper()
	if _, err := r.pair.Replay(testwait.Context(t), pairSession); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Fatalf("replay = %v, want the word of each server, which has the view's subscription by then, that nobody serves the session", err)
	}
}

func (v *pairView) requireOpen(t *testing.T, after string) {
	t.Helper()
	select {
	case <-v.lost:
		t.Fatalf("the view ended after %s, want it open", after)
	default:
	}
}

func (r *pairRig) lose(t *testing.T, set int) {
	t.Helper()
	unheard := r.view(t, "unheard")
	defer unheard.close()
	if _, err := r.pair.Replay(testwait.Context(t), "unheard"); err == nil {
		t.Fatal("a session that nobody serves answered a replay")
	}
	r.sets[set].Stop(t)
	testwait.Receive(t, "a view that has heard nothing to end at the loss of "+setNames[set], unheard.lost)
}

func (r *pairRig) watchFrame(t *testing.T, view *pairView) {
	t.Helper()
	if err := r.pair.Watch(pairSession); err != nil {
		t.Fatalf("watch the session: %v", err)
	}
	testwait.Receive(t, "the frame that the agent sends once it is watched", view.frames)
}

type pairCall struct {
	name string
	ask  func(ctx context.Context, source agentstream.Source) (agentstream.Frame, error)
}

var pairCalls = []pairCall{
	{"replay", func(ctx context.Context, source agentstream.Source) (agentstream.Frame, error) {
		return source.Replay(ctx, pairSession)
	}},
	{"history", func(ctx context.Context, source agentstream.Source) (agentstream.Frame, error) {
		return source.History(ctx, pairSession, contracts.AgentStreamHistoryProbe)
	}},
	{"interrupt", func(ctx context.Context, source agentstream.Source) (agentstream.Frame, error) {
		return source.Interrupt(ctx, ctx, pairSession, "turn")
	}},
}

func TestAPairSaysNobodyServesASessionOnlyWhenBothSetsSaySo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		down []int
	}{
		{"both sets up", nil},
		{"the first set down", []int{onFirst}},
		{"the second set down", []int{onSecond}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPairRig(t, row.down...)
			for _, call := range pairCalls {
				frame, err := call.ask(testwait.Context(t), rig.pair)
				if err == nil {
					t.Errorf("%s answered %s, want an error", call.name, frame)
				} else if nobody := errors.Is(err, agentstream.ErrNoResponder); nobody != (row.down == nil) {
					t.Errorf("%s = %v, said that nobody serves the session: %t, want %t", call.name, err, nobody, row.down == nil)
				}
			}
		})
	}
}

// The agent takes the order on one set and has left it when it answers: its rights on the other set must let that answer through.
func TestAPairTakesTheAnswerOfAnAgentThatMovedBeforeItAnswered(t *testing.T) {
	t.Parallel()
	for from, to := range map[int]int{onFirst: onSecond, onSecond: onFirst} {
		t.Run("from "+setNames[from], func(t *testing.T) {
			t.Parallel()
			rig := newPairRig(t)
			refused := make(chan error, 8)
			left := rig.sets[from].Session(t, pairSession)
			current := rig.sets[to].Session(t, pairSession, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { refused <- err }))
			var orders [2]chan *natsgo.Msg
			for set, conn := range map[int]*natsgo.Conn{from: left, to: current} {
				orders[set] = make(chan *natsgo.Msg, 8)
				if _, err := conn.ChanSubscribe(contracts.AgentStreamControlSubject(pairSession), orders[set]); err != nil {
					t.Fatal(err)
				}
				if err := conn.Flush(); err != nil {
					t.Fatal(err)
				}
			}
			for _, call := range pairCalls {
				type result struct {
					frame agentstream.Frame
					err   error
				}
				answered := make(chan result, 1)
				go func() {
					frame, err := call.ask(testwait.Context(t), rig.pair)
					answered <- result{frame, err}
				}()
				testwait.Receive(t, "the "+call.name+" on "+setNames[to], orders[to])
				order := testwait.Receive(t, "the "+call.name+" on "+setNames[from], orders[from])
				if err := current.Publish(order.Reply, []byte(stoppedAnswer)); err != nil {
					t.Fatal(err)
				}
				if err := current.Flush(); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-refused:
					t.Fatalf("the server of %s refused the agent's answer to the %s: %v", setNames[to], call.name, err)
				default:
				}
				if got := testwait.Receive(t, "the answer to the "+call.name, answered); got.err != nil || string(got.frame) != stoppedAnswer {
					t.Errorf("%s = %s, %v, want the answer that came over %s", call.name, got.frame, got.err, setNames[to])
				}
			}
		})
	}
}

func (r *pairRig) stopper(t *testing.T, set int, answer func() string) <-chan struct{} {
	t.Helper()
	conn := r.sets[set].Session(t, pairSession)
	asked := make(chan struct{}, 8)
	if _, err := conn.Subscribe(contracts.AgentStreamControlSubject(pairSession), func(order *natsgo.Msg) {
		asked <- struct{}{}
		if body := answer(); body != "" {
			_ = order.Respond([]byte(body))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return asked
}

func (r *pairRig) interrupt(t *testing.T) <-chan string {
	t.Helper()
	answered := make(chan string, 1)
	go func() {
		ctx := testwait.Context(t)
		frame, err := r.pair.Interrupt(ctx, ctx, pairSession, "turn")
		if err != nil {
			frame = agentstream.Frame(err.Error())
		}
		answered <- string(frame)
	}()
	return answered
}

func TestAPairsInterruptPrefersTheSetThatStoppedTheTurn(t *testing.T) {
	t.Parallel()
	for late, early := range map[int]int{onFirst: onSecond, onSecond: onFirst} {
		t.Run(setNames[late]+" stopped it", func(t *testing.T) {
			t.Parallel()
			rig := newPairRig(t)
			release := make(chan struct{})
			rig.stopper(t, late, func() string { <-release; return stoppedAnswer })
			rig.stopper(t, early, func() string { return nothingAnswer })
			now := rig.clock.Now()
			answered := rig.interrupt(t)
			rig.clock.AwaitArmedAt(t, "the wait for the other set", now.Add(time.Second))
			close(release)
			if got := testwait.Receive(t, "the interrupt's answer", answered); got != stoppedAnswer {
				t.Errorf("interrupt = %s, want %s", got, stoppedAnswer)
			}
		})
	}
}

func TestAPairsInterruptWaitsASecondForASilentSet(t *testing.T) {
	t.Parallel()
	rig := newPairRig(t)
	rig.stopper(t, onFirst, func() string { return nothingAnswer })
	rig.stopper(t, onSecond, func() string { return "" })
	now := rig.clock.Now()
	answered := rig.interrupt(t)
	rig.clock.AwaitArmedAt(t, "the wait for the other set", now.Add(time.Second))
	select {
	case got := <-answered:
		t.Fatalf("the interrupt answered %s while the other set could still speak", got)
	default:
	}
	rig.clock.Advance(time.Second)
	if got := testwait.Receive(t, "the interrupt's answer", answered); got != nothingAnswer {
		t.Errorf("interrupt = %s, want %s", got, nothingAnswer)
	}
}

// The clock stands still, so an interrupt that waited for the other set would not answer.
func TestAPairsInterruptWaitsForNoSetThatCannotSpeak(t *testing.T) {
	t.Parallel()
	for agent, other := range map[int]int{onFirst: onSecond, onSecond: onFirst} {
		t.Run("the agent on "+setNames[agent], func(t *testing.T) {
			t.Parallel()
			rig := newPairRig(t)
			rig.stopper(t, agent, func() string { return nothingAnswer })
			if got := testwait.Receive(t, "the answer while the other set says that nobody serves the session", rig.interrupt(t)); got != nothingAnswer {
				t.Errorf("interrupt = %s, want %s", got, nothingAnswer)
			}
			rig.lose(t, other)
			if got := testwait.Receive(t, "the answer while the other set is down", rig.interrupt(t)); got != nothingAnswer {
				t.Errorf("interrupt = %s, want %s", got, nothingAnswer)
			}
		})
	}
}

func TestAPairsViewEndsAtTheLossOfTheSetItRestsOn(t *testing.T) {
	t.Parallel()
	for rests, other := range map[int]int{onFirst: onSecond, onSecond: onFirst} {
		for _, heard := range []string{"frame", "replay"} {
			t.Run("heard a "+heard+" on "+setNames[rests], func(t *testing.T) {
				t.Parallel()
				rig := newPairRig(t)
				rig.standIn(t, rests, "turn")
				view := rig.view(t, pairSession)
				if heard == "frame" {
					rig.watchFrame(t, view)
				} else if _, err := rig.pair.Replay(testwait.Context(t), pairSession); err != nil {
					t.Fatal(err)
				}
				rig.lose(t, other)
				view.requireOpen(t, "the loss of "+setNames[other])
				rig.watchFrame(t, view)
				rig.sets[rests].Stop(t)
				testwait.Receive(t, "the view to end at the loss of "+setNames[rests], view.lost)
			})
		}
		t.Run("the agent left "+setNames[other], func(t *testing.T) {
			t.Parallel()
			rig := newPairRig(t)
			view := rig.view(t, pairSession)
			rig.awaitSubscribed(t)
			for _, set := range []int{other, rests} {
				if err := rig.sets[set].Session(t, pairSession).Publish(contracts.AgentStreamFramesSubject(pairSession), []byte(`{}`)); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the agent's frame over "+setNames[set], view.frames)
			}
			view.requireOpen(t, "the agent's move between two sets that were up")
			rig.lose(t, other)
			view.requireOpen(t, "the loss of the set that the agent left")
			rig.sets[rests].Stop(t)
			testwait.Receive(t, "the view to end at the loss of "+setNames[rests], view.lost)
		})
	}
}

// Dispatch cannot have got the frames that the agent sent over a set while that set was down.
func TestAPairsViewEndsWhenItsAgentSpeaksFromASetThatWasDown(t *testing.T) {
	t.Parallel()
	rig := newPairRig(t, onSecond)
	rig.standIn(t, onFirst, "turn")
	view := rig.view(t, pairSession)
	rig.watchFrame(t, view)
	rig.sets[onSecond].Start(t)
	agentstreamtest.AwaitConnected(t, rig.conns[onSecond])
	view.requireOpen(t, "the second set came up")
	moved := rig.sets[onSecond].Session(t, pairSession)
	testwait.Eventually(t, "the view to end at a frame from the second set", func() bool {
		if err := moved.Publish(contracts.AgentStreamFramesSubject(pairSession), []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-view.lost:
			return true
		default:
			return false
		}
	})
}

func TestAPairReachesTheAgentOfASetThatComesUpLater(t *testing.T) {
	t.Parallel()
	for later := range setNames {
		t.Run(setNames[later], func(t *testing.T) {
			t.Parallel()
			rig := newPairRig(t, later)
			view := rig.view(t, pairSession)
			if frame, err := rig.pair.Replay(testwait.Context(t), pairSession); err == nil {
				t.Fatalf("replay = %s with no agent, want an error", frame)
			}
			rig.sets[later].Start(t)
			testwait.Receive(t, "the view that no set has answered to end once the set is up, so that its page asks again", view.lost)
			rig.standIn(t, later, "turn")
			rig.watchFrame(t, view)
			for _, call := range pairCalls {
				if _, err := call.ask(testwait.Context(t), rig.pair); err != nil {
					t.Errorf("%s: %v", call.name, err)
				}
			}
		})
	}
}

func (r *pairRig) requireUnknown(t *testing.T, sessionID string, want error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := r.pair.Replay(ctx, sessionID); !errors.Is(err, want) {
		t.Errorf("replay of the session %s, which nobody serves = %v, want %v: one set has not said that nobody serves it", sessionID, err, want)
	}
}

func TestASetWhoseServerIsSilentHoldsNoCallOnTheOther(t *testing.T) {
	t.Parallel()
	for silent, agent := range map[int]int{onFirst: onSecond, onSecond: onFirst} {
		t.Run(setNames[silent], func(t *testing.T) {
			t.Parallel()
			rig := &pairRig{sets: agentstreamtest.StartSets(t, pairSession), clock: clocktest.New(time.Now())}
			hold := testnats.StartHandshakeHold(t, rig.sets[silent].URL())
			urls := [2]string{rig.sets[0].URL(), rig.sets[1].URL()}
			urls[silent] = hold.URL()
			rig.dial(t, urls)
			rig.standIn(t, agent, "turn")
			unheard := rig.view(t, "unheard")
			hold.HoldReconnectUntilEnded(t, rig.conns[silent])
			t.Cleanup(hold.Release)
			testwait.Receive(t, "the source to note the loss", unheard.lost)

			view := rig.view(t, pairSession)
			rig.watchFrame(t, view)
			for _, call := range pairCalls {
				if _, err := call.ask(testwait.Context(t), rig.pair); err != nil {
					t.Errorf("%s: %v", call.name, err)
				}
			}
			view.requireOpen(t, "the calls")
			if got := testwait.Receive(t, "the answer to an interrupt of a turn that has ended", rig.interrupt(t)); got != nothingAnswer {
				t.Errorf("interrupt = %s, want %s", got, nothingAnswer)
			}
			rig.view(t, "opened-in-the-silence")
			for _, sessionID := range []string{"unheard", "opened-in-the-silence"} {
				rig.requireUnknown(t, sessionID, natsgo.ErrDisconnected)
			}
			view.close()
			testnats.RequireLockHeld(t, rig.conns[silent])
		})
	}
}

func TestASetThatRefusesDispatchHoldsNothingBack(t *testing.T) {
	t.Parallel()
	for refusing, agent := range map[int]int{onFirst: onSecond, onSecond: onFirst} {
		t.Run(setNames[refusing], func(t *testing.T) {
			t.Parallel()
			rig := newPairRig(t)
			rig.sets[refusing].RefuseDispatch(t)
			rig.standIn(t, agent, "turn")
			view := rig.view(t, pairSession)
			rig.watchFrame(t, view)
			for _, call := range pairCalls {
				if _, err := call.ask(testwait.Context(t), rig.pair); err != nil {
					t.Errorf("%s: %v", call.name, err)
				}
			}
			rig.requireUnknown(t, "unheard", context.DeadlineExceeded)
		})
	}
}

func (r *pairRig) requireClosed(t *testing.T) {
	t.Helper()
	for set, conn := range r.conns {
		if !conn.IsClosed() || conn.NumSubscriptions() != 0 {
			t.Errorf("the connection to %s is %v with %d subscriptions after Close, want it closed with none", setNames[set], conn.Status(), conn.NumSubscriptions())
		}
	}
	for _, call := range pairCalls {
		if _, err := call.ask(t.Context(), r.pair); !errors.Is(err, natsgo.ErrConnectionClosed) {
			t.Errorf("%s after Close = %v, want %v", call.name, err, natsgo.ErrConnectionClosed)
		}
	}
	if _, err := r.pair.Subscribe(pairSession, func(agentstream.Frame) {}); !errors.Is(err, natsgo.ErrConnectionClosed) {
		t.Errorf("subscribe after Close = %v, want %v", err, natsgo.ErrConnectionClosed)
	}
	if err := r.pair.Watch(pairSession); !errors.Is(err, natsgo.ErrConnectionClosed) {
		t.Errorf("watch after Close = %v, want %v", err, natsgo.ErrConnectionClosed)
	}
}

func TestAPairsCloseEndsItsViewAndAnInterruptThatNobodyAnswers(t *testing.T) {
	t.Parallel()
	rig := newPairRig(t)
	asked := rig.stopper(t, onFirst, func() string { return "" })
	alsoAsked := rig.stopper(t, onSecond, func() string { return "" })
	view := rig.view(t, pairSession)
	answered := rig.interrupt(t)
	testwait.Receive(t, "the agent of the first set to take the interrupt", asked)
	testwait.Receive(t, "the agent of the second set to take the interrupt", alsoAsked)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		rig.pair.Close()
	}()
	if got := testwait.Receive(t, "the interrupt to end with the connections", answered); !strings.Contains(got, natsgo.ErrConnectionClosed.Error()) {
		t.Errorf("interrupt = %s, want %v", got, natsgo.ErrConnectionClosed)
	}
	testwait.Receive(t, "the view to end with the connections", view.lost)
	testwait.Receive(t, "Close to return", closed)
	rig.requireClosed(t)
}

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack to find the stalled transport write.
func TestAPairsExitWaitsForNoSetWhoseLinkIsStuck(t *testing.T) {
	testnats.RequireSocketQueues(t)
	for stuck := range setNames {
		t.Run(setNames[stuck], func(t *testing.T) {
			rig := &pairRig{sets: agentstreamtest.StartSets(t, pairSession), clock: clocktest.New(time.Now())}
			hold := testnats.StartHandshakeHold(t, rig.sets[stuck].URL())
			urls := [2]string{rig.sets[0].URL(), rig.sets[1].URL()}
			urls[stuck] = hold.URL()
			rig.dial(t, urls)
			t.Cleanup(hold.Release)
			rig.view(t, pairSession)
			rig.awaitSubscribed(t)
			thaw := hold.HoldStalledWrite(t, rig.conns[stuck])
			defer thaw()
			rig.pair.ArmExit(time.Now().Add(100 * time.Millisecond))
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				rig.pair.Close()
			}()
			if _, returned := testwait.Within(closed, 5*time.Second); !returned {
				t.Fatal("Close waited for the stuck link past the armed exit")
			}
			rig.requireClosed(t)
		})
	}
}

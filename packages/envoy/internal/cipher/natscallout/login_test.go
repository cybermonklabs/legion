package natscallout

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natslevel"
)

type scriptedHub struct {
	mu                sync.Mutex
	accepts           []string
	epoch             uint64
	connected         bool
	keyRefused        time.Time
	subs              []*scriptedSub
	asked             []string
	roundTrips        int
	refusing          bool
	cutsAnswer        bool
	waiting           chan error
	arrived           chan struct{}
	changed           chan struct{}
	onAnswer, onLeave func()
}

type scriptedSub struct {
	hub           *scriptedHub
	queue         string
	refused, left bool
}

var errScripted = errors.New("scripted")

func newScriptedHub() *scriptedHub {
	return &scriptedHub{arrived: make(chan struct{}, 1), changed: make(chan struct{}, 1)}
}

func (h *scriptedHub) Changed() <-chan struct{} { return h.changed }

func (h *scriptedHub) change() {
	select {
	case h.changed <- struct{}{}:
	default:
	}
}

func (h *scriptedHub) Connection() (uint64, bool, time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.epoch, h.connected, h.keyRefused
}

func (h *scriptedHub) Subscribe(queue string) (levelSub, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.connected {
		return nil, errScripted
	}
	sub := &scriptedSub{hub: h, queue: queue}
	h.subs = append(h.subs, sub)
	h.asked = append(h.asked, queue)
	return sub, nil
}

func (h *scriptedHub) RoundTrip(ctx context.Context, enough func() bool) error {
	h.mu.Lock()
	if !h.connected {
		h.mu.Unlock()
		return errScripted
	}
	answer := make(chan error, 1)
	h.waiting = answer
	h.roundTrips++
	h.mu.Unlock()
	for {
		select {
		case err := <-answer:
			if err == nil && h.onAnswer != nil {
				h.onAnswer()
			}
			return err
		case <-h.arrived:
			if enough() {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.waiting = nil
				return errScripted
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *scriptedSub) Refused() error {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	if s.refused {
		return errScripted
	}
	return nil
}

func (s *scriptedSub) Leave() {
	s.hub.mu.Lock()
	s.left = true
	onLeave := s.hub.onLeave
	s.hub.onLeave = nil
	s.hub.mu.Unlock()
	if onLeave != nil {
		onLeave()
	}
}

func (h *scriptedHub) connect(accepts ...string) {
	h.lose()
	h.mu.Lock()
	h.epoch++
	h.connected, h.keyRefused, h.accepts = true, time.Time{}, accepts
	h.asked, h.roundTrips = nil, 0
	for _, sub := range h.held() {
		sub.refused = false
		h.asked = append(h.asked, sub.queue)
	}
	h.mu.Unlock()
	h.change()
}

func (h *scriptedHub) lose() {
	h.mu.Lock()
	h.connected = false
	h.mu.Unlock()
	h.expire()
	h.change()
}

// expire ends the round trip that waits, with no answer.
func (h *scriptedHub) expire() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waiting != nil {
		h.waiting <- errScripted
		h.waiting = nil
	}
}

func (h *scriptedHub) refuseKey() {
	h.lose()
	h.mu.Lock()
	h.epoch++
	h.keyRefused, h.refusing = time.Now(), true
	h.mu.Unlock()
	h.change()
}

// refuse sends the hub's refusals of the queues that the service asks for, and no answer to its round trip.
func (h *scriptedHub) refuse() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.connected {
		return
	}
	h.judge()
	select {
	case h.arrived <- struct{}{}:
	default:
	}
}

func (h *scriptedHub) judge() {
	h.refusing = true
	for _, sub := range h.held() {
		sub.refused = !slices.Contains(h.accepts, sub.queue)
		if !sub.refused && sub.queue != natslevel.NoneQueue {
			h.refusing = false
		}
	}
}

func (h *scriptedHub) answer() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waiting == nil {
		return
	}
	h.judge()
	var lost error
	if h.cutsAnswer {
		h.connected, lost = false, errScripted
		h.change()
	}
	h.waiting <- lost
	h.waiting = nil
}

func (h *scriptedHub) take(accepts ...string) {
	if _, connected, _ := h.Connection(); connected {
		h.connect(accepts...)
	}
}

// hearLate tells of a loss and of the connection that followed it once the loop may have asked on that
// connection: nats.go's callbacks run later than the connection that they tell of.
func (h *scriptedHub) hearLate() {
	for _, connected := range []bool{false, true} {
		h.mu.Lock()
		if h.connected == connected {
			h.mu.Unlock()
			return
		}
		h.connected = connected
		h.mu.Unlock()
		h.change()
		synctest.Wait()
	}
}

func (h *scriptedHub) loseOnLeave() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onLeave = h.lose
}

func (h *scriptedHub) held() []*scriptedSub {
	return slices.DeleteFunc(slices.Clone(h.subs), func(sub *scriptedSub) bool { return sub.left })
}

func (h *scriptedHub) queues() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var queues []string
	for _, sub := range h.held() {
		queues = append(queues, sub.queue)
	}
	return queues
}

func (h *scriptedHub) asks() (asked []string, roundTrips int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Sorted(slices.Values(h.asked)), h.roundTrips
}

type loopRig struct {
	*scriptedHub
	status *loginStatus
	end    context.CancelFunc
	ended  chan struct{}
}

func startLoop(offered ...int) *loopRig {
	ctx, cancel := context.WithCancel(context.Background())
	rig := &loopRig{scriptedHub: newScriptedHub(), status: newLoginStatus(time.Now()), end: cancel, ended: make(chan struct{})}
	loop := &loginLoop{hub: rig.scriptedHub, offered: offered, now: time.Now, report: func(answer loginAnswer) { rig.status.take(answer) }}
	go func() {
		defer close(rig.ended)
		loop.run(ctx)
	}()
	return rig
}

func (r *loopRig) state() LoginState {
	state, _, _ := r.status.read()
	return state
}

func (r *loopRig) stop() {
	r.end()
	<-r.ended
}

func (r *loopRig) settled() {
	synctest.Wait()
	r.answer()
	synctest.Wait()
}

func queuesOf(levels ...int) []string {
	queues := make([]string, len(levels))
	for index, level := range levels {
		queues[index] = natslevel.Queue(level)
	}
	return queues
}

var withoutLevel = append(queuesOf(0, 1, 2), natslevel.NoneQueue)

func TestLoginLevelLoopFindsTheOneLevelTheHubAccepts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		rig := startLoop(0, 1, 2)
		defer rig.stop()
		every := slices.Sorted(slices.Values(withoutLevel))
		for _, level := range []int{1, 2, 0, 2, 2, 1, 0} {
			rig.connect(queuesOf(level)...)
			rig.settled()
			require.Equal(t, LoginState{Level: level}, rig.state())
			require.Equal(t, queuesOf(level), rig.queues(), "the queues that the service holds on a hub at level %d", level)
			asked, roundTrips := rig.asks()
			require.Equal(t, every, asked, "each queue is asked for once on each connection, a held one by nats.go")
			require.Equal(t, 1, roundTrips)
		}
		require.Zero(t, time.Since(start), "the service waited before it asked")
	})
}

func TestLoginLevelLoopAnswersAtLevelZeroOnAHubWithoutALevel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := startLoop(0, 1, 2)
		defer rig.stop()
		for _, before := range []string{"at the start", "after a reconnect", "after a reconnect from level 1"} {
			if strings.HasSuffix(before, "level 1") {
				rig.connect(queuesOf(1)...)
				rig.settled()
				require.Equal(t, queuesOf(1), rig.queues())
			}
			rig.connect(withoutLevel...)
			rig.settled()
			require.Equal(t, LoginState{Level: 0}, rig.state(), before)
			require.Equal(t, queuesOf(0), rig.queues(), "the service holds envoy-auth and no other queue "+before)
		}
	})
}

func TestLoginLevelLoopAsksARefusingHubOncePerConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := startLoop(0, 1)
		defer rig.stop()
		rig.connect(queuesOf(2)...)
		rig.settled()
		for range 3 {
			rig.change()
			synctest.Wait()
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		_, roundTrips := rig.asks()
		require.Equal(t, 1, roundTrips, "the service asked again on a connection that refused each queue")
		require.Equal(t, LoginState{Level: noLevel, Refused: true}, rig.state())
		require.Empty(t, rig.queues())

		rig.connect(queuesOf(1)...)
		rig.settled()
		require.Equal(t, LoginState{Level: 1}, rig.state(), "after its next connection")
	})
}

// TestLoginLevelLoopReportsARefusalBeforeItLeavesItsQueues reads the state as the loop leaves its first queue.
// An answer that accepts the service comes after that, since Ready waits for the queues that were left.
func TestLoginLevelLoopReportsARefusalBeforeItLeavesItsQueues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := startLoop(0, 1)
		defer rig.stop()
		for _, row := range []struct {
			level  int
			atLeft LoginState
		}{
			{1, LoginState{Level: noLevel}},
			{2, LoginState{Level: noLevel, Refused: true}},
		} {
			var atLeft *LoginState
			rig.mu.Lock()
			rig.onLeave = func() { state := rig.state(); atLeft = &state }
			rig.mu.Unlock()
			rig.connect(queuesOf(row.level)...)
			rig.settled()
			require.Equal(t, &row.atLeft, atLeft, "on a hub at level %d", row.level)
		}
	})
}

func TestLoginLevelLoopKeepsItsQueueOnOneConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := startLoop(0, 1)
		defer rig.stop()
		rig.connect(queuesOf(1)...)
		rig.settled()
		rig.change()
		synctest.Wait()
		_, roundTrips := rig.asks()
		require.Equal(t, 1, roundTrips, "the service asked again on the same connection")
		require.Equal(t, LoginState{Level: 1}, rig.state())
	})
}

func TestLoginLevelLoopCallsSilenceNoRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := startLoop(0, 1)
		defer rig.stop()
		for _, accepts := range [][]string{queuesOf(0, 1), queuesOf(0), queuesOf(1)} {
			rig.connect(accepts...)
			synctest.Wait()
			rig.refuse()
			time.Sleep(time.Hour)
			synctest.Wait()
			require.Equal(t, LoginState{Level: noLevel}, rig.state(), "a hub that has not answered the round trip and accepts %q", accepts)
			_, roundTrips := rig.asks()
			require.Equal(t, 1, roundTrips, "the refusal of some queues ended the wait on a hub that accepts %q", accepts)
		}
		rig.expire()
		synctest.Wait()
		require.Equal(t, LoginState{Level: noLevel}, rig.state(), "a round trip that ended without an answer")
		rig.answer()
		synctest.Wait()
		require.Equal(t, LoginState{Level: 1}, rig.state())
	})
}

func TestLoginLevelLoopEveryOrderOfEvents(t *testing.T) {
	const depth = 5
	type move struct {
		name   string
		do     func(*loopRig)
		events int
	}
	connect := func(name string, accepts ...string) move {
		return move{"connect to a hub " + name, func(r *loopRig) { r.connect(accepts...) }, 1}
	}
	refusedAndLost := func(name string, cutsAnswer bool) move {
		return move{"be refused each queue and lose the connection " + name, func(r *loopRig) {
			r.connect(queuesOf(2)...)
			synctest.Wait()
			if r.cutsAnswer = cutsAnswer; !cutsAnswer {
				r.onAnswer = func() { r.onAnswer = nil; r.lose() }
			}
			r.answer()
			synctest.Wait()
			r.cutsAnswer, r.onAnswer = false, nil
		}, 3}
	}
	moves := []move{
		{"answer", (*loopRig).answer, 1},
		{"lose the connection", (*loopRig).lose, 1},
		{"refuse the key", (*loopRig).refuseKey, 1},
		{"hear late of the last loss and reconnect", (*loopRig).hearLate, 1},
		{"lose the connection when the loop next leaves a queue", (*loopRig).loseOnLeave, 1},
		{"take the held queue", func(r *loopRig) {
			if slices.Equal(r.accepts, queuesOf(1)) {
				r.take(queuesOf(0)...)
			} else {
				r.take(queuesOf(1)...)
			}
		}, 1},
		connect("without a level", withoutLevel...),
		connect("at level 1", queuesOf(1)...),
		connect("that refuses each queue", queuesOf(2)...),
		refusedAndLost("with the answer", false),
		refusedAndLost("before the answer", true),
		{"be refused each queue and get no answer", func(r *loopRig) { r.connect(queuesOf(2)...); synctest.Wait(); r.refuse() }, 2},
	}
	check := func(t *testing.T, order []move) {
		t.Helper()
		rig := startLoop(0, 1)
		names := make([]string, len(order))
		for index, move := range order {
			names[index] = move.name
			move.do(rig)
			synctest.Wait()
		}
		require.NoError(t, loopFault(rig), "after %s", strings.Join(names, ", "))
		interrupted := startLoop(0, 1)
		for _, move := range order {
			move.do(interrupted)
			synctest.Wait()
		}
		interrupted.stop()
		require.Empty(t, interrupted.queues(), "the queues after a shutdown right after %s", strings.Join(names, ", "))
	}
	var walk func(t *testing.T, order []move, left int)
	walk = func(t *testing.T, order []move, left int) {
		check(t, order)
		for _, move := range moves {
			if move.events <= left {
				walk(t, append(slices.Clip(order), move), left-move.events)
			}
		}
	}
	timeless := func(t *testing.T, body func(*testing.T)) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			body(t)
			require.Zero(t, time.Since(start), "the service waited before it asked")
		})
	}
	timeless(t, func(t *testing.T) { check(t, nil) })
	for _, first := range moves {
		t.Run(first.name, func(t *testing.T) {
			t.Parallel()
			timeless(t, func(t *testing.T) { walk(t, []move{first}, depth-first.events) })
		})
	}
}

func loopFault(rig *loopRig) error {
	rig.settled()
	epoch, connected, keyRefused := rig.Connection()
	state, held := rig.state(), rig.queues()
	_, roundTrips := rig.asks()
	want := LoginState{Level: noLevel}
	var queues []string
	switch {
	case !keyRefused.IsZero():
		want.Refused, queues = true, held
	case !connected:
		want.Refused, queues = rig.refusing, held
	case slices.Contains(rig.accepts, natslevel.NoneQueue), slices.Equal(rig.accepts, queuesOf(0)):
		want.Level, queues = 0, queuesOf(0)
	case slices.Equal(rig.accepts, queuesOf(1)):
		want.Level, queues = 1, queuesOf(1)
	default:
		want.Refused = true
	}
	switch {
	case state != want:
		return fmt.Errorf("the state is %+v on connection %d, want %+v", state, epoch, want)
	case !slices.Equal(held, queues) || len(held) > 1:
		return fmt.Errorf("the service holds %q, want %q", held, queues)
	case connected && roundTrips != 1:
		return fmt.Errorf("the service made %d round trips on this connection", roundTrips)
	}
	rig.stop()
	if held := rig.queues(); len(held) != 0 {
		return fmt.Errorf("the service still holds %q after its shutdown", held)
	}
	return nil
}

// TestLoginLevelLoopDropsTheAnswerOfALostConnection loses the connection between a hub's answer and the
// loop's read of it. A level reported from it would keep a pod healthy that no hub accepts. The loop
// reports an answer again at each change of a connection that it asked, so equal ones in a row are one.
func TestLoginLevelLoopDropsTheAnswerOfALostConnection(t *testing.T) {
	for _, row := range []struct {
		name        string
		first, next []string
		want        loginAnswer
	}{
		{"accepted, then a hub that refuses each level", queuesOf(1), queuesOf(2), loginAnswer{epoch: 2, level: noLevel, refuse: refusedLevels}},
		{"refused, then a hub that accepts a level", queuesOf(2), queuesOf(1), loginAnswer{epoch: 2, level: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hub := newScriptedHub()
				hub.onAnswer = func() {
					hub.onAnswer = nil
					hub.connect(row.next...)
				}
				var answers []loginAnswer
				loop := &loginLoop{hub: hub, offered: []int{0, 1}, now: time.Now, report: func(answer loginAnswer) {
					answer.at = time.Time{}
					if answer.level != noLevel || answer.refuse != "" {
						answers = append(answers, answer)
					}
				}}
				ctx, cancel := context.WithCancel(t.Context())
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					loop.run(ctx)
				}()
				hub.connect(row.first...)
				for range 2 {
					synctest.Wait()
					hub.answer()
				}
				synctest.Wait()
				cancel()
				<-ended
				require.Equal(t, []loginAnswer{row.want}, slices.Compact(answers))
			})
		})
	}
}

// TestLoginLevelLoopReportsARefusalOfALostConnection loses the connection for good at each moment after
// the hub's answer. A refusal that went unreported would turn a new pod healthy once the wait for the
// hub's first answer ends, and an acceptance that no standing connection gave would do so at once.
func TestLoginLevelLoopReportsARefusalOfALostConnection(t *testing.T) {
	for _, answer := range []struct {
		name    string
		accepts []string
		want    LoginState
		ready   error
	}{
		{"refused", queuesOf(2), LoginState{Level: noLevel, Refused: true}, ErrLoginRefused},
		{"accepted", queuesOf(1), LoginState{Level: noLevel}, nil},
	} {
		for _, loss := range []struct {
			name          string
			script        func(*scriptedHub)
			afterAccepted error
		}{
			{"before the round trip ends", func(hub *scriptedHub) { hub.cutsAnswer = true }, ErrLoginPending},
			{"before the loop reads the answer", func(hub *scriptedHub) { hub.onAnswer = hub.lose }, ErrLoginPending},
			{"as the loop leaves its queues", (*scriptedHub).loseOnLeave, nil},
		} {
			t.Run(answer.name+", lost "+loss.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					rig := startLoop(0, 1)
					defer rig.stop()
					synctest.Wait()
					loss.script(rig.scriptedHub)
					rig.connect(answer.accepts...)
					rig.settled()
					_, connected, _ := rig.Connection()
					require.False(t, connected)
					require.Equal(t, answer.want, rig.state())
					atOnce := answer.ready
					if !answer.want.Refused {
						atOnce = loss.afterAccepted
					}
					require.Equal(t, atOnce, rig.status.ready(time.Now(), time.Time{}))
					require.Equal(t, answer.ready, rig.status.ready(time.Now().Add(time.Hour), time.Time{}))
				})
			})
		}
	}
}

// TestLoginLevelLoopReadsARefusalAsItArrives has the hub refuse each queue and then say nothing more. A
// refusal that is read only after the round trip has ended counts from then, and so not at all where that
// is after the wait for the hub's first answer.
func TestLoginLevelLoopReadsARefusalAsItArrives(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := startLoop(0, 1)
		defer rig.stop()
		rig.connect(queuesOf(2)...)
		time.Sleep(loginPendingBound - time.Nanosecond)
		rig.refuse()
		synctest.Wait()
		require.Equal(t, LoginState{Level: noLevel, Refused: true}, rig.state())
		require.Empty(t, rig.queues())
		require.ErrorIs(t, rig.status.ready(time.Now().Add(time.Hour), time.Time{}), ErrLoginRefused)
	})
}

// TestLoginLevelLoopCountsARefusedKeyBeforeTheLoopReadsIt has no loop read the hub, as while the loop waits
// for nats.go's lock on the connection.
func TestLoginLevelLoopCountsARefusedKeyBeforeTheLoopReadsIt(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(1_000_000, 0))
	service := &Service{logins: []*hubLogin{{hub: newNATSHub(1, fake), status: newLoginStatus(fake.Now())}}, clock: fake}
	require.ErrorIs(t, service.LoginReady(), ErrLoginPending)
	fake.Advance(loginPendingBound - time.Nanosecond)
	service.logins[0].hub.hear(false, nats.ErrAuthorization)
	refused := LoginState{Level: noLevel, Refused: true}
	require.ErrorIs(t, service.LoginReady(), ErrLoginRefused)
	require.Equal(t, refused, service.LoginState())
	fake.Advance(time.Hour)
	require.ErrorIs(t, service.LoginReady(), ErrLoginRefused)
	service.logins[0].hub.hear(true, nil)
	require.NoError(t, service.LoginReady(), "a refusal of the key counts until a connection stands")
	require.Equal(t, LoginState{Level: noLevel}, service.LoginState())
	service.logins[0].hub.hear(false, nats.ErrAuthorization)
	require.NoError(t, service.LoginReady(), "it was healthy before")
	require.Equal(t, refused, service.LoginState())

	late := &Service{logins: []*hubLogin{{hub: newNATSHub(1, fake), status: newLoginStatus(fake.Now())}}, clock: fake}
	fake.Advance(loginPendingBound)
	late.logins[0].hub.hear(false, nats.ErrAuthorization)
	require.NoError(t, late.LoginReady(), "the hub had said nothing for the whole wait")
}

func TestLoginLevelLoopWaitsTenSecondsForTheFirstAnswer(t *testing.T) {
	t.Parallel()
	started := time.Unix(1_000_000, 0)
	at := func(after time.Duration) time.Time { return started.Add(after) }
	const bound = 10 * time.Second
	refused := func(after time.Duration) loginAnswer {
		return loginAnswer{level: noLevel, refuse: refusedLevels, at: at(after)}
	}
	accepted := loginAnswer{level: 0}

	silent := newLoginStatus(started)
	require.ErrorIs(t, silent.ready(at(bound-time.Nanosecond), time.Time{}), ErrLoginPending)
	require.NoError(t, silent.ready(at(bound), time.Time{}))
	silent.take(refused(bound))
	require.NoError(t, silent.ready(at(bound), time.Time{}), "the first refusal came after the wait had ended")

	early := newLoginStatus(started)
	early.take(refused(bound - time.Nanosecond))
	require.ErrorIs(t, early.ready(at(bound-time.Nanosecond), time.Time{}), ErrLoginRefused)
	require.ErrorIs(t, early.ready(at(time.Hour), time.Time{}), ErrLoginRefused)
	early.take(accepted)
	require.NoError(t, early.ready(at(time.Hour), time.Time{}))
	early.take(refused(time.Hour + time.Second))
	require.NoError(t, early.ready(at(time.Hour+time.Second), time.Time{}), "it was healthy before")

	unread := newLoginStatus(started)
	unread.take(refused(bound - time.Nanosecond))
	require.ErrorIs(t, unread.ready(at(bound), time.Time{}), ErrLoginRefused, "a refusal that the loop reported after the wait had ended")

	late := newLoginStatus(started)
	require.NoError(t, late.ready(at(bound), time.Time{}))
	late.take(refused(bound - time.Nanosecond))
	require.NoError(t, late.ready(at(bound), time.Time{}), "it was healthy before the loop reported the refusal")
}

func TestLoginLevelLoopShowsNoLevelBeforeItsStart(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	NewMetrics(registry)
	require.Contains(t, scrape(t, registry), "\nbroker_nats_callout_login_level -1\n")
}

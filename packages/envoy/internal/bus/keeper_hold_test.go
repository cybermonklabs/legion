package bus

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptOnFake is the keep clock of a keeper a test starts (WithKeepClock): a clocktest.Fake of that
// keeper's own, which nothing but the test moves. The keeper keeps the default period
// (defaultKeepInterval) and runs a pass only when the test moves its clock to the period it armed
// (keeperPasses, awaitKeptBy, startNextPass), so no pass comes on a span of the wall clock. Each
// call is a fake of its own: two keepers on one fake would arm their periods on it side by side,
// and a move to the earliest would drive one of them only.
func keptOnFake() ConnectOption {
	return WithKeepClock(clocktest.New(time.Now()))
}

// keepClockOf is the clocktest.Fake keeper keeps its period on (keptOnFake), failing the test by
// name when its period runs on another clock: nothing the test moves would ever bring its pass.
func keepClockOf(t *testing.T, keeper *Client) *clocktest.Fake {
	t.Helper()
	keeps, ok := keeper.keepClock.(*clocktest.Fake)
	if !ok {
		t.Fatalf("the keeper of client %q keeps its period on %T, want a clocktest.Fake of its own (keptOnFake)", keeper.name, keeper.keepClock)
	}
	return keeps
}

// toArmedPeriod moves keeps, a keeper's keep clock, to the period the keeper armed on it, when one
// is armed. The keeper arms each period only once the pass before it has ended (keep), so the move
// never lands while a pass runs, and the keeper begins its next pass at once. It waits for
// nothing: the period is a channel timer, which the move fires with one send, and the question and
// the move are one hold of the fake's lock (SetWhen), so a read func of a testwait wait may call
// it.
func toArmedPeriod(keeps *clocktest.Fake) {
	keeps.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return now, false
		}
		return armed[0], true
	})
}

// startNextPass waits until keeper has armed its next period, so the pass before it has ended, and
// moves its keep clock there, so the keeper begins its next pass; it does not wait for that pass.
func startNextPass(t *testing.T, keeper *Client) {
	t.Helper()
	keeps := keepClockOf(t, keeper)
	keeps.AwaitArmed(t, "the keeper's next period, armed once its pass before has ended", 1)
	toArmedPeriod(keeps)
}

// keeperPasses waits until the keeper of each of keepers has ended n passes begun after the call
// (Client.keepPasses): the counted event a test reads an absence after, since a pass that finds
// nothing to restore sends nothing and logs nothing. A keeper that never counts a pass, as one that
// is not connected and skips each period, ends the test where the wait gives up, naming what it
// waited for.
//
// A keeper whose period runs on a clocktest.Fake of its own (keptOnFake) runs a pass only when the
// test moves that clock, and counts each pass before it arms the next period (keep). The wait first
// waits until such a keeper has armed its next period, so a pass in flight at the call has ended,
// and reads its count there. Then, at each ask, it reads the keeper's count and moves the clock to
// the period the keeper armed in one step, under one hold of the fake's lock (SetWhen), and moves
// it only when a period is armed and the count has not yet grown by n. A period armed while that
// lock is held means the keeper has counted the pass before it, or skipped that tick, and waits for
// the armed period, which only the move fires, so the count read there cannot grow before the
// move: each move begins one tick, which runs a pass while the keeper is connected, and no pass
// begins once the count has grown by n. A keeper whose count is short with no period armed has
// had its armed period fired and has not armed the next one yet (keep), or has stopped; the ask
// moves nothing. Every pass so counted began after the count the wait first read, and none runs
// once the wait has returned, where it could undo the test's next write.
//
// A keeper on another clock, as the wall clock with WithKeepInterval the keepers of
// stream_max_consumers_live_test.go keep, runs its passes by itself, and a pass in flight at the
// call may have read the stream before it, so the wait for such a keeper is for one pass more than
// n.
func keeperPasses(t *testing.T, keepers []*Client, n int) {
	t.Helper()
	clocks := make([]*clocktest.Fake, len(keepers))
	from := make([]uint64, len(keepers))
	want := make([]uint64, len(keepers))
	for i, keeper := range keepers {
		want[i] = uint64(n) + 1
		if keeps, ok := keeper.keepClock.(*clocktest.Fake); ok {
			keeps.AwaitArmed(t, fmt.Sprintf("the next period of keeper %d of %d, armed once its pass in flight has ended", i+1, len(keepers)), 1)
			clocks[i], want[i] = keeps, uint64(n)
		}
		from[i] = keeper.keepPasses.Load()
	}
	testwait.Until(t, fmt.Sprintf("each of %d keepers to end %d passes begun after %v had ended", len(keepers), n, from), func() ([]uint64, bool) {
		ended := make([]uint64, len(keepers))
		all := true
		for i, keeper := range keepers {
			if clocks[i] == nil {
				ended[i] = keeper.keepPasses.Load()
			} else {
				clocks[i].SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
					ended[i] = keeper.keepPasses.Load()
					if len(armed) == 0 || ended[i] >= from[i]+want[i] {
						return now, false
					}
					return armed[0], true
				})
			}
			if ended[i] < from[i]+want[i] {
				all = false
			}
		}
		return ended, all
	})
}

// heldFor waits for passes passes of each of keepers, one at a time (keeperPasses, which drives
// each pass of a keeper on a fake keep clock), and fails the test when, after any of them, still
// stops reporting that the stream is as it was left.
func heldFor(t *testing.T, keepers []*Client, js nats.JetStreamContext, stream, what string, passes int, still func(*nats.StreamInfo) bool) {
	t.Helper()
	for range passes {
		keeperPasses(t, keepers, 1)
		if info := readStream(t, js, stream); !still(info) {
			t.Fatalf("%s: %s changed: %+v", stream, what, info.Config)
		}
	}
}

// interleavedJetStream runs another program's write in the middle of one program's read and write
// of the stream: firstRead, when set, answers its first StreamInfo in place of the server, a read
// the test made before that write, and beforeUpdate runs just before its first UpdateStream is
// sent, once and only when set. It counts the stream updates sent through it.
type interleavedJetStream struct {
	nats.JetStreamContext
	firstRead            *nats.StreamInfo
	beforeUpdate         func()
	readOnce, updateOnce sync.Once
	updates              atomic.Int32
	// updateErr is the server's answer to the last update sent through the wrapper: nil when the
	// update was applied, an unanswered wait when nats-server never answered it.
	updateErr atomic.Pointer[error]
}

func (js *interleavedJetStream) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	var stale *nats.StreamInfo
	js.readOnce.Do(func() { stale = js.firstRead })
	if stale != nil {
		return stale, nil
	}
	return js.JetStreamContext.StreamInfo(stream, opts...)
}

func (js *interleavedJetStream) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.beforeUpdate != nil {
		js.updateOnce.Do(js.beforeUpdate)
	}
	js.updates.Add(1)
	info, err := js.JetStreamContext.UpdateStream(cfg, opts...)
	js.updateErr.Store(&err)
	return info, err
}

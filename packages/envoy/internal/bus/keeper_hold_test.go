package bus

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func keptOnFake() ConnectOption {
	return WithKeepClock(clocktest.New(time.Now()))
}

func toArmedPeriod(now time.Time, armed []time.Time) (time.Time, bool) {
	if len(armed) == 0 {
		return now, false
	}
	return armed[0], true
}

// movedKeepClock is the clock a keeper keeps its period on when the test moves it (keptOnFake).
func movedKeepClock(keeper *Client) (*clocktest.Fake, bool) {
	keeps, ok := keeper.keepClock.(*clocktest.Fake)
	return keeps, ok
}

func keeperPasses(t *testing.T, keepers []*Client, n int) {
	t.Helper()
	moved := make([]*clocktest.Fake, len(keepers))
	from := make([]uint64, len(keepers))
	for i, keeper := range keepers {
		if keeps, ok := movedKeepClock(keeper); ok {
			keeps.AwaitArmed(t, fmt.Sprintf("the next period of keeper %d of %d, armed once its pass in flight has ended", i+1, len(keepers)), 1)
			moved[i] = keeps
		}
		from[i] = keeper.keepPasses.Load()
	}
	testwait.Until(t, fmt.Sprintf("each of %d keepers to end %d passes begun after %v had ended", len(keepers), n, from), func() ([]uint64, bool) {
		ended := make([]uint64, len(keepers))
		all := true
		for i, keeper := range keepers {
			if moved[i] == nil {
				ended[i] = keeper.keepPasses.Load()
				all = all && ended[i] > from[i]+uint64(n)
				continue
			}
			moved[i].SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				ended[i] = keeper.keepPasses.Load()
				if ended[i] >= from[i]+uint64(n) {
					return now, false
				}
				return toArmedPeriod(now, armed)
			})
			all = all && ended[i] >= from[i]+uint64(n)
		}
		return ended, all
	})
}

func awaitKeptBy(t *testing.T, keepers []*Client, js nats.JetStreamContext, stream, what string, kept func(*nats.StreamInfo) bool) *nats.StreamInfo {
	t.Helper()
	clocks := make([]*clocktest.Fake, len(keepers))
	for i, keeper := range keepers {
		keeps, ok := movedKeepClock(keeper)
		if !ok {
			t.Fatalf("keeper %d of %d keeps its period on %T, not on a clocktest.Fake the test moves (keptOnFake)", i+1, len(keepers), keeper.keepClock)
		}
		clocks[i] = keeps
	}
	return testwait.Until(t, stream+": "+what+" kept", func() (infoRead, bool) {
		read := readOf(js, stream)
		if read.err == nil && kept(read.info) {
			return read, true
		}
		for _, keeps := range clocks {
			keeps.SetWhen(toArmedPeriod)
		}
		return read, false
	}).info
}

func heldFor(t *testing.T, keepers []*Client, js nats.JetStreamContext, stream, what string, passes int, still func(*nats.StreamInfo) bool) {
	t.Helper()
	for range passes {
		keeperPasses(t, keepers, 1)
		if info := readStream(t, js, stream); !still(info) {
			t.Fatalf("%s: %s changed: %+v", stream, what, info.Config)
		}
	}
}

type interleavedJetStream struct {
	nats.JetStreamContext
	firstRead            *nats.StreamInfo
	beforeUpdate         func()
	readOnce, updateOnce sync.Once
	updates              atomic.Int32
	updateErr            atomic.Pointer[error]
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

func holdKeeperUpdates(t *testing.T, keepers ...*Client) func() {
	t.Helper()
	gate := make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(open)
	for _, keeper := range keepers {
		keeper.mu.Lock()
		keeper.js = &interleavedJetStream{JetStreamContext: keeper.js, beforeUpdate: func() { <-gate }}
		keeper.mu.Unlock()
	}
	keeperPasses(t, keepers, 1)
	return open
}

func heldKeeperStepGuard(t *testing.T) ConnectOption {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return withKeeperStepGuard(time.Until(end))
	}
	return withKeeperStepGuard(24 * time.Hour)
}

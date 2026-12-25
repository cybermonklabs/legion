//go:build natslive

package nativeclient_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell8bACallerReconnectOptionStillRequiresANewAuthenticatedTail(t *testing.T) {
	t.Parallel()
	const reconnect = 20 * time.Minute
	r := newLiveRig(t, true)
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.ReconnectPeriod = reconnect
		cfg.NATS = append(cfg.NATS, func(options *nats.Options) error {
			options.AllowReconnect = true
			options.MaxReconnect = -1
			options.ReconnectWait = time.Hour
			return nil
		})
	})
	r.awaitView(s, "the initial authenticated tail and read", func(v nativeclient.ContextView) bool {
		return v.Held != "" && !v.Reading
	})
	r.readsEnded()
	first := r.conns.all()[0]
	before := r.clock.Now()
	proxy.Cut()
	testwait.Until(t, "the original NATS connection ending or reconnecting", func() (struct{}, bool) {
		return struct{}{}, first.IsClosed() || first.IsReconnecting()
	})
	if !first.IsClosed() {
		t.Fatalf("the original connection entered %s after a caller enabled reconnect; the session must close it and authenticate a new tail", first.Status())
	}
	r.view(s, "the session observing the lost connection", func(v nativeclient.ContextView) bool { return !v.Subscribed })
	r.clock.AwaitArmedWhere(t, "the session's reconnect deadline", func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, func(at time.Time) bool {
			return !at.Before(before.Add(reconnect)) && !at.After(r.clock.Now().Add(reconnect))
		})
	})
	due := armedWithin(t, r.clock, "the reconnect deadline", before.Add(reconnect), r.clock.Now().Add(reconnect))
	tail := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
	held := proxy.Withhold(tail, "")
	defer held.Release()
	proxy.Restore()
	r.advanceTo(due)
	testwait.Receive(t, "the new connection's tail request", held.Held())
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	seq := r.store(1)
	v := r.view(s, "the live copy waiting for the authenticated tail", func(v nativeclient.ContextView) bool {
		return slices.Equal(v.Live, []uint64{seq})
	})
	if v.Held != "" || len(r.host.calls.all()) != 0 {
		t.Fatalf("the live copy passed before the new tail answer: view=%+v calls=%v", v, shown(r.host.calls.all()))
	}
	held.Release()
	if got := r.copies(1); !slices.Equal(got, []uint64{seq}) {
		t.Fatalf("the host received copies %v, want %d once after the authenticated tail", got, seq)
	}
	r.flushed(s)
	if conns, tails := len(r.conns.all()), len(sentOn(tap.carried.all(), tail)); conns != 2 || tails != 2 {
		t.Fatalf("the session opened %d connections and sent %d tails, want two of each", conns, tails)
	}
}

type cell7UnfollowingHost struct {
	nativeclient.Host
	ready <-chan *nativeclient.Session
	done  chan<- error
}

func (h cell7UnfollowingHost) Handle(ctx context.Context, copy nativeclient.Copy) (nativeclient.HostOutcome, error) {
	outcome, err := h.Host.Handle(ctx, copy)
	if err != nil {
		return outcome, err
	}
	var session *nativeclient.Session
	select {
	case session = <-h.ready:
	case <-ctx.Done():
		return nativeclient.HostWait, ctx.Err()
	}
	err = withLiveUnfollowRecovery(ctx, func() error {
		return session.UnfollowInEachContext(ctx, liveSendSubject)
	})
	h.done <- err
	return outcome, err
}

func TestCell7ARefusedUnfollowInsideHandleReportsBeforeItCompletes(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			ready := make(chan *nativeclient.Session, 1)
			done := make(chan error, 1)
			tap := newWireTap()
			s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.Host = cell7UnfollowingHost{Host: cfg.Host, ready: ready, done: done}
			})
			r.awaitView(s, "the initial read before subscription removal", func(v nativeclient.ContextView) bool {
				return v.Held != "" && !v.Reading
			})
			ready <- s
			retirement := r.endRegistration(code)
			seq := r.store(1)
			err, returned := testwait.Within(done, 10*time.Second)
			if !returned {
				t.Fatal("UnfollowInEachContext inside Handle did not finish its refused-change recovery")
			}
			if err != nil {
				t.Fatalf("UnfollowInEachContext inside Handle: %v", err)
			}
			r.awaitView(s, "the handling copy committed after its unfollow", func(v nativeclient.ContextView) bool {
				return v.MailboxSeq >= seq && len(v.Topics) == 0
			})
			gaps := r.contextGaps()
			if len(gaps) != 1 {
				t.Fatalf("the recovery gave the host gaps %+v, want one", gaps)
			}
			wantKind := nativeclient.GapContextUnknown
			if code == listenerwire.CatchupRefusalRetired {
				wantKind = nativeclient.GapContextRetired
			}
			if gaps[0].Kind != wantKind || gaps[0].RetirementSeq != retirement {
				t.Fatalf("the recovery report is %+v, want %s from retirement %d", gaps[0], wantKind, retirement)
			}
			if code == listenerwire.CatchupRefusalUnknown {
				if questions := r.host.questions.all(); len(questions) != 1 || questions[0].isNew {
					t.Fatalf("the missing-head recovery asked %+v, want one known answer during Handle", questions)
				}
			}
			regs := registrations(t, tap, r.ctx)
			if len(regs) != 1 || regs[0].Acknowledges == nil || !reflect.DeepEqual(regs[0].Topics, []string{liveSendSubject}) {
				t.Fatalf("the recovery registered %+v, want one acknowledged registration before the unfollow", regs)
			}
			if head := r.headInForce(r.ctx); head.Change.Kind != listenerwire.CatchupChangeUnfollow || len(head.Follows) != 0 {
				t.Fatalf("the service's head is %+v, want the unfollow committed", head)
			}
		})
	}
}

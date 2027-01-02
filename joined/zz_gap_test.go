package rolescenarios

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

type untellable struct {
	roleservice.Notices
	out *atomic.Bool
}

func (n untellable) Store(ctx context.Context, subject, id string, body []byte) error {
	if n.out.Load() {
		return errDied
	}
	return n.Notices.Store(ctx, subject, id, body)
}

type unanswered struct {
	roleservice.Bucket
	out *atomic.Bool
}

func (b unanswered) Read(ctx context.Context, key string) (roleservice.Record, error) {
	if b.out.Load() {
		return roleservice.Record{}, errDied
	}
	return b.Bucket.Read(ctx, key)
}

func (b unanswered) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	if b.out.Load() {
		return false, errDied
	}
	return b.Bucket.Write(ctx, key, value, read)
}

func (r *rig) zzMinutes(a *agent, pushed <-chan *nats.Msg, minutes int) (pushes int) {
	r.t.Helper()
	for range minutes {
		r.clock.Pass(time.Minute)
		a.beat()
		r.pass()
		pushes += a.takes(pushed)
	}
	return pushes
}

// A message expires, and its end is written. What else belongs to the end comes later. No mail waits then, so only the
// gap can tell the holder that it has lost a message.
func TestZZAnEndThatIsFinishedLateIsPushed(t *testing.T) {
	for _, late := range []time.Duration{time.Minute, 4 * time.Minute, 6 * time.Minute, 10 * time.Minute, 3 * time.Hour} {
		for _, by := range []string{"a pass after the replica died", "the same send again", "a pass once notices can be stored", "a pass once the leases answer"} {
			t.Run(by+" "+late.String(), func(t *testing.T) {
				out := &atomic.Bool{}
				r := newRig(t, func(stores roleservice.Stores) roleservice.Stores {
					if by == "a pass once the leases answer" {
						stores.Leases = unanswered{stores.Leases, out}
					} else {
						stores.Notices = untellable{stores.Notices, out}
					}
					return stores
				})
				sender, a, copies := r.zzOld("one")
				pushed := r.pushesTo(a)
				r.clock.Pass(2 * time.Minute)
				a.beat()
				out.Store(true)
				if err := r.replicas[0].engine.Pass(t.Context()); err == nil {
					t.Error("a pass that could not finish an end counts as whole")
				}
				if got := r.zzOutcome(copies[0]); got.Ended != rolelease.EndExpired {
					t.Fatalf("the outcome names the end %q", got.Ended)
				}
				if by == "a pass once notices can be stored" || by == "a pass once the leases answer" {
					tries := min(int(late/time.Minute), 10)
					for range tries {
						r.clock.Pass(late / time.Duration(tries))
						a.beat()
						for _, p := range r.replicas {
							if err := p.engine.Pass(testwait.Context(t)); err == nil {
								t.Error("a pass that could not finish an end counts as whole")
							}
						}
						if by == "a pass once the leases answer" {
							continue
						}
						if got := a.reads(); len(got) != 0 || a.gapAt != 0 {
							t.Errorf("before the sender is told the holder reads %d copies and a gap at %d", len(got), a.gapAt)
						}
					}
				} else {
					r.clock.Pass(late)
					a.beat()
				}
				early := a.takes(pushed)
				out.Store(false)
				if by == "the same send again" {
					if got := r.send(sender, reviewer, "one", "one"); got.Outcome != rolelease.SendEnded || got.Reason != rolelease.EndExpired {
						t.Errorf("the same send again hears %+v", got)
					}
					if n := r.inMailbox(); n != 0 {
						t.Errorf("%d copies wait after the same send", n)
					}
				}
				r.pass()
				first := a.takes(pushed)
				next := r.zzMinutes(a, pushed, 2)
				if n := r.inMailbox(); n != 0 {
					t.Errorf("%d copies wait after the pass", n)
				}
				t.Logf("pushes: %d before the end is finished, %d at the pass that finds it finished, %d in the two after it", early, first, next)
				if first+next == 0 {
					t.Error("the holder gets no push, so it does not hear that it lost a message")
				}
				a.reads()
				gap := a.gapAt
				if gap == 0 {
					t.Error("the page names no gap")
				}
				r.zzMinutes(a, pushed, 10)
				if n := r.zzMinutes(a, pushed, 3); n != 0 {
					t.Errorf("more than ten minutes later the holder still gets %d pushes in three minutes", n)
				}
				if a.reads(); a.gapAt != gap {
					t.Errorf("the gap moved from %d to %d with no other loss", gap, a.gapAt)
				}
				if notices := r.noticesFor("ses_sender", ""); len(notices) != 1 {
					t.Errorf("the sender reads %d notices, want one", len(notices))
				}
			})
		}
	}
}

// The holder heard of the gap, and only the delete was left. The late delete is no other loss.
func TestZZAGapThatWasNotedDoesNotMoveAtTheLateDelete(t *testing.T) {
	r := newRig(t)
	_, a, _ := r.zzOld("one")
	dying := r.replica(func(stores roleservice.Stores) roleservice.Stores {
		stores.Mail = diesBeforeTheDelete{stores.Mail}
		return stores
	})
	pushed := r.pushesTo(a)
	r.clock.Pass(2 * time.Minute)
	a.beat()
	if err := dying.engine.Pass(t.Context()); err == nil {
		t.Error("a pass that cannot delete a copy counts as whole")
	}
	a.reads()
	gap := a.gapAt
	if gap == 0 || r.inMailbox() != 1 {
		t.Fatalf("the holder hears of a gap at %d, and %d copies wait, want a gap and 1", gap, r.inMailbox())
	}
	r.clock.Pass(10 * time.Minute)
	a.beat()
	a.takes(pushed)
	r.pass()
	t.Logf("%d pushes at the late delete", a.takes(pushed))
	if a.reads(); a.gapAt != gap || r.inMailbox() != 0 {
		t.Errorf("the gap moved from %d to %d with no other loss, and %d copies wait", gap, a.gapAt, r.inMailbox())
	}
	if notices := r.noticesFor("ses_sender", ""); len(notices) != 1 {
		t.Errorf("the sender reads %d notices, want one", len(notices))
	}
}

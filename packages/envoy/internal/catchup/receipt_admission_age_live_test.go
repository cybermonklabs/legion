//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

func TestCatchupAdmissionWaitsCountTowardQueueAge(t *testing.T) {
	testReceiptAdmissionAge(t, listenerwire.CatchupVerbCatchup)
}

func TestInheritedAdmissionWaitsCountTowardQueueAge(t *testing.T) {
	testReceiptAdmissionAge(t, listenerwire.CatchupVerbInherited)
}

func testReceiptAdmissionAge(t *testing.T, verb listenerwire.CatchupVerb) {
	t.Helper()
	for _, wait := range []string{"hub_check", "registration"} {
		t.Run(wait, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			check := holdHubCheck(t, natsversion.HubRule{})
			defer check.release()
			entered, released := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			defer release()
			var holdRegistration atomic.Bool
			var offset atomic.Int64
			started := &recorder[string]{}
			chains := catchuptest.NewChains()
			const predecessor = "ses_receipt_age_predecessor"
			chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
			a := r.start("receipt-age", 0, replicaConfig{
				now:     func() time.Time { return time.Now().Add(time.Duration(offset.Load())) },
				hubGate: check.gate,
				chain:   chains,
				env:     []string{catchup.MaxQueueAgeSetting + "=1m"},
				hooks: catchup.Hooks{
					Started: func(_ context.Context, queued listenerwire.CatchupQueuedRequest) {
						if queued.Inherited != nil {
							started.add(queued.Inherited.Request)
						} else {
							started.add(queued.Request.RequestID)
						}
					},
					EndpointsFlush: func(ctx context.Context, flush func(context.Context) error) error {
						if err := flush(ctx); err != nil {
							return err
						}
						if holdRegistration.CompareAndSwap(true, false) {
							close(entered)
							select {
							case <-released:
							case <-ctx.Done():
								return ctx.Err()
							}
						}
						return nil
					},
				},
			})
			old, fresh := r.client(1, r.ownContext()), r.client(1, r.ownContext())
			var freshCopy uint64
			if verb == listenerwire.CatchupVerbInherited {
				freshCopy = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: predecessor, ContextID: newContext()})
			} else {
				r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: old.ctx})
				freshCopy = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: fresh.ctx})
			}
			before := r.requests().State.LastSeq
			frame := ".(*Service).checkHub("
			releaseWait := check.release
			var registered chan struct{}
			if wait == "hub_check" {
				check.arm(a.service)
			} else {
				catchup.SetReplyPrefixForTest(a.service, false)
				holdRegistration.Store(true)
				registered = make(chan struct{})
				go func() {
					catchup.SetReplyPrefixForTest(a.service, true)
					close(registered)
				}()
				t.Cleanup(func() {
					release()
					testwait.ReceiveInCleanup(t, "the held endpoint registration", registered)
				})
				testwait.Receive(t, "the replacement endpoints' flushed subscriptions", entered)
				for _, c := range []*client{old, fresh} {
					r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, must(native.SessionServiceSubject(string(verb), c.sid, c.ctx)))
				}
				frame = ".(*Service).servingAfterRegistration("
				releaseWait = release
			}
			oldID := sendReceiptAgeRequest(old, verb)
			if wait == "hub_check" {
				testwait.Receive(t, "the held admission hub check", check.checking)
			}
			awaitReceiptAdmissionWait(t, frame, 1)
			offset.Store(int64(2 * time.Minute))
			freshID := sendReceiptAgeRequest(fresh, verb)
			awaitReceiptAdmissionWait(t, frame, 2)
			if state := r.requests().State; state.LastSeq != before || state.Msgs != 0 {
				t.Fatalf("requests reached the queue before endpoint admission ended: %+v", state)
			}
			releaseWait()
			if registered != nil {
				testwait.Receive(t, "the endpoint registration", registered)
			}
			oldAnswer := receiptAgeAnswer(t, old, oldID)
			freshAnswer := receiptAgeAnswer(t, fresh, freshID)
			r.idle(old.ctx)
			r.idle(fresh.ctx)
			if state := r.requests().State; state.LastSeq != before+2 || state.Msgs != 0 {
				t.Errorf("the two admitted requests left queue state %+v, want two stored requests and neither pending", state)
			}
			if reads := started.all(); slices.Contains(reads, oldID) || !slices.Contains(reads, freshID) {
				t.Errorf("reads started for %v, want only the fresh request %s and not the request delayed past Q %s", reads, freshID, oldID)
			}
			if frames := old.framesOf(oldID, -1); len(frames) != 0 {
				t.Errorf("the request delayed past Q in %s sent %d frames, want none", wait, len(frames))
			}
			frames := fresh.framesOf(freshID, -1)
			if verb == listenerwire.CatchupVerbInherited {
				requireInherited(t, freshAnswer.inherited, frames, freshCopy)
				if oldAnswer.inherited.Result != nil {
					t.Errorf("the inherited request delayed past Q in %s returned a result: %+v", wait, oldAnswer.inherited.Result)
				}
				refusedUnavailable(t, "an inherited request delayed past Q before its handler", oldID, listenerwire.CatchupCatchupAnswer{
					RequestID: oldAnswer.inherited.RequestID, Refusal: oldAnswer.inherited.Refusal,
				})
			} else {
				result := resultOf(t, "the fresh catch-up request", freshID, freshAnswer.answer)
				if result.LastFrameSeq != freshCopy || len(frames) != 1 || frames[0].frame.Sequence != freshCopy {
					t.Errorf("the fresh catch-up request answered %+v and sent %d frames, want its copy %d", result, len(frames), freshCopy)
				}
				refusedUnavailable(t, "a catch-up request delayed past Q before its handler", oldID, oldAnswer.answer)
			}
		})
	}
}

func sendReceiptAgeRequest(c *client, verb listenerwire.CatchupVerb) string {
	c.t.Helper()
	if verb == listenerwire.CatchupVerbInherited {
		return c.sendInherited("", nil)
	}
	id := newRequestID()
	c.send(own(id, 0))
	return id
}

func receiptAgeAnswer(t *testing.T, c *client, id string) delivery {
	t.Helper()
	got := waitFor(t, "the answer to request "+id, c.log, func(log []delivery) (delivery, bool) {
		for _, d := range log {
			if d.requestID == id {
				return d, true
			}
		}
		return delivery{}, false
	})
	if got.err != nil {
		t.Fatalf("the answer to request %s does not decode: %v", id, got.err)
	}
	return got
}

func awaitReceiptAdmissionWait(t *testing.T, frame string, count int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d delivered requests to wait before their handlers", count), func() ([]string, bool) {
		var waiting []string
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, ".(*Service).serve.func") && strings.Contains(trace, frame) {
				waiting = append(waiting, trace)
			}
		}
		return waiting, len(waiting) >= count
	})
}

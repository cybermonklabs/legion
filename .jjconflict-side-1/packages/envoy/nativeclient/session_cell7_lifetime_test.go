package nativeclient_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell7HeldRecoveryReportPreventsHandleRedelivery(t *testing.T) {
	t.Parallel()
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostWait, nativeclient.HostApplied} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			var handles atomic.Int32
			rehandled := make(chan struct{})
			cancelCall := make(chan context.CancelFunc, 1)
			r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil, func(r *sessionRig) {
				r.host.reportHold = make(chan struct{})
				r.host.handle = func(ctx context.Context, _ nativeclient.Copy) (nativeclient.HostOutcome, error) {
					if handles.Add(1) > 1 {
						close(rehandled)
						return nativeclient.HostApplied, nil
					}
					callCtx, cancel := context.WithCancel(ctx)
					defer cancel()
					cancelCall <- cancel
					_ = r.host.withUnfollowRecovery(r.mailbox, func() error { return r.s.UnfollowInEachContext(callCtx, originTopic) })
					return outcome, nil
				}
			})
			r.connect(3)
			r.readDone()
			r.frame(r.liveCopyFor(4, 3))
			cancel := testwait.Receive(t, "Handle's unfollow context", cancelCall)
			unfollow := r.requestOf(listenerwire.CatchupVerbUnfollow, 1)
			r.answerTopic(unfollow, listenerwire.CatchupVerbUnfollow, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown})
			tail := r.requestOf(listenerwire.CatchupVerbTail, 2)
			binding := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, t0)
			answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(tail), Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: r.tailRequest(tail), Challenge: binding}}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
			testwait.WithinPolling(t, 3*time.Second, time.Millisecond, "held recovery ReportGap during Handle", func() bool { return len(r.host.calls.all()) >= 2 })
			cancel()
			wantPosition := uint64(4)
			if outcome == nativeclient.HostWait {
				testwait.Until(t, "Handle waiting for retry", func() (bool, bool) {
					v, err := r.s.View(testwait.Context(t))
					if err != nil {
						t.Fatal(err)
					}
					return v.HostWaiting, v.HostWaiting
				})
				r.clock.AwaitArmedAt(t, "Handle retry", t0.Add(sessionPeriods.Retry))
				r.clock.Advance(sessionPeriods.Retry)
			} else {
				r.positionAtLeast(4)
				r.frame(r.liveCopyFor(5, 4))
				wantPosition = 5
			}
			if _, err := r.s.View(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			if handles.Load() != 1 {
				t.Fatal("another Handle ran while its recovery ReportGap was still outstanding")
			}
			close(r.host.reportHold)
			if outcome == nativeclient.HostWait {
				testwait.Receive(t, "Handle redelivered after recovery report returned", rehandled)
			}
			reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
			answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 3, t0), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
			r.answerTopic(r.requestOf(listenerwire.CatchupVerbUnfollow, 2), listenerwire.CatchupVerbUnfollow, nil)
			if outcome == nativeclient.HostApplied {
				read := r.requestOf(listenerwire.CatchupVerbCatchup, 2)
				r.read(read, 5, 5)
				testwait.Receive(t, "next Handle after recovery", rehandled)
			}
			r.positionAtLeast(wantPosition)
		})
	}
}

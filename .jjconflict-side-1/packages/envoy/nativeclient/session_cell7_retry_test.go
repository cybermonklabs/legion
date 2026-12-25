package nativeclient_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell7FailedRecoveryReportRetriesBeforeUnfollow(t *testing.T) {
	t.Parallel()
	handled := make(chan error, 1)
	var mu sync.Mutex
	var reports []string
	records := map[string]bool{}
	r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil, func(r *sessionRig) {
		r.host.handle = func(ctx context.Context, _ nativeclient.Copy) (nativeclient.HostOutcome, error) {
			err := r.host.withUnfollowRecovery(r.mailbox, func() error { return r.s.UnfollowInEachContext(ctx, originTopic) })
			handled <- err
			return nativeclient.HostApplied, err
		}
		r.host.report = func(_ context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
			mu.Lock()
			defer mu.Unlock()
			reports = append(reports, g.RecordKey)
			if records[g.RecordKey] {
				return nativeclient.HostAlreadyApplied, nil
			}
			records[g.RecordKey] = true
			return nativeclient.HostError, errors.New("answer lost after durable record")
		}
	})
	r.connect(3)
	r.readDone()
	r.frame(r.liveCopyFor(4, 3))
	unfollow := r.requestOf(listenerwire.CatchupVerbUnfollow, 1)
	r.answerTopic(unfollow, listenerwire.CatchupVerbUnfollow, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown})
	tail := r.requestOf(listenerwire.CatchupVerbTail, 2)
	binding := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, t0)
	answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(tail), Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: r.tailRequest(tail), Challenge: binding}}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
	testwait.WithinPolling(t, 3*time.Second, time.Millisecond, "first recovery report during Handle", func() bool { mu.Lock(); defer mu.Unlock(); return len(reports) == 1 })
	r.clock.AwaitArmedAt(t, "failed report retry", t0.Add(sessionPeriods.Retry))
	if _, err := r.s.View(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, p := range r.published.all() {
		if p.msg.Subject == verbSubject(t, listenerwire.CatchupVerbRegister, r.ctx) {
			t.Fatal("failed report sent acknowledged registration")
		}
	}
	r.clock.Advance(sessionPeriods.Retry)
	reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
	mu.Lock()
	if len(reports) != 2 || reports[0] != recordKeyOf(t, binding) || reports[1] != reports[0] || len(records) != 1 {
		t.Errorf("reports %v, durable records %v", reports, records)
	}
	mu.Unlock()
	if a := r.registerRequest(reg).Acknowledges; a == nil || *a != binding {
		t.Fatalf("acknowledgment %+v, want original binding", a)
	}
	answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 3, t0), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	r.answerTopic(r.requestOf(listenerwire.CatchupVerbUnfollow, 2), listenerwire.CatchupVerbUnfollow, nil)
	if err := testwait.Receive(t, "recovered unfollow", handled); err != nil {
		t.Fatal(err)
	}
	r.positionAtLeast(4)
}

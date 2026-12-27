//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAHeldVisibilityWorkerDoesNotForgetANewerWait(t *testing.T) {
	var holding atomic.Bool
	follower, resumeFollower := make(chan struct{}), make(chan struct{})
	v := newVisibilityWaitCaseWith(t, "own_project", 1, false, catchup.Hooks{PassReading: func(ctx context.Context) {
		if !holding.Load() {
			return
		}
		select {
		case follower <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-resumeFollower:
		case <-ctx.Done():
		}
	}})
	other := v.r.clientOf(1, "ses_wait_second", v.r.publicContext("ses_wait_second", closingListed))
	v.waits(v.n)
	holding.Store(true)
	testwait.Receive(t, "the pass follower before its next read", follower)
	oldHeld, nextHeld := make(chan struct{}), make(chan struct{})
	resumeOld, resumeNext := make(chan struct{}), make(chan struct{})
	releaseOld := sync.OnceFunc(func() { close(resumeOld) })
	releaseNext := sync.OnceFunc(func() { close(resumeNext) })
	t.Cleanup(func() {
		holding.Store(false)
		close(resumeFollower)
		releaseOld()
		releaseNext()
	})
	var firstSeen, holdNext atomic.Bool
	t.Cleanup(catchup.AnswerStoreReadsForTest(v.replicas[0].service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == bus.Stream && read.Subject == bus.NotificationTopicPrefix+">" && read.Seq == 0 {
			if !firstSeen.Swap(true) {
				close(oldHeld)
				<-resumeOld
			} else if holdNext.CompareAndSwap(true, false) {
				close(nextHeld)
				<-resumeNext
			}
		}
		return leader()
	}))
	resumeFollower <- struct{}{}
	testwait.Receive(t, "the follower after queueing the old view", follower)
	testwait.Receive(t, "the old view's worker before reading newest stored traffic", oldHeld)

	v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: other.sid, ContextID: other.ctx, OriginSubject: contracts.AgentSubject(waitZ, other.sid)})
	v.r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		{Project: waitW, Outcome: listenerwire.CatchupPassFailed},
		{Project: waitZ, Outcome: listenerwire.CatchupPassFailed},
	}})
	v.waits(other)
	v.step(30 * time.Second)
	v.waits(other)
	requireWaitGauge(t, v.replicas[0], "own", "no_line", 30)

	resumeFollower <- struct{}{}
	testwait.Receive(t, "the follower after queueing the newer view", follower)
	holdNext.Store(true)
	releaseOld()
	testwait.Receive(t, "the next scan after the old worker finished", nextHeld)
	requireWaitGauge(t, v.replicas[0], "own", "no_line", 30)
	releaseNext()
}

func TestMailboxLeaderStatusReadsUpdateLossWithoutACapture(t *testing.T) {
	r := newRig(t, rigConfig{daemonTokens: []string{infraToken}})
	var lost atomic.Uint64
	var refused atomic.Bool
	lost.Store(7)
	p := r.start("mailbox-observations", 0, replicaConfig{hooks: catchup.Hooks{StreamStatus: func(_ context.Context, stream string, status bus.StreamStatus) (bus.StreamStatus, error) {
		if stream == native.MailboxStream {
			status.LostMessages = lost.Load()
			if refused.Load() {
				return status, errors.New("mailbox status read refused")
			}
		}
		return status, nil
	}}})
	requireLost := func(want float64) {
		t.Helper()
		text := metricsText(t, p.service)
		got, present := metricSample(text, `envoy_catchup_stream_lost_messages{stream="ENVOY_MAILBOXES"}`)
		if !present || got != want {
			t.Fatalf("mailbox lost-message sample = %g, present=%t, want %g:\n%s", got, present, want, text)
		}
	}
	requireLost(7)
	r.cover(p)
	conn := r.cluster.Connect(t, 2, r.cluster.Daemon(t, infraToken))
	read := func() listenerwire.CatchupDaemonReadAnswer {
		p.slotRun.Step(t, time.Second)
		zero := uint64(0)
		out := requestAsync[listenerwire.CatchupDaemonReadAnswer](t, conn, must(native.DaemonReadSubject(infraToken)), encode(t, listenerwire.CatchupDaemonReadRequest{
			RequestID: newRequestID(), SessionID: rigSession, ContextID: newContext(),
			StreamID: r.writer.MailboxIdentity(), AfterSeq: &zero, Max: 1,
		}))
		result := testwait.Receive(t, "the daemon's mailbox stored-read answer", out)
		if result.err != nil {
			t.Fatal(result.err)
		}
		return result.answer
	}
	lost.Store(11)
	if answer := read(); answer.Result == nil || answer.Refusal != nil {
		t.Fatalf("a healthy daemon mailbox read answered %+v, want a page", answer)
	}
	requireLost(11)
	lost.Store(99)
	refused.Store(true)
	answer := read()
	readRefused(t, "the daemon's refused mailbox status read", answer.Refusal, unavailableRead())
	requireLost(11)
}

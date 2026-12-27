package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func (r servingRun) case12(t *testing.T) {
	at := servingContext(t, "ses_case_12", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.bind(t, at)
	js := f.rig.operatorJetStream(t)
	stream, err := js.Stream(testnats.Context(t), catchuptest.ContextRecordsStream)
	require.NoError(t, err)
	info := stream.CachedInfo()
	config := info.Config
	config.MaxBytes = int64(info.State.Bytes)
	_, err = js.UpdateStream(testnats.Context(t), config)
	require.NoError(t, err)
	f.rig.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream)

	r.series.sample(t, "12", f)
	f.requireUnavailable(t, "the DELETE at a full context store", at.SessionID, "unavailable")
	f.requirePending(t, at.SessionID)
	f.ageAttempts(t)
	f.sweep(t)
	f.requirePending(t, at.SessionID)
	require.True(t, f.rig.holds(t, at, f.topics()[0]))
	f.requireCounts(t, 0, 1)
	change := f.rig.recorder.requireOneChange(t, at.SessionID)
	require.True(t, slices.ContainsFunc(f.rig.recorder.returned(), func(answer recordedAnswer) bool {
		if answer.change != change || answer.noResponders {
			return false
		}
		decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowAnswer](answer.body)
		return err == nil && decoded.Refusal != nil && decoded.Refusal.Code == listenerwire.CatchupRefusalUnavailable
	}), "catch-up did not answer unavailable at the full store: %+v", f.rig.recorder.returned())
}

func (r servingRun) case13(t *testing.T) {
	at := servingContext(t, "ses_case_13", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.bind(t, at)
	r.series.sample(t, "13", f)
	f.rig.signalCatchup(t, syscall.SIGSTOP)
	t.Cleanup(func() { _ = f.rig.catchup.Cmd.Process.Signal(syscall.SIGCONT) })
	f.requireUnavailable(t, "the DELETE while catch-up never answers", at.SessionID, "timeout")
	f.requirePending(t, at.SessionID)
	f.ageAttempts(t)
	f.sweep(t)
	f.requirePending(t, at.SessionID)
	require.True(t, f.rig.holds(t, at, f.topics()[0]))
	f.requireCounts(t, 0, 1)
	require.Len(t, f.rig.recorder.sentFor(at.SessionID), 2)
	require.Empty(t, f.rig.recorder.returned())
}

func (r servingRun) case15(t *testing.T) {
	at := servingContext(t, "ses_case_15", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.bind(t, at)
	f.rig.stopCatchup(t)
	f.requireUnavailable(t, "the DELETE with catch-up stopped", at.SessionID, "no_responders")
	require.Equal(t, 1, f.count(t, "subscription.remove_legacy_done"))
	require.Empty(t, f.rig.legacyTopics(t, at.SessionID))

	followed := append(slices.Clone(f.topics()), "notifications.dispatch.issue.KEEP-1.>")
	f.rig.heartbeat(t, at.SessionID, followed...)
	require.Subset(t, f.rig.legacyTopics(t, at.SessionID), f.topics())
	for range 2 {
		f.sweep(t)
		require.Subset(t, f.rig.legacyTopics(t, at.SessionID), f.topics())
	}
	f.rig.startCatchup(t)
	f.sweep(t)
	removed := f.requireRemoved(t, at.SessionID, 1)
	require.Subset(t, f.rig.legacyTopics(t, at.SessionID), f.topics())
	require.NotEmpty(t, removed.Topics)

	f.rig.lapse(t, at.SessionID, removed.Topics...)
	kept := slices.DeleteFunc(slices.Clone(followed), func(topic string) bool { return slices.Contains(removed.Topics, topic) })
	f.rig.heartbeat(t, at.SessionID, kept...)
	for _, topic := range f.topics() {
		require.NotContains(t, f.rig.legacyTopics(t, at.SessionID), topic)
	}
	f.rig.heartbeat(t, at.SessionID, kept...)
	for _, topic := range f.topics() {
		require.NotContains(t, f.rig.legacyTopics(t, at.SessionID), topic)
	}
}

func (r servingRun) case23(t *testing.T) {
	t.Run("row_1", func(t *testing.T) {
		r.beside(t)
		at := servingContext(t, "ses_case_23_1", "TEST")
		f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
		f.bind(t, at)
		f.rig.signalCatchup(t, syscall.SIGSTOP)
		t.Cleanup(func() { _ = f.rig.catchup.Cmd.Process.Signal(syscall.SIGCONT) })
		resumed := make(chan struct{})
		var once sync.Once
		f.rig.recorder.hooking(func(recordedRequest) {
			once.Do(func() {
				time.AfterFunc(3*time.Second, func() {
					_ = f.rig.catchup.Cmd.Process.Signal(syscall.SIGCONT)
					close(resumed)
				})
			})
		})
		started := time.Now()
		f.requireUnavailable(t, "the DELETE while catch-up answers after 3 s", at.SessionID, "timeout")
		require.Less(t, time.Since(started), 2*time.Second)
		f.requirePending(t, at.SessionID)

		testwait.Receive(t, "catch-up to resume 3 s after the DELETE's request", resumed)
		f.sweep(t)
		require.False(t, f.rig.holds(t, at, f.topics()[0]))
		f.requireRemoved(t, at.SessionID, 1)
		f.rig.recorder.requireOneChange(t, at.SessionID)
	})
	t.Run("row_2", func(t *testing.T) {
		r.beside(t)
		at := servingContext(t, "ses_case_23_2", "TEST")
		f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
		f.bind(t, at)
		t.Cleanup(func() { _ = f.rig.catchup.Cmd.Process.Signal(syscall.SIGCONT) })
		resumed := make(chan struct{}, 4)
		f.rig.recorder.hooking(func(recordedRequest) {
			_ = f.rig.catchup.Cmd.Process.Signal(syscall.SIGSTOP)
			time.AfterFunc(1500*time.Millisecond, func() {
				_ = f.rig.catchup.Cmd.Process.Signal(syscall.SIGCONT)
				resumed <- struct{}{}
			})
		})
		started := time.Now()
		f.requireUnavailable(t, "the DELETE whose catch-up answers in 1.5 s", at.SessionID, "timeout")
		require.Less(t, time.Since(started), 2*time.Second)
		f.requirePending(t, at.SessionID)
		testwait.Receive(t, "catch-up to resume after the DELETE's pause", resumed)

		f.sweep(t)
		testwait.Receive(t, "catch-up to resume after the sweep's pause", resumed)
		f.requireRemoved(t, at.SessionID, 1)
		require.False(t, f.rig.holds(t, at, f.topics()[0]))
		f.rig.recorder.requireOneChange(t, at.SessionID)
	})
}

func (f *servingFrame) sweepOwingADelivery(t *testing.T) time.Duration {
	t.Helper()
	owed := sweepRig{t: t, database: f.database}.strandMentions(f.key, 1, "10 minutes", false)[0]
	started := time.Now()
	maintenancePass(t.Context(), f.database.Pool, f.served.settleOwedDeliveries, f.served.resumePendingRemovals)
	took := time.Since(started)
	var state, cause string
	require.NoError(t, f.database.Pool.QueryRow(t.Context(), `
		select state, coalesce(error, '') from comment_deliveries where comment_id = $1::uuid`, owed).Scan(&state, &cause))
	require.Equal(t, "failed", state, "the owed delivery after the pass")
	require.Equal(t, undeliverableMentionGone, cause)
	return took
}

func servingContexts(t *testing.T, prefix string, count int) []testnats.SessionContext {
	t.Helper()
	list := make([]testnats.SessionContext, count)
	for i := range list {
		list[i] = servingContext(t, fmt.Sprintf("%s_%02d", prefix, i), "TEST")
	}
	return list
}

func completeAllButTheStuckRemoval(t *testing.T, prefix string, count int) {
	t.Helper()
	list := servingContexts(t, prefix, count)
	f := newServingFrame(t, servingOptions{build: nativeCatchup, noListener: true, sessions: list})
	records := make([]pendingRemoval, len(list))
	for i, at := range list {
		f.rig.register(t, at, []string{"TEST"}, f.topics()[0])
		records[i] = f.seedRequest(t, at.SessionID, aliceActor, true)
	}
	stuck := records[0].change()
	f.rig.recorder.ruling(func(req recordedRequest) answerRule {
		return answerRule{drop: req.removal.Change == stuck}
	})
	f.sweep(t)
	f.requirePending(t, list[0].SessionID)
	f.ageAttempts(t)
	f.sweep(t)
	for _, at := range list[1:] {
		require.False(t, f.rig.holds(t, at, f.topics()[0]))
		f.requireRemoved(t, at.SessionID, 1)
	}
	f.requirePending(t, list[0].SessionID)
	f.requireCounts(t, 0, 1)
	require.Zero(t, f.rig.follows.asked())
}

func (r servingRun) case28(t *testing.T) {
	t.Run("row_1", func(t *testing.T) {
		r.beside(t)
		list := servingContexts(t, "ses_case_28_1", 10)
		f := newServingFrame(t, servingOptions{build: nativeCatchup, noListener: true, sessions: list})
		for _, at := range list {
			f.rig.register(t, at, []string{"TEST"}, f.topics()[0])
			f.seedRequest(t, at.SessionID, aliceActor, true)
		}
		f.rig.signalCatchup(t, syscall.SIGSTOP)
		t.Cleanup(func() { _ = f.rig.catchup.Cmd.Process.Signal(syscall.SIGCONT) })
		require.Less(t, f.sweepOwingADelivery(t), MaintenanceSweepInterval)
		require.Len(t, f.rig.recorder.sent(), 1)
		for _, at := range list {
			f.requirePending(t, at.SessionID)
		}
		require.Zero(t, f.rig.follows.asked())
	})
	t.Run("row_2", func(t *testing.T) {
		r.beside(t)
		completeAllButTheStuckRemoval(t, "ses_case_28_2", 10)
	})
	t.Run("row_3", func(t *testing.T) {
		r.beside(t)
		list := servingContexts(t, "ses_case_28_3", 10)
		f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: list})
		for _, at := range list {
			f.rig.register(t, at, []string{"TEST"}, f.topics()[0])
			f.rig.heartbeat(t, at.SessionID, f.topics()...)
			f.seedRequest(t, at.SessionID, aliceActor, false)
		}
		f.rig.follows.answering(func(ctx context.Context) int {
			select {
			case <-time.After(1900 * time.Millisecond):
				return 0
			case <-ctx.Done():
				return http.StatusServiceUnavailable
			}
		})
		f.rig.recorder.ruling(func(req recordedRequest) answerRule {
			switch {
			case req.subject == f.rig.unfollow:
				return answerRule{hold: 9900 * time.Millisecond}
			case strings.HasPrefix(req.subject, "$JS.API.STREAM.INFO.") && len(req.body) > 0:
				return answerRule{hold: 900 * time.Millisecond}
			default:
				return answerRule{}
			}
		})
		elapsed := f.sweepOwingADelivery(t)
		require.Less(t, elapsed, 34*time.Second)
		require.Greater(t, elapsed, 24*time.Second)
		require.Len(t, f.rig.recorder.sent(), 2)
		completed, pending := 0, 0
		for _, at := range list {
			if len(f.removed(t, at.SessionID)) == 1 {
				completed++
				require.False(t, f.rig.holds(t, at, f.topics()[0]))
			} else {
				pending++
				f.requirePending(t, at.SessionID)
			}
		}
		require.Equal(t, 2, completed)
		require.Equal(t, 8, pending)
	})
	t.Run("row_3_legacy_timeout", func(t *testing.T) {
		r.beside(t)
		f := newServingFrame(t, servingOptions{build: noCatchup})
		for i := range 10 {
			session := fmt.Sprintf("ses_case_28_l_%02d", i)
			f.rig.heartbeat(t, session, f.topics()...)
			f.seedRequest(t, session, aliceActor, false)
		}
		f.rig.follows.answering(func(ctx context.Context) int {
			<-ctx.Done()
			return http.StatusServiceUnavailable
		})
		require.Less(t, f.sweepOwingADelivery(t), 10*time.Second)
		require.Equal(t, 1, f.rig.follows.asked())
		require.Empty(t, f.rig.recorder.sent())
		for i := range 10 {
			f.requirePending(t, fmt.Sprintf("ses_case_28_l_%02d", i))
		}
	})
	t.Run("row_3_transfer_timeout", func(t *testing.T) {
		r.beside(t)
		f := newServingFrame(t, servingOptions{build: noCatchup})
		for i := range 10 {
			session := fmt.Sprintf("ses_case_28_t_%02d", i)
			f.rig.heartbeat(t, session, f.topics()...)
			f.seedRequest(t, session, aliceActor, false)
		}
		var reads atomic.Int64
		f.rig.recorder.ruling(func(req recordedRequest) answerRule {
			if strings.HasPrefix(req.subject, "$JS.API.STREAM.INFO.") && len(req.body) > 0 {
				reads.Add(1)
				return answerRule{drop: true}
			}
			return answerRule{}
		})
		require.Less(t, f.sweepOwingADelivery(t), 10*time.Second)
		require.Equal(t, int64(1), reads.Load(), "the pass must reach the first transfer read and stop at its timeout")
		require.Zero(t, f.rig.follows.asked())
		require.Empty(t, f.rig.recorder.sent())
		for i := range 10 {
			f.requirePending(t, fmt.Sprintf("ses_case_28_t_%02d", i))
		}
	})
}

func (r servingRun) case29(t *testing.T) {
	completeAllButTheStuckRemoval(t, "ses_case_29", 6)
}

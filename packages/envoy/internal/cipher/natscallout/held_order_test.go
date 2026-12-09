package natscallout

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// A decision never mixes two refreshes: it reads the member kind, the refusal of the broker's
// token and its projects' answers under one lock. Two states alternate, each written by one whole
// refresh, and neither admits PUB's daemon; only a torn read does. In the project row, the first
// state has Dispatch answer OTHER and say PUB's person cannot see PUB (no refusal, PUB not
// visible), and the second has Dispatch refuse the broker's token on OTHER and say PUB is visible
// (a refusal, PUB visible): the refusal from the first and PUB's answer from the second admit it.
// In the member-kind row, the first state answers PUB's person a limited member with no refusal,
// and the second a full member beside a refusal on OTHER: the second's member kind and the first's
// absent refusal admit it. Each row runs until the refresher has made 5,000 refreshes and the
// decisions number 2,000,000, however long that takes; a deadline of five minutes fails only a stuck
// run. The control reads the member kind, the refusal and the answers under separate locks: PUB's
// daemon is admitted many times, and the test fails naming how many.
func TestADecisionNeverMixesTwoRefreshes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// visible is whether PUB's person sees PUB, and kind their member kind, in each state.
		visible func(second bool) bool
		kind    func(second bool) string
	}{
		{"PUB's answer", func(second bool) bool { return second }, func(bool) string { return projectaccess.MemberFull }},
		{"the person's member kind", func(bool) bool { return true }, func(second bool) string {
			if second {
				return projectaccess.MemberFull
			}
			return projectaccess.MemberRestricted
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			services := []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(pubDaemonAccount)}, {Kind: config.NATSDaemon, Account: inCluster(otherDaemonAccount)}}
			var second atomic.Bool
			access := func(_ context.Context, project, _ string) (projectaccess.Answer, error) {
				switch {
				case second.Load() && project == "OTHER":
					return projectaccess.Answer{}, dispatchread.ErrBrokerRefused
				case project == "PUB":
					return projectaccess.Answer{Project: project, Visible: row.visible(second.Load())}, nil
				default:
					return projectaccess.Answer{Project: project, Visible: true}, nil
				}
			}
			memberKind := func(context.Context, string) (string, time.Time, error) {
				return row.kind(second.Load()), time.Time{}, nil
			}
			deps := refreshedDeps(t, Deps{Exchange: exchangeOf(map[string][]string{pubDaemonAccount: {"PUB"}, otherDaemonAccount: {"OTHER"}}), Access: access, MemberKind: memberKind}, services)

			stop, done := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() {
				close(stop)
				<-done
			})
			var refreshes atomic.Int64
			go func() {
				defer close(done)
				for flip := true; ; flip = !flip {
					select {
					case <-stop:
						return
					default:
					}
					second.Store(flip)
					deps.held.refresh(context.Background())
					refreshes.Add(1)
				}
			}()
			const wantRefreshes, wantDecisions, stuck = 5000, 2000000, 5 * time.Minute
			admitted, decisions := 0, 0
			for start := time.Now(); refreshes.Load() < wantRefreshes || decisions < wantDecisions; decisions++ {
				if _, err := scopeGrant(deps, services[0], natsgrant.Daemon(), ""); err == nil {
					admitted++
				}
				if decisions%4096 == 0 && time.Since(start) > stuck {
					t.Fatalf("stuck: %d decisions and %d refreshes after %s", decisions, refreshes.Load(), stuck)
				}
			}
			t.Logf("%d decisions over %d refreshes, %d admitted", decisions, refreshes.Load(), admitted)
			require.Zero(t, admitted, "PUB's daemon was admitted %d times on answers from two different refreshes", admitted)
		})
	}
}

// run makes one refresh at a time, even when a refresh outlasts accessRefresh many times over, so
// refresh, which is not safe beside itself, never runs beside itself. Each ask here, a project's or
// a member kind's, takes 20 ms and the service asks again every millisecond. The control starts each
// refresh on a goroutine of its own: many ask about PUB, and many ask the member kind, at once, and
// the test fails naming how many.
func TestRunNeverOverlapsTwoRefreshes(t *testing.T) {
	// Not parallel: withAccessRefresh changes accessRefresh, a package variable the service reads.
	withAccessRefresh(t, time.Millisecond)
	// asking counts one question's asks in flight, the most at once, and every ask.
	type asking struct{ inflight, most, calls atomic.Int32 }
	ask := func(ctx context.Context, a *asking) {
		n := a.inflight.Add(1)
		for m := a.most.Load(); n > m && !a.most.CompareAndSwap(m, n); m = a.most.Load() {
		}
		a.calls.Add(1)
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
		}
		a.inflight.Add(-1)
	}
	var project, kind asking
	access := func(ctx context.Context, name, _ string) (projectaccess.Answer, error) {
		ask(ctx, &project)
		return projectaccess.Answer{Project: name, Visible: true}, nil
	}
	memberKind := func(ctx context.Context, _ string) (string, time.Time, error) {
		ask(ctx, &kind)
		return projectaccess.MemberFull, time.Time{}, nil
	}
	services := []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(pubDaemonAccount)}}
	h := newHeldAccess(Deps{Exchange: exchangeOf(map[string][]string{pubDaemonAccount: {"PUB"}}), Access: access, MemberKind: memberKind}, services)
	require.NotNil(t, h)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); h.run(ctx) }()
	testwait.Eventually(t, "ten asks about PUB and ten of its person's member kind", func() bool {
		select {
		case <-done:
			t.Fatal("run returned before the context ended")
		default:
		}
		return project.calls.Load() >= 10 && kind.calls.Load() >= 10
	})
	cancel()
	<-done
	t.Logf("%d asks about PUB, at most %d at once; %d member-kind asks, at most %d at once", project.calls.Load(), project.most.Load(), kind.calls.Load(), kind.most.Load())
	require.EqualValues(t, 1, project.most.Load(), "%d refreshes asked about PUB at once", project.most.Load())
	require.EqualValues(t, 1, kind.most.Load(), "%d refreshes asked the member kind at once", kind.most.Load())
}

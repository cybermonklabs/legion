package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type privacyStateReader func(context.Context, string) (dispatch.Privacy, error)

func (f privacyStateReader) ProjectPrivacy(ctx context.Context, project string) (dispatch.Privacy, error) {
	return f(ctx, project)
}

func TestAPublicBootProbeDefersWhenTheStateStopsBeingPublic(t *testing.T) {
	t.Parallel()
	var closing atomic.Bool
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	gate := privacy.New("ACME", privacyStateReader(func(context.Context, string) (dispatch.Privacy, error) {
		if closing.Load() {
			return dispatch.Privacy{Project: "ACME", State: dispatch.PrivacyClosing, ClosingSince: &since}, nil
		}
		return dispatch.Privacy{Project: "ACME", State: dispatch.PrivacyPublic}, nil
	}), privacy.Options{})
	entered := make(chan struct{})
	type result struct {
		deferred bool
		err      error
	}
	done := make(chan result, 1)
	go func() {
		_, deferred, err := publicPrivacyProbe(t.Context(), gate, func(ctx context.Context) (bootprobe.ImageReport, error) {
			close(entered)
			<-ctx.Done()
			return bootprobe.ImageReport{}, ctx.Err()
		})
		done <- result{deferred, err}
	}()
	testwait.Receive(t, "the synchronous public image probe", entered)
	closing.Store(true)
	gate.Refresh(t.Context())
	got := testwait.Receive(t, "the cancelled public image probe to defer", done)
	if !got.deferred || got.err != nil {
		t.Fatalf("probe outcome = %+v, want a deferred probe, not a refused boot", got)
	}
}

func TestADeferredProbeRetriesFromThirtySecondsToTenMinutesAndHoldsLaunches(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	gate := privacy.New("ACME", privacyStateReader(func(context.Context, string) (dispatch.Privacy, error) {
		return dispatch.Privacy{Project: "ACME", State: dispatch.PrivacyPrivate}, nil
	}), privacy.Options{Clock: clock, PrivateLoginConfigured: true})
	gate.SetProbePending(true)
	s := &supervision{runtime: fake.NewRuntime(), log: quietLogger()}
	var attempts atomic.Int64
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		done <- s.deferredPrivacyProbe(ctx, gate, clock, func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
			if attempts.Add(1) <= 8 {
				return bootprobe.ImageReport{}, errors.New("image refused")
			}
			return bootprobe.ImageReport{ModelFallback: "on"}, nil
		}, false)
	}()
	for i, delay := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute, 10 * time.Minute} {
		testwait.Eventually(t, "the deferred probe attempt", func() bool { return attempts.Load() == int64(i+1) })
		armed := clock.AwaitArmed(t, "the failed probe retry", 1)
		if want := clock.Now().Add(delay); !armed[0].Equal(want) {
			t.Fatalf("probe retry %d armed %s, want %s", i, armed[0], want)
		}
		if s.deployment().Probed || gate.LaunchHold(t.Context()) != privacy.ProbePending {
			t.Fatal("a failed deferred probe released a launch or reported probed")
		}
		clock.Advance(delay)
	}
	if err := testwait.Receive(t, "the passing deferred probe", done); err != nil {
		t.Fatal(err)
	}
	if !s.deployment().Probed || gate.LaunchHold(t.Context()) != "" {
		t.Fatal("the passing probe did not release launches and report probed")
	}
}

func TestADeferredPrivateProbeWaitsForTheConfiguredLogin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		state := dispatch.PrivacyPrivate
		gate := privacy.New("ACME", privacyStateReader(func(context.Context, string) (dispatch.Privacy, error) {
			return dispatch.Privacy{Project: "ACME", State: state}, nil
		}), privacy.Options{})
		gate.Refresh(t.Context())
		gate.SetProbePending(true)
		s := &supervision{runtime: fake.NewRuntime(), log: quietLogger()}
		var attempts atomic.Int64
		done := make(chan error, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			done <- s.deferredPrivacyProbe(ctx, gate, nil, func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
				attempts.Add(1)
				return bootprobe.ImageReport{}, nil
			}, false)
		}()
		synctest.Wait()
		if attempts.Load() != 0 || s.deployment().Probed || gate.LaunchHold(t.Context()) != privacy.PrivateLoginUnconfigured {
			t.Fatal("an unconfigured private login released the probe or a launch")
		}
		state = dispatch.PrivacyPublic
		gate.Refresh(t.Context())
		synctest.Wait()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if attempts.Load() != 1 || !s.deployment().Probed || gate.LaunchHold(t.Context()) != "" {
			t.Fatal("a ready public login did not release the deferred probe and launches")
		}
	})
}

func TestAPublicProbeCannotFinishOnAStalePrivacyRead(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	gate := privacy.New("ACME", privacyStateReader(func(context.Context, string) (dispatch.Privacy, error) {
		return dispatch.Privacy{Project: "ACME", State: dispatch.PrivacyPublic}, nil
	}), privacy.Options{Clock: clock})
	_, deferred, err := publicPrivacyProbe(t.Context(), gate, func(context.Context) (bootprobe.ImageReport, error) {
		clock.Advance(privacy.FreshFor + time.Second)
		return bootprobe.ImageReport{}, errors.New("a stale probe refusal")
	})
	if !deferred || err != nil {
		t.Fatalf("stale completion = deferred %v, error %v; want held, not fatal", deferred, err)
	}
}

package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestUnfinishedBootRepairRetriesWithCappedExponentialBackoff(t *testing.T) {
	t.Parallel()
	t.Run("the server's own first wait", func(t *testing.T) {
		t.Parallel()
		requireBootRepairWaits(t, bootRepairRetry, time.Minute)
	})
	t.Run("a first wait that its caller sets", func(t *testing.T) {
		t.Parallel()
		requireBootRepairWaits(t, 5*time.Second, 5*time.Second)
	})
}

func requireBootRepairWaits(t *testing.T, retry, first time.Duration) {
	t.Helper()
	clk := clocktest.New(time.Time{})
	ctx, cancel := context.WithCancel(t.Context())
	attempted := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runBootRepairs(ctx, clk, retry, func(job bootRepairJob) bootRepairOutcome {
			if job.name != "retire-plain-refresh-tokens" {
				return bootRepairOutcome{finished: true}
			}
			select {
			case attempted <- struct{}{}:
			case <-ctx.Done():
			}
			return bootRepairOutcome{}
		})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "boot repairs to stop", done)
	})

	testwait.Receive(t, "the first failed repair attempt", attempted)
	jittered := false
	for i, multiplier := range []time.Duration{1, 2, 4, 8, 16, 32, 64, 64, 64} {
		deadline := clk.AwaitArmed(t, "the next boot repair retry", 1)[0]
		base := multiplier * first
		got := deadline.Sub(clk.Now())
		if got < base || got > base+base/10 {
			t.Fatalf("retry %d wait = %v, want between %v and %v", i+1, got, base, base+base/10)
		}
		jittered = jittered || got > base
		clk.Set(deadline)
		testwait.Receive(t, "the next failed repair attempt", attempted)
	}
	if !jittered {
		t.Error("no wait between two repair attempts has a random part")
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestTheDeliverySeedTriesAHeldEventAgainUpToItsBound(t *testing.T) {
	held := func(id int64, n int) []error {
		answers := make([]error, n)
		for i := range answers {
			answers[i] = &store.DeliverySeedBusyError{EventID: id}
		}
		return answers
	}
	refused := errors.New("the database refused the page")
	for _, row := range []struct {
		name       string
		answers    []error
		failure    string
		progressed bool
	}{
		{name: "an event freed at the last try", answers: held(7, deliverySeedBusyTries-1), progressed: true},
		{name: "two events held one after the other", answers: append(held(7, deliverySeedBusyTries-1), held(9, deliverySeedBusyTries-1)...), progressed: true},
		{name: "an event held past the bound", answers: held(7, deliverySeedBusyTries), failure: "another transaction holds event 7"},
		{name: "an event held past the bound after another one was freed", answers: append(held(7, 1), held(9, deliverySeedBusyTries)...), failure: "another transaction holds event 9", progressed: true},
		{name: "a failure after a held event", answers: append(held(7, 1), refused), failure: "the database refused the page"},
		{name: "a failure after a copied page", answers: []error{nil, refused}, failure: "the database refused the page", progressed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			clk := clocktest.New(time.Time{})
			clk.MoveAtEachArm(t)
			pages := 0
			outcome := runDeliverySeed(t.Context(), clk, func(context.Context) (bool, error) {
				pages++
				if pages > len(row.answers) {
					return true, nil
				}
				return false, row.answers[pages-1]
			})
			wantPages, wantLines := len(row.answers)+1, 0
			if row.failure != "" {
				wantPages, wantLines = len(row.answers), 1
			}
			lines := logged.Lines("dispatch: seed event delivery state")
			want := bootRepairOutcome{finished: row.failure == "", progressed: row.progressed}
			if outcome != want || pages != wantPages || strings.Count(lines, "\n") != wantLines || !strings.Contains(lines, row.failure) {
				t.Fatalf("%+v after %d pages with log %q, want %+v after %d pages and %d lines with %q", outcome, pages, lines, want, wantPages, wantLines, row.failure)
			}
		})
	}
}

func TestASeedPassThatCopiesAPageIsFollowedByTheFirstWait(t *testing.T) {
	t.Parallel()
	refused := errors.New("the database refused the page")
	atTheBound := context.DeadlineExceeded
	passes := []struct {
		pages      []error
		progressed bool
		wait       time.Duration
	}{
		{pages: []error{refused}, wait: 1},
		{pages: []error{refused}, wait: 2},
		{pages: []error{nil, nil, atTheBound}, progressed: true, wait: 1},
		{pages: []error{refused}, wait: 2},
		{pages: []error{atTheBound}, wait: 4},
		{pages: []error{nil, refused}, progressed: true, wait: 1},
	}
	scripts := make(chan []error, len(passes))
	for _, pass := range passes {
		scripts <- pass.pages
	}
	const retry = time.Millisecond
	clk, pauses := clocktest.New(time.Time{}), clocktest.New(time.Time{})
	pauses.MoveAtEachArm(t)
	ctx, cancel := context.WithCancel(t.Context())
	passed := make(chan bootRepairOutcome)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runBootRepairs(ctx, clk, retry, func(job bootRepairJob) bootRepairOutcome {
			if job.name != "seed-event-delivery-state" {
				return bootRepairOutcome{finished: true}
			}
			var pages []error
			select {
			case pages = <-scripts:
			case <-ctx.Done():
				return bootRepairOutcome{}
			}
			job.run = func(ctx context.Context, _ *bootRepairDeps) bootRepairOutcome {
				return runDeliverySeed(ctx, pauses, func(context.Context) (bool, error) {
					err := pages[0]
					pages = pages[1:]
					if errors.Is(err, atTheBound) {
						clk.Advance(bootRepairPassTimeout)
					}
					return false, err
				})
			}
			outcome := runBootRepairPass(ctx, clk, job, nil)
			select {
			case passed <- outcome:
			case <-ctx.Done():
			}
			return outcome
		})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "boot repairs to stop", done)
	})

	for i, pass := range passes {
		if got, want := testwait.Receive(t, "the seed's next pass", passed), (bootRepairOutcome{progressed: pass.progressed}); got != want {
			t.Fatalf("pass %d = %+v, want %+v", i+1, got, want)
		}
		deadline := clk.AwaitArmed(t, "the wait after the seed's pass", 1)[0]
		base := pass.wait * retry
		if got := deadline.Sub(clk.Now()); got < base || got > base+base/10 {
			t.Fatalf("wait after pass %d = %v, want between %v and %v", i+1, got, base, base+base/10)
		}
		clk.Set(deadline)
	}
}

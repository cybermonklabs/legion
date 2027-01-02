package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

// rosterUnreadable is the error cipherd's token source gives, for the token and for the rate read,
// when GitHub reports that the installation cannot read the repository.
var rosterUnreadable = fmt.Errorf("%w: %w", ordinarygrade.ErrForwardUnknown, secrets.ErrRepositoryUnreadable)

// At the start of a rate window the roster reads GitHub's rate limit through the first selected
// admission's repository, and through the next repository only when GitHub reports that the
// installation cannot read that one. So one repository that the App can no longer read does not
// stop the grades of the others: on each of three rosters over six admissions in two repositories,
// the readable repository's rows get their tickets and their tip reads, and only the first roster
// reads the rate. A failure that does not depend on the repository, such as a refused App key, is
// not asked again through the next repository: each roster makes one rate read, through the first,
// and its rows carry no ticket.
func TestOrdinaryGradeRosterReadsTheRateThroughTheNextRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// gone is the repository whose token and rate read fail because GitHub reports that the
		// installation cannot read it, or 0 for none.
		gone int64
		// failed, when set, is the failure of every rate read of a repository not gone.
		failed    error
		ticketed  int
		reads     int
		rateReads map[int64]int
	}{
		{name: "every repository readable", ticketed: 6, reads: 6, rateReads: map[int64]int{42: 1}},
		{name: "repository 42 no longer readable", gone: 42, ticketed: 3, reads: 3, rateReads: map[int64]int{42: 1, 43: 1}},
		{name: "a failure of no one repository", failed: fmt.Errorf("the App key was refused: %w", ordinarygrade.ErrForwardUnknown),
			ticketed: 0, reads: 0, rateReads: map[int64]int{42: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			rateReads := map[int64]int{}
			f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
				sources.RepositoryToken = func(_ context.Context, _, repositoryID int64) (string, string, error) {
					if repositoryID == tc.gone {
						return "", "", rosterUnreadable
					}
					return transportToken, rosterRepository(repositoryID), nil
				}
				sources.ReadRate = func(_ context.Context, installationID, repositoryID int64) (store.OrdinaryGradeRateReading, error) {
					mu.Lock()
					rateReads[repositoryID]++
					mu.Unlock()
					if repositoryID == tc.gone {
						return store.OrdinaryGradeRateReading{}, rosterUnreadable
					}
					if tc.failed != nil {
						return store.OrdinaryGradeRateReading{}, tc.failed
					}
					now := time.Now().UTC().Add(-time.Second)
					return store.OrdinaryGradeRateReading{InstallationID: installationID, Remaining: 9000, ObservedAt: now,
						ResetAt: now.Add(30 * time.Minute).Truncate(time.Second)}, nil
				}
			})
			f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), 6)
			for roster := 1; roster <= 3; roster++ {
				before := len(f.callsSince(0))
				out := f.do(t, http.MethodGet, rosterInstalls, nil)
				var answer OrdinaryGradeRoster
				if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &answer) != nil {
					t.Fatalf("roster %d = %d %s; want 200", roster, out.Code, out.Body)
				}
				ticketed := 0
				for _, row := range answer.Rows {
					if row.ReadID == "" {
						continue
					}
					ticketed++
					if row.Install.RepositoryID == tc.gone {
						t.Errorf("roster %d gave run %s of unreadable repository %d a ticket", roster, row.Install.RunUUID, tc.gone)
					}
				}
				if ticketed != tc.ticketed {
					t.Errorf("roster %d: %d of %d rows have a ticket; want %d", roster, ticketed, len(answer.Rows), tc.ticketed)
				}
				calls := f.callsSince(before)
				if len(calls) != tc.reads {
					t.Errorf("roster %d made %d GitHub reads %v; want %d", roster, len(calls), calls, tc.reads)
				}
				for _, call := range calls {
					if tc.gone == 42 && !strings.HasPrefix(call, "/repos/example/second/git/ref/heads/") {
						t.Errorf("roster %d read %s; want only the tips of repository 43", roster, call)
					}
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if !maps.Equal(rateReads, tc.rateReads) {
				t.Errorf("rate reads by repository over three rosters = %v; want %v", rateReads, tc.rateReads)
			}
		})
	}
}

// Once the request has ended, the roster reads the rate through no other repository, even when
// GitHub reported that the installation cannot read the first one.
func TestOrdinaryGradeRosterReadsNoRateOnceTheRequestEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var mu sync.Mutex
	rateReads := map[int64]int{}
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
		sources.ReadRate = func(_ context.Context, _, repositoryID int64) (store.OrdinaryGradeRateReading, error) {
			mu.Lock()
			rateReads[repositoryID]++
			mu.Unlock()
			cancel()
			return store.OrdinaryGradeRateReading{}, rosterUnreadable
		}
	})
	f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), 2)
	f.mux.ServeHTTP(httptest.NewRecorder(), f.rosterRequestUnder(t, ctx))
	mu.Lock()
	defer mu.Unlock()
	if want := map[int64]int{42: 1}; !maps.Equal(rateReads, want) {
		t.Errorf("rate reads by repository = %v; want %v: the request ended during the first", rateReads, want)
	}
	if calls := f.callsSince(0); len(calls) != 0 {
		t.Errorf("roster made GitHub reads %v; want none without a rate reading", calls)
	}
}

// A rate read through a later repository starts only before the end of the roster's read budget,
// 15 seconds after the roster's start under the broker's 45-second request deadline, and ends
// there. The roster runs on a fake clock, which the rate reads themselves move.
func TestOrdinaryGradeRosterEndsALaterRateReadWithItsReadBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// first is how far the first rate read moves the fake before it fails.
		first time.Duration
		// later reports whether the rate read through repository 43 runs.
		later bool
	}{
		{name: "the first rate read ends inside the budget", later: true},
		{name: "the first rate read ends at the budget's end", first: 15 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now().Round(0))
			start := fake.Now()
			// What the rate read through repository 43 saw: the fake's armed timers when it began,
			// its context's end 1 nanosecond before the budget's end, and its end at the budget's
			// end.
			var armed []time.Time
			var before, at error
			rateReads := map[int64]int{}
			f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
				sources.Clock = fake
				sources.ReadRate = func(ctx context.Context, _, repositoryID int64) (store.OrdinaryGradeRateReading, error) {
					rateReads[repositoryID]++
					switch repositoryID {
					case 42:
						fake.Advance(tc.first)
					case 43:
						armed = fake.Armed()
						fake.Advance(15*time.Second - time.Nanosecond)
						before = ctx.Err()
						fake.Advance(time.Nanosecond)
						at = ctx.Err()
					}
					return store.OrdinaryGradeRateReading{}, rosterUnreadable
				}
			})
			f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), 2)
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			f.mux.ServeHTTP(httptest.NewRecorder(), f.rosterRequestUnder(t, ctx))
			if !tc.later {
				if want := map[int64]int{42: 1}; !maps.Equal(rateReads, want) {
					t.Errorf("rate reads by repository = %v; want %v: the budget ended during the first", rateReads, want)
				}
				return
			}
			if want := map[int64]int{42: 1, 43: 1}; !maps.Equal(rateReads, want) {
				t.Fatalf("rate reads by repository = %v; want %v", rateReads, want)
			}
			if want := []time.Time{start.Add(15 * time.Second)}; !slices.EqualFunc(armed, want, time.Time.Equal) {
				t.Errorf("timers armed when the rate read through repository 43 began = %v; want only its end, 15 seconds after the start: %v", armed, want)
			}
			if before != nil || !errors.Is(at, context.DeadlineExceeded) {
				t.Errorf("rate read through repository 43: context error %v 1 nanosecond before the budget's end and %v at it; want none and then the deadline", before, at)
			}
		})
	}
}

package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/logtest"
)

type listedProjects struct {
	mu     sync.Mutex
	named  []string
	held   []telemetry.Visibility
	writes int
	answer func(context.Context) error
	wrote  func(writes int)
}

func listing(repositories ...string) []telemetry.Visibility {
	return []telemetry.Visibility{{Project: "PV", Visibility: "private", EventID: 1, Repositories: repositories}}
}

func (p *listedProjects) read(context.Context) ([]telemetry.Visibility, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return listing(p.named...), nil
}

func (p *listedProjects) Update(ctx context.Context, read func(context.Context) ([]telemetry.Visibility, error), open bool) (int, error) {
	if p.answer != nil {
		if err := p.answer(ctx); err != nil {
			return 0, err
		}
	}
	current, err := read(ctx)
	if err != nil {
		return 0, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !open && p.held == nil {
		return 0, telemetry.ErrNoSnapshot
	}
	if reflect.DeepEqual(p.held, current) {
		return 0, nil
	}
	p.held = current
	p.writes++
	if p.wrote != nil {
		p.wrote(p.writes)
	}
	return len(current), nil
}

func (p *listedProjects) name(repositories ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.named = repositories
}

func (p *listedProjects) wantHeld(t *testing.T, when string, want []telemetry.Visibility) {
	t.Helper()
	synctest.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !reflect.DeepEqual(p.held, want) {
		t.Fatalf("%s, the store holds %v, want %v", when, p.held, want)
	}
}

func keepInBubble(t *testing.T, projects *listedProjects, wake <-chan struct{}, migrate func(context.Context) bool) {
	t.Helper()
	keepRefreshInBubble(t, &projectsRefresh{read: projects.read, store: projects, timeout: eventStoreProjectsPassTimeout, current: time.Now()}, wake, migrate)
}

func keepRefreshInBubble(t *testing.T, refresh *projectsRefresh, wake <-chan struct{}, migrate func(context.Context) bool) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	var kept sync.WaitGroup
	t.Cleanup(func() { stop(); kept.Wait() })
	kept.Go(func() { keepProjects(ctx, refresh, wake, migrate) })
}

func untilStopped(ctx context.Context) bool {
	<-ctx.Done()
	return false
}

func after(wait time.Duration) func(context.Context) bool {
	return func(ctx context.Context) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
			return true
		}
	}
}

// A migration waits minutes for a replica that does not answer, and tries again without end. A
// repository a private project names meanwhile must reach the store, or its rows stay public.
// Control: a worker that starts the passes once the migrations end stores none of these lists.
func TestARepositoryNamedWhileTheMigrationsWaitReachesTheStore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		projects, wake := &listedProjects{named: []string{"acme/a"}, held: listing()}, make(chan struct{}, 1)
		keepInBubble(t, projects, wake, untilStopped)
		projects.wantHeld(t, "at the start", listing("acme/a"))
		time.Sleep(3 * time.Minute)
		projects.name("acme/a", "acme/b")
		wake <- struct{}{}
		time.Sleep(eventStoreProjectsGap)
		projects.wantHeld(t, "5 seconds after an issue named a second repository", listing("acme/a", "acme/b"))
		projects.name("acme/a", "acme/moved")
		time.Sleep(eventStoreProjectsInterval)
		projects.wantHeld(t, "a minute after the second repository moved with no wake", listing("acme/a", "acme/moved"))
	})
}

// The public views open at a store's first snapshot row, so that row waits for the views' newest
// form. Control: a pass that tells the store it may open before the migrations end stores the list.
func TestAStoreWithNoSnapshotWaitsForTheMigrations(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		projects := &listedProjects{named: []string{"acme/a"}}
		keepInBubble(t, projects, nil, after(3*time.Minute))
		time.Sleep(3*time.Minute - time.Second)
		projects.wantHeld(t, "a second before the migrations end", nil)
		time.Sleep(time.Second + eventStoreProjectsGap)
		projects.wantHeld(t, "5 seconds after the migrations ended", listing("acme/a"))
	})
}

// Control: a worker that waits for its first pass without a limit never starts the migrations here.
func TestAStoreThatDoesNotAnswerTheFirstPassHoldsNoMigration(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		projects := &listedProjects{answer: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
		began, started := time.Now(), make(chan time.Duration, 1)
		keepInBubble(t, projects, nil, func(ctx context.Context) bool {
			started <- time.Since(began)
			return untilStopped(ctx)
		})
		if after := <-started; after != eventStoreProjectsPassTimeout {
			t.Fatalf("the migrations started after %s, want the first pass's limit of %s", after, eventStoreProjectsPassTimeout)
		}
	})
}

// Another worker's older list can land between a pass's read and its write, or after both. Control:
// a pass that stored a list and asks for no other pass leaves the older list for a minute.
func TestAPassThatStoredAListLooksAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		projects := &listedProjects{named: []string{"acme/a", "acme/b"}, held: listing()}
		projects.wrote = func(writes int) {
			if writes == 1 {
				projects.held = listing("acme/a")
			}
		}
		keepInBubble(t, projects, nil, untilStopped)
		projects.wantHeld(t, "after the pass whose list an older one replaced", listing("acme/a"))
		time.Sleep(eventStoreProjectsGap)
		projects.wantHeld(t, "5 seconds later", listing("acme/a", "acme/b"))
	})
}

//nolint:paralleltest // it reads the pass's lines through the process's default logger.
func TestAWorkerReportsAStoreThatStaysBehindOnceAndItsRecovery(t *testing.T) {
	unmigrated := &telemetry.Error{Status: 404, Code: 60, Detail: "Unknown table expression identifier 'events.project_visibility'"}
	oldForm := &telemetry.Error{Status: 404, Code: 47, Detail: "Unknown expression identifier `repositories`"}
	for _, row := range []struct {
		name                    string
		refusal                 error
		from, until, migrated   time.Duration
		failed, late, recovered int
	}{
		{name: "a silent store for seven minutes", refusal: errors.New("the test's store refuses"), until: 7 * time.Minute, migrated: 7 * time.Minute, failed: 1, late: 1, recovered: 1},
		{name: "a silent store for two minutes", refusal: errors.New("the test's store refuses"), until: 2 * time.Minute, migrated: 2 * time.Minute, failed: 1, recovered: 1},
		{name: "a store that answers again past the fifth minute, before the next pass", refusal: errors.New("the test's store refuses"), from: 30 * time.Second, until: 4*time.Minute + 50*time.Second, failed: 1, late: 1, recovered: 1},
		{name: "a table without a column yet", refusal: oldForm, until: 2 * time.Minute, migrated: 2 * time.Minute, failed: 1, recovered: 1},
		{name: "no table until the migrations made it", refusal: unmigrated, until: 7 * time.Minute, migrated: 7 * time.Minute},
		{name: "no table on a store that answered before", refusal: unmigrated, from: time.Minute, until: 3 * time.Minute, migrated: time.Hour, failed: 1, recovered: 1},
		{name: "no table after the migrations", refusal: unmigrated, until: 2 * time.Minute, failed: 1, recovered: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logged logtest.Recorder
			logtest.SetDefault(t, &logged)
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				projects := &listedProjects{named: []string{"acme/a"}, held: listing(), answer: func(context.Context) error {
					if since := time.Since(began); since >= row.from && since < row.until {
						return row.refusal
					}
					return nil
				}}
				keepInBubble(t, projects, nil, after(row.migrated))
				time.Sleep(row.until + eventStoreProjectsInterval)
				projects.wantHeld(t, "a minute after the store answered again", listing("acme/a"))
				time.Sleep(10 * time.Minute)
			})
			errorsSeen, got := map[string]int{}, map[string]int{}
			for _, record := range logged.Records() {
				got[record.Message]++
				if record.Level == slog.LevelError {
					errorsSeen[record.Message]++
				}
			}
			if errorsSeen[eventStoreProjectsFailedLine] != row.failed || errorsSeen[eventStoreProjectsLateLine] != row.late || got[eventStoreProjectsCaughtUp] != row.recovered {
				t.Errorf("the worker logged %d failed, %d late and %d recovered lines, want %d, %d and %d: %v", errorsSeen[eventStoreProjectsFailedLine],
					errorsSeen[eventStoreProjectsLateLine], got[eventStoreProjectsCaughtUp], row.failed, row.late, row.recovered, got)
			}
		})
	}
}

//nolint:paralleltest // it reads the pass's lines through the process's default logger.
func TestAWorkerThatKeepsTheListAloneReportsAStoreThatNobodyMigrates(t *testing.T) {
	unmigrated := &telemetry.Error{Status: 404, Code: 60, Detail: "Unknown table expression identifier 'events.project_visibility'"}
	for _, row := range []struct {
		name           string
		held           []telemetry.Visibility
		refusal        error
		until          time.Duration
		alone, waiting map[string]int
	}{
		{name: "a store with a snapshot", held: listing(),
			alone: map[string]int{eventStoreProjectsBootLine: 1}, waiting: map[string]int{eventStoreProjectsLine: 1}},
		{name: "a store with no table", refusal: unmigrated, until: time.Hour,
			alone: map[string]int{eventStoreProjectsFailedLine: 1}},
		{name: "a store with no snapshot row",
			alone: map[string]int{eventStoreProjectsFailedLine: 1}},
		{name: "a store that refuses for a minute", held: listing(), refusal: errors.New("the test's store refuses"), until: time.Minute,
			alone:   map[string]int{eventStoreProjectsFailedLine: 1, eventStoreProjectsCaughtUp: 1, eventStoreProjectsBootLine: 1},
			waiting: map[string]int{eventStoreProjectsFailedLine: 1, eventStoreProjectsCaughtUp: 1, eventStoreProjectsLine: 1}},
	} {
		for _, worker := range []struct {
			name  string
			alone bool
			want  map[string]int
		}{
			{"keeps the list alone", true, row.alone},
			{"waits for its migrations", false, row.waiting},
		} {
			t.Run(row.name+", a worker that "+worker.name, func(t *testing.T) {
				var logged logtest.Recorder
				logtest.SetDefault(t, &logged)
				synctest.Test(t, func(t *testing.T) {
					began := time.Now()
					projects := &listedProjects{named: []string{"acme/a"}, held: row.held, answer: func(context.Context) error {
						if time.Since(began) < row.until {
							return row.refusal
						}
						return nil
					}}
					keepRefreshInBubble(t, &projectsRefresh{read: projects.read, store: projects, projectsOnly: worker.alone,
						timeout: eventStoreProjectsPassTimeout, current: time.Now()}, nil, untilStopped)
					time.Sleep(4 * time.Minute)
				})
				got := map[string]int{}
				for _, record := range logged.Records() {
					got[record.Message]++
				}
				if !maps.Equal(got, worker.want) {
					t.Errorf("the worker logged %v, want %v", got, worker.want)
				}
			})
		}
	}
}

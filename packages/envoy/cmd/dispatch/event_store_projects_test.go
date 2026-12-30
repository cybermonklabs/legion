package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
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
	held   []string
	writes int
	answer func(context.Context) error
	wrote  func(writes int)
}

func (p *listedProjects) read(context.Context) ([]telemetry.Visibility, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return []telemetry.Visibility{{Project: "PV", Visibility: "private", EventID: 1, Repositories: slices.Clone(p.named)}}, nil
}

func (p *listedProjects) Update(ctx context.Context, read func(context.Context) ([]telemetry.Visibility, error)) (int, error) {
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
	if slices.Equal(p.held, current[0].Repositories) {
		return 0, nil
	}
	p.held = current[0].Repositories
	p.writes++
	if p.wrote != nil {
		p.wrote(p.writes)
	}
	return 1, nil
}

func (p *listedProjects) name(repositories ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.named = repositories
}

func (p *listedProjects) wantHeld(t *testing.T, when string, repositories ...string) {
	t.Helper()
	synctest.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Equal(p.held, repositories) {
		t.Fatalf("%s, the store lists %q, want %q", when, p.held, repositories)
	}
}

func keepInBubble(t *testing.T, projects *listedProjects, wake <-chan struct{}, migrate func(context.Context)) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	var kept sync.WaitGroup
	t.Cleanup(func() { stop(); kept.Wait() })
	refresh := &projectsRefresh{read: projects.read, store: projects, timeout: eventStoreProjectsPassTimeout, current: time.Now()}
	kept.Go(func() { keepProjects(ctx, refresh, wake, migrate) })
}

func untilStopped(ctx context.Context) { <-ctx.Done() }

// A migration waits minutes for a replica that does not answer, and tries again without end. A
// repository a private project names meanwhile must reach the store, or its rows stay public.
// Control: a worker that starts the passes once the migrations end stores none of these lists.
func TestARepositoryNamedWhileTheMigrationsWaitReachesTheStore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		projects, wake := &listedProjects{named: []string{"acme/a"}}, make(chan struct{}, 1)
		keepInBubble(t, projects, wake, untilStopped)
		projects.wantHeld(t, "at the start", "acme/a")
		time.Sleep(3 * time.Minute)
		projects.name("acme/a", "acme/b")
		wake <- struct{}{}
		time.Sleep(eventStoreProjectsGap)
		projects.wantHeld(t, "5 seconds after an issue named a second repository", "acme/a", "acme/b")
		projects.name("acme/a", "acme/moved")
		time.Sleep(eventStoreProjectsInterval)
		projects.wantHeld(t, "a minute after the second repository moved with no wake", "acme/a", "acme/moved")
	})
}

// Control: a worker that waits for its first pass without a limit never starts the migrations here.
func TestAStoreThatDoesNotAnswerTheFirstPassHoldsNoMigration(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		projects := &listedProjects{answer: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
		began, started := time.Now(), make(chan time.Duration, 1)
		keepInBubble(t, projects, nil, func(ctx context.Context) { started <- time.Since(began); untilStopped(ctx) })
		if after := <-started; after != eventStoreProjectsPassTimeout {
			t.Fatalf("the migrations started after %s, want the first pass's limit of %s", after, eventStoreProjectsPassTimeout)
		}
	})
}

// Another worker's older list can land between a pass's read and its write, or after both. Control:
// a pass that looks once leaves the older list until the next pass.
func TestAPassReplacesAnOlderListThatLandedOverItsOwn(t *testing.T) {
	t.Parallel()
	projects := &listedProjects{named: []string{"acme/a", "acme/b"}}
	projects.wrote = func(writes int) {
		if writes == 1 {
			projects.held = []string{"acme/a"}
		}
	}
	refresh := &projectsRefresh{read: projects.read, store: projects, timeout: eventStoreProjectsPassTimeout, current: time.Now()}
	if err := refresh.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/a", "acme/b"}; !slices.Equal(projects.held, want) {
		t.Fatalf("after the pass the store lists %q, want %q", projects.held, want)
	}
}

//nolint:paralleltest // it reads the pass's lines through the process's default logger.
func TestAWorkerReportsAStoreThatStaysBehindOnceAndItsRecovery(t *testing.T) {
	unmigrated := &telemetry.Error{Status: 404, Code: 60, Detail: "Unknown table expression identifier 'events.project_visibility'"}
	oldForm := &telemetry.Error{Status: 404, Code: 47, Detail: "Unknown expression identifier `repositories`"}
	for _, row := range []struct {
		name                    string
		refusal                 error
		until                   time.Duration
		failed, late, recovered int
	}{
		{name: "a silent store for seven minutes", refusal: errors.New("the test's store refuses"), until: 7 * time.Minute, failed: 1, late: 1, recovered: 1},
		{name: "a silent store for two minutes", refusal: errors.New("the test's store refuses"), until: 2 * time.Minute, failed: 1, recovered: 1},
		{name: "a table without a column yet", refusal: oldForm, until: 2 * time.Minute, failed: 1, recovered: 1},
		{name: "no table for two minutes", refusal: unmigrated, until: 2 * time.Minute},
		{name: "no table for seven minutes", refusal: unmigrated, until: 7 * time.Minute, late: 1, recovered: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logged logtest.Recorder
			logtest.SetDefault(t, &logged)
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				projects := &listedProjects{named: []string{"acme/a"}, answer: func(context.Context) error {
					if time.Since(began) < row.until {
						return row.refusal
					}
					return nil
				}}
				keepInBubble(t, projects, nil, func(ctx context.Context) {
					select {
					case <-ctx.Done():
					case <-time.After(row.until):
					}
				})
				time.Sleep(row.until + eventStoreProjectsGap)
				projects.wantHeld(t, "5 seconds after the store answered", "acme/a")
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

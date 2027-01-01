//go:build twobuild && testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	rankLoadVariable = "DISPATCH_RANK_LOAD"
	rankLoadWriters  = 8
	rankLoadTime     = time.Minute
	rankLoadLimit    = 10 * time.Second
)

type rankLoadSide struct {
	what     string
	mu       sync.Mutex
	answered int
	refused  map[string]int
	longest  time.Duration
}

func (s *rankLoadSide) String() string {
	return fmt.Sprintf("%s: %d answered, refused %v, the longest took %s", s.what, s.answered, s.refused, s.longest.Round(time.Millisecond))
}

func (s *rankLoadSide) send(ctx context.Context, write crossBuildWrite, want int) {
	ctx, cancel := context.WithTimeout(ctx, rankLoadLimit)
	defer cancel()
	began := time.Now()
	answer, err := write.process.trySendWithin(ctx, write.method, write.path, write.body, asUser(dispatchTestLogin))
	took := time.Since(began)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.longest = max(s.longest, took)
	switch {
	case err != nil:
		s.refused[err.Error()]++
	case answer.status != want:
		s.refused[answer.String()]++
	default:
		s.answered++
	}
}

func (s *rankLoadSide) requireShareOfTheLine(t *testing.T, all, othersInLine int) {
	t.Helper()
	fair := float64(all) / float64(othersInLine+1)
	if float64(s.answered) < fair*3/4 {
		t.Errorf("%d %s of %d writes were answered, want at least three quarters of %.0f: this build puts one write in PostgreSQL's line for the key, and the previous one all %d of its own", s.answered, s.what, all, fair, othersInLine)
	}
}

func runRankLoad(ctx context.Context, project string, anchors, cards []string, creates, moves *dispatchProcess) (created, moved *rankLoadSide) {
	created = &rankLoadSide{what: "creates", refused: map[string]int{}}
	moved = &rankLoadSide{what: "moves", refused: map[string]int{}}
	loading, stop := context.WithTimeout(ctx, rankLoadTime)
	defer stop()
	var writers sync.WaitGroup
	for _, card := range cards {
		writers.Go(func() {
			for gap := 0; loading.Err() == nil; gap = 1 - gap {
				moved.send(ctx, crossBuildWrite{moves, http.MethodPatch, "/api/v1/issues/" + card,
					fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, anchors[gap], anchors[gap+1])}, http.StatusOK)
			}
		})
	}
	for writer := range rankLoadWriters {
		writers.Go(func() {
			for number := 0; loading.Err() == nil; number++ {
				created.send(ctx, crossBuildWrite{creates, http.MethodPost, "/api/v1/issues",
					fmt.Sprintf(`{"project":%q,"title":"Card %d of writer %d","spec":"A spec.\n","force":true}`, project, number, writer)}, http.StatusCreated)
			}
		})
	}
	writers.Wait()
	return created, moved
}

//nolint:paralleltest // each pair of processes is counted with nothing beside it
func TestCreatesGoOnBesideTheBoardMovesOfTheirProject(t *testing.T) {
	if os.Getenv(rankLoadVariable) == "" {
		t.Skipf("%s is unset. The Bazel target dispatch_twobuild_rank_load_test sets it, since this test loads two servers for minutes.", rankLoadVariable)
	}
	baseline := 0
	for _, row := range []struct {
		name                 string
		oldCreates, oldMoves bool
		moveWriters          int
	}{
		{name: "both in the previous build", oldCreates: true, oldMoves: true, moveWriters: rankLoadWriters},
		{name: "creates in this build and moves in the previous one", oldMoves: true, moveWriters: rankLoadWriters},
		{name: "creates in this build and two moves in the previous one", oldMoves: true, moveWriters: 2},
		{name: "creates in the previous build and moves in this one", oldCreates: true, moveWriters: rankLoadWriters},
		{name: "both in this build", moveWriters: rankLoadWriters},
	} {
		t.Run(row.name, func(t *testing.T) {
			builds := newTwoBuilds(t)
			creates, moves := builds.startNamed(t, row.oldCreates, "rank-load-creates"), builds.startNamed(t, row.oldMoves, "rank-load-moves")
			project := uniqueProjectKey(t, "RKL")
			creates.createProject(t, project, "Creates beside board moves")
			issues := make([]string, 3+row.moveWriters)
			for index := range issues {
				issues[index], _ = creates.createIssueIn(t, project, fmt.Sprintf("Board card %d", index), "A spec.\n")
			}
			setRankAcrossCards(t, testwait.Context(t), builds.database, [][2]string{{issues[0], "C"}, {issues[1], "M"}, {issues[2], "Y"}})

			created, moved := runRankLoad(t.Context(), project, issues[:3], issues[3:], creates, moves)
			t.Logf("%s; %s", created, moved)
			if len(created.refused) > 0 || len(moved.refused) > 0 {
				t.Errorf("writes had no answer within %s or were refused: creates %v, moves %v", rankLoadLimit, created.refused, moved.refused)
			}
			all := created.answered + moved.answered
			switch {
			case row.oldCreates && row.oldMoves:
				baseline = created.answered
			case row.oldMoves:
				created.requireShareOfTheLine(t, all, row.moveWriters)
			case row.oldCreates:
				moved.requireShareOfTheLine(t, all, rankLoadWriters)
			case 2*created.answered < baseline:
				t.Errorf("%d creates were answered, want at least half of the %d with the previous build on both sides", created.answered, baseline)
			}
			if created.answered == 0 || moved.answered == 0 {
				t.Errorf("one side stored nothing: %s; %s", created, moved)
			}
			for _, process := range []*dispatchProcess{creates, moves} {
				if deadlocks := loggedDeadlocks(process.Output.String()); len(deadlocks) > 0 {
					t.Errorf("a server logged a deadlock:\n%s", strings.Join(deadlocks, "\n"))
				}
			}
		})
	}
}

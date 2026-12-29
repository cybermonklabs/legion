package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// If this test fails because it is brittle, delete it.
func TestEveryMoveOutOfAStepNamesItsEnd(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	moved := 0
	for i, row := range Table {
		s, runs := placeOnWalk(todaysWalk(), standingIn(row.From))
		if !runs {
			continue
		}
		from := s.place
		moved++
		name := fmt.Sprintf("%s --%s--> %s", row.From, row.Trigger, row.To)
		key := fmt.Sprintf("LEGION-%d", 400+i)
		issue := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key, Project: "LEGION",
			Title: name, Phase: row.From, Generation: 1, Status: PhaseStatus(row.From), Rank: "U", LastDispatchSeq: 1}
		seedAt(t, pool, issue, row.From)
		seedTreeLifecycle(t, pool, key)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 400 + i,
			Branch: "legion/" + key, HeadSHA: "head", Failing: []string{}})
		target := record.TaskPlace{}
		if row.Trigger == TriggerBackward {
			target = row.ToPlace
		}
		var named StepEnd
		var found bool
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			pr, err := engine.store.PullRequestOnBranch(ctx, tx, key, claim.IssueBranch(key))
			if err != nil {
				return err
			}
			s, err := firstScope(ctx, tx, engine, issue)
			if err != nil {
				return err
			}
			if err := engine.transition(ctx, tx, s, row.Trigger, target, record.PhaseRow{}, pr, "the table test's move"); err != nil {
				return err
			}
			runs, err := factRunsOf(ctx)
			if err != nil {
				return err
			}
			named, found = runs.ends[runAt{issue: key, generation: 1, place: from}]
			return nil
		})
		want, _ := endOf(row.Trigger)
		if !found {
			t.Errorf("%s leaves a step and names no end", name)
			continue
		}
		if named.Result != want {
			t.Errorf("%s names the end %q, want %q", name, named.Result, want)
		}
		var ends []string
		for _, w := range writesAt(stepWrites(t, pool, key), from.Kind, from.Place) {
			if isEnd(w) {
				ends = append(ends, resultOf(w))
			}
		}
		if !slices.Equal(ends, []string{string(want)}) {
			t.Errorf("%s wrote the ends %v of the step it left, want one, %s", name, ends, want)
		}
	}
	if moved < 15 {
		t.Fatalf("moved %d rows of the table out of a step, want every row that leaves one", moved)
	}
}

// If this test fails because it is brittle, delete it.
func TestAMoveAnOpenChildHoldsNamesTheEndOfTheStepItLeaves(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	held := 0
	for i, row := range Table {
		s, runs := placeOnWalk(todaysWalk(), standingIn(row.From))
		if !runs {
			continue
		}
		from := s.place
		name := fmt.Sprintf("%s --%s--> %s", row.From, row.Trigger, row.To)
		key, child := fmt.Sprintf("LEGION-%d", 600+i), fmt.Sprintf("LEGION-%d", 900+i)
		issue := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key, Project: "LEGION",
			Title: name, Phase: row.From, Generation: 1, Status: PhaseStatus(row.From), Rank: "U", LastDispatchSeq: 1}
		seedAt(t, pool, issue, row.From)
		seedTreeLifecycle(t, pool, key)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 600 + i,
			Branch: "legion/" + key, HeadSHA: "head", Failing: []string{}})
		seedMirrorChild(t, pool, child, "todo", key)
		target := record.TaskPlace{}
		if row.Trigger == TriggerBackward {
			target = row.ToPlace
		}
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			pr, err := engine.store.PullRequestOnBranch(ctx, tx, key, claim.IssueBranch(key))
			if err != nil {
				return err
			}
			s, err := firstScope(ctx, tx, engine, issue)
			if err != nil {
				return err
			}
			return engine.transition(ctx, tx, s, row.Trigger, target, record.PhaseRow{}, pr, "the held move")
		})
		if issueRecord(t, pool, key).Phase != phase.AwaitingChildren {
			continue
		}
		held++
		want, _ := endOf(row.Trigger)
		var ends []string
		for _, w := range writesAt(stepWrites(t, pool, key), from.Kind, from.Place) {
			if isEnd(w) {
				ends = append(ends, resultOf(w))
			}
		}
		if !slices.Equal(ends, []string{string(want)}) {
			t.Errorf("%s, held by the open child %s, wrote the ends %v of the step it left, want one, %s", name, child, ends, want)
		}
	}
	if held < 8 {
		t.Fatalf("an open child held %d moves of the table out of a step, want every move into planning through accepting", held)
	}
}

func TestAnUnmergedCloseEndsAMergeWhoseFenceIsAnEarlierLingers(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Reviewing)
	root.Generation = 2
	seedAt(t, pool, root, phase.Reviewing)
	engine := stepEngine(nil)
	mergingChild(t, pool, engine)
	apply := applyFacts(t, pool, engine)
	apply("park-root", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "U"})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.PutHandover(t.Context(), tx, record.Handover{Issue: "LEGION-209", Tree: root.Tree, Generation: root.Generation - 1})
	})
	if _, end := runOf(stepWrites(t, pool, "LEGION-209"), "merge", 0); isEnd(end) {
		t.Fatalf("the park ended LEGION-209's merge %+v; a merge that awaits its landing in the linger stays open", end)
	}
	parked := issueRecord(t, pool, root.Key)
	engine.cfg.Clock = func() time.Time { return parked.LingerUntil.Add(time.Second) }
	apply("close-unmerged", intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 43, HeadSHA: "head-43"})
	start, end := runOf(stepWrites(t, pool, "LEGION-209"), "merge", 0)
	if !isEnd(end) || end.ID != start.ID {
		t.Fatalf("after the unmerged close past the deadline LEGION-209's merge is %+v then %+v, want its start and its end", start, end)
	}
	assertEnd(t, end, "merge", 0, 3, "stopped", nil)
}

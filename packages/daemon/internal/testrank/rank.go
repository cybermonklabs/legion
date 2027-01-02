package testrank

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type Issue struct {
	Key, Rank string
	Priority  record.Priority
}

// Keys orders issues as the fixtures' Dispatch does: by priority, then by rank, then by key.
func Keys(listed []Issue) []string {
	ordered := slices.Clone(listed)
	slices.SortFunc(ordered, func(a, b Issue) int { return cmp.Or(Compare(a, b), cmp.Compare(a.Key, b.Key)) })
	keys := make([]string, 0, len(ordered))
	for _, issue := range ordered {
		keys = append(keys, issue.Key)
	}
	return keys
}

// Compare compares the ranks of two issues of the fixtures' Dispatch, 0 where they stand at one rank.
func Compare(a, b Issue) int {
	level := func(issue Issue) int {
		if level := issue.Priority.Level(); level != nil {
			return *level
		}
		return int(record.P3) + 1
	}
	return cmp.Or(cmp.Compare(level(a), level(b)), cmp.Compare(a.Rank, b.Rank))
}

// Work is what the fixtures' Dispatch answers for project: the order that a test gave the daemon at a revision above 0,
// or else an order at revision 0 of the issues that the daemon records.
func Work(ctx context.Context, tx pgx.Tx, records record.Store, project string) (issues.ProjectWork, error) {
	state, err := records.RankState(ctx, tx, project)
	if err != nil {
		return issues.ProjectWork{}, err
	}
	if stored := state.Decision; stored.Revision() > 0 {
		return issues.ProjectWork{Project: project, Revision: stored.Revision(), Keys: stored.Keys()}, nil
	}
	live, err := records.LiveIssues(ctx, tx, project)
	if err != nil {
		return issues.ProjectWork{}, err
	}
	listed := make([]Issue, 0, len(live))
	for _, issue := range live {
		listed = append(listed, Issue{Key: issue.Key, Rank: issue.Rank, Priority: issue.AdmissionPriority()})
	}
	return issues.ProjectWork{Project: project, Keys: Keys(listed)}, nil
}

var reads atomic.Uint64

// Order gives handlers the order that Work answers for project, until the daemon has it.
func Order(ctx context.Context, pool store.TxPool, project string, handlers ...intake.Handler) error {
	return Answer(ctx, pool, project, func(ctx context.Context) (issues.ProjectWork, error) {
		return store.ReadOnly(ctx, pool, "order the fixture's issues", func(ctx context.Context, tx pgx.Tx) (issues.ProjectWork, error) {
			return Work(ctx, tx, record.NewStore(), project)
		})
	}, handlers...)
}

// Answer gives handlers what read answers for project, until the daemon has that order.
func Answer(ctx context.Context, pool store.TxPool, project string, read func(context.Context) (issues.ProjectWork, error), handlers ...intake.Handler) error {
	for range 10 {
		work, err := read(ctx)
		if err != nil {
			return fmt.Errorf("read the fixture's order of %s: %w", project, err)
		}
		state, err := store.ReadOnly(ctx, pool, "read the daemon's order", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
			return record.NewStore().RankState(ctx, tx, project)
		})
		if err != nil {
			return err
		}
		stored := state.Decision
		if state.Unread == nil && stored.Keys() != nil && stored.NoNewer == nil && slices.Equal(stored.Keys(), record.StartOrder(work, stored.Keys())) {
			return nil
		}
		id := fmt.Sprintf("fixture-order:%s:%d", project, reads.Add(1))
		result, err := intake.ApplyFact(ctx, pool, "fixture", id, intake.OrderRead{Work: work}, handlers...)
		if err != nil || result.Refusal != nil {
			return fmt.Errorf("apply the fixture's order of %s: %+v, %v", project, result, err)
		}
	}
	return fmt.Errorf("the daemon did not take the fixture's order of %s in 10 reads", project)
}

// Drain is Order for a test, of each project whose issues the daemon records and whose order an admission among handlers takes.
func Drain(t testing.TB, pool store.TxPool, handlers ...intake.Handler) {
	t.Helper()
	if !slices.ContainsFunc(handlers, func(h intake.Handler) bool { _, admits := h.(interface{ OwesReread() bool }); return admits }) {
		return
	}
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	projects, err := store.ReadOnly(ctx, pool, "list the fixture's projects", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select distinct project from issues order by project`)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range projects {
		taken, err := firstOrder(ctx, pool, project, handlers...)
		if err == nil && taken {
			err = Order(ctx, pool, project, handlers...)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// firstOrder gives handlers the order of project as an event, which only the daemon of that project takes.
func firstOrder(ctx context.Context, pool store.TxPool, project string, handlers ...intake.Handler) (taken bool, err error) {
	read := func() (work issues.ProjectWork, ordered bool, err error) {
		err = store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			state, err := record.NewStore().RankState(ctx, tx, project)
			if err != nil || state.Decision != nil {
				ordered = state.Decision != nil
				return err
			}
			work, err = Work(ctx, tx, record.NewStore(), project)
			return err
		})
		return work, ordered, err
	}
	work, ordered, err := read()
	if err != nil || ordered {
		return ordered, err
	}
	id := fmt.Sprintf("fixture-order:%s:%d", project, reads.Add(1))
	result, err := intake.ApplyFact(ctx, pool, "fixture", id, intake.RankOrder{Project: project, Keys: work.Keys}, handlers...)
	if err != nil || result.Refusal != nil {
		return false, fmt.Errorf("apply the fixture's first order of %s: %+v, %v", project, result, err)
	}
	_, ordered, err = read()
	return ordered, err
}

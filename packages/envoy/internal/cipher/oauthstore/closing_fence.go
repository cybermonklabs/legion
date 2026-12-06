package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// FencedAfter answers the first project of asked, by key, that a closing fence of the broker's
// (closing_fences, store.Store.FenceClosing) was written for later than the time asked gives it,
// the time the project answer a mint rests on was asked, and "" for none, read in the transaction
// ctx carries. A mint of an identity outside the project reads it once it holds the project's
// shared lock (LockDeveloperBoxProjects), so a fence written before that lock was taken is read,
// and one written after it waited for the mint to end. A fence is later than an answer only when
// it was written after that answer was asked, so a fence of an earlier closing state refuses
// nothing that rests on a later answer.
func (s *Store) FencedAfter(ctx context.Context, asked map[string]time.Time) (string, error) {
	if len(asked) == 0 {
		return "", nil
	}
	projects := slices.Sorted(maps.Keys(asked))
	times := make([]time.Time, len(projects))
	for i, project := range projects {
		times[i] = asked[project]
	}
	var fenced string
	err := s.db(ctx).QueryRow(ctx, `select a.project from unnest($1::text[], $2::timestamptz[]) as a(project, asked)
		where exists (select 1 from closing_fences f where f.project = a.project and f.fenced_at > a.asked)
		order by a.project limit 1`, projects, times).Scan(&fenced)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the closing fences of %v: %w", projects, err)
	}
	return fenced, nil
}

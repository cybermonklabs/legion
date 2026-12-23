//go:build testhooks

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	relatedTermsRefreshRounds = 11
	relatedTermsRefreshWrites = 20
)

// MeasureRelatedTermsRefresh compares the released full rebuild to the current refresh
// with no change and with one hundred new writes. It leaves the 1,100 writes in the database.
func MeasureRelatedTermsRefresh(ctx context.Context, out io.Writer, databaseURL string) error {
	runner, err := benchtime.Connect(ctx, databaseURL, out)
	if err != nil {
		return err
	}
	defer runner.Close()
	project := runner.Subjects().Project
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the measurement database: %w", err)
	}
	defer database.Pool.Close()
	projects, err := SearchTermStatsProjects(ctx, database.Pool)
	if err != nil {
		return fmt.Errorf("read the projects: %w", err)
	}
	if len(projects) == 0 {
		return errors.New("the database holds no project, so a refresh pass has nothing to count")
	}

	started := time.Now()
	for _, project := range projects {
		if _, err := runMainSearchTermStatsRebuild(ctx, database, project); err != nil {
			return err
		}
	}
	before := time.Since(started)
	fmt.Fprintf(out, "one whole pass, the released full rebuild, %d projects: %v\n", len(projects), before)

	// The old release advances refreshed_at without writing a snapshot, causing the next
	// pass to rebuild all projects. Record that settling pass outside the comparison.
	settling, settlingNote, err := refreshTimingPass(ctx, database, projects)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "the settling pass after the released rebuild, untimed by the protocol: %v (%s)\n", settling, settlingNote)

	noChange, noChangeNote, err := refreshTimingPass(ctx, database, projects)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "one whole pass, this build with no change: %v (%s)\n", noChange, noChangeNote)

	var rounds [relatedTermsRefreshRounds]time.Duration
	for round := range rounds {
		if err := writeRefreshTimingRound(ctx, database, project, round); err != nil {
			return err
		}
		took, note, err := refreshTimingPass(ctx, database, projects)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "round %d, after %d writes to %s: %v (%s)\n",
			round+1, 5*relatedTermsRefreshWrites, project, took, note)
		rounds[round] = took
	}
	sorted := rounds
	slices.Sort(sorted[:])
	fmt.Fprintf(out, "the median of %d rounds of a hundred writes: %v; every round: %v\n",
		len(rounds), sorted[len(sorted)/2], rounds)

	var failures error
	if noChange >= before {
		failures = fmt.Errorf("a pass with no change took %v, not below the released whole pass at %v", noChange, before)
	}
	for round, took := range rounds {
		if took >= before {
			failures = errors.Join(failures, fmt.Errorf("round %d took %v, not below the released whole pass at %v", round+1, took, before))
		}
	}
	return failures
}

// refreshTimingPass records both the duration and whether the pass drained the queue or rebuilt.
func refreshTimingPass(ctx context.Context, database *store.Store, projects []string) (time.Duration, string, error) {
	started := time.Now()
	changes, full := 0, 0
	for _, project := range projects {
		refreshed, err := refreshSearchTermStats(ctx, database.Pool, project)
		if err != nil {
			return 0, "", fmt.Errorf("refresh %s's term statistics: %w", project, err)
		}
		changes += refreshed.Changes
		if refreshed.Mode == searchTermModeFull {
			full++
		}
	}
	took := time.Since(started)
	return took, fmt.Sprintf("%d items applied, %d of %d projects counted in full", changes, full, len(projects)), nil
}

// writeRefreshTimingRound queues twenty writes of each of five item kinds. SQL sends only the
// writes that fire the queue triggers, and each round uses the next twenty issues and documents.
func writeRefreshTimingRound(ctx context.Context, database *store.Store, project string, round int) error {
	offset := round * relatedTermsRefreshWrites
	for _, write := range []struct{ what, statement string }{
		{"the title edits", `
			update issues set title = title || ' ' || $4::text
			 where key in (select i.key from issues i where i.project_key = $1
			                order by i.key limit $3 offset $2)`},
		{"the document versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select v.artifact_id, max(v.number) + 1,
			       '# Bench round ' || $4::text || chr(10) || chr(10) ||
			       'The plateau ranges north and the rete needs cleaning.' || chr(10), '[]'
			  from artifact_versions v
			 where v.artifact_id in (select a.id from artifacts a
			                          where a.project_key = $1 and a.kind = 'doc'
			                          order by a.id limit $3 offset $2)
			 group by v.artifact_id`},
		{"the comments", `
			insert into comments (issue_key, author, body)
			select i.key, '{"kind":"user","id":"bench"}'::jsonb,
			       'Bench round ' || $4::text || ': the rete needs cleaning.'
			  from (select key from issues where project_key = $1 order by key limit $3 offset $2) i`},
		{"the asks", `
			insert into asks (issue_key, author, question)
			select i.key, '{"kind":"user","id":"bench"}'::jsonb,
			       'Bench round ' || $4::text || ': which quadrant do we keep?'
			  from (select key from issues where project_key = $1 order by key limit $3 offset $2) i`},
		{"the messages", `
			insert into messages (issue_key, author, body)
			select i.key, '{"kind":"user","id":"bench"}'::jsonb,
			       'Bench round ' || $4::text || ': the survey is booked.'
			  from (select key from issues where project_key = $1 order by key limit $3 offset $2) i`},
	} {
		tag, err := database.Pool.Exec(ctx, write.statement,
			project, offset, relatedTermsRefreshWrites, strconv.Itoa(round+1))
		if err != nil {
			return fmt.Errorf("round %d, write %s: %w", round+1, write.what, err)
		}
		if tag.RowsAffected() != relatedTermsRefreshWrites {
			return fmt.Errorf("round %d, %s wrote %d rows, want %d: %s has too few issues or documents for %d rounds",
				round+1, write.what, tag.RowsAffected(), relatedTermsRefreshWrites, project, relatedTermsRefreshRounds)
		}
	}
	return nil
}

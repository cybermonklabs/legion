package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
)

func TestOutsideTaskSourcesReadsOnlyTheExecutingTeamsSourcesOnAGatedPool(t *testing.T) {
	t.Parallel()
	const team, other = "TEST-51", "TEST-52"
	const live, otherLive = "SOURCE-101", "SOURCE-102"
	const beforeWrite = "TEST-53"
	ctx := t.Context()
	plain := migratedStore(t)
	gated, err := OpenGated(ctx, plain.Pool().Config().ConnString(), pg.Gate{Project: testProject}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)
	if _, err := gated.PG().TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Transact(ctx, gated.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1), ($2)`, team, other); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into task_agent_launches (issue, team_run, task_key, attempt, launch, claim_token, process_generation, ended_at)
			select fixture.source, c.team_run, 'work', gen_random_uuid(), 1, fixture.worker, 7,
			       case when fixture.ended then now() end
			from (values
				($1, $2, 'legion-test-test-51-live-worker', false),
				($1, $2, 'legion-test-test-51-second-worker', false),
				($1, $1, 'legion-test-test-51-local-worker', false),
				($1, 'SOURCE-103', 'legion-test-test-51-ended-worker', true),
				($3, $4, 'legion-test-test-52-other-worker', false)
			) as fixture(team, source, worker, ended)
			join task_issue_custody c on c.issue = fixture.team`, team, live, other, otherLive)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var issue string
	if err := gated.Pool().QueryRow(ctx, `select issue from task_agent_launches where issue = $1`, live).Scan(&issue); !errors.Is(err, pg.ErrWriteOutsideTransaction) {
		t.Fatalf("bare launch lookup on the gated pool returned %v, want the gate's refusal", err)
	}
	opening := pg.WithFirst(ctx, pg.Write(`insert into task_issue_custody (issue) values ($1)`, beforeWrite))
	for holding, want := range map[string][]string{team: {live, "SOURCE-103"}, other: {otherLive}} {
		got, err := gated.OutsideTaskSources(opening, holding)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("outside task sources for %s = %v, %v, want %v", holding, got, err, want)
		}
	}
	preludeRan := func() bool {
		t.Helper()
		got, err := ReadOnly(ctx, gated.Pool(), "check the write prelude", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found bool
			err := tx.QueryRow(ctx, `select exists (select 1 from task_issue_custody where issue = $1)`, beforeWrite).Scan(&found)
			return found, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if preludeRan() {
		t.Fatal("the stop lookup sent the write transaction's prelude")
	}
	if err := Transact(opening, gated.Pool(), func(context.Context, pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if !preludeRan() {
		t.Fatal("the subsequent write lost its prelude")
	}
}

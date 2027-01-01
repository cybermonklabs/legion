package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const checkStatesSerial = 20261224064840

func storeWithBaseReads(t *testing.T) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	parts := []string{oldStoreSQL, seedSQL}
	for _, migration := range all {
		if migration.Version == checkStatesSerial {
			parts = append(parts, migration.SQL, "insert into schema_version (version) values (20261224064840)")
		}
	}
	parts = append(parts, baseReadsSQL, `insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at, failing,
			fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, merge_read_fence, state_read_at)
		select case when n < 206 then 'FIX-1' else 'FIX-5' end, 'acme/widgets', n, 'legion/FIX-1-' || n, 'main', repeat('4', 40), '2026-12-20 03:00:00+00', '[]', 0, 0, '[]', 1, '', '', 'open',
			'2026-12-22 10:00:00+00', '2026-12-22 09:00:00+00' from generate_series(201, 206) n`)
	return copyOf(t, template(t, "base_reads", parts...))
}

const baseReadRow = `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
	($1, 'base_merge_read', 'FIX', jsonb_build_object('repo', 'acme/widgets', 'branch', 'main', 'pulls', $2::jsonb), 0, now(), '')`

func pull(number, fence, outcome string) string {
	if outcome != "" {
		outcome = `, "outcome": "` + outcome + `"`
	}
	return `{"repo": "acme/widgets", "number": ` + number + `, "fence": "` + fence + `", "once": false` + outcome + `}`
}

const (
	currentFence = "2026-12-22T10:00:00Z"
	earlierFence = "2026-12-21T10:00:00Z"
	owedLine     = "FIX: 2 target(s) are still owed an answer, and the new daemon never asks for them again (1 more are not current)"
)

func TestAnOwedBaseReadTargetIsAFindingOfItsOwn(t *testing.T) {
	t.Parallel()
	store := storeWithBaseReads(t)
	alter(t, store, baseReadRow, 2001, "["+strings.Join([]string{
		pull("201", currentFence, ""), pull("202", currentFence, ""), pull("203", currentFence, ""),
		pull("204", currentFence, "answered"), pull("205", currentFence, ""), pull("206", earlierFence, ""),
	}, ", ")+"]")
	alter(t, store, baseReadRow, 2002, "["+pull("205", currentFence, "")+"]")
	alter(t, store, `insert into base_merge_read_outcomes (outbox_id, repo, number, outcome) values
		(2001, 'acme/widgets', 201, 'answered'), (2001, 'acme/widgets', 202, 'no_answer'), (2001, 'acme/widgets', 203, 'superseded')`)
	o := rehearse(t, store, options{}, "read")
	requireRefused(t, o, "base reads", owedLine, "FIX-1")
	requireRefused(t, o, "versions", "the new daemon does not know version 20261225192954, which this store holds")
	requireRefused(t, o, "versions", "base_merge_read_outcomes", "3 row(s) of 1 open request(s)")
	requireRefused(t, o, "read", "base_merge_read")
	const counted = "outcomes in the table: answered=1 no_answer=1 superseded=1; outcomes inside queued rows: answered=1 no_answer=0 superseded=0; " +
		"targets owed an answer: 2 current, 1 not current; queued rows: base_merge_read=2 base_recheck=0 base_settlement=0 forward_merge_read=0"
	for _, when := range []string{"before: ", "after:  "} {
		if !strings.Contains(o.stdout, when+counted) {
			t.Errorf("the output does not count %q", when+counted)
		}
	}
	if strings.Contains(o.everything(), "acme/widgets") {
		t.Error("the check printed the repository of a target")
	}
}

func TestABaseReadWithAnOutcomeOwesNothing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ inside, table string }{
		"answered":           {table: "answered"},
		"no answer":          {table: "no_answer"},
		"superseded":         {table: "superseded"},
		"answered in a row":  {inside: "answered"},
		"no answer in a row": {inside: "no_answer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := storeWithBaseReads(t)
			alter(t, store, baseReadRow, 2001, "["+pull("201", currentFence, c.inside)+"]")
			if c.table != "" {
				alter(t, store, `insert into base_merge_read_outcomes (outbox_id, repo, number, outcome) values (2001, 'acme/widgets', 201, $1)`, c.table)
			}
			o := rehearse(t, store, options{}, "base reads")
			if strings.Contains(o.everything(), "still owed an answer") {
				t.Error("the check says that a target with an outcome is owed an answer")
			}
			held := "base_merge_read_outcomes: 1 stored (FIX-1), hold"
			if c.inside != "" {
				held = "base_merge_read.outcome: 1 stored, hold"
			}
			requireRefused(t, o, "base reads", held)
		})
	}
}

func TestATargetWithoutAnOutcomeStandsInItsRequestAlone(t *testing.T) {
	t.Parallel()
	store := storeWithBaseReads(t)
	alter(t, store, baseReadRow, 2001, "["+pull("201", currentFence, "")+"]")
	for name, c := range map[string]struct{ row, code, constraint, column string }{
		"a target beside no request":     {"(2002, 'acme/widgets', 201, 'no_answer')", "23503", "base_merge_read_outcomes_outbox_id_fkey", ""},
		"a target without an outcome":    {"(2001, 'acme/widgets', 201, null)", "23502", "", "outcome"},
		"a target with an empty outcome": {"(2001, 'acme/widgets', 201, '')", "23514", "base_merge_read_outcomes_outcome_check", ""},
	} {
		err := storesServer(t).on(store, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, "insert into base_merge_read_outcomes (outbox_id, repo, number, outcome) values "+c.row)
			return err
		})
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != c.code || refused.ConstraintName != c.constraint || refused.ColumnName != c.column {
			t.Errorf("%s: error %v; want PostgreSQL to refuse it with %s for %s%s", name, err, c.code, c.constraint, c.column)
		}
	}
	o := rehearse(t, store, options{given: recorded(t, store, []int64{outcomesVersion})}, "base reads")
	requireRefused(t, o, "base reads", "FIX: 1 target(s) are still owed an answer, and the new daemon never asks for them again (0 more are not current)", "FIX-1")
}

func TestQueuedBaseWorkOfAnotherBuildIsRefused(t *testing.T) {
	t.Parallel()
	store := storeWithBaseReads(t)
	alter(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('base_recheck', 'FIX', '{"repo": "acme/widgets", "branch": "main", "moved": [{"repo": "acme/widgets", "number": 201, "issue": "FIX-1", "branch": "b"},
			{"repo": "acme/widgets", "number": 999, "issue": "FIX-2", "branch": "b"}]}', 0, now(), ''),
		('base_settlement', 'FIX-1', '{}', 0, now(), '')`)
	o := rehearse(t, store, options{}, "read")
	requireRefused(t, o, "base reads", "base_recheck: 1 stored that name 1 pull request(s) still on that base and 1 no longer on it (FIX-1), hold")
	requireRefused(t, o, "base reads", "base_settlement: 1 stored beside 0 open forward_merge_read of any issue (FIX-1), hold", "Empty queues do not prove it")
	requireRefused(t, o, "read", "base_settlement", "FIX-1")
}

func TestCopiesOfOneReceiptCountOnceAndMustAgree(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ inside, says string }{
		"they agree":    {"answered", "1 outcome(s) inside a queued row are copies of a row of the table, and count once"},
		"they disagree": {"no_answer", "finding: 1 finished read(s) stand with one outcome in the table and with another in their request: FIX-1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := storeWithBaseReads(t)
			alter(t, store, baseReadRow, 2001, "["+pull("201", currentFence, c.inside)+", "+pull("202", currentFence, "")+"]")
			alter(t, store, `insert into base_merge_read_outcomes (outbox_id, repo, number, outcome) values (2001, 'acme/widgets', 201, 'answered')`)
			o := rehearse(t, store, options{}, "base reads")
			if !strings.Contains(o.stdout, c.says) {
				t.Errorf("the output does not say %q", c.says)
			}
			requireRefused(t, o, "base reads", "FIX: 1 target(s) are still owed an answer", "FIX-1")
			if strings.Contains(o.stdout, "base_merge_read.outcome: ") {
				t.Error("the check counts a copy of a receipt as another receipt")
			}
		})
	}
}

func TestAReceiptThatIsLostIsFoundThoughItsPullRequestStays(t *testing.T) {
	t.Parallel()
	store := storeWithBaseReads(t)
	alter(t, store, baseReadRow, 2001, "["+pull("201", currentFence, "")+"]")
	alter(t, store, `insert into base_merge_read_outcomes (outbox_id, repo, number, outcome) values (2001, 'acme/widgets', 201, 'no_answer')`)
	o := rehearse(t, store, losing("delete from base_merge_read_outcomes;"), "base reads")
	requireRefused(t, o, "base reads", "1 receipt(s) of finished base reads do not stand as they stood, so their reads would be repeated", "FIX-1")
	requireRefused(t, o, "diff", "base_merge_read_outcomes deleted: 1 row(s)", "no reviewed change explains it")
}

func TestAnEmptyTableOfOutcomesAndAnUnknownVersionAreTwoFindings(t *testing.T) {
	t.Parallel()
	const table = "the new daemon does not know the table base_merge_read_outcomes, which holds 0 row(s) of 0 open request(s)"
	const version = "the new daemon does not know version 20261225192954, which this store holds"
	for name, c := range map[string]struct {
		sql  string
		says []string
	}{
		"both":              {"", []string{table, version}},
		"the table alone":   {"delete from schema_version where version = 20261225192954", []string{table}},
		"the version alone": {"drop table base_merge_read_outcomes", []string{version}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := storeWithBaseReads(t)
			if c.sql != "" {
				alter(t, store, c.sql)
			}
			o := rehearse(t, store, options{}, "read")
			if want := fmt.Sprintf("legion-store-check: REFUSED: %d finding(s)", len(c.says)); o.last() != want {
				t.Errorf("last line %q, want %q", o.last(), want)
			}
			for _, says := range c.says {
				requireRefused(t, o, "versions", says)
			}
		})
	}
}

func TestABaseReadThatCannotBeReadIsNoPass(t *testing.T) {
	t.Parallel()
	store := storeWithBaseReads(t)
	alter(t, store, baseReadRow, 2001, `[{"repo": "acme/widgets", "number": 201, "fence": "`+planted+`"}]`)
	o := rehearse(t, store, options{}, "base reads")
	requireRefused(t, o, "base reads", "1 queued base read(s) cannot be read")
	requireNothingPlanted(t, o)
}

func TestAComparisonOfAPullRequestThatMovedOnIsHeldAsWell(t *testing.T) {
	t.Parallel()
	const read = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('forward_merge_read', 'FIX-1', jsonb_build_object('id', 'read-1', 'generation', 1,
		'task', 'default', 'repo', 'acme/widgets', 'number', 101, 'baseBranch', $1::text, 'from', repeat('1', 40), 'head', repeat($2::text, 40)), 0, now(), '')`
	const counted = "forward_merge_read: 2 stored (FIX-1), hold"
	t.Run("in a store without other base work", func(t *testing.T) {
		t.Parallel()
		store := seededStore(t)
		alter(t, store, read, "main", "9")
		alter(t, store, read, "release", "2")
		requireRefused(t, rehearse(t, store, options{}, "base reads"), "base reads", counted)
	})
	t.Run("beside other base work", func(t *testing.T) {
		t.Parallel()
		store := storeWithBaseReads(t)
		alter(t, store, read, "main", "9")
		alter(t, store, read, "release", "2")
		o := rehearse(t, store, options{}, "base reads")
		requireRefused(t, o, "base reads", counted)
		if strings.Contains(o.stdout, "no base work is queued,") {
			t.Error("the check says that no base work is queued beside two queued comparisons")
		}
	})
}

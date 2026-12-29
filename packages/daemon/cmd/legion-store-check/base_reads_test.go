package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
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
	owedLine     = "FIX: 1 target(s) are still owed an answer, and the new daemon never asks for them again (1 more are not current)"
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
	o := checkStore(t, store, options{})
	requireRefused(t, o, "base reads", owedLine, "FIX-1")
	requireRefused(t, o, "versions", "the new daemon does not know version 20261225192954, which this store holds")
	requireRefused(t, o, "versions", "base_merge_read_outcomes", "3 row(s) of 1 open request(s)")
	requireRefused(t, o, "read", "base_merge_read")
	const counted = "outcomes in the table: answered=1 no_answer=1 superseded=1; outcomes inside queued rows: answered=1 no_answer=0 superseded=0; " +
		"targets owed an answer: 1 current, 1 not current; queued rows: base_merge_read=2 base_recheck=0 base_settlement=0"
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
			o := checkStore(t, store, options{})
			if strings.Contains(o.everything(), "still owed an answer") {
				t.Error("the check says that a target with an outcome is owed an answer")
			}
			held := "base_merge_read_outcomes: 1 stored, UNSURE"
			if c.inside != "" {
				held = "base_merge_read.outcome: 1 stored, UNSURE"
			}
			requireRefused(t, o, "base reads", held)
		})
	}
}

func TestQueuedBaseWorkOfAnotherBuildIsRefused(t *testing.T) {
	t.Parallel()
	store := storeWithBaseReads(t)
	alter(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('base_recheck', 'FIX', '{"repo": "acme/widgets", "branch": "main", "moved": []}', 0, now(), ''),
		('base_settlement', 'FIX-1', '{}', 0, now(), '')`)
	o := checkStore(t, store, options{})
	requireRefused(t, o, "base reads", "base_recheck: 1 stored, UNSURE")
	requireRefused(t, o, "base reads", "base_settlement: 1 stored, UNSURE")
	requireRefused(t, o, "read", "base_settlement", "FIX-1")
}

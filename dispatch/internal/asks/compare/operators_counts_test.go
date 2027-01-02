package compare

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheOperatorsCountsAreRight(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "..", "docs", "site", "src", "content", "docs", "dispatch", "server", "ask-comparison.md"))
	if err != nil {
		t.Fatal(err)
	}
	queries := regexp.MustCompile("(?s)```sql\n(.*?)```").FindAllStringSubmatch(string(page), -1)
	if len(queries) != 2 {
		t.Fatalf("the page holds %d queries, want the count and the draw", len(queries))
	}
	w := newWorld(t)
	w.exec(`
		create function pg_temp.checked(id uuid, at timestamptz, session text, outcome text, reason text, detail jsonb) returns void language sql as $f$
			insert into near_copy_checks (id, created_at, kind, project_key, issue_key, actor_kind, actor_id, outcome, reason, force, detail, title, spec_sha256, refuse_score, nudge_score)
			values (id, at, 'ask', 'DEMO', 'DEMO-41', 'session', session, outcome, reason, outcome = 'forced', detail, '', '', 0, 0)
		$f$;
		select pg_temp.checked(id::uuid, now() - ago::interval, session, 'refused', null, '{"question": "A question"}')
		from (values
			('00000001-0000-4000-8000-000000000000', '5 hours', 'one'),
			('00000002-0000-4000-8000-000000000000', '4 hours', 'one'),
			('00000003-0000-4000-8000-000000000000', '3 hours', 'one'),
			('00000004-0000-4000-8000-000000000000', '3 hours', 'late'),
			('00000005-0000-4000-8000-000000000000', '15 days', 'one'),
			('00000006-0000-4000-8000-000000000000', '2 hours', 'both'),
			('00000007-0000-4000-8000-000000000000', '119 minutes', 'both')
		) refusals (id, ago, session);
		select pg_temp.checked(gen_random_uuid(), now() - ago::interval, session, 'forced', null, detail::jsonb)
		from (values
			('{"refusal": "00000001-0000-4000-8000-000000000000"}', '280 minutes', 'one'),
			('{"refusal": "00000001-0000-4000-8000-000000000000"}', '270 minutes', 'one'),
			('{"refusal": "00000002-0000-4000-8000-000000000000"}', '230 minutes', 'one'),
			('{}', '170 minutes', 'one'),
			('{}', '170 minutes', 'another'),
			('{}', '110 minutes', 'late'),
			('{"refusal_unknown": true}', '175 minutes', 'late'),
			('{}', '119 minutes 30 seconds', 'both'),
			('{"refusal": "00000007-0000-4000-8000-000000000000"}', '118 minutes', 'both')
		) forces (detail, ago, session);
		select pg_temp.checked(gen_random_uuid(), now(), 'one', 'not_made', reason, '{}')
		from unnest(array['time', 'unread', 'search', 'model', 'unrecorded', 'private', 'off', 'off']) reason;
		insert into near_copy_checks (created_at, project_key, actor_kind, actor_id, outcome, force, title, spec, spec_sha256, refuse_score, nudge_score)
		values (now() - interval '175 minutes', 'DEMO', 'session', 'one', 'refused', false, 'A near copy', '', '', 0, 0)`)

	type key struct{ outcome, reason string }
	type counts struct{ comparisons, forced int }
	got := map[key]counts{}
	counted, err := w.database.Pool.Query(t.Context(), queries[0][1])
	if err != nil {
		t.Fatal(err)
	}
	var outcome, reason *string
	var c counts
	if _, err := pgx.ForEachRow(counted, []any{&outcome, &reason, &c.comparisons, &c.forced}, func() error {
		var k key
		if outcome != nil {
			k.outcome = *outcome
		}
		if reason != nil {
			k.reason = *reason
		}
		got[k] = c
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := map[key]counts{
		{"refused", ""}: {6, 5}, {"forced", ""}: {9, 0},
		{"not_made", "time"}: {1, 0}, {"not_made", "unread"}: {1, 0}, {"not_made", "search"}: {1, 0}, {"not_made", "model"}: {1, 0},
		{"not_made", "unrecorded"}: {1, 0}, {"not_made", "private"}: {1, 0}, {"not_made", "off"}: {2, 0},
	}
	if !maps.Equal(got, want) {
		t.Errorf("the count gives %v, want %v", got, want)
	}

	drawn := func() int {
		t.Helper()
		rows, err := w.database.Pool.Query(t.Context(), queries[1][1])
		if err != nil {
			t.Fatal(err)
		}
		refusals, err := pgx.CollectRows(rows, pgx.RowToMap)
		if err != nil {
			t.Fatal(err)
		}
		return len(refusals)
	}
	if count := drawn(); count != 6 {
		t.Errorf("the draw gives %d refusals, want the 6 of the last 14 days", count)
	}
	w.exec(`
		insert into near_copy_checks (kind, project_key, issue_key, actor_kind, actor_id, outcome, force, detail, title, spec_sha256, refuse_score, nudge_score)
		select 'ask', 'OTHER', 'OTHER-1', 'session', 'one', 'refused', false, '{"question": "A question"}', '', '', 0, 0 from generate_series(1, 50)`)
	if count := drawn(); count != 40 {
		t.Errorf("the draw gives %d of 56 refusals, want 40", count)
	}
	w.exec(`update projects set owner = 'dana@example.com', visibility = 'private' where key = 'OTHER'`)
	if count := drawn(); count != 6 {
		t.Errorf("the draw gives %d refusals beside those of a private project, want 6", count)
	}
}

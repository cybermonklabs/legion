package main

import (
	"fmt"
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func seedReleaseFill(t *testing.T, db *store.Store, documents int) {
	t.Helper()
	migrateSQL(t, db, migrateProject)
	migrateSQL(t, db, `with seeded as (
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			select ('00000000-0000-0000-0000-' || lpad(n::text, 12, '0'))::uuid,
			'REL-1', 'REL', 'doc-' || n, 'doc-' || n || '.md', 'doc', false, '{"kind":"session","id":"old"}'
			from generate_series(1, $1::int) n returning id
		)
		insert into artifact_versions (artifact_id, number, created_at, markdown)
		select id, 1, '2026-10-01 UTC', 'The document' from seeded`, documents)
	migrateSQL(t, db, `delete from artifact_version_counts`)
}

const (
	releaseFillAsk      = "7d1c0000-0000-4000-8000-000000000001"
	releaseFillReply    = "7d1c0000-0000-4000-8000-0000000000c1"
	releaseFillStep     = "7d1c0000-0000-4000-8000-0000000000d1"
	releaseFillAnswerAt = "2026-10-02T00:00:00Z"
	releaseFillNodes    = `select count(*) from graph_nodes where (kind, id) in (
		select 'issue', key from issues where key = 'REL-1'
		union all select 'artifact', ref_key from artifacts where issue_key = 'REL-1'
		union all select 'ask', $1::text)`
)

func seedReleasePassWork(t *testing.T, db *store.Store) int64 {
	t.Helper()
	migrateSQL(t, db, `
		insert into asks (id, issue_key, author, question, state, answer, created_at)
		values ($1::uuid, 'REL-1', '{"kind":"user","id":"operator@example.com"}', 'Ship it?', 'answered',
			jsonb_build_object('user', 'operator@example.com', 'selected', jsonb_build_array('ship'), 'at', $2::text),
			'2026-10-01 UTC')`, releaseFillAsk, releaseFillAnswerAt)
	migrateSQL(t, db, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select issue_key, 1, 'ask.opened', author,
			jsonb_build_object('id', id, 'issue_key', issue_key, 'author', author, 'question', question, 'state', 'open'),
			false, created_at from asks where id = $1::uuid`, releaseFillAsk)
	answered := migrateRead[int64](t, db, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select issue_key, 2, 'ask.answered', '{"kind":"user","id":"operator@example.com"}',
			jsonb_build_object('id', id, 'answer', answer), false, $2::timestamptz
		from asks where id = $1::uuid returning id`, releaseFillAsk, releaseFillAnswerAt)
	migrateSQL(t, db, `
		insert into comments (id, issue_key, ask_id, author, body, turn, created_at)
		values ($1::uuid, 'REL-1', $2::uuid, '{"kind":"user","id":"operator@example.com"}', 'Ship it.', 'human', '2026-10-03 UTC')`,
		releaseFillReply, releaseFillAsk)
	migrateSQL(t, db, `
		update issues set last_seq = 2, last_event_at = '2026-10-02 UTC', last_event_at_seq = 2 where key = 'REL-1';
		delete from issue_last_event where key = 'REL-1'`)
	migrateSQL(t, db, `delete from person_answers where ask_id = $1::uuid`, releaseFillAsk)
	if !migrateRead[bool](t, db, `
		select not exists (select from issue_last_event where key = 'REL-1')
			and not exists (select from person_answers where ask_id = $1::text::uuid)
			and (`+releaseFillNodes+`) = 0`, releaseFillAsk) {
		t.Fatal("the release fills must start with the seeded projections and graph nodes absent")
	}
	migrateSQL(t, db, `
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('step', $1, 'step', 'project', 'live', '{"task":"build","generation":2,"started_at":"2026-10-02T00:00:00Z"}',
			'2026-10-02 UTC', '{"kind":"session","id":"old"}', 0)`, releaseFillStep)
	migrateSQL(t, db, `
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', $1, 'part_of', 'issue', 'REL-1', '2026-10-02 UTC', '{"kind":"session","id":"old"}', 0)`, releaseFillStep)
	migrateSQL(t, db, `
		delete from workflow_step_order;
		update workflow_step_fill set after_id = '', done = false`)
	if !migrateRead[bool](t, db, `
		select not done and not exists (select from workflow_step_order)
			and not exists (select from workflow_step_groups) and not exists (select from workflow_step_counts)
		from workflow_step_fill where singleton`) {
		t.Fatal("the workflow step order fill must start undone with the seeded run in no table of its order")
	}
	migrateSQL(t, db, fmt.Sprintf(`
		create schema release_witness;
		create table release_witness.effects (effect text not null, verb text not null, item text not null);
		create function release_witness.effect() returns trigger language plpgsql as $$
		declare changed jsonb := case when tg_op = 'DELETE' then to_jsonb(old) else to_jsonb(new) end;
		begin
			if changed->>tg_argv[1] = tg_argv[2]
				and (tg_nargs = 4 or changed->>'kind' = tg_argv[4]) then
				insert into release_witness.effects values (tg_argv[0], tg_op, changed->>tg_argv[3]);
			end if;
			return null;
		end $$;
		create trigger release_witness_effect after insert or update or delete on issue_last_event
			for each row execute function release_witness.effect('issue-last-event', 'key', 'REL-1', 'key');
		create trigger release_witness_effect after insert or update or delete on person_answers
			for each row execute function release_witness.effect('person-answers', 'ask_id', '%[1]s', 'item');
		create trigger release_witness_effect after insert or update or delete on graph_tuples
			for each row execute function release_witness.effect('decisions-node', 'from_id', '%[1]s', 'to_id', 'state');`, releaseFillAsk))
	return answered
}

func requireReleaseFillEffects(t *testing.T, db *store.Store, answered int64) {
	t.Helper()
	got := migrateRead[map[string]int](t, db, `
		select coalesce(jsonb_object_agg(effect, n), '{}'::jsonb) from (
			select effect || '/' || verb || '/' || item as effect, count(*) as n
			from release_witness.effects group by effect, verb, item
		) counts`)
	want := map[string]int{
		"issue-last-event/INSERT/REL-1":                1,
		"person-answers/INSERT/" + releaseFillAnswerAt: 1,
		"person-answers/INSERT/" + releaseFillReply:    1,
		"decisions-node/INSERT/live":                   1,
	}
	if !maps.Equal(got, want) {
		t.Errorf("committed release effects = %v, want %v", got, want)
	}
	if !migrateRead[bool](t, db, `
		select count(*) = 1 and bool_and(project_key = 'REL' and last_event_id = $1)
		from issue_last_event where key = 'REL-1'`, answered) {
		t.Error("the filled issue_last_event must name REL-1's answered event and project")
	}
	if !migrateRead[bool](t, db, `
		select count(*) = 2 and bool_and(login = 'operator@example.com' and issue_key is not distinct from 'REL-1'
			and document_issue_key is null and project_key is not distinct from 'REL' and not act_recorded and token_name is null
			and case when event_id is not null then event_id = $2 and item = '`+releaseFillAnswerAt+`'
				and at = '2026-10-02 UTC' and reply_id is null
			else reply_id = '`+releaseFillReply+`'::uuid and item = '`+releaseFillReply+`'
				and at = '2026-10-03 UTC' end)
		from person_answers where ask_id = $1::uuid`, releaseFillAsk, answered) {
		t.Error("person_answers must hold exactly the seeded answer and user reply with their owners and sources")
	}
	if got := migrateRead[int](t, db, releaseFillNodes, releaseFillAsk); got != 4 {
		t.Errorf("the seeded issue, two documents and ask have %d graph nodes, want 4", got)
	}
	if !migrateRead[bool](t, db, `
		select count(*) = 1 and bool_and(to_kind = 'value' and to_id = 'live' and asserted
			and at = '2026-10-01 UTC' and who = '{"kind":"user","id":"operator@example.com"}'::jsonb)
		from graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'state'`, releaseFillAsk) {
		t.Error("the ask's graph node must be stated live once, by the ask's author when it was asked")
	}
	if !migrateRead[bool](t, db, `
		select count(*) = 1 and bool_and(id = $1 and issue = 'REL-1' and task = 'build' and generation = 2
			and started = '2026-10-02T00:00:00000000000') from workflow_step_order`, releaseFillStep) {
		t.Error("workflow_step_order must hold exactly the seeded run, in its task and at its start")
	}
	if !migrateRead[bool](t, db, `
		select (select count(*) = 1 and bool_and(issue = 'REL-1' and task = 'build' and runs = 1 and id = $1) from workflow_step_groups)
			and (select count(*) = 1 and bool_and(issue = 'REL-1' and runs = 1) from workflow_step_counts)`, releaseFillStep) {
		t.Error("the workflow step order must count the seeded run once in its task and once in its issue")
	}
}

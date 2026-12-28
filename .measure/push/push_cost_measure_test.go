package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const pushCostRepo = "acme/gadgets"

// pushCostHelpers give pull request n its head and its issue. One pull request in 300 belongs to the private project.
const pushCostHelpers = `
create or replace function measure_sha(n bigint, k text) returns text language sql immutable as $$ select md5('h' || n || k) || substr(md5(k || n), 1, 8) $$;
create or replace function measure_issue(n bigint) returns text language sql immutable as $$
	select case when n % 300 = 0 then 'PRIV' when n % 10 < 7 then 'VIS' when n % 10 < 9 then 'VISB' else 'VISC' end || '-' || (1 + n % 40) $$;
create or replace function measure_rank(n bigint) returns jsonb language sql immutable as $$
	select jsonb_build_object('known', true, 'has_issue', true, 'issue_key', measure_issue(n), 'project', split_part(measure_issue(n), '-', 1), 'priority', 2, 'board_rank', 'a0' || n,
		'ranked', jsonb_build_object('Own', jsonb_build_object('Issue', measure_issue(n), 'Priority', 2, 'Rank', 'a0' || n), 'Effective', jsonb_build_object('Issue', measure_issue(n), 'Priority', 2, 'Rank', 'a0' || n))) $$`

const pushCostProjects = `
insert into projects (key, name, default_assignee, visibility, owner, default_repo) values
	('VIS', 'Visible', 'alice@example.com', 'public', null, 'acme/gadgets'), ('VISB', 'Visible B', 'alice@example.com', 'public', null, null),
	('VISC', 'Visible C', 'alice@example.com', 'public', null, null), ('PRIV', 'Private', 'alice@example.com', 'private', 'alice@example.com', null);
insert into issues (key, project_key, number, title, status, created_by, rank, repo)
	select p || '-' || n, p, n, 'Work ' || n, 'todo', '{"kind":"system","id":"test"}', p || '-' || n, 'acme/gadgets' from unnest(array['VIS', 'VISB', 'VISC', 'PRIV']) p, generate_series(1, 40) n;
insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('acme/gadgets', 'main', 'x', '{}', now());
insert into issue_external_links (issue_key, url, kind) select 'VISB-7', 'https://github.com/acme/gadgets/pull/' || n, 'pull_request' from generate_series(<first_linked>, <last_linked>) n`

// pushCostIssues stores the issues that no pull request here names, without what their triggers keep for a search.
const pushCostIssues = `
insert into projects (key, name, default_assignee, visibility) select 'OT' || chr(64 + n), 'Other ' || n, 'alice@example.com', 'public' from generate_series(1, 22) n;
insert into issues (key, project_key, number, title, status, created_by, rank, repo)
	select p.key || '-' || n, p.key, n, 'Work ' || n, 'todo', '{"kind":"system","id":"test"}', p.key || '-' || n, case when n % 7 < 3 then 'acme/gadgets' end
	from projects p cross join lateral generate_series(41, 40 + case when p.key = 'VIS' then <largest_project> else <other_project> end) n`

// pushCostLinks stores links to the issues and the pull requests of other repositories, which a read of the claims can meet.
const pushCostLinks = `
insert into issue_external_links (issue_key, url, kind)
	select 'VIS-' || (1 + n % 40), 'https://github.com/acme/other/' || case when n % 2 = 0 then 'pull/' else 'issues/' end || n, 'url' from generate_series(1, <links>) n`

const pushCostKeyColumns = `target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties, source_rule_required, words_unread`

// pushCostOthers stores the pull requests that no write names, and their rows in the largest tables, with the keys that
// the triggers give such a row, because the triggers take milliseconds for each row. requireKeys compares a sample. Their
// words are unread, since neither a delivery row nor a read of the reconciliation has stored them.
const pushCostOthers = `
create table measure_others as select n, n <= <pulls> * 4 / 5 as merged, measure_issue(n) as issue, split_part(measure_issue(n), '-', 1) as project, measure_sha(n, '') as sha
	from generate_series(1, <pulls>) n;
insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at, facts_at, attribution_rule,
	merge_commit_sha, merged_at, attribution_complete, commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, ci_head_version,
	item_claim_issue_keys, item_claims_unread, item_own_claimed, item_words_unread, <keys>)
select 'acme/gadgets', n, sha, 'legion/work-' || n, 'main', case when merged then 'merged' else 'open' end, issue, 'title_body', issue || ': the work of ' || n,
	'https://github.com/acme/gadgets/pull/' || n, now() - interval '1 day', now(), now(), 1, case when merged then measure_sha(n, 'm') else '' end,
	case when merged then now() - interval '1 day' end, true, '{}', '{}', sha, 'main', 1, 1,
	array[issue], false, true, true, array[project], false, '{}', '{}', false, '{}', true, true from measure_others;
insert into pull_request_items (repo, number, item_claim_issue_keys, item_claims_unread, item_own_claimed, item_words_unread, <keys>)
select 'acme/gadgets', n, array[issue], false, true, true, array[project], false, '{}', '{}', false, '{}', true, true from measure_others;
insert into pull_request_item_heads (repo, number, head_sha, head_ref, <keys>)
select 'acme/gadgets', n, sha, 'legion/work-' || n, array[project], false, '{}', '{}', false, '{}', true, true from measure_others;
insert into merge_window_events (repo, number, head, kind, source, event_at, <keys>)
select 'acme/gadgets', n, sha, 'read', 'dispatch', now() - k * interval '1 minute', array[project], false, '{}', '{}', false, '{}', true, true from measure_others, generate_series(1, 7) k;
insert into ci_merged_head_runs (repo, head_sha, check_key, name, check_run_id, status, conclusion, url, app_id, observed_at, pull_request, source, <keys>)
select 'acme/gadgets', sha, 'k' || k, 'c' || k, k, 'completed', 'success', 'u', '1', 'x', n, 'github', array[project], false, '{}', '{}', false, '{}', true, true from measure_others, generate_series(1, 18) k;
insert into pull_request_window_facts (repo, number, head_sha, <keys>)
select 'acme/gadgets', n, sha, array[project], false, '{}', '{}', false, '{}', true, true from measure_others where n % 5 < 2;
insert into branch_commits (repo, branch, sha, on_branch, <keys>)
select 'acme/gadgets', 'main', sha, false, array[project], false, '{}', '{}', false, '{}', true, true from measure_others where n % 3 < 2;
drop table measure_others`

// pushCostRowsOf stores the rows about the pull requests from <from> to <to>: production's largest count of each table
// for <largest> = true, and else what a pull request has there in the mean.
const pushCostRowsOf = `
insert into pull_request_former_heads (repo, number, head_sha, event_at)
	select 'acme/gadgets', n, measure_sha(n, 'former' || k), now() - k * interval '1 hour' from generate_series(<from>, <to>) n, generate_series(1, case when <largest> then <former> else 1 end) k;
insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
	select 'acme/gadgets', n, measure_sha(n, 'former' || k), '{}', '{}' from generate_series(<from>, <to>) n, generate_series(1, case when <largest> then <window_checks> else 1 end) k on conflict do nothing;
insert into commit_pull_reads (repo, sha, not_before)
	select 'acme/gadgets', measure_sha(n, 'former' || k), now() from generate_series(<from>, <to>) n, generate_series(1, <commit_reads>) k where <largest>;
insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
	select 'acme/gadgets', measure_sha(n, 'former' || k), measure_sha(n, 'merge' || k), false, now() from generate_series(<from>, <to>) n, generate_series(1, 11) k where <largest>;
insert into merge_bot_outcomes (repo, number, head, kind, ended_at)
	select 'acme/gadgets', n, measure_sha(n, 'former' || k), 'landed', now() from generate_series(<from>, <to>) n, generate_series(1, 5) k where <largest>;
insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
	select 'acme/gadgets', n, 'reviewer' || k, n * 10 + k, 'APPROVED', measure_sha(n, 'former1'), now() from generate_series(<from>, <to>) n, generate_series(1, case when <largest> then 3 else 1 end) k;
insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo)
	select 'acme/gadgets', n, measure_sha(n, 'former1'), '', false from generate_series(<from>, <to>) n on conflict do nothing;
insert into pull_request_window_facts (repo, number, head_sha) select 'acme/gadgets', n, measure_sha(n, 'former1') from generate_series(<from>, <to>) n on conflict do nothing;
insert into branch_commits (repo, branch, sha, on_branch) select 'acme/gadgets', 'main', measure_sha(n, 'former1'), false from generate_series(<from>, <to>) n;
insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits, ended_at)
	select 'acme/gadgets', md5('staging' || p.place || '/' || k)::uuid, md5('group' || k)::uuid, 'x', (select jsonb_agg(jsonb_build_object('number', m)) from generate_series(p.lowest, least(p.lowest + 5, <to>)) m), measure_sha(p.lowest, 's' || k), '[]', now()
	from (select l as lowest, l as place from generate_series(<from>, <to>, 6) l) p, generate_series(1, 31) k where <largest>;
insert into merge_bot_tells (repo, number, head, staging)
	select 'acme/gadgets', n, measure_sha(n, 'former' || k), md5('staging' || (<from> + (n - <from>) / 6 * 6) || '/' || k)::uuid from generate_series(<from>, <to>) n, generate_series(1, 14) k where <largest>;
insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
	select 'acme/gadgets', md5('staging' || (<from> + (n - <from>) / 6 * 6) || '/' || k)::uuid, n, measure_sha(n, 'former' || k), '', 'x', 1, 'x' from generate_series(<from>, <to>) n, generate_series(1, 13) k where <largest>`

// pushCostBulkOf stores the rows of the two largest tables with the keys that the pull request's item holds. Each of its 31
// stagings has stored a window event already.
const pushCostBulkOf = `
insert into merge_window_events (repo, number, head, kind, source, event_at, <keys>)
	select i.repo, i.number, h.head_sha, 'read', 'dispatch', now() - k * interval '1 minute', <item_keys>
	from pull_request_items i join pull_request_heads h on h.repo = i.repo and h.number = i.number, generate_series(1, case when <largest> then greatest(1, <window_events> - 31) else 7 end) k where i.number between <from> and <to>;
insert into ci_merged_head_runs (repo, head_sha, check_key, name, check_run_id, status, conclusion, url, app_id, observed_at, pull_request, source, <keys>)
	select i.repo, h.head_sha, 'k' || k, 'c' || k, k, 'completed', 'success', 'u', '1', 'x', i.number, 'github', <item_keys>
	from pull_request_items i join pull_request_heads h on h.repo = i.repo and h.number = i.number, generate_series(1, case when <largest> then <head_runs> else 18 end) k where i.number between <from> and <to>`

// pushCostLists chooses the pull requests of each batch: four of the large ones in the first <batches>, whose sizes have
// production's median, 95th percentile and maximum, and none of them in the batches of the day that is read.
const pushCostLists = `
create table measure_lists as
select s.i, o.k, (case when s.i <= <batches> and o.k <= 4 then (array[<named>])[o.k]
		else 1 + ((s.i::bigint * (<pulls> - least(700, <pulls> * 4 / 5)) / (<batches> + <day>)) + (o.k::bigint * 7919 + s.i * 31) % least(700, <pulls> * 4 / 5)) % <pulls> end)::integer as n
from (select i, case when i <= <batches> then greatest(8, least(572, round(103 * exp(0.774 * sqrt(-2 * ln(random(1, 999999) / 1000000.0)) * cos(2 * pi() * random())))))::integer
		else 103 + (i - <batches>) * 265 / <day> end as size from generate_series(1, <batches> + <day>) i) s
cross join lateral generate_series(1, least(s.size, <pulls> / 2)) o(k);
create index on measure_lists (i);
analyze measure_lists`

const pushCostBatches = `
insert into merge_bot_groups (repo, id, pass_at, judgement, base_sha, members, size, left_out, mode, waits, verdicts)
select 'acme/gadgets', md5('group' || l.i)::uuid,
	case when l.i <= <batches> then now() - interval '1 day' * (1 + l.i % 20) else date_trunc('day', now() at time zone 'utc') at time zone 'utc' - interval '40 days' + (l.i - <batches>) * interval '2 minutes' end,
	l.i, measure_sha(l.i, 'b'),
	coalesce(jsonb_agg(jsonb_build_object('number', l.n, 'head', measure_sha(l.n, ''), 'rank', measure_rank(l.n)) order by l.k) filter (where l.k % 5 = 1), '[]'), count(*) filter (where l.k % 5 = 1),
	coalesce(jsonb_agg(jsonb_build_object('number', l.n, 'head', measure_sha(l.n, ''), 'rank', measure_rank(l.n), 'reason', 'not_green', 'check', 'build') order by l.k) filter (where l.k % 5 <> 1), '[]'),
	'on', '', '[]'
from measure_lists l where l.i > <after> and l.i <= <after> + 50 group by l.i`

const pushCostQueueReads = `
insert into merge_bot_queue_reads (repo, read_at, groups, entries)
select 'acme/gadgets', now() - r.i * interval '1 minute', '[]', (select jsonb_agg(jsonb_build_object('number', case when r.i <= <queue_reads_of> and k <= 4 then (array[<named>])[k]
		else 1 + (r.i * 37 + k * 7919) % <pulls> end, 'head', measure_sha(k, ''), 'position', k)) from generate_series(1, r.size) k)
from (select i, greatest(4, least(194, round(8 * exp(1.1 * sqrt(-2 * ln(random(1, 999999) / 1000000.0)) * cos(2 * pi() * random())))))::integer as size from generate_series(1, <queue_reads>) i) r`

// pushCostNewRows stores a row in each table that can name pull request <number>, whose head is <commit>, before it is stored.
const pushCostNewRows = `
insert into ci_check_maps (repo, commit_sha, blob_sha, apps) values ('acme/gadgets', '<commit>', '<commit>', '{}');
insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
	values (<number>, 1, 'acme/gadgets', '<commit>', now(), now(), 1, 1, 'x', true);
insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
	values (<number>, 'acme/gadgets', '<commit>', <number>, 1, 'completed', now(), now(), 1, 1, 'x');
insert into ci_check_runs (check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
	values (<number>, 'acme/gadgets', '<commit>', now(), now(), 1, 1, 'x', true);
insert into ci_check_suites (check_suite_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
	values (<number>, 'acme/gadgets', '<commit>', now(), now(), 1, 1, 'x', true);
insert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
	values ('acme/gadgets', 1, '<commit>', 'x', true, now(), now(), 1, 1, 'x');
insert into branch_commits (repo, branch, sha, on_branch) values ('acme/gadgets', 'main', '<commit>', false);
insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ('acme/gadgets', '<commit>', '<commit>', false, now());
insert into commit_pull_reads (repo, sha, not_before) values ('acme/gadgets', '<commit>', now());
insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
	values ('acme/gadgets', <number>, 'pr_checks', <number>, '<commit>', now(), now(), 'x');
insert into delivery_run_jobs (repo, run_id, name) values ('acme/gadgets', <number>, 'x');
insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/gadgets', '<commit>', 'gh-readonly-queue/main/pr-<number>-aa', 'x');
insert into merge_window_events (repo, number, kind, source, event_at) values ('acme/gadgets', <number>, 'x', 'github', now());
insert into merge_window_label_writes (repo, number, head, action, outcome) values ('acme/gadgets', <number>, '<commit>', 'add', 'written');
insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
	values ('acme/gadgets', <number>, 'x', <number>, 'APPROVED', '<commit>', now())`

// pushCostStarted are the tables whose fill the server starts before it fills the claims of a head.
const pushCostStarted = `'agent_sessions', 'session_titles', 'artifact_versions', 'artifacts', 'asks', 'comments', 'messages', 'broadcasts', 'check_results', 'check_result_retractions',
	'handoffs', 'definitions', 'going_requests', 'going_runs', 'going_plans', 'going_plan_rows', 'going_request_posts', 'going_events', 'going_run_steps', 'going_run_events',
	'comment_deliveries', 'message_deliveries', 'events'`

// pushCostUnfill takes the keys away from the rows that name a pull request from <from> to <to>, as the release before
// stored them, and leaves the progress that the server has when it comes to the claims of the heads.
const pushCostUnfill = `
do $$ declare r record; begin
	for r in select c.relname, n.attname as named, string_agg(format('%I = null', a.attname), ', ') as emptied
		from pg_class c join pg_attribute a on a.attrelid = c.oid
		join pg_attribute n on n.attrelid = c.oid and n.attname in ('number', 'pull_request') and n.atttypid = 'integer'::regtype
		where c.relkind = 'r' and c.relnamespace = 'public'::regnamespace and a.attname in ('target_project_keys', 'target_owner_required', 'target_parties',
				'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread',
				'item_claim_issue_keys', 'item_claims_unread', 'item_own_claimed', 'item_words_unread')
			and exists (select from pg_attribute k where k.attrelid = c.oid and k.attname = 'source_rule_required')
		group by 1, 2 loop
		execute format('alter table %I disable trigger user', r.relname);
		if r.relname in ('pull_request_items', 'pull_request_item_heads') then
			execute format('delete from %I where %I between <from> and <to>', r.relname, r.named);
		else
			execute format('update %I set %s where %I between <from> and <to>', r.relname, r.emptied, r.named);
		end if;
		execute format('alter table %I enable trigger user', r.relname);
	end loop;
	delete from pull_request_item_claim_marks;
	delete from key_fills;
	insert into key_fills (table_name, started_at, done_at) select n, now(), now() from unnest(array[<started>]) n;
	insert into key_fills (table_name, started_at) values ('pull_request_heads', now());
	insert into key_fills (table_name) values ('pull_request_heads_item_claims');
end $$`

// pushCostFill is the statement of store.repositoryItemKeyFills for pull_request_heads.
const pushCostFill = `
	with items as materialized (
		select distinct regexp_replace(lower(t.repo), '\.git$', '') as repo, t.number from public.pull_request_heads t
		where t.ctid >= $1::tid and t.ctid < $2::tid and (t.item_claim_issue_keys is null or t.item_claims_unread is null
				or t.item_own_claimed is null or t.item_words_unread is null)
			and t.repo <> '' and t.number > 0
	), filled as materialized (
		select public.fill_pull_request_item_claims(items.repo, items.number) from items
	)
	select count(*) from filled`

const pushCostKeys = `
	select k.name, coalesce(to_jsonb(h)->>k.name, 'null'), coalesce(to_jsonb(i)->>k.name, 'null')
	from pull_request_heads h join pull_request_items i on i.repo = lower(h.repo) and i.number = h.number,
		unnest(array['target_project_keys', 'target_owner_required', 'target_parties', 'source_rule_required', 'words_unread', 'item_claim_issue_keys', 'item_claims_unread', 'item_own_claimed']) k(name)
	where h.repo = 'acme/gadgets' and h.number = $1 order by k.name`

const (
	plainPush  = "Do the work"
	pushUses   = 7
	mainUses   = 3
	fillerUses = pushUses - mainUses
)

// pushCostGroup is the pull requests of one kind, first the large ones and then the middle ones. Each round takes mainUses of
// the large ones and fillerUses and pushUses of the middle ones, and explain takes the last two large ones.
type pushCostGroup struct {
	title                                string
	large, lastLarge, middle, lastMiddle int
}

// pushCostRig holds three groups: the title of a pull request in named names its issue, a link gives it to one in linked,
// and nothing gives one to those in unnamed, so a push to them reads the commits. The words of the last two groups are read
// before any row names them, and those of the first in a part of the measurement.
type pushCostRig struct {
	t                      *testing.T
	database               *store.Store
	github                 struct{ pull, commits any }
	fake                   *fakeGitHub
	texts                  *strings.Replacer
	rounds, batches, fresh int
	named, linked, unnamed pushCostGroup
	titles                 map[int]string
	heads                  map[int]string
	pushes                 int
	superuser              bool
	took                   map[string]map[int][]time.Duration
	order                  []string
}

func (r *pushCostRig) exec(sql string, more ...string) {
	r.t.Helper()
	sql = r.texts.Replace(strings.NewReplacer(more...).Replace(sql))
	if err := testdb.ExecSetupMaintenance(r.t.Context(), r.database.Pool, sql); err != nil {
		r.t.Fatalf("%v\n%.600s", err, sql)
	}
}

func pushCostNumber(t *testing.T, name string, otherwise int) int {
	t.Helper()
	value, err := strconv.Atoi(cmp.Or(os.Getenv(name), strconv.Itoa(otherwise)))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return value
}

func newPushCostRig(t *testing.T) *pushCostRig {
	t.Helper()
	percent := pushCostNumber(t, "MEASURE_PERCENT", 100)
	pulls, batches := 47764*percent/100, pushCostNumber(t, "MEASURE_BATCHES", 0)
	share := func(count int) string { return strconv.Itoa(max(20, count*percent/100)) }
	r := &pushCostRig{t: t, database: storetest.Open(t), fake: newFakeGitHub(t), rounds: pushCostNumber(t, "MEASURE_ROUNDS", 9), batches: batches, took: map[string]map[int][]time.Duration{}, titles: map[int]string{}, heads: map[int]string{}}
	r.fresh = pulls + 1
	group := func(title string) pushCostGroup {
		g := pushCostGroup{title: title, large: r.fresh}
		g.middle = g.large + mainUses*r.rounds + 2
		r.fresh = g.middle + (fillerUses+pushUses)*r.rounds
		g.lastLarge, g.lastMiddle = g.middle-1, r.fresh-1
		return g
	}
	r.named, r.linked, r.unnamed = group("VISB-7: the work"), group("The linked work"), group("The work")
	itemKeys := strings.Split(pushCostKeyColumns, ", ")
	for at := range itemKeys {
		itemKeys[at] = "i." + itemKeys[at]
	}
	r.texts = strings.NewReplacer("<pulls>", strconv.Itoa(pulls), "<batches>", strconv.Itoa(batches), "<day>", "500", "<first_linked>", strconv.Itoa(r.linked.large), "<last_linked>", strconv.Itoa(r.linked.lastMiddle),
		"<named>", fmt.Sprintf("%d, %d, %d, %d", r.named.large, r.named.large+1, r.named.lastLarge-1, r.named.lastLarge),
		"<former>", share(252), "<window_checks>", share(66), "<commit_reads>", share(60), "<queue_reads>", share(9430), "<queue_reads_of>", share(667), "<window_events>", share(1379), "<head_runs>", share(429), "<largest_project>", share(10193), "<other_project>", share(801),
		"<started>", pushCostStarted, "<keys>", pushCostKeyColumns, "<item_keys>", strings.Join(itemKeys, ", "))
	if err := r.database.Pool.QueryRow(t.Context(), `select rolsuper from pg_roles where rolname = current_user`).Scan(&r.superuser); err != nil {
		t.Fatal(err)
	}
	r.fake.handle("GET /repos/acme/gadgets/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, r.github.pull) })
	r.fake.handle("GET /repos/acme/gadgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, r.github.commits) })
	return r
}

func (r *pushCostRig) withoutTriggers(sql string, more ...string) {
	r.t.Helper()
	var off, on strings.Builder
	for _, table := range []string{"pull_request_heads", "pull_request_items", "pull_request_item_heads", "merge_window_events", "ci_merged_head_runs", "pull_request_window_facts", "branch_commits", "issue_external_links", "issues"} {
		off.WriteString("alter table " + table + " disable trigger user;\n")
		on.WriteString(";\nalter table " + table + " enable trigger user")
	}
	r.exec(off.String()+sql+on.String(), more...)
}

func (r *pushCostRig) groups() []pushCostGroup { return []pushCostGroup{r.named, r.linked, r.unnamed} }

func (r *pushCostRig) seed() {
	r.t.Helper()
	began := time.Now()
	r.exec(pushCostHelpers)
	r.exec(pushCostProjects)
	r.withoutTriggers(pushCostOthers)
	r.withoutTriggers(pushCostIssues)
	r.withoutTriggers(pushCostLinks, "<links>", strconv.Itoa(pushCostNumber(r.t, "MEASURE_LINKS", 10902)))
	r.exec(`analyze`)
	in := r.intake(r.database.Pool)
	for _, group := range r.groups() {
		for number := group.large; number <= group.lastMiddle; number++ {
			r.push(in, number, "opened", group.title, plainPush)
			if group != r.named {
				r.read(r.database.Pool, number)
			}
		}
		for _, rows := range []struct {
			from, to int
			largest  string
		}{{group.large, group.lastLarge, "true"}, {group.middle, group.lastMiddle, "false"}} {
			named := []string{"<from>", strconv.Itoa(rows.from), "<to>", strconv.Itoa(rows.to), "<largest>", rows.largest}
			r.exec(pushCostRowsOf, named...)
			r.settle()
			r.withoutTriggers(pushCostBulkOf, named...)
		}
	}
	if r.batches != 0 {
		r.exec(`select setseed(0.42); ` + pushCostLists)
		for after := 0; after < r.batches+500; after += 50 {
			r.exec(pushCostBatches, "<after>", strconv.Itoa(after))
		}
		r.exec(pushCostQueueReads)
		r.exec(`drop table measure_lists`)
	}
	var shape string
	if err := r.database.Pool.QueryRow(r.t.Context(), `
		with listed as (
			select jsonb_array_length(g.members) + jsonb_array_length(g.left_out) as size, g.pass_at < now() - interval '30 days' as of_the_day,
				$1 = any(array(select (e->>'number')::integer from jsonb_array_elements(g.members || g.left_out) e)) as named from merge_bot_groups g
		)
		select format('%s batches with the large pull request, sizes %s; %s batches of the day that is read; %s queue reads, %s with it; %s of %s window events; %s of %s head runs; %s of %s former heads; %s stagings of %s; %s pull requests',
			(select count(*) from listed where named), (select percentile_disc(array[0.5, 0.95, 1]) within group (order by size) from listed where named), (select count(*) from listed where of_the_day),
			(select count(*) from merge_bot_queue_reads), (select count(*) from merge_bot_queue_reads where entries @> jsonb_build_array(jsonb_build_object('number', $1))),
			(select count(*) from merge_window_events where number = $1), (select count(*) from merge_window_events), (select count(*) from ci_merged_head_runs where pull_request = $1), (select count(*) from ci_merged_head_runs),
			(select count(*) from pull_request_former_heads where number = $1), (select count(*) from pull_request_former_heads),
			(select count(*) from merge_bot_stagings where members @> jsonb_build_array(jsonb_build_object('number', $1))), (select count(*) from merge_bot_stagings), (select count(*) from pull_request_heads))`, r.named.large).Scan(&shape); err != nil {
		r.t.Fatal(err)
	}
	r.t.Logf("SEEDED in %s: %s", time.Since(began).Round(time.Second), shape)
}

func (r *pushCostRig) settle() {
	r.t.Helper()
	if err := r.database.SettleItemClaimMarks(r.t.Context(), ""); err != nil {
		r.t.Fatal(err)
	}
}

func (r *pushCostRig) intake(pool *store.Pool) *Intake {
	r.t.Helper()
	return newIntake(tuningFor(r.t), nil, pool, deliveryTestLeases(r.t, r.database.Pool), r.fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
}

// connection is a pool of one new connection, whose first use of each statement plans it.
func (r *pushCostRig) connection(configure func(*pgx.ConnConfig)) *store.Pool {
	r.t.Helper()
	return storetest.Reopened(r.t, r.database, func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns, config.MaxConns = 0, 0, 1
		if configure != nil {
			configure(config.ConnConfig)
		}
	}).Pool
}

func pushCostFirstHead(number int) string { return fmt.Sprintf("%040x", 0x5e771f<<24+number) }

// push sends an event of the pull request through the intake, under its title of before where title is empty. A push has a
// head that no earlier event had, and no other event changes the head.
func (r *pushCostRig) push(in *Intake, number int, action, title, message string) time.Duration {
	r.t.Helper()
	r.pushes++
	title = cmp.Or(title, r.titles[number])
	r.titles[number] = title
	before := cmp.Or(r.heads[number], pushCostFirstHead(number))
	head := before
	if action == "synchronize" {
		head = fmt.Sprintf("%040x", 0x5e771e<<24+r.pushes)
	}
	r.heads[number] = head
	pull := firstSourcePull{title: title, branch: "topic", commits: []string{message}}
	pull.updated = time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC).Add(time.Duration(r.pushes) * time.Second).Format(time.RFC3339)
	answer := firstSourcePullJSON(number, pull)
	answer["head"].(map[string]any)["sha"] = head
	r.github.pull = answer
	r.github.commits = []any{map[string]any{"sha": head, "commit": map[string]any{"message": message, "author": map[string]any{"date": pull.updated}}}}
	body := map[string]any{"action": action, "repository": map[string]any{"full_name": pushCostRepo}, "pull_request": answer}
	if action == "synchronize" {
		body["before"], body["after"] = before, head
	}
	payload := envelopePayload(r.t, body)
	began := time.Now()
	if _, err := in.handlePullRequestEnvelope(r.t.Context(), nil, payload); err != nil {
		r.t.Fatalf("%s #%d: %v", action, number, err)
	}
	return time.Since(began)
}

// read stores the words of the pull request at the head that it has now, as the reconcile does.
func (r *pushCostRig) read(pool *store.Pool, number int) time.Duration {
	r.t.Helper()
	ctx := r.t.Context()
	var head, title string
	var updated time.Time
	if err := r.database.Pool.QueryRow(ctx, `select head_sha, title, event_at from pull_request_heads where repo = $1 and number = $2`, pushCostRepo, number).Scan(&head, &title, &updated); err != nil {
		r.t.Fatal(err)
	}
	answer := firstSourcePullJSON(number, firstSourcePull{title: title, branch: "topic", updated: updated.UTC().Format(time.RFC3339)})
	answer["head"].(map[string]any)["sha"] = head
	r.github.pull = answer
	r.github.commits = []any{map[string]any{"sha": head, "commit": map[string]any{"message": plainPush, "author": map[string]any{"date": updated}}}}
	reconcile := NewReconcile(pool, r.fake.newTestClient(), events.NewBroker(), NewAttributor())
	began := time.Now()
	if err := reconcile.readObservedItemClaims(ctx, PullRequestKey{Repo: pushCostRepo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls)); err != nil {
		r.t.Fatalf("read the words of #%d: %v", number, err)
	}
	return time.Since(began)
}

func (r *pushCostRig) keep(name string, use int, took time.Duration) {
	if r.took[name] == nil {
		r.took[name] = map[int][]time.Duration{}
		r.order = append(r.order, name)
	}
	r.took[name][use] = append(r.took[name][use], took)
}

// pushCostWrite is a write of one pull request on a pool of one connection.
type pushCostWrite func(in *Intake, pool *store.Pool, number int) time.Duration

// eachRound times write in seven uses of one connection in every round: the large pull requests at the first, the second
// and the seventh use, with middle ones between them, and the middle ones by themselves.
func (r *pushCostRig) eachRound(name string, group pushCostGroup, write pushCostWrite) {
	r.t.Helper()
	for round := range r.rounds {
		large, filler := group.large+mainUses*round, group.middle+(fillerUses+pushUses)*round
		pool := r.connection(nil)
		in := r.intake(pool)
		for use := 1; use <= pushUses; use++ {
			switch {
			case use <= 2:
				r.keep(name+", largest pull request", use, write(in, pool, large+use-1))
			case use == pushUses:
				r.keep(name+", largest pull request", use, write(in, pool, large+2))
			default:
				write(in, pool, filler+use-3)
			}
		}
		pool.Close()
		pool = r.connection(nil)
		in = r.intake(pool)
		for use := 1; use <= pushUses; use++ {
			r.keep(name+", middle pull request", use, write(in, pool, filler+fillerUses+use-1))
		}
		pool.Close()
	}
}

func (r *pushCostRig) keysOf(number int) map[string][2]string {
	r.t.Helper()
	rows, err := r.database.Pool.Query(r.t.Context(), pushCostKeys, number)
	if err != nil {
		r.t.Fatal(err)
	}
	keys := map[string][2]string{}
	var name string
	var held [2]string
	if _, err := pgx.ForEachRow(rows, []any{&name, &held[0], &held[1]}, func() error { keys[name] = held; return nil }); err != nil {
		r.t.Fatal(err)
	}
	return keys
}

// pushCostStatement is where the time of one nested statement went, as auto_explain measured it.
type pushCostStatement struct {
	runs, stamps                                   int
	whole, search, stamping, passing, other, wrote float64
}

type pushCostPlan struct {
	Text string `json:"Query Text"`
	Plan struct {
		Node      string  `json:"Node Type"`
		Operation string  `json:"Operation"`
		Relation  string  `json:"Relation Name"`
		Time      float64 `json:"Actual Total Time"`
		Plans     []struct {
			Time  float64 `json:"Actual Total Time"`
			Loops float64 `json:"Actual Loops"`
		} `json:"Plans"`
	} `json:"Plan"`
	Triggers []struct {
		Name  string  `json:"Trigger Name"`
		Time  float64 `json:"Time"`
		Calls int     `json:"Calls"`
	} `json:"Triggers"`
}

var (
	pushCostDuration = regexp.MustCompile(`^duration: ([\d.]+) ms  plan:\s*`)
	pushCostSpaces   = regexp.MustCompile(`\s+`)
	pushCostLocked   = regexp.MustCompile(`from (?:public\.)?(\w+)`)
)

func (r *pushCostRig) addPlan(work map[string]*pushCostStatement, notice string) {
	found := pushCostDuration.FindStringSubmatch(notice)
	if found == nil {
		return
	}
	var plan pushCostPlan
	if err := json.Unmarshal([]byte(notice[len(found[0]):]), &plan); err != nil {
		r.t.Errorf("read a plan of auto_explain: %v", err)
		return
	}
	text := pushCostSpaces.ReplaceAllString(plan.Text, " ")
	name := "read " + text[:min(len(text), 60)]
	search := plan.Plan.Time
	switch {
	case plan.Plan.Node == "ModifyTable":
		name, search = strings.ToLower(plan.Plan.Operation)+" "+plan.Plan.Relation, 0
		for _, below := range plan.Plan.Plans {
			search += below.Time * below.Loops
		}
	case strings.Contains(text, " for update") || strings.Contains(text, " for no key update") || strings.Contains(text, " for key share"):
		name = "lock " + pushCostLocked.FindStringSubmatch(text)[1]
	}
	statement := work[name]
	if statement == nil {
		statement = &pushCostStatement{}
		work[name] = statement
	}
	whole, _ := strconv.ParseFloat(found[1], 64)
	var fired float64
	for _, trigger := range plan.Triggers {
		fired += trigger.Time
		switch {
		case strings.Contains(trigger.Name, "row_security_stamp"):
			statement.stamping += trigger.Time
			if trigger.Name == "zz_row_security_stamp" {
				statement.stamps += trigger.Calls
			}
		case strings.Contains(trigger.Name, "row_security_propagate"):
			statement.passing += trigger.Time
		default:
			statement.other += trigger.Time
		}
	}
	statement.runs++
	statement.whole += whole
	statement.search += search
	statement.wrote += max(0, whole-search-fired)
}

// explain prints, for the second use of write by a connection, which keys of the pull request it changed, how often each
// stamp ran, and where its time went, table by table.
func (r *pushCostRig) explain(name string, group pushCostGroup, write pushCostWrite) {
	r.t.Helper()
	first, second := group.lastLarge-1, group.lastLarge
	name += ", largest pull request"
	ctx := r.t.Context()
	work := map[string]*pushCostStatement{}
	pool := r.connection(func(config *pgx.ConnConfig) {
		if !r.superuser {
			return
		}
		config.RuntimeParams["track_functions"] = "all"
		config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { r.addPlan(work, notice.Message) }
	})
	defer pool.Close()
	in := r.intake(pool)
	write(in, pool, first)
	before := r.keysOf(second)
	send := func(on *store.Pool, statements ...string) {
		for _, sql := range statements {
			if _, err := on.Exec(ctx, sql); err != nil {
				r.t.Fatalf("%v\n%s", err, sql)
			}
		}
	}
	if r.superuser {
		send(pool, `load 'auto_explain'`, `select pg_stat_force_next_flush()`)
		send(r.database.Pool, `select pg_stat_reset()`)
		send(pool, `set auto_explain.log_nested_statements = on`, `set auto_explain.log_analyze = on`, `set auto_explain.log_triggers = on`, `set auto_explain.log_format = 'json'`,
			`set client_min_messages = log`, `set auto_explain.log_min_duration = '0.5ms'`)
	}
	took := write(in, pool, second)
	if r.superuser {
		send(pool, `set auto_explain.log_min_duration = -1`, `set client_min_messages = warning`, `select pg_stat_force_next_flush()`)
	}
	after := r.keysOf(second)
	var changes []string
	for _, column := range slices.Sorted(maps.Keys(after)) {
		for at, row := range []string{"head", "item"} {
			if before[column][at] != after[column][at] {
				changes = append(changes, fmt.Sprintf("%s.%s %s -> %s", row, column, before[column][at], after[column][at]))
			}
		}
	}
	r.t.Logf("KEYS %s: %s", name, cmp.Or(strings.Join(changes, "; "), "no key column changed"))
	if !r.superuser {
		r.t.Logf("CALLS %s: not counted, because the login is no superuser", name)
		return
	}
	rows, err := r.database.Pool.Query(ctx, `select format('%s %s', replace(funcname, '_row_security_stamp', ''), calls) from pg_stat_user_functions where calls > 0 and funcname like '%\_row\_security\_stamp' order by calls desc, 1`)
	if err != nil {
		r.t.Fatal(err)
	}
	stamps, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Logf("STAMPS %s: %s", name, cmp.Or(strings.Join(stamps, ", "), "none"))
	r.t.Logf("PARTS %s: %.0f ms with the clocks of auto_explain; the time of a statement holds that of the statements that its triggers run", name, float64(took.Microseconds())/1000)
	for _, statement := range slices.SortedFunc(maps.Keys(work), func(a, b string) int { return cmp.Compare(work[b].whole, work[a].whole) })[:min(24, len(work))] {
		s := work[statement]
		r.t.Logf("PARTS %s: %-64s runs %4d, whole %8.1f ms: search %7.1f, %5d stamps %8.1f, passing on %8.1f, other triggers %6.1f, writing %7.1f",
			name, statement, s.runs, s.whole, s.search, s.stamps, s.stamping, s.passing, s.other, s.wrote)
	}
}

// requireEveryKey stamps every row about the written pull requests again, and compares all its keys. A table that names a
// pull request only by a commit or in a list gives its newest rows, which are about these pull requests.
func (r *pushCostRig) requireEveryKey(when string) {
	r.t.Helper()
	ctx := r.t.Context()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		r.t.Fatal(err)
	}
	var compared, differing int
	for _, table := range r.keyedTables(tx) {
		rows := `ctid = any(array(select ctid from ` + table.Name + ` order by ctid desc limit 3000))`
		if table.Number != "" {
			rows = fmt.Sprintf("%s >= %d", table.Number, r.named.large)
		}
		var stamped, wrong int
		var example string
		if err := tx.QueryRow(ctx, `with stamped as (update `+table.Name+` t set words_unread = words_unread where `+rows+`
			returning to_jsonb(old) is distinct from to_jsonb(new) as wrong, to_jsonb(old)::text || ' -> ' || to_jsonb(new)::text as both_rows)
			select count(*), count(*) filter (where wrong), coalesce(min(both_rows) filter (where wrong), '') from stamped`).Scan(&stamped, &wrong, &example); err != nil {
			r.t.Fatalf("stamp %s again: %v", table.Name, err)
		}
		if wrong != 0 {
			r.t.Errorf("KEYED %s: %d of %d rows of %s hold other keys than their stamp gives, one is %.900s", when, wrong, stamped, table.Name, example)
		}
		compared, differing = compared+stamped, differing+wrong
	}
	r.t.Logf("KEYED %s: every key of %d rows about the written pull requests compared, %d rows differ", when, compared, differing)
}

type pushCostTable struct{ Name, Number string }

// keyedTables are the tables that store the source rule, each with its column that names one pull request.
func (r *pushCostRig) keyedTables(tx pgx.Tx) []pushCostTable {
	r.t.Helper()
	rows, err := tx.Query(r.t.Context(), `select quote_ident(c.relname), coalesce((select n.attname::text from pg_attribute n where n.attrelid = c.oid and n.attname in ('number', 'pull_request', 'pr_number') and n.atttypid = 'integer'::regtype limit 1), '')
		from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attname = 'source_rule_required' where c.relkind = 'r' and c.relnamespace = 'public'::regnamespace and c.relname <> 'events' order by 1`)
	if err != nil {
		r.t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pushCostTable])
	if err != nil {
		r.t.Fatal(err)
	}
	return tables
}

// deliver gives the pull requests of group the delivery row that a merge stores.
func (r *pushCostRig) deliver(group pushCostGroup) {
	r.exec(`insert into delivery_pull_requests (repo, number, title, url, author, issue_key, merged_at, attribution_title_keys, attribution_cited_issues, attribution_branch_keys,
			attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo, attribution_inputs_stale)
		select repo, number, title, url, 'octocat', issue_key, now(), array[issue_key], '{}', '{}', '{}', '{}', '{}', array[issue_key], repo, false from pull_request_heads where number between <from> and <to>
		on conflict do nothing`, "<from>", strconv.Itoa(group.large), "<to>", strconv.Itoa(group.lastMiddle))
	r.settle()
}

// move gives the pull request an issue of another project than its title names now.
func (r *pushCostRig) move(in *Intake, _ *store.Pool, number int) time.Duration {
	r.t.Helper()
	project, _, _ := strings.Cut(r.titles[number], "-")
	next := map[string]string{"VIS": "VISC", "VISC": "VISB", "VISB": "VIS"}[project]
	return r.push(in, number, "edited", next+"-9: the moved work", plainPush)
}

// requireIssues fails where a pull request holds another issue than its title names.
func (r *pushCostRig) requireIssues(from, to int) {
	r.t.Helper()
	rows, err := r.database.Pool.Query(r.t.Context(), `select number, coalesce(issue_key, 'none') from pull_request_heads where number between $1 and $2`, from, to)
	if err != nil {
		r.t.Fatal(err)
	}
	var number int
	var issue string
	if _, err := pgx.ForEachRow(rows, []any{&number, &issue}, func() error {
		if !strings.HasPrefix(r.titles[number], issue+":") {
			r.t.Errorf("KEYED pull request %d holds the issue %s, and its title is %q", number, issue, r.titles[number])
		}
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
}

// measureNew times a pull request that Dispatch stores for the first time, which one row in each table names already.
func (r *pushCostRig) measureNew(name string) {
	r.t.Helper()
	first := r.fresh
	r.fresh += pushUses * r.rounds
	last := r.fresh - 1
	for number := first; number <= last; number++ {
		r.exec(pushCostNewRows, "<number>", strconv.Itoa(number), "<commit>", pushCostFirstHead(number))
	}
	r.exec(`vacuum analyze`)
	for round := range r.rounds {
		pool := r.connection(nil)
		in := r.intake(pool)
		for use := 1; use <= pushUses; use++ {
			r.keep(name, use, r.push(in, first+pushUses*round+use-1, "opened", "VIS-9: the new work", plainPush))
		}
		pool.Close()
	}
	r.requireIssues(first, last)
	r.requireSettled(first, last)
}

// requireSettled says how the opened webhooks of new pull requests left them, and by what each is still for a reader of every
// project alone. None may leave a mark.
func (r *pushCostRig) requireSettled(first, last int) {
	r.t.Helper()
	rows, err := r.database.Pool.Query(r.t.Context(), `
		select format('%s of %s have %s, target %s', count(*), sum(count(*)) over (), left_with, case when reserved then 'every project' else 'their own project' end), marked
		from (
			select '*' = any(h.target_project_keys) as reserved, m.number is not null as marked,
				concat_ws(' and ', case when m.number is not null then 'a mark' end, case when i.number is null then 'no item' end,
					case when i.own_words_unread then 'own words unread' end, case when i.own_claims_unread then 'own claims unread' end,
					case when i.item_claims_unread and not i.own_words_unread and not i.own_claims_unread then 'other claims unread' end,
					case when i.item_claims_unread is false then 'every word read' end) as left_with
			from pull_request_heads h
			left join pull_request_items i on i.repo = lower(h.repo) and i.number = h.number
			left join (select distinct repo, number from pull_request_item_claim_marks) m on m.repo = lower(h.repo) and m.number = h.number
			where h.repo = $1 and h.number between $2 and $3
		) opened group by left_with, reserved, marked order by 1`, pushCostRepo, first, last)
	if err != nil {
		r.t.Fatal(err)
	}
	var said string
	var marked bool
	if _, err := pgx.ForEachRow(rows, []any{&said, &marked}, func() error {
		r.t.Logf("KEYS of new pull requests after their opened webhook: %s", said)
		if marked {
			r.t.Errorf("a webhook did not settle its own item: %s", said)
		}
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
}

// unfill takes the keys away from the rows about the named pull requests, and their items.
func (r *pushCostRig) unfill() {
	r.t.Helper()
	r.exec(pushCostUnfill, "<from>", strconv.Itoa(r.named.large), "<to>", strconv.Itoa(r.named.lastMiddle))
	r.exec(`vacuum analyze`)
}

// measureFirstItems times the two writes that make the item of a pull request that the release before stored. The item of a
// large one takes its 252 former commits then, each with the lock on it.
func (r *pushCostRig) measureFirstItems(plain pushCostWrite) {
	r.t.Helper()
	queue := func(_ *Intake, pool *store.Pool, number int) time.Duration {
		began := time.Now()
		if err := QueueObservedPullRequest(r.t.Context(), pool, pushCostRepo, number); err != nil {
			r.t.Fatalf("queue #%d: %v", number, err)
		}
		return time.Since(began)
	}
	for _, way := range []struct {
		name  string
		write pushCostWrite
	}{{"push that makes the item with every former commit", plain}, {"queued read that makes the item with every former commit", queue}} {
		r.unfill()
		r.explain(way.name, r.named, way.write)
		r.eachRound(way.name, r.named, way.write)
		var items, fewest, most int
		if err := r.database.Pool.QueryRow(r.t.Context(), `select count(*), min(held), max(held) from (
			select i.number, (select count(*) from pull_request_item_heads h where h.repo = i.repo and h.number = i.number) as held
			from pull_request_items i where i.number between $1 and $2) counted`, r.named.large, r.named.lastLarge).Scan(&items, &fewest, &most); err != nil {
			r.t.Fatal(err)
		}
		r.t.Logf("COMMITS %s: the %d large pull requests hold %d to %d commits", way.name, items, fewest, most)
	}
}

// measureFills times the fill of the claims of one head whose rows have no keys, with the settings of the server's fill.
// A fill that the timeout cancels counts with the time until then, which is less than it needs.
func (r *pushCostRig) measureFills() {
	r.t.Helper()
	ctx := r.t.Context()
	fill := func(_ *Intake, pool *store.Pool, number int) time.Duration {
		var first, past string
		if err := r.database.Pool.QueryRow(ctx, `select ctid::text, format('(%s,%s)', (ctid::text::point)[0], (ctid::text::point)[1] + 1) from pull_request_heads where repo = $1 and number = $2`,
			pushCostRepo, number).Scan(&first, &past); err != nil {
			r.t.Fatal(err)
		}
		began := time.Now()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local lock_timeout = '500ms'; set local statement_timeout = '5s'; set local plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			var filled int
			if err := tx.QueryRow(ctx, pushCostFill, first, past).Scan(&filled); err != nil {
				return err
			}
			if filled != 1 {
				return fmt.Errorf("the statement filled %d pull requests at %s", filled, first)
			}
			_, err := tx.Exec(ctx, `update key_fills set filled = filled + $1 where table_name = 'pull_request_heads_item_claims'`, filled)
			return err
		}); store.ReadSQLState(err).Is(pgerrcode.QueryCanceled, pgerrcode.LockNotAvailable) {
			r.t.Logf("FILL #%d: over the timeout, %v", number, err)
		} else if err != nil {
			r.t.Fatalf("fill #%d: %v", number, err)
		}
		return time.Since(began)
	}
	r.unfill()
	r.explain("key fill of one row", r.named, fill)
	r.unfill()
	r.eachRound("key fill of one row", r.named, fill)
}

// measureReads times the batch list of one day for a full member outside the private project, for a member who sees every
// project, both under the request role, and for the tables' owner.
// measureIssues times the creation of an issue whose key stored pull requests name already. The creation marks them. Each
// is settled after its commit, in a transaction of its own, and a request waits for that for at most two seconds.
func (r *pushCostRig) measureIssues() {
	r.t.Helper()
	ctx, number := r.t.Context(), 900000
	var searched bool
	if err := r.database.Pool.QueryRow(ctx, `select exists (select from pg_attribute where attrelid = 'pull_request_items'::regclass and attname = 'unfound_issue_keys')`).Scan(&searched); err != nil {
		r.t.Fatal(err)
	}
	for _, named := range []struct{ count, rounds, uses int }{{0, r.rounds, pushUses}, {1, r.rounds, pushUses}, {min(1000, r.named.large-1), min(3, r.rounds), 1}} {
		name := fmt.Sprintf("new issue that %d stored pull requests name", named.count)
		for range named.rounds {
			pool := r.connection(nil)
			for use := 1; use <= named.uses; use++ {
				number++
				key := fmt.Sprintf("PRIV-%d", number)
				if named.count != 0 {
					naming := `update pull_request_heads set title = '<key>: the work' where number <= <count>`
					if searched {
						naming += `; update pull_request_items set unfound_issue_keys = '{<key>}' where number <= <count>`
					}
					r.withoutTriggers(naming, "<key>", key, "<count>", strconv.Itoa(named.count))
				}
				began := time.Now()
				if _, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
					values ($1, 'PRIV', $2, 'New work', 'todo', '{"kind":"system","id":"test"}', $1)`, key, number); err != nil {
					r.t.Fatalf("create %s: %v", key, err)
				}
				r.keep(name, use, time.Since(began))
				began = time.Now()
				r.settle()
				r.keep(name+", until they are settled", use, time.Since(began))
				var claimed int
				if err := r.database.Pool.QueryRow(ctx, `select count(*) from pull_request_items where item_claim_issue_keys @> array[$1::text]`, key).Scan(&claimed); err != nil {
					r.t.Fatal(err)
				}
				if searched && claimed != named.count {
					r.t.Errorf("KEYED %s claims %d stored pull requests, want %d", key, claimed, named.count)
				}
			}
			pool.Close()
		}
	}
}

func (r *pushCostRig) measureReads() {
	r.t.Helper()
	ctx := r.t.Context()
	day := time.Now().UTC().AddDate(0, 0, -40)
	reader := func(viewer store.Viewer) context.Context {
		return store.WithOwnerRules(store.WithViewer(ctx, viewer), "the batch list of a day", nil)
	}
	for _, by := range []struct {
		name    string
		ctx     context.Context
		request bool
	}{
		{"batch list of a day, for the outsider", reader(store.Viewer{Person: "outsider@example.com", Sees: []string{"VIS", "VISB", "VISC"}, Open: true}), true},
		{"batch list of a day, for a reader of every project", reader(store.Viewer{Person: "reader@example.com", Sees: []string{"VIS", "VISB", "VISC", "PRIV"}, Open: true, EveryProject: true}), true},
		{"batch list of a day, for the tables' owner", ctx, false},
	} {
		var listed, places int
		for range r.rounds {
			pool := r.connection(nil)
			if by.request {
				pool = storetest.Request(r.t, &store.Store{Pool: pool}).Pool
			}
			for use := 1; use <= pushUses; use++ {
				began := time.Now()
				tx, err := pool.BeginTx(by.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
				if err != nil {
					r.t.Fatal(err)
				}
				groups, err := mergebotstore.NewReader(tx).DayGroups(by.ctx, pushCostRepo, day)
				if err != nil {
					r.t.Fatalf("%s: %v", by.name, err)
				}
				if err := tx.Rollback(by.ctx); err != nil {
					r.t.Fatal(err)
				}
				r.keep(by.name, use, time.Since(began))
				listed, places = len(groups), 0
				for _, group := range groups {
					places += len(group.Members) + len(group.LeftOut)
				}
			}
			pool.Close()
		}
		r.t.Logf("LIST %s: %d batches with %d places", by.name, listed, places)
	}
}

// requireKeys stamps a sample of every seeded table again, and rows of the first large pull request, and compares their keys. It
// also compares the claims of a sample of pull requests with those that the server's function computes.
func (r *pushCostRig) requireKeys(when string) {
	r.t.Helper()
	ctx := r.t.Context()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		r.t.Fatal(err)
	}
	var said []string
	for _, table := range r.keyedTables(tx) {
		name, places := table.Name, ""
		sample := `(select ctid from ` + name + ` order by random() limit 200)`
		if table.Number != "" {
			places = ` union (select ctid from ` + name + ` where ` + table.Number + ` = ` + strconv.Itoa(r.named.large) + ` limit 200)`
		}
		var stamped, wrong int
		if err := tx.QueryRow(ctx, `with stamped as (update `+name+` t set words_unread = words_unread where ctid = any(array(`+sample+places+`))
			returning old.target_project_keys is null or old.source_rule_required is null or old.words_unread is null
				or (old.target_project_keys, old.source_rule_required, old.words_unread) is distinct from (new.target_project_keys, new.source_rule_required, new.words_unread) as wrong)
			select count(*), count(*) filter (where wrong) from stamped`).Scan(&stamped, &wrong); err != nil {
			r.t.Fatalf("stamp %s again: %v", table.Name, err)
		}
		if wrong != 0 {
			r.t.Errorf("%s, %d of %d rows of %s hold other keys than their stamp gives", when, wrong, stamped, table.Name)
		}
		if stamped != 0 {
			said = append(said, fmt.Sprintf("%s %d", table.Name, stamped))
		}
	}
	var compared, wrong int
	if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where (i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread)
			is distinct from (c.issue_keys, c.unread, c.own_claimed, c.words_unread))
		from (select * from pull_request_items where number % 200 = 0 or number between $1 and $2) i cross join lateral pull_request_item_claims(i.repo, i.number) c`, r.named.large, r.unnamed.lastMiddle).Scan(&compared, &wrong); err != nil {
		r.t.Fatal(err)
	}
	if wrong != 0 {
		r.t.Errorf("%s, %d of %d pull requests hold other claims than the function gives", when, wrong, compared)
	}
	r.t.Logf("KEYED %s, rows compared: %s; claims of %d pull requests", when, strings.Join(said, ", "), compared)
}

// pushCostBound is the most that a use of a write may take, and zero for a read.
func pushCostBound(name string, use int) time.Duration {
	switch {
	case strings.HasPrefix(name, "batch list"), strings.HasSuffix(name, "until they are settled"):
		return 0
	case strings.HasPrefix(name, "key fill"):
		return 500 * time.Millisecond
	case use == 1 || strings.HasPrefix(name, "first whole read") || strings.HasPrefix(name, "move"):
		return 2 * time.Second
	}
	return 500 * time.Millisecond
}

func (r *pushCostRig) report() {
	for _, name := range r.order {
		for _, use := range []int{1, 2, pushUses} {
			took := slices.Sorted(slices.Values(r.took[name][use]))
			if len(took) == 0 {
				continue
			}
			verdict := ""
			if bound := pushCostBound(name, use); bound != 0 {
				verdict = fmt.Sprintf(", bound %d: held", bound.Milliseconds())
				if took[len(took)-1] > bound {
					verdict = fmt.Sprintf(", bound %d: BROKEN", bound.Milliseconds())
				}
			}
			at := func(share float64) float64 {
				return float64(took[min(len(took)-1, int(share*float64(len(took))+0.999999)-1)].Microseconds()) / 1000
			}
			r.t.Logf("MEASURED %-82s use %d, n %2d: median %8.1f ms, 95th percentile %8.1f, maximum %8.1f%s", name, use, len(took), at(0.5), at(0.95), at(1), verdict)
		}
	}
}

// TestMeasureWhatThePullRequestsWritesCost times each write of the largest and of a middle pull request on the counts of
// production: a push, the reads of its words, its move to an issue of another project, and the key fill of its row, and a
// new pull request. MEASURE_PARTS names the parts, MEASURE_PERCENT the share of production's counts, MEASURE_BATCHES the
// merge batches that list the pull request, MEASURE_LINKS the external links to other repositories, and MEASURE_ROUNDS
// turns the test on.
//
//nolint:paralleltest // it measures times
func TestMeasureWhatThePullRequestsWritesCost(t *testing.T) {
	if os.Getenv("MEASURE_ROUNDS") == "" {
		t.Skip("MEASURE_ROUNDS asks for no measurement")
	}
	r := newPushCostRig(t)
	defer r.report()
	calibrate := time.Now()
	r.exec(`select sum(sqrt(g)) from generate_series(1, 4000000) g`)
	calibrated := time.Since(calibrate).Round(time.Millisecond)
	var version string
	if err := r.database.Pool.QueryRow(t.Context(), `select version()`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("MACHINE %s; 4,000,000 square roots in one statement take %s; the login is a superuser: %t", version, calibrated, r.superuser)
	r.seed()
	r.exec(`vacuum analyze`)
	r.requireKeys("after the seed")
	r.exec(`vacuum analyze`)

	firstRead := func(_ *Intake, pool *store.Pool, number int) time.Duration { return r.read(pool, number) }
	plain := func(in *Intake, _ *store.Pool, number int) time.Duration {
		return r.push(in, number, "synchronize", "", plainPush)
	}
	// The writes follow the life of a pull request, so each part finds the state that the one before it left.
	parts := strings.Split(cmp.Or(os.Getenv("MEASURE_PARTS"), "first-read,push,move,new,other-pushes,issues,window,delivered,fill,fill-by-write"), ",")
	for _, part := range parts {
		if spent := time.Since(calibrate); !strings.HasPrefix(part, "fill") && spent > 60*time.Minute {
			t.Errorf("MACHINE too slow: %s had gone when the part %q was due, so it is left out", spent.Round(time.Second), part)
			continue
		}
		switch part {
		case "first-read":
			r.explain("first whole read", r.named, firstRead)
			r.eachRound("first whole read", r.named, firstRead)
			r.exec(`vacuum analyze`)
		case "push":
			r.eachRound("push that names nothing new", r.named, plain)
			r.exec(`vacuum analyze`)
			r.eachRound("its words are read, and name nothing new", r.named, firstRead)
			r.exec(`vacuum analyze`)
			r.explain("push that names nothing new", r.named, plain)
			r.explain("its words are read, and name nothing new", r.named, firstRead)
		case "other-pushes":
			r.eachRound("push of a pull request that a link gives its issue", r.linked, plain)
			r.explain("push of a pull request that a link gives its issue", r.linked, plain)
			r.eachRound("push of a pull request without an issue", r.unnamed, plain)
			r.explain("push of a pull request without an issue", r.unnamed, plain)
			labelled := func(in *Intake, _ *store.Pool, number int) time.Duration {
				return r.push(in, number, "labeled", "", plainPush)
			}
			r.eachRound("label", r.unnamed, labelled)
			r.explain("label", r.unnamed, labelled)
		case "move":
			r.eachRound("move to an issue of another project", r.named, r.move)
			r.requireIssues(r.named.large, r.named.lastMiddle)
			r.exec(`vacuum analyze`)
			r.explain("move to an issue of another project", r.named, r.move)
			r.requireEveryKey("after the reads, the pushes and the moves")
		case "window":
			r.exec(`create table measure_parked as select * from merge_window_events where number between <from> and <to>; delete from merge_window_events where number between <from> and <to>`,
				"<from>", strconv.Itoa(r.named.large), "<to>", strconv.Itoa(r.named.lastMiddle))
			r.exec(`vacuum analyze`)
			r.eachRound("move to an issue of another project, without its merge_window_events", r.named, r.move)
			r.exec(`insert into merge_window_events overriding system value select * from measure_parked; drop table measure_parked`)
			r.exec(`update merge_window_events set words_unread = words_unread where number between <from> and <to>`, "<from>", strconv.Itoa(r.named.large), "<to>", strconv.Itoa(r.named.lastMiddle))
			r.exec(`vacuum analyze`)
		case "new":
			r.measureNew("new pull request")
		case "issues":
			r.measureIssues()
			r.exec(`vacuum analyze`)
		case "delivered":
			r.deliver(r.named)
			r.exec(`vacuum analyze`)
			r.eachRound("push that names nothing new, with a delivery row", r.named, plain)
			r.eachRound("move to an issue of another project, with a delivery row", r.named, r.move)
			r.requireIssues(r.named.large, r.named.lastMiddle)
			r.explain("move to an issue of another project, with a delivery row", r.named, r.move)
			r.requireEveryKey("after the writes with a delivery row")
			r.exec(`delete from delivery_pull_requests`)
			r.settle()
			r.exec(`vacuum analyze`)
		case "reads":
			r.measureReads()
		case "fill":
			r.requireKeys("after the writes")
			r.measureFills()
		case "fill-by-write":
			r.measureFirstItems(plain)
		default:
			t.Fatalf("MEASURE_PARTS names %q, want first-read, push, move, new, other-pushes, issues, window, delivered, reads, fill or fill-by-write", part)
		}
	}
}

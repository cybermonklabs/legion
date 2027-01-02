package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const rowsForEveryReason = `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, hold_reason, held_from, repo, github_repo, default_branch) values
	('FIX-6', 'FIX-6', 'FIX', 'joining', 'testing', 1, 'in_progress', 'f', 16, 'admitted', null, null, 'acme/widgets', 'acme/widgets', 'main'),
	('FIX-8', 'FIX-8', 'FIX', 'held at a step', 'held', 1, 'in_progress', 'g', 17, 'admitted', null, 'testing', 'acme/widgets', 'acme/widgets', 'main'),
	('FIX-9', 'FIX-9', 'FIX', 'held before a step', 'held', 1, 'in_progress', 'h', 18, 'admitted', null, 'testing', 'acme/widgets', 'acme/widgets', 'main');
insert into tree_lifecycles (project, tree, epoch, authority) select 'fix', key, 1, 'workflow' from issues where key in ('FIX-6', 'FIX-8', 'FIX-9');
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) select key, 1, 1, 'default', 'a-' || key, 'seed', now() from issues where key in ('FIX-6', 'FIX-8', 'FIX-9');
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch, passed_head) values ('FIX-6', 1, 'prior', 1, 'built', 'passed', 'legion/FIX-6-prior', repeat('3', 40));
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch, running_kind, position, needs, step_wait, step_wait_since, join_attempt)
	values ('FIX-6', 1, 'joiner', 1, 'waiting', 'running', 'legion/FIX-6-joiner', 'step', 1, '{prior}', 'join', now(), 1);
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, steps_by_default)
	values ('FIX-8', 1, 'default', 1, 'test it', 'held', 'step', 2, true), ('FIX-9', 1, 'default', 1, 'test it', 'held', 'step', 2, true);
insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) select 'FIX-6', 1, task, 1, 'tester', 'testing', '', 'tester' from plan_tasks where issue = 'FIX-6';
insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
	select k, 1, 'default', s.position, s.role, s.type, '', s.role from unnest(array['FIX-8', 'FIX-9']) k, (values (1, 'implementer', 'implementation'), (2, 'tester', 'testing')) s(position, role, type);
insert into step_starts (issue, task, kind, place, starts, claim, started_at, run, generation, entry, branch, role, entry_task)
	values ('FIX-8', 'default', 'step', 2, 1, 'legion-fix-fix-8-tester', now(), 'open', 1, 3, 'legion/FIX-8', 'tester', 'Test it.');
insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
	('task_branch', 'FIX-6', jsonb_build_object('generation', 1, 'task', 'joiner', 'attempt', 1, 'heads', jsonb_build_object('legion/FIX-6-prior', repeat('3', 40))), 0, now(), ''),
	('supervise', 'FIX-8', '{"op":"start","tree":"FIX-8","role":"tester","generation":1,"entry":3,"phase":"testing","planTask":"default","task":"Test it.","resumeTask":true}', 0, now(), ''),
	('supervise', 'FIX-1', '{"op":"start","tree":"FIX-1","role":"reviewer","generation":1,"releaseResume":true}', 0, now(), ''),
	('supervise', 'FIX-1', '{"op":"start","tree":"FIX-1","role":"planner","generation":1,"exitWake":true}', 0, now(), ''),
	('issue_bundle', 'FIX-2', '{"tree":"FIX-2","generation":1,"treeGeneration":1,"launcher":true,"close":true,"allHeads":true}', 0, now(), ''),
	('controller_notice', 'FIX-1', '{"kind":"tick","reason":"a tick","silent":["x"],"stalledMerges":["y"]}', 0, now(), ''),
	('phase_ended', 'FIX-1', '{"role":"implementer","from":"implementing","to":"awaiting_children","reason":"r","mergeForward":{"head":"h","base":"main","role":"implementer"}}', 0, now(), ''),
	('design_gates_publish', 'FIX-1', '{"issue":"FIX-1","gates":[{"step":"decisions","artifactId":"a-old","holds":false},{"step":"spec","artifactId":"a-FIX-1","holds":true}],"open":true}', 0, now(), '');
insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by)
	values ('FIX-2', 1, 'FIX-2', now(), now(), now(), now(), 'legion-fix-fix-2-implementer', 0, now(), 'stopped', 'bound');
update issues set ready_pending_step = 'decisions', ready_pending_version = 1 where key = 'FIX-1';
insert into pod_holds (project, issue, reason, first_at, at) values ('fix', 'FIX-1', 'unpushed_work', now(), now());
insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, with_pod, record, written_at)
	values ('fix', 'op-1', 'FIX-1', 'u-1', 'pod', 'u-2', false, '{"at":"x","role":"tester","head":"h","kept":"k"}', now());
insert into project_releases (project, started_at, bound_at) values ('fix', now() - interval '1 hour', now());
insert into dispatch_issue_refills (project, marked_at, refilled_at) values ('FIX', now(), now());
insert into core_subjects (core, subject, now, minted) values ('workflow', 'FIX-8', 5, 3);
insert into core_obligation_tables (core, project, now, state) values ('workflow', 'OUT', 1, '{"Table":{"Entries":[],"Highest":[],"LastEffect":3,"Outage":9,"LastOutage":9},"Issues":null}');
insert into core_outage_origins (core, project, item, issue) values ('workflow', 'OUT', 9, 'FIX-1');
insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
	('core_outage', 'FIX-1', '{"project":"OUT","action":"join","item":9,"effect":4,"obligation":{"kind":"step","subject":"FIX-1/default/2/implementer/1","episode":13}}', 0, now(), '');
insert into design_gates (issue, artifact_id, latest_version, step, ever_opened, latest_digest_version, latest_digest, approval_current) values ('FIX-1', 'a-FIX-1', 2, 'spec', true, 1, 'd', false);
update pull_requests set merge_forward = jsonb_build_object('head', head_sha, 'base', 'main', 'phase', 'implementing', 'why', 'merge-next', 'askedAt', '2026-12-20T00:00:00Z') where number = 101;
update pull_requests set merge_forward = jsonb_build_object('head', 'earlier', 'base', 'main', 'phase', 'implementing', 'why', 'merge-next', 'askedAt', '2026-12-20T00:00:00Z') where number = 102;`

var reasonsThatAnOldStoreCannotMeet = map[string]string{
	"outbox.retro_bound-task":       "the same move deletes the row that task_retros changes",
	"task_retros.ended_by":          "the table comes with the same move",
	"dispatch_issue_refills.marked": "the move marks a project only in a store that already has the column which it adds",
}

func another(value any) any {
	switch v := value.(type) {
	case bool:
		return !v
	case float64:
		return -1
	case string:
		if at, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return at.AddDate(50, 0, 0)
		}
		return "zz"
	case []any:
		return []any{"zz"}
	case map[string]any:
		return map[string]any{"zz": 1}
	}
	return "zz"
}

func altered(t *testing.T, was, is, column string) string {
	t.Helper()
	var before, after map[string]any
	if err := errors.Join(json.Unmarshal([]byte(was), &before), json.Unmarshal([]byte(is), &after)); err != nil {
		t.Fatal(err)
	}
	name, field, nested := strings.Cut(column, ".")
	in, from, now := name, before, after
	if nested {
		in = field
		from, _ = before[name].(map[string]any)
		if now, _ = after[name].(map[string]any); now == nil {
			now = map[string]any{}
			after[name] = now
		}
	}
	value := now[in]
	if value == nil {
		value = from[in]
	}
	now[in] = another(value)
	encoded, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestEachReasonForAChangeLetsGoOfAnotherValue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := seededStore(t)
	alter(t, store, rowsForEveryReason+quietTreeTold+quietTreeNotice)
	m, err := loadManifest(reviewedJSON)
	if err != nil {
		t.Fatal(err)
	}
	c := &check{manifest: m, report: &report{out: io.Discard}}
	dump, err := copyDump(dumpOf(t, store))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := dump.remove(); err != nil {
			t.Error(err)
		}
	}()
	if c.build, err = buildMigrations(); err != nil {
		t.Fatal(err)
	}
	if c.copies, err = openCopies(ctx, scratchServer(t).dsn, c.report); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.copies.dropAll(context.Background()) })
	passed, _, err := c.passDump(ctx, dump)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.versions(ctx, passed); err != nil {
		t.Fatal(err)
	}
	if _, err := c.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !c.migrated {
		t.Fatalf("the store was not migrated: %v", c.report.Findings)
	}
	met := map[word]bool{}
	compare := func(from, to string, mapped bool, causes func(string) bool) {
		one := &comparison{stage: "s", manifest: m, mapped: mapped, causes: causes, names: &c.report.names,
			from: func(ctx context.Context) (*pgx.Conn, error) { return c.copies.connect(ctx, from) },
			to:   func(ctx context.Context) (*pgx.Conn, error) { return c.copies.connect(ctx, to) }}
		one.everyLoss = func(table *judgedTable, losses []loss) error {
			for _, each := range losses {
				if each.difference != rowsChanged {
					continue
				}
				for i := range m.Changes {
					entry := &m.Changes[i]
					if entry.Verdict == verdictHold || entry.Table != table.label || !slices.ContainsFunc(entry.Cause, causes) || !entry.matches(table.names, &each) {
						continue
					}
					held, err := one.hold(ctx, entry, []loss{each}, []int{0})
					if err != nil {
						return err
					}
					if len(held) == 0 {
						continue
					}
					met[entry.ID] = true
					for _, column := range each.columns {
						if !entry.covers(column) {
							continue
						}
						other := each
						other.now = altered(t, each.old, each.now, column)
						held, err := one.hold(ctx, entry, []loss{other}, []int{0})
						if err != nil {
							return fmt.Errorf("%s, with another value of %s: %w", entry.ID, column, err)
						}
						if len(held) != 0 {
							t.Errorf("%s still explains the row after its %s became another value", entry.ID, column)
						}
					}
				}
			}
			return nil
		}
		if _, err := one.run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	compare(untouched, migrated, true, func(string) bool { return true })
	if err := c.copies.create(ctx, booted, migrated); err != nil {
		t.Fatal(err)
	}
	if err := c.bootProject(ctx, booted, "FIX"); err != nil {
		t.Fatal(err)
	}
	compare(migrated, booted, false, isBoot)
	for _, entry := range m.Changes {
		if entry.Difference == rowsChanged && entry.Verdict != verdictHold && !met[entry.ID] && reasonsThatAnOldStoreCannotMeet[string(entry.ID)] == "" {
			t.Errorf("no row of this store meets the reason %s, so nothing here shows what it refuses", entry.ID)
		}
	}
	if len(met) == 0 || !slices.Contains(slices.Collect(maps.Keys(met)), "issues.released") {
		t.Error("the rows meet no reason")
	}
}

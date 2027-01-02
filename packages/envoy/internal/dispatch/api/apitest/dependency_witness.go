//go:build testhooks

package apitest

import (
	"cmp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var dependencyWitness = []string{
	`create or replace function dependency_witness_holds(space integer, id integer, exclusive boolean) returns boolean language sql volatile as $$
		select exists (
			select from pg_locks
			where locktype = 'advisory' and granted and pid = pg_backend_pid() and objsubid = 2
			  and database = (select oid from pg_database where datname = current_database())
			  and classid::bigint = (space::bigint & 4294967295) and objid::bigint = (id::bigint & 4294967295)
			  and (not exclusive or mode = 'ExclusiveLock'))
	$$`,
	`create or replace function dependency_witness_root(issue text) returns text language sql volatile as $$
		with recursive up as (
			select key, parent_key from issues where key = issue
			union
			select parent.key, parent.parent_key from issues parent join up on parent.key = up.parent_key
		)
		select coalesce((select key from up where parent_key is null), issue)
	$$`,
	`create or replace function dependency_witness_want(changed text, root text, exclusive boolean) returns void language plpgsql volatile as $$
	begin
		if not dependency_witness_holds(x'54524545'::integer, hashtext(root), exclusive) then
			raise exception 'dependency witness: % changed without the % dependency-tree lock of %',
				changed, case when exclusive then 'exclusive' else 'shared' end, root;
		end if;
	end
	$$`,
	`create or replace function dependency_witness_inserted(issue text) returns boolean language sql volatile as $$
		select position(' ' || issue || ' ' in coalesce(current_setting('dependency_witness.inserted', true), '')) > 0
	$$`,
	`create or replace function dependency_witness_tasks(attributes jsonb) returns jsonb language sql immutable as $$
		select case
			when jsonb_typeof(attributes->'tasks') is distinct from 'array' then null
			when jsonb_array_length(attributes->'tasks') = 0 then '[]'::jsonb
			when exists (
				select from jsonb_array_elements(attributes->'tasks') as task
				where task ?| array['role', 'type', 'agent', 'model', 'attests', 'workspace', 'merges', 'repository', 'pull_request', 'child_issue', 'qualified_needs'])
			then (
				select jsonb_agg(jsonb_build_object('id', task->'id', 'needs', task->'needs', 'qualified_needs', task->'qualified_needs',
					'child_issue', task->'child_issue', 'attests', task->'attests', 'merges', task->'merges', 'role', task->'role', 'type', task->'type')
					order by task->>'id')
				from jsonb_array_elements(attributes->'tasks') as task)
		end
	$$`,
	`create or replace function dependency_witness_issue_inserted() returns trigger language plpgsql volatile as $$
	begin
		if not dependency_witness_watches() then
			return null;
		end if;
		perform set_config('dependency_witness.inserted', coalesce(current_setting('dependency_witness.inserted', true), '') || ' ' || NEW.key || ' ', true);
		if NEW.parent_key is not null then
			perform dependency_witness_want('issues of ' || NEW.key, dependency_witness_root(NEW.parent_key), false);
		end if;
		return null;
	end
	$$`,
	`create or replace function dependency_witness_issue_updated() returns trigger language plpgsql volatile as $$
	declare
		root text;
	begin
		if not dependency_witness_watches() then
			return null;
		end if;
		foreach root in array array[
			case when OLD.parent_key is null then NEW.key else dependency_witness_root(OLD.parent_key) end,
			dependency_witness_root(NEW.key)]
		loop
			if root <> NEW.key or not dependency_witness_inserted(NEW.key) then
				perform dependency_witness_want('issues of ' || NEW.key, root, true);
			end if;
		end loop;
		return null;
	end
	$$`,
	`create or replace function dependency_witness_link_changed() returns trigger language plpgsql volatile as $$
	declare
		link issue_links%rowtype;
		root text;
	begin
		if not dependency_witness_watches() then
			return null;
		end if;
		if TG_OP = 'DELETE' then
			link := OLD;
		else
			link := NEW;
		end if;
		if link.kind <> 'blocked_by' then
			return null;
		end if;
		root := dependency_witness_root(link.issue_key);
		if root = link.issue_key and dependency_witness_inserted(root) then
			perform dependency_witness_want('issue_links of ' || link.issue_key, dependency_witness_root(link.target_key), false);
		else
			perform dependency_witness_want('issue_links of ' || link.issue_key, root, true);
		end if;
		return null;
	end
	$$`,
	`create or replace function dependency_witness_plan_changed() returns trigger language plpgsql volatile as $$
	declare
		before jsonb;
		issue text := coalesce(NEW.attributes->>'issue', NEW.id);
	begin
		if not dependency_witness_watches() then
			return null;
		end if;
		if TG_OP = 'UPDATE' then
			before := dependency_witness_tasks(OLD.attributes);
		end if;
		if before is distinct from dependency_witness_tasks(NEW.attributes) then
			perform dependency_witness_want('workflow_nodes of ' || issue, dependency_witness_root(issue), true);
		end if;
		return null;
	end
	$$`,
	`create or replace function dependency_witness_field_changed() returns trigger language plpgsql volatile as $$
	declare
		issue text := to_jsonb(case when TG_OP = 'DELETE' then OLD else NEW end)->>TG_ARGV[0];
	begin
		if dependency_witness_watches() and not dependency_witness_inserted(issue) then
			perform dependency_witness_want(TG_TABLE_NAME || ' of ' || issue, dependency_witness_root(issue), true);
		end if;
		return null;
	end
	$$`,
	`create or replace trigger dependency_witness_issue_inserted after insert on issues
		for each row execute function dependency_witness_issue_inserted()`,
	`create or replace trigger dependency_witness_issue_updated after update on issues for each row
		when (OLD.parent_key is distinct from NEW.parent_key or OLD.priority is distinct from NEW.priority
			or (OLD.closed_at is null and OLD.status <> 'done') is distinct from (NEW.closed_at is null and NEW.status <> 'done'))
		execute function dependency_witness_issue_updated()`,
	`create or replace trigger dependency_witness_link_changed after insert or delete on issue_links
		for each row execute function dependency_witness_link_changed()`,
	`create or replace trigger dependency_witness_plan_changed after insert or update on workflow_nodes for each row
		when (NEW.kind = 'plan') execute function dependency_witness_plan_changed()`,
	`create or replace trigger dependency_witness_repo_changed after update on issues for each row
		when (OLD.repo is distinct from NEW.repo) execute function dependency_witness_field_changed('key')`,
	`create or replace trigger dependency_witness_components_changed after insert or update or delete on issue_components
		for each row execute function dependency_witness_field_changed('issue_key')`,
	`create or replace trigger dependency_witness_component_changed after insert or update or delete on issue_component_members
		for each row execute function dependency_witness_field_changed('issue_key')`,
	`create or replace trigger dependency_witness_advances_changed after insert or update on priority_tuples for each row
		when (NEW.from_kind = 'issue' and NEW.kind = 'advances') execute function dependency_witness_field_changed('from_id')`,
}

// InstallDependencyWitness makes database refuse, until t ends, each write of the wait graph, and of what
// an existing issue advances, its repository and its components, whose transaction does not hold the lock
// of each issue tree that the write changes.
func InstallDependencyWitness(t testing.TB, database *store.Store) {
	t.Helper()
	watch := func(watches string) {
		SeedExec(t, database, "whether the dependency witness watches", `create or replace function dependency_witness_watches() returns boolean language sql stable as 'select `+watches+`'`)
	}
	watch("true")
	testcleanup.Add(t, func() { watch("false") })
	for _, part := range dependencyWitness {
		SeedExec(t, database, "the dependency witness", part)
	}
}

// RingAmong returns a ring of waits that database stores and that one of issues reaches, or nothing.
func RingAmong(t testing.TB, database *store.Store, issues []string) []workflowstore.DependencyNode {
	t.Helper()
	plans, err := workflowstore.NewestPlans(t.Context(), database.Pool, issues)
	if err != nil {
		t.Fatal(err)
	}
	graph := workflowstore.NewDependencyGraph(database.Pool, nil)
	for _, issue := range issues {
		ring, err := graph.PlanCycle(t.Context(), cmp.Or(plans[issue], &workflowstore.Plan{Issue: issue}))
		if err != nil {
			t.Fatal(err)
		}
		if len(ring) != 0 {
			return ring
		}
	}
	return nil
}

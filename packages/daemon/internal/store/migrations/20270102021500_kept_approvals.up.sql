-- 20270102021500_kept_approvals.up.sql — one kept approval for each design step of a root.
--
-- readmitted_approvals has room for one approval of a root. The release before reads and writes that table,
-- so the trigger kept_approvals_old_table keeps one there: the spec's, or the criteria's where the spec's is
-- not owed. Its condition leaves out what a foreign key does, because the release before also deletes rows of
-- outbox and issues, and a stale row must not replace an approval that it kept since. Its lock for each root lets
-- a second writer see the first one's row, where it would else write a step of its own over the spec's. A later
-- release drops readmitted_approvals and the trigger, once no release that can still be rolled back to reads the
-- table.
--
-- generation is the root's issues.generation when the row was written. An admission of the root raises it and
-- marks each step that it decides on with the new one. An admission of the release before leaves kept_approvals
-- as it is, so a mark above a row's generation says that the row is older than that decision
-- (record.TakeOverKeptApprovals).
--
-- The foreign keys lock issues and outbox against writes until the commit, and a daemon of the release before
-- can be writing both, outbox first or issues first. So the migration takes the two locks together before it
-- makes the table, each try for at most half a second, and gives both back where a try fails: a writer that
-- holds one and waits for the other goes on, and PostgreSQL ends neither side for a deadlock.
--
-- It carries no way back: the release before finds readmitted_approvals as it needs it, and this release takes
-- over what that one wrote there when it starts again (record.TakeOverKeptApprovals).
do $$
declare
  started constant timestamptz := clock_timestamp();
  budget constant interval := interval '15 seconds';
  pause double precision := 0.1;
  previous constant text := current_setting('lock_timeout');
begin
  perform set_config('lock_timeout', '500ms', true);
  loop
    begin
      lock table outbox, issues in share row exclusive mode;
      exit;
    exception when lock_not_available then
      if clock_timestamp() - started >= budget then
        raise;
      end if;
      perform pg_sleep(least(pause, extract(epoch from budget - (clock_timestamp() - started))));
      pause := least(pause * 2, 2);
    end;
  end loop;
  perform set_config('lock_timeout', previous, true);
end $$;
create table kept_approvals (
  issue text not null references issues (key) on delete cascade,
  step text not null check (step in ('criteria', 'spec')),
  artifact text not null default '',
  approved_version integer not null check (approved_version > 0),
  latest_version integer not null,
  generation bigint not null,
  claimed_by bigint references outbox (id) on delete set null,
  held_by_claim text,
  held_by_delivery text,
  primary key (issue, step),
  check (latest_version > approved_version));
create trigger kept_approvals_tree_fence after insert or update or delete on kept_approvals
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger kept_approvals_truncate_fence before truncate on kept_approvals
  for each statement execute function legion_tree_fence();
create function legion_keep_old_approval() returns trigger language plpgsql as $$
declare
  root text := case tg_op when 'DELETE' then old.issue else new.issue end;
begin
  perform pg_advisory_xact_lock(hashtext('legion.kept_approvals'), hashtext(root));
  insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version, claimed_by, held_by_claim, held_by_delivery)
    select issue, step, artifact, approved_version, latest_version, claimed_by, held_by_claim, held_by_delivery
    from kept_approvals where issue = root order by array_position(array['spec', 'criteria'], step) limit 1
    on conflict (issue) do update set step = excluded.step, artifact = excluded.artifact,
      approved_version = excluded.approved_version, latest_version = excluded.latest_version,
      claimed_by = excluded.claimed_by, held_by_claim = excluded.held_by_claim, held_by_delivery = excluded.held_by_delivery;
  if not found then
    delete from readmitted_approvals where issue = root;
  end if;
  return null;
end $$;
create trigger kept_approvals_old_table after insert or update or delete on kept_approvals
  for each row when (pg_trigger_depth() = 0) execute function legion_keep_old_approval();

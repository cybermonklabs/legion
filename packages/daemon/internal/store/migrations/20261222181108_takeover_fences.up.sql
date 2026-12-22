-- A take-in reserves issues across trees. A takeover acknowledgement binds the source's
-- authority to a destination. A manager row changes which tree governs an issue without
-- necessarily moving its environment. These writes need the exclusive project barrier:
-- each row's tree column names only the destination, not every tree that the write affects.
-- This migration follows both the takeover tables and the tree fence function.
--
-- Stop the daemons that share the database before running the way back.
--
-- begin;
-- drop trigger if exists issue_managers_tree_fence on issue_managers;
-- drop trigger if exists issue_managers_truncate_fence on issue_managers;
-- drop trigger if exists take_ins_tree_fence on take_ins;
-- drop trigger if exists take_ins_truncate_fence on take_ins;
-- drop trigger if exists takeover_acknowledgements_tree_fence on takeover_acknowledgements;
-- drop trigger if exists takeover_acknowledgements_truncate_fence on takeover_acknowledgements;
-- delete from schema_version where version = 20261222181108;
-- commit;
set local lock_timeout = '500ms';

-- Like the tree fence migration, release all table locks on a timeout before retrying.
do $fence$
declare
  started constant timestamptz := clock_timestamp();
  budget constant interval := interval '15 seconds';
  pause double precision := 0.1;
  fenced text;
begin
  loop
    begin
      foreach fenced in array array['issue_managers', 'take_ins', 'takeover_acknowledgements'] loop
        execute format('create trigger %I after insert or update or delete on %I for each row execute function legion_tree_fence(''exclusive'')',
          fenced || '_tree_fence', fenced);
        execute format('create trigger %I before truncate on %I for each statement execute function legion_tree_fence()',
          fenced || '_truncate_fence', fenced);
      end loop;
      return;
    exception when lock_not_available then
      if clock_timestamp() - started >= budget then
        raise;
      end if;
      perform pg_sleep(least(pause, extract(epoch from budget - (clock_timestamp() - started))));
      pause := least(pause * 2, 2);
    end;
  end loop;
end $fence$;

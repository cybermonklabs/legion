-- 20270102031700_decisions_step_gone.up.sql — the rows of the removed design-gate step decisions go.
--
-- A deployment gates the steps criteria and spec. No release since the contract entry
-- 20261202213731_decisions-step-gone writes a row of the step decisions or acts on one: each read of
-- these tables passes over such a row. This release drops that condition from its reads, so the rows
-- go here: the step's rows of design_gates and readmitted_approvals, and its entry in each queued
-- publication of an issue's design gates, which keeps its other entries and its place in the queue.
-- An issue that names the step in ready_pending_step loses that name with ready_pending_version, as
-- issues_ready_pending_shape ties the two. No code reads or writes that pair.
--
-- No approval is lost. A row's approved version is the daemon's copy of a review that Dispatch keeps.
--
-- It raises one warning with the count of each, also where all are zero, which the daemon writes to
-- its log (pg.Open). The warning names each document with an approved version, by which Dispatch
-- answers the review.
--
-- Another daemon of the database can write these rows meanwhile, and a writer of a row that the
-- migration holds waits behind it. So the issues come first, and the migration holds no outbox row
-- while it waits for an issue. Each wait for a lock ends at 500 ms, as in 20261222035058_tree_fence:
-- the try rolls back to its savepoint and lets every row go, and the next one starts after a pause
-- that doubles from 100 ms to at most 2 s. A lock timeout at or after 15 s from the first try fails
-- the migration with SQLSTATE 55P03, and the daemon's restart runs it again.
--
-- The checks design_gates_step_check, readmitted_approvals_step_check and
-- issues_ready_pending_step_check still admit the step: the release check runs the tests of the
-- release before on this schema, and those tests store such a row.
--
-- There is no down file. The way back deletes this migration's version row alone, so a roll forward
-- runs the file again. The release before reads past the rows that are gone, so it needs none back.
-- Stop the daemons first.
--
-- begin;
-- delete from schema_version where version = 20270102031700;
-- commit;
set local lock_timeout = '500ms';

do $decisions$
declare
  started constant timestamptz := clock_timestamp();
  budget constant interval := interval '15 seconds';
  pause double precision := 0.1;
  pending bigint;
  gates bigint;
  approved text;
  kept bigint;
  publications bigint;
begin
  loop
    begin
      update issues set ready_pending_step = null, ready_pending_version = null where ready_pending_step = 'decisions';
      get diagnostics pending = row_count;

      with gone as (
        delete from design_gates where step = 'decisions' returning issue, artifact_id, approved_version)
      select count(*), string_agg(format('%s document %s version %s', issue, artifact_id, approved_version), ', ' order by issue)
          filter (where approved_version is not null)
        into gates, approved from gone;

      delete from readmitted_approvals where step = 'decisions';
      get diagnostics kept = row_count;

      update outbox set payload = jsonb_set(payload, '{gates}',
          (select coalesce(jsonb_agg(entry.gate order by entry.position), '[]'::jsonb)
            from jsonb_array_elements(payload -> 'gates') with ordinality as entry (gate, position)
            where entry.gate ->> 'step' is distinct from 'decisions'))
        where kind = 'design_gates_publish' and payload -> 'gates' @> '[{"step": "decisions"}]';
      get diagnostics publications = row_count;
      exit;
    exception when lock_not_available then
      if clock_timestamp() - started >= budget then
        raise;
      end if;
      perform pg_sleep(least(pause, extract(epoch from budget - (clock_timestamp() - started))));
      pause := least(pause * 2, 2);
    end;
  end loop;

  raise warning 'removed the design-gate step decisions: % design gates, % kept approvals, % queued publications, % pending steps; approved: %',
    gates, kept, publications, pending, coalesce(approved, 'none');
end $decisions$;

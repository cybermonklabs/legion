-- 20270101112417_decisions_step_gone.up.sql — the rows of the removed design-gate step decisions go.
--
-- A deployment gates the steps criteria and spec. No release since the contract entry
-- 20261202213731_decisions-step-gone writes a row of the step decisions or acts on one, and each of
-- them read past such a row. This release reads none past it, so the rows go here: the step's rows of
-- design_gates and readmitted_approvals, and its entry in each queued publication of an issue's
-- design gates. A publication keeps its other entries and its place in the queue. An issue that names
-- it in ready_pending_step loses that name with ready_pending_version, as issues_ready_pending_shape
-- ties the two. No code reads or writes that pair.
--
-- No approval is lost. A row's approved version is the daemon's copy of a review that Dispatch keeps.
--
-- Where it removes something it raises a warning that says how much, which the daemon writes to its
-- log (pg.Open). It names each document with an approved version, by which Dispatch answers the review.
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
-- delete from schema_version where version = 20270101112417;
-- commit;
do $decisions$
declare
  gates bigint;
  kept bigint;
  publications bigint;
  pending bigint;
  approved text;
begin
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

  update issues set ready_pending_step = null, ready_pending_version = null where ready_pending_step = 'decisions';
  get diagnostics pending = row_count;

  if gates + kept + publications + pending > 0 then
    raise warning 'removed the design-gate step decisions: % design gates, % kept approvals, % queued publications, % pending steps; approved: %',
      gates, kept, publications, pending, coalesce(approved, 'none');
  end if;
end $decisions$;

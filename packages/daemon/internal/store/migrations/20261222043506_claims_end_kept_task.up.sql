-- 20261222043506_claims_end_kept_task.up.sql — a claim records whether the last end of its session
-- kept its phase task for the start that brings the claim back.
--
-- A worker's stop keeps the task of its phase, so the operator's retry sends it, the task the
-- provider-error ladder kept among them, and the phase restart's own task waits behind it (R3,
-- scripts/e2e/provider-error-retry.sh). A worker's exit and every close keep it too. A tree root's
-- stop and exit, and every end the daemon makes on its own, retire that task, so the next start
-- hands over the task its own start brings (supervise's endKeepsTask). The release before told the
-- two apart by state: a claim whose end kept the task was retired, one whose end retired it
-- suspended. Both are now queued with their session kept (20261222043505_claims_over), so a build
-- from the store after a daemon restart between a stop and its retry would retire the kept task.
-- end_kept_task records which end it was (supervise.Claim.EndKeptTask): each end of a claim's
-- session writes it, and the build reads it.
--
-- The backfill marks each claim that 20261222043505_claims_over queued from retired and that is
-- still queued (claims_queued_from_retired records their tokens): the release before kept the
-- phase task of every retired claim, and the mark keeps it across the upgrade. Every other claim
-- reads false, as a suspended claim of the release before retired its phase task. A schema that
-- 20261222043505_claims_over did not make has no claims_queued_from_retired and no claim queued
-- from retired, so the backfill reads the table only where it stands: a test that applies this
-- migration alone over an older schema builds such a one. The column's default is a constant, so
-- adding it rewrites no row, and no index reads it.
--
-- Run the way back with every daemon sharing the database stopped, in its place among the ways back
-- the store's recorded application order determines ("The ways back a rollback runs" in
-- docs/kubernetes.md). It drops the column, which nothing of the release before reads.
--
-- begin;
-- alter table claims drop column if exists end_kept_task;
-- delete from schema_version where version = 20261222043506;
-- commit;
alter table claims add column end_kept_task boolean not null default false;
do $$
begin
  if to_regclass('claims_queued_from_retired') is not null then
    update claims set end_kept_task = true
      where state = 'queued' and token in (select token from claims_queued_from_retired);
  end if;
end
$$;

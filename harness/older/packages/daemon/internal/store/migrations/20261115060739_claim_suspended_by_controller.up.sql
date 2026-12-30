-- 20261115060739_claim_suspended_by_controller.up.sql — 'controller' joins the sources of
-- supervise.Claim.SuspendedBy: the project's controller suspended the claim's agent through its own
-- `legion` tool (api's suspendAgent). The daemon holds it as it holds an operator's suspension:
-- no rule resumes it, it keeps the claim's phase and its pending delivery, and only a resume by
-- the controller or the operator lifts it. The check 20261101201850 wrote is dropped and written
-- again with the new value. No row holds it yet, so there is nothing to backfill.
--
-- It carries no way back of its own: the check keeps the new source after a rollback, since an
-- earlier release never writes it, and the way back of 20261126110259_merge_holds_changed, the
-- newest migration of its release, hands each suspension the controller holds to the operator.
alter table claims drop constraint if exists claims_suspended_by_check;
alter table claims add constraint claims_suspended_by_check
  check (suspended_by in ('', 'unknown', 'operator', 'daemon', 'exit', 'released', 'controller'));

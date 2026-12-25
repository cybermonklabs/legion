-- 20261225124047_left_pod_close_removed.up.sql — no close of a left pod.
--
-- The daemon no longer runs a pod pass that closes the pod of a child that left the workflow while
-- its tree runs on. Only that close, and the conversion in 20261224143259_no_sandbox_check, queued
-- an end_session row or an issue_suspend row that names a turn start (turnStart) or a pod (podUid).
-- This release decodes outbox rows strictly and its payloads have neither key, so such a row fails
-- on every attempt and stalls its issue's lane. This deletes each such row. The rows that an issue's
-- done event queues name neither key, and this leaves them.
--
-- It carries no way back: the release before decodes every row this leaves, and a row this deletes
-- does not come back.
delete from outbox where kind = 'supervise' and payload->>'op' = 'end_session'
  and (payload ? 'turnStart' or payload ? 'podUid');
delete from outbox where kind = 'issue_suspend'
  and (payload ? 'turnStart' or payload ? 'podUid');

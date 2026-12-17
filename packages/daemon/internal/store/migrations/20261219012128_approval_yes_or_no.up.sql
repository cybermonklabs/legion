-- 20261219012128_approval_yes_or_no.up.sql — an approval of a head the pull request has left is set to no.
--
-- An approval is yes or no (spec v129 R13): yes from its review until a reset sets it to no, which
-- the decision's endedReason names, whatever head the pull request stands at now. This release makes
-- each reset when its event happens, and judges each move of the head by walking its commits against
-- main (pull_requests.move_reads, classify.ForwardMergesFrom). The
-- release before compared the approved head with the head the pull request stands at instead, and
-- let an approval stand at a later head only through one read of the move from the approved head to
-- it (forward_read, which 20261219012127_move_reads turned into one move read). So this migration
-- sets to no, once, every approval with no reset whose head is not the head its open pull request
-- stands at, unless a move read from the approved head to that head is judged forward or is still
-- owed; such an approval the release before let stand, or held on a read still on its way. It does
-- so on the reviewer's phase row, against the own pull request of the row's task (the pull request
-- on that task's branch at the issue's generation, or on the issue's own branch where the issue has
-- no plan), and on a pull request's own decision against itself. A decision of a pull request that
-- is not open, and an approval of the head the pull request stands at, stay as they are.
--
-- The way back, the paragraph below, run with the daemon stopped and before the way back of
-- 20261219012127_move_reads, deletes this migration's version row. The release before reads the
-- reset this migration writes as an ended approval, and it would not have let such an approval
-- stand either; so nothing it wrote needs restoring. A roll forward finds those approvals already no.
--
-- delete from schema_version where version = 20261219012128;
update phases p
set decision = jsonb_set(p.decision, '{endedReason}',
  to_jsonb('it approves ' || (p.decision->>'head') || ', not the head ' || own.head_sha))
from (
  select pr.issue, coalesce(t.task, '') as task, pr.head_sha, pr.move_reads
  from pull_requests pr
  join issues i on i.key = pr.issue
  left join plan_tasks t on t.issue = i.key and t.generation = i.generation and t.branch = pr.branch
  where pr.state = 'open'
) own
where p.role = 'reviewer' and own.issue = p.issue and own.task = p.step_task
  and p.decision->>'state' = 'approved' and coalesce(p.decision->>'endedReason', '') = ''
  and coalesce(p.decision->>'head', '') <> own.head_sha
  and not exists (select 1 from jsonb_array_elements(coalesce(own.move_reads, '[]'::jsonb)) move
    where move->>'before' = p.decision->>'head' and move->>'sha' = own.head_sha
      and coalesce((move->>'forward')::boolean, true));
update pull_requests pr
set review_decision = jsonb_set(pr.review_decision, '{endedReason}',
  to_jsonb('it approves ' || (pr.review_decision->>'head') || ', not the head ' || pr.head_sha))
where pr.state = 'open' and pr.review_decision->>'state' = 'approved' and coalesce(pr.review_decision->>'endedReason', '') = ''
  and coalesce(pr.review_decision->>'head', '') <> pr.head_sha
  and not exists (select 1 from jsonb_array_elements(coalesce(pr.move_reads, '[]'::jsonb)) move
    where move->>'before' = pr.review_decision->>'head' and move->>'sha' = pr.head_sha
      and coalesce((move->>'forward')::boolean, true));

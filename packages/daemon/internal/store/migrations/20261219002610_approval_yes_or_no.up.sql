-- 20261219002610_approval_yes_or_no.up.sql — an approval of a head the pull request has left is set to no.
--
-- An approval is yes or no (spec v117 R13): yes from its review until a reset sets it to no, which
-- the decision's endedReason names, whatever head the pull request stands at now. This release makes
-- each reset when its event happens, and judges a move of the head while the approval is yes by
-- Dispatch's comparison of that move (the pull request's forward_read at its head). A release before
-- this one compared the approved head with the head the pull request stands at instead, so it could
-- leave an approval of a head the branch has left with no reset and no comparison at the head; this
-- release would read that approval as yes. So this migration sets to no, once, every approval with
-- no reset whose head is not the head its open pull request stands at, where no comparison at that
-- head on its base will judge the move: on the reviewer's phase row, against the own pull request of
-- the row's task (the pull request on that task's branch at the issue's generation, or on the issue's
-- own branch where the issue has no plan), and on a pull request's own decision against itself. A
-- decision of a pull request that is not open, and an approval of the head the pull request stands
-- at, stay as they are.
--
-- The way back, the paragraph below, run with the daemon stopped, deletes this migration's version
-- row. The release before reads the reset this migration writes as an ended approval, and it would
-- not have let such an approval stand either, since its head is not the head the pull request
-- stands at; so nothing it wrote needs restoring. A roll forward finds those approvals already no.
--
-- delete from schema_version where version = 20261219002610;
update phases p
set decision = jsonb_set(p.decision, '{endedReason}',
  to_jsonb('it approves ' || (p.decision->>'head') || ', not the head ' || own.head_sha))
from (
  select pr.issue, coalesce(t.task, '') as task, pr.head_sha, pr.base, pr.forward_read
  from pull_requests pr
  join issues i on i.key = pr.issue
  left join plan_tasks t on t.issue = i.key and t.generation = i.generation and t.branch = pr.branch
  where pr.state = 'open'
) own
where p.role = 'reviewer' and own.issue = p.issue and own.task = p.step_task
  and p.decision->>'state' = 'approved' and coalesce(p.decision->>'endedReason', '') = ''
  and coalesce(p.decision->>'head', '') <> own.head_sha
  and not (coalesce(own.forward_read->>'head', '') = own.head_sha and coalesce(own.forward_read->>'baseBranch', '') = own.base);
update pull_requests
set review_decision = jsonb_set(review_decision, '{endedReason}',
  to_jsonb('it approves ' || (review_decision->>'head') || ', not the head ' || head_sha))
where state = 'open' and review_decision->>'state' = 'approved' and coalesce(review_decision->>'endedReason', '') = ''
  and coalesce(review_decision->>'head', '') <> head_sha
  and not (coalesce(forward_read->>'head', '') = head_sha and coalesce(forward_read->>'baseBranch', '') = base);

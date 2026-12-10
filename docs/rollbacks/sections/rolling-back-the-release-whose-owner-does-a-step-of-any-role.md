# Rolling back the release whose owner does a step of any role

This release lets an issue's own architect do an owner-keyed step of any role and its retro.
Identify it by `packages/daemon/internal/api/contract_20261208191510_complete-step.go`, which adds `POST /legion/v1/steps/complete`, rather than by a release number.
The earlier release already holds the owner's acceptance and reads and delivers its `owner-step` notices.
A rollback below that earlier release also takes [its separate procedure](../20261128211638_step_owner_told.md#rolling-back-below-the-release-whose-owner-does-a-step), after this one.
Do not delete its owner-step notices as part of a rollback to that release.

## Park each issue whose plan the release before refuses, before its image is pinned

The earlier registration and default-step loaders refuse five task shapes that this release can run:
an `owner` key on a role other than `acceptance`; an unkeyed `acceptance` or an acceptance key other than `owner`; no `implementer` step; a tester, reviewer or acceptance before the implementer; and another implementation-type role after the implementer.
Its stored-plan reader does not validate an existing plan again, so leaving such a task active can run it incorrectly.
It has no route for the owner's step or retro report and does not resolve a keyed retro through this release's stored worker selection.
A retro with no implementation and no pull request can wait forever in its merge under that release.

Before pinning the earlier image, change each project's `default_steps` to shapes its loader accepts.
Change or remove each experiment arm whose `plan` is `owner-alone`; the earlier loader accepts only `owner` and `default`.
If removing an arm leaves one under a mode that needs several, change the mode too.
Keep a record of each configuration change for the roll-forward.
Do not clear persisted assignments to make the configuration load: the task inventory below includes the plans they selected.
The earlier release reads a persisted `owner-alone` assignment but carries out no rule for that word, so it takes later plans and stops as for `owner`; rolling forward does not undo those plans or runs.

Run the four statements below in order: list, acts, unpublished count, check.
Run the list, acts and check on the daemon's database and the unpublished count on Dispatch's database.
Replace `<PROJECT>` with the project key of the daemon that rolls back.
The list reads every generation's version in force, not only the newest generation or newest giver.
It includes every unsupported task not done, and unsupported done tasks from an owner's plan, which a new run could take again.
It deliberately does not copy the daemon's plan-selection rules into SQL.
It prints the inputs those rules read: issue, task, state, place, phase, status, step and reason, generation and own generation, time and givers, and the persisted experiment plan.
An unrecorded issue can have a generation-zero plan; its phase is `not recorded`, status empty and own generation null.
Each reason is a separate line.

Read each listed issue and all its descendants in Dispatch, including descendants of another project.
Use `dispatch read --issue <KEY>` and replace `<DISPATCH_READS>` with a JSON array of these observations:
`[{"key":"<KEY>","status":"<status>","label":true,"parent":"<parent key, or empty>"}]`.
Set `label` to whether `legion` is present.
A missing listed key prevents the check from clearing.

The acts print what the operator must do, in `seq` order, children first.
They do not write Dispatch themselves.
Move active listed issues and active descendants of this project to `backlog`, and remove their `legion` labels.
For a listed issue already at `triage`, `backlog` or `icebox`, remove only the label.
An issue already at one of those statuses is not a moved issue and does not receive a roll-forward `todo`.
A done issue keeps its label: Dispatch refuses label edits on closed issues.
Keep a list of moves separately from label-only changes.

Follow Dispatch's parent-status rule.
A child's backlog precedes its parent's backlog.
If another project's open child prevents a parent's move, leave that parent's label unchanged and wait for that child's own project to act.
No statement below changes another project.
Removing a parked root's label prevents a later spec approval from handing it back to Legion under the earlier release.
Until the roll-forward, nobody writes `todo` or `done` on a listed issue, including one already done, or runs it again with `rerun_child`.
A later close can open a retro whose plan the earlier release cannot run.

End every open retro before pinning the earlier image, including retros of done issues and retros beside merges.
Its agent reports it: an owner uses rated `complete_step`, a worker `handoff_complete`.
Otherwise let the retro reach its existing bound, 24 hours after its start.
Let this release deliver every queued status write for a listed issue.
A write whose label has gone acts no further; if a queued write moved an issue again, move it back to backlog.

Read the intake drain while this release still runs.
Replace `<INTAKE_PENDING>` with all five observations:
`{"unpublished":0,"num_pending":0,"num_ack_pending":0,"give_ups":0,"store":"none"}`.
Zero is an observed count, not a value to assume.

- `unpublished` is the third statement below, run on Dispatch's database.
  It includes unpublished issue events, including retries, but excludes pending subscription commands, which Dispatch never publishes.

- `num_pending` and `num_ack_pending` come from `nats consumer info ENVOY_NOTIFICATIONS legion-go-<PROJECT>-dispatch --json`.
  Keep its `delivered.stream_seq` too.

- If both consumer counts are zero, inspect the stream itself after that delivered sequence on `notifications.dispatch.issue.>`, the subject the consumer reads:
  use `nats request '$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS' '{"seq":<delivered + 1>,"next_by_subj":"notifications.dispatch.issue.>"}'`.
  A stored message can precede the update of a consumer's pending count.
  Use `store: "message"` if the response holds a message, `"none"` only if it returns no message found, code 404, and `"failed"` for another answer or no answer.
  When either pending count is positive, use `"none"`; the positive count already holds the check.

- `give_ups` is the sum of open counts under `intakeGiveUps.consumers` in `GET /legion/v1/state`.

The check prints every remaining reason to wait in `selected_by`:
`in_workflow`, a listed recorded issue still active; `record_status`, a recorded active status even if its phase is done; `status`, an active Dispatch observation; `label`, an unclosed listed issue still labelled; `missing_key`, an absent Dispatch observation; `open_retro`, any open project retro; `queued_write`, a queued status write for a listed issue; and `intake_pending`, any undrained input.
An open retro with no listed plan gets its own line.
An intake hold gets a line even if the inventory is empty.
Act on the clauses, reread and repeat until the check returns no rows.
Stop every daemon sharing the database and run the check once more with those same observed inputs.
If it returns a row, restart this release, act and repeat the drain.
A new plan, status or retro can have arrived since the previous read.

## Statements

```sql
-- 1. The list, on this release's database: each task the release before refuses, one line for each reason.
with listed as (
  select t.issue, t.generation, t.task, t.state, t.running_kind, t.position, v.given_at, v.given_by, v.earlier_givers,
    (select min(s.position) from plan_steps s where (s.issue, s.generation, s.task) = (t.issue, t.generation, t.task) and s.role = 'implementer') as implementer_at
  from plan_tasks t
  join issue_plans v on (v.issue, v.generation) = (t.issue, t.generation)
    and v.version = (select max(n.version) from issue_plans n where (n.issue, n.generation) = (t.issue, t.generation))
  where split_part(t.issue, '-', 1) = '<PROJECT>'
    and (t.state <> 'done' or v.source = 'owner')
), reasons as (
  select issue, generation, task, null::integer as step, 'no step implementer' as reason from listed where implementer_at is null
  union all
  select l.issue, l.generation, l.task, s.position, r.reason
  from listed l
  join plan_steps s on (s.issue, s.generation, s.task) = (l.issue, l.generation, l.task)
  cross join lateral (values
    (s.agent_key = 'owner' and s.role <> 'acceptance', s.role || ':owner, the key owner on a role but acceptance'),
    (s.role = 'acceptance' and s.agent_key = '', 'acceptance with no key'),
    (s.role = 'acceptance' and s.agent_key not in ('', 'owner'), 'acceptance:' || s.agent_key || ', a key on acceptance but owner'),
    (s.role in ('tester', 'reviewer', 'acceptance') and s.position < coalesce(l.implementer_at, s.position + 1), s.role || ' with no step implementer before it'),
    (s.role <> 'implementer' and s.type = 'implementation' and s.position > l.implementer_at, s.role || ' of the type implementation after the step implementer')
  ) as r (hit, reason)
  where r.hit
)
select l.issue, l.task, l.state,
  case l.running_kind when '' then 'none' when 'step' then 'step ' || l.position else l.running_kind end as place,
  coalesce(i.phase, 'not recorded') as phase, coalesce(i.status, '') as status, r.step, r.reason,
  l.generation, i.generation as own_generation, l.given_at, l.given_by, l.earlier_givers,
  coalesce((select string_agg(e.plan, ' ' order by e.experiment) from experiment_assignments e where e.issue_key = l.issue and e.plan <> ''), '') as experiment_plan
from reasons r
join listed l on (l.issue, l.generation, l.task) = (r.issue, r.generation, r.task)
left join issues i on i.key = l.issue
order by l.issue, l.generation, l.task, r.step nulls first, r.reason;

-- 2. The acts, on this release's database: each move to backlog and each label taken off, children first.
with recursive listed as (
  select t.issue, t.generation, t.task, t.state, t.running_kind, t.position, v.given_at, v.given_by, v.earlier_givers,
    (select min(s.position) from plan_steps s where (s.issue, s.generation, s.task) = (t.issue, t.generation, t.task) and s.role = 'implementer') as implementer_at
  from plan_tasks t
  join issue_plans v on (v.issue, v.generation) = (t.issue, t.generation)
    and v.version = (select max(n.version) from issue_plans n where (n.issue, n.generation) = (t.issue, t.generation))
  where split_part(t.issue, '-', 1) = '<PROJECT>'
    and (t.state <> 'done' or v.source = 'owner')
), reasons as (
  select issue, generation, task, null::integer as step, 'no step implementer' as reason from listed where implementer_at is null
  union all
  select l.issue, l.generation, l.task, s.position, r.reason
  from listed l
  join plan_steps s on (s.issue, s.generation, s.task) = (l.issue, l.generation, l.task)
  cross join lateral (values
    (s.agent_key = 'owner' and s.role <> 'acceptance', s.role || ':owner, the key owner on a role but acceptance'),
    (s.role = 'acceptance' and s.agent_key = '', 'acceptance with no key'),
    (s.role = 'acceptance' and s.agent_key not in ('', 'owner'), 'acceptance:' || s.agent_key || ', a key on acceptance but owner'),
    (s.role in ('tester', 'reviewer', 'acceptance') and s.position < coalesce(l.implementer_at, s.position + 1), s.role || ' with no step implementer before it'),
    (s.role <> 'implementer' and s.type = 'implementation' and s.position > l.implementer_at, s.role || ' of the type implementation after the step implementer')
  ) as r (hit, reason)
  where r.hit
), reads as (
  select d.key, d.status, d.label, d.parent from jsonb_to_recordset('<DISPATCH_READS>'::jsonb) as d (key text, status text, label boolean, parent text)
), beneath (key, depth) as (
  select distinct issue, 0 from reasons
  union
  select d.key, b.depth + 1 from beneath b join reads d on d.parent = b.key
)
select row_number() over (order by max(b.depth) desc, b.key, x.position) as seq, b.key as issue, x.act
from beneath b
join reads d on d.key = b.key
cross join lateral (values
  (1, 'move to backlog', d.status not in ('triage', 'backlog', 'icebox', 'done')),
  (2, 'take the label legion off', d.label and d.status <> 'done' and (d.status not in ('triage', 'backlog', 'icebox', 'done') or b.key in (select issue from reasons)))
) as x (position, act, due)
where split_part(b.key, '-', 1) = '<PROJECT>' and x.due
group by b.key, x.position, x.act
order by seq;

-- 3. The unpublished count, on Dispatch's database: the project's events that wait to be published.
select count(*) as unpublished
from events e
where e.published_at is null
  and (e.payload ->> 'pending') is distinct from 'true'
  and split_part(e.issue_key, '-', 1) = '<PROJECT>';

-- 4. The check, on this release's database: each line that still holds the rollback, with the clauses that select it.
with listed as (
  select t.issue, t.generation, t.task, t.state, t.running_kind, t.position, v.given_at, v.given_by, v.earlier_givers,
    (select min(s.position) from plan_steps s where (s.issue, s.generation, s.task) = (t.issue, t.generation, t.task) and s.role = 'implementer') as implementer_at
  from plan_tasks t
  join issue_plans v on (v.issue, v.generation) = (t.issue, t.generation)
    and v.version = (select max(n.version) from issue_plans n where (n.issue, n.generation) = (t.issue, t.generation))
  where split_part(t.issue, '-', 1) = '<PROJECT>'
    and (t.state <> 'done' or v.source = 'owner')
), reasons as (
  select issue, generation, task, null::integer as step, 'no step implementer' as reason from listed where implementer_at is null
  union all
  select l.issue, l.generation, l.task, s.position, r.reason
  from listed l
  join plan_steps s on (s.issue, s.generation, s.task) = (l.issue, l.generation, l.task)
  cross join lateral (values
    (s.agent_key = 'owner' and s.role <> 'acceptance', s.role || ':owner, the key owner on a role but acceptance'),
    (s.role = 'acceptance' and s.agent_key = '', 'acceptance with no key'),
    (s.role = 'acceptance' and s.agent_key not in ('', 'owner'), 'acceptance:' || s.agent_key || ', a key on acceptance but owner'),
    (s.role in ('tester', 'reviewer', 'acceptance') and s.position < coalesce(l.implementer_at, s.position + 1), s.role || ' with no step implementer before it'),
    (s.role <> 'implementer' and s.type = 'implementation' and s.position > l.implementer_at, s.role || ' of the type implementation after the step implementer')
  ) as r (hit, reason)
  where r.hit
), reads as (
  select d.key, d.status, d.label, d.parent from jsonb_to_recordset('<DISPATCH_READS>'::jsonb) as d (key text, status text, label boolean, parent text)
), intake as (
  select (p.unpublished > 0 or p.num_pending > 0 or p.num_ack_pending > 0 or p.give_ups > 0 or p.store <> 'none') as pending
  from jsonb_to_record('<INTAKE_PENDING>'::jsonb) as p (unpublished integer, num_pending integer, num_ack_pending integer, give_ups integer, store text)
), retros as (
  select o.issue, o.generation from run_retros o
  where split_part(o.issue, '-', 1) = '<PROJECT>' and o.opened_at is not null and o.ended_at is null
), lines as (
  select r.issue, r.generation, r.task, r.step, r.reason, true as listed from reasons r
  union all
  select o.issue, o.generation, null, null, null, false from retros o where o.issue not in (select issue from reasons)
  union all
  select null, null, null, null, null, false where not exists (select 1 from reasons)
), judged as (
  select l.issue, l.generation, l.task, l.step, l.reason, array_remove(array[
    case when l.listed and i.status not in ('triage', 'backlog', 'icebox', 'done') and i.phase <> 'done' then 'in_workflow' end,
    case when l.listed and i.status not in ('triage', 'backlog', 'icebox', 'done') then 'record_status' end,
    case when l.listed and d.status not in ('triage', 'backlog', 'icebox', 'done') then 'status' end,
    case when l.listed and d.label and d.status <> 'done' then 'label' end,
    case when l.listed and d.key is null then 'missing_key' end,
    case when l.issue in (select issue from retros) then 'open_retro' end,
    case when l.listed and exists (select 1 from outbox w where w.kind = 'dispatch_status' and w.issue = l.issue) then 'queued_write' end,
    case when (select pending from intake) then 'intake_pending' end
  ], null) as selected_by
  from lines l
  left join issues i on i.key = l.issue
  left join reads d on d.key = l.issue
)
select issue, generation, task, step, reason, selected_by from judged
where cardinality(selected_by) > 0
order by issue nulls last, generation, task, step nulls first, reason;
```

## Roll forward after parking

Set the `legion` label again before writing a person's `todo` on each moved issue.
Write parents before children: Dispatch refuses a child's todo under a parent at backlog.
A moved child whose parent was not moved can take todo at once.
If that parent has since moved to backlog through its own owner or project, keep the child on the list and retry only after that parent reopens.
Do not act in another project to force it.
Restore only the label, with no todo, for each label-only change.
A person's label on an unrecorded triage root hands it to Legion at that write; to keep it out, leave the label off and tell its owner.

Todo starts a moved issue again at its plan's first step; this is the cost of parking it.
Admission decides when it runs:

- A root or a child beneath a parent at work runs again in its tree.

- A child beneath an accepted ancestor, in retro or merging or held from either, waits at admitted until that ancestor closes.
  A parent held before its retro for its children is different: its child can run at once.

- A child of a lingering closed tree becomes its own root.
  A plan given only by an architect of the old tree is passed over for the project's defaults, with one `plan-not-taken` notice.
  Its new owner can give a plan before that first step.

- A never-recorded child is recorded by todo beneath its recorded parent.
  If that parent is also unrecorded, it becomes its own root, takes no slot while a live ancestor holds it, and starts once that tree closes without waiting for the unrecorded parent.

- An issue left at icebox or triage with its label restored but no todo stays there until a person moves it and its parent.

## Clear only incompatible queued rows

Do this only after the final check is empty, with this project's daemon stopped and before pinning the earlier image.
For a rollback across several releases, perform this procedure before older procedures that delete plan tables.
Use one `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1` session and replace `<PROJECT>`.
The earlier reader rejects `slot_credential`, `merge-forward-lost`, the merge-forward `covers` field, and an acceptance-role merge-forward hold or landed outside the deployment-role phase.
It retries those rows indefinitely; an unreadable queued slot operation can also break the reads used by admission.
No earlier migration removes them.
The following statements keep owner-step notices and all other compatible payloads, strip only `covers` where necessary, and affect this project alone.

```sql
delete from outbox where kind = 'supervise' and payload->>'op' = 'slot_credential' and split_part(issue, '-', 1) = '<PROJECT>';
delete from outbox where kind = 'notice' and payload->>'kind' = 'merge-forward-lost' and split_part(issue, '-', 1) = '<PROJECT>';
delete from outbox where kind = 'merge_forward' and payload->>'step' in ('hold', 'landed') and payload->>'role' = 'acceptance' and split_part(issue, '-', 1) = '<PROJECT>';
update outbox set payload = payload - 'covers' where kind = 'merge_forward' and payload ? 'covers' and split_part(issue, '-', 1) = '<PROJECT>';
```

The earlier reader tolerates `agent` and `told` in `pull_requests.merge_forward`, dropping them when it rewrites the record; they need no SQL.
Start the earlier image only after the queue cleanup.
Each deleted slot write-back is lost, but the earlier refresh writes the claim's own App within its ordinary minute.
Each deleted merge-forward-lost notice is lost; the earlier release only logs such a failure.
A deleted acceptance hold or landed no longer tells that waiting agent the merged head.
An ask whose `covers` was stripped still reaches its named claim, but no longer tells that claim the duty of the unqueued hold.
This cleanup does not restore a policy that asks for a new GitHub review after an already-approved forward merge.

## A launcher and a daemon of different releases

This release's launcher advertises `credentialCheck` in its hello and answers `launcher_credential_check`: it reads a slot's `hosts.yml` once, as a bounded regular file, and compares the token's SHA-256 digest with the digest the daemon supplies.
An earlier daemon ignores the hello's `credentialCheck` member and sends no check.
An earlier worker image's launcher advertises no `credentialCheck` capability.
For that launcher, sandbox's `SlotHoldsCredential` returns `ErrAwaitsPodUpdate` without sending the new frame.
A capable launcher's lost or replaced connection returns `ErrSlotCredentialPending`, not `ErrAwaitsPodUpdate`.

## Retain last-pass decisions and immutable run identities

`20261208192307_owner_steps.up.sql` adds nullable `step_starts.passed_with_pull_request` and the task's `last_pass_generation`, `last_pass_place` and `last_pass_starts` pointer.
A last pass freezes PR presence on the actual stored run, and a carried task keeps the pointer to that run.
A fresh copy keeps no decision.
The upgrade recovers a decision for tasks already in retro or merge from the PR record as it stands at upgrade; it cannot reconstruct a record changed before upgrade.
A merger's return and a held retro's later start must not overwrite that decision.
A matching actual task, generation, place and attempt is required to read it.
Another task or a later start uses its own decision, or the current PR record where no decision exists.
The no-PR branch finishes at the retro with no merger or production check.
The PR-present branch retains the current retro-beside-merge schedule, including parent holds and merger returns.

Leave these nullable columns and this migration's version in place during rollback.
The earlier image does not name them and its later starts have no decision.
A roll-forward does not run a recorded migration twice, so the old values remain available only to their original runs.
Two older ways back drop these columns and delete this migration's version, so the roll-forward runs it again:
the step-run way back ([Rolling back the release that stores one row for each run of a step](../20261207052831_step_runs.md#rolling-back-the-release-that-stores-one-row-for-each-run-of-a-step)) drops `step_run_role`, whose owner rule only this migration writes, and the issue-plans way back ([Rolling back the release whose owner's plan picks the steps](../20261117034837_issue_plans.md#rolling-back-the-release-whose-owners-plan-picks-the-steps)) drops the plan tables and the last-pass pointers with them.
The roll-forward recreates the columns and recovers a decision only for a task already past its last step, from the pull request records then present; every other decision, and each plan the issue-plans way back drops, is lost.
The migration changes future run-role selection, not the immutable role or claim of existing runs.
Upgrade or roll back every daemon sharing the database in the same change: one migration serves the whole database, and an earlier daemon cannot freeze new decisions while another runs this release.

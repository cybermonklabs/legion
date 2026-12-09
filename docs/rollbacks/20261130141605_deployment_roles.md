20261130141605_deployment_roles writes the role checks of `claims`, `phases` and `issue_releases` and the checks `issues_phase_check` and `issues_held_from_check` again, and touches none of the six, so the block holds over it; a rollback past it runs that migration's own way back first ([Rolling back the release whose deployment defines roles](#rolling-back-the-release-whose-deployment-defines-roles)), so that the roll-forward writes the checks again.

# Rolling back the release whose deployment defines roles

This release's migration `20261130141605_deployment_roles.up.sql` writes five checks again.
The role checks of `claims`, `phases` and `issue_releases` take a name of the role grammar `^[a-z][a-z0-9-]{0,31}$` but `controller` and `sub-owner` (`claim.IsRole`), the names a deployment gives the roles it defines, and the `claims` check also takes the controller's own claim; `issues_phase_check` and `issues_held_from_check` take the phase `step`, where a step of such a role runs.
`issues_phase_check` keeps `awaiting_children`, which `20261114232555_awaiting_children` wrote before it, and so does the check the way back writes.
An earlier release has no role of the deployment and no phase `step`, and the checks it wrote refuse a row of either; written again over such a row, a check refuses the whole statement, naming the check and no row, since `alter table … add constraint … check` reads every row the table holds.
Before a rollback past this release, and with each project's daemon still running, finish each issue whose plan names a role of the deployment, or take it out of the workflow with a person's Dispatch status such as `backlog`, which that project's daemon writes done; wait until its record reads `done`, then stop the daemons.
A status an agent session writes is not always taken: on any issue of a tree whose claim the session holds, and on the root of a running tree, the daemon sets it back, except the owning architect's move of a child out of the workflow (workflow's `sessionStatusWrite`).
The way back in the migration's header refuses while such an issue stands at step, is held from it, waits on its open children to start it (`children_wait_start` is `step`) or one claim of such a role remains, and names it.
A `stop_task` is no way out: it holds the issue from `step` (`held_from` is `step`), which the way back refuses.
It also refuses, naming the row, while a phases row or an idle release of such a role remains.
A role's claim and its phases rows, one for each step it ran and the implementer's retro row, stay after its issue is done, so once the issue is done, delete each row the way back names (`delete from claims where token = '<token>';`, `delete from phases where issue = '<issue>' and role = '<role>';`, `delete from issue_releases where issue = '<issue>';`) and run it again.
With no such row left, it writes the five checks again as the earlier release wrote them and deletes the migration's version row, so the roll-forward's `Migrate` runs the migration again (`versionRecorded` in `internal/store/store.go` decides each migration on its own row).
Run it with every project's daemon on that database stopped, before the earlier image is pinned: the checks are the database's, and so are the rows they read.
The controller's claim and the release of an unowned pod, which names no role, pass the way back and stay.

**A queued outbox row that names a role of the deployment, and a queued hook prompt of a move that leaves or reaches `step`, must be cleared before the earlier image is pinned.**
Finishing an issue, or taking it out of the workflow, does not take back a row queued for it before then.
A release before cybermonklabs/legion#6423 decodes an outbox payload strictly (`record.DecodeOutboxPayload`, `DisallowUnknownFields`), refuses a controller notice of a kind it does not know, holds the role a row names to Legion's six (its `claim.IsRole`), refuses a conflict notice addressed to a claim whose token ends in no role of the six (its `claim.Token.Role`), holds the move a hook prompt names to two different phases of its own line, which has no `step` (its `phase.IsMovePair` over `phase.Order`), and runs a `supervise` row by deriving the claim of the row's role (its `claim.NewToken`, which holds the six alone), so each row below fails its decode or its run at every attempt, logs the failure each time and never finishes: its `permanentRefusal` ends none of them.
The block below clears those rows of one project, a statement for each kind of row.

Its first statement deletes each `pod-wait-held` notice to the controller, a kind the earlier release does not know, which tells of a start that waits for its pod: the start of a role that release does not have.
Its second takes `stepRole`, the role of an issue's running step, off each issue of a queued catch-up notice.
A notice row that fails its decode costs more than its own delivery: while it waits on its backoff, `record.Store.WaitingNotices` returns it, `daemon.pacedCatchUps` returns its decode error, and `GET /legion/v1/state` answers an error for the whole project.
The delivery replaces the issues of a catch-up with its own read of the tree, so the notice loses nothing.
Its third deletes each queued `phase_ended` message, hook prompt, update ask, merge-forward hold or landed, and `supervise` row other than a start that names a phase, whose `role` is none of Legion's six.
Of the `supervise` rows it deletes, the earlier release's decode refuses a pause's stop (`op` is `pause_stop`), and its outbox fails, where it derives the claim of the row's role, a task's stop (`step_stop`), a suspension (`suspend`), an idle release (`release`), a tree's close (`tree_close`), an issue's close (`issue_close`), a stopped task's retirement (`retire_task`) and a start that names no phase, such as a wake's or the resume of a cancelled release.
A start that names a phase, such as a phase start at `step`, stays: the earlier release finishes it without acting, since the issue it serves has left that phase once it is done.
Each row the statement deletes is work for a role the earlier release has no claim of: the way back in the migration's header refuses while an issue stands at such a role's step or a claim of such a role remains, so deleting the row loses nothing that release could do.
Its fourth deletes each queued hook prompt whose move leaves or reaches `step` (its `from` or its `to` is `step`), whatever role it goes to.
A step of a role of the deployment that fails moves the issue back from `step`, and a move back can reach such a step, so a hook fires on such a move and prompts each role it names, Legion's own among them: the hook a deployment runs when it writes no `hooks:` key prompts the implementer, the tester and the reviewer on every fifth move back of any kind.
Only an issue whose plan names a role of the deployment makes such a move, and it is done before the rollback, so deleting the prompt loses nothing the earlier release could act on.

Its fifth deletes each queued state event (`state_change`) that names `stepRole` or a claim of a role outside the six, which the earlier release's check of a state change refuses.
Such a row holds back every later state row of its project, so Dispatch would hear no state event of the project again, the earlier release's own boot event included.
The statement deletes the row rather than the change: a row whose one change it took out could not stand, since a state change names at least one field, and Dispatch would keep the role or the claim that a change taken out of a longer row moved.
Dispatch reads each project's state events in sequence order (`stateMessage.unfollowed` in `packages/envoy/internal/dispatch/legion/state_message.go`).
The first message after a deleted row starts past the sequence Dispatch expects, so Dispatch takes the daemon's whole state again (`GET /legion/v1/state`), which restates every field the deleted rows moved.
A message that carried rows on both sides of a deleted row skips a sequence inside it: Dispatch refuses that message, logging `legion intake: decode a state message; acknowledging it` at ERROR, and the next message is then the gap that makes the whole read.
The earlier release queues a boot event when it starts, after every row still queued, so that whole read comes at the latest with that event.
What the deleted rows cost is the moment of each move they named, since a whole read stamps what it finds with Dispatch's clock at the read.

Its sixth deletes each queued conflict notice, a `role_message` whose payload has `conflict`, addressed to the claim of a role outside the six: the role the claim's token names after the issue's number, as `legion-<project>-<issue project>-<number>-<role>` spells it.
At `step` this release tells a confirmed conflict to the role of the running step (`conflictNoticeRole` in `internal/workflow/conflict_notice.go`), and the decode of a release before #6423 refuses such a notice at every attempt; a conflict notice to one of the six it decodes, and that notice stays.
The issue the notice is of is done before the rollback, so deleting the notice loses nothing the earlier release could deliver.
A rollback to a release before conflict notices runs the way back in the header of `20261129140936_pull_request_conflict_notice.up.sql` as well, which deletes every queued conflict notice, whatever role it goes to.

Run this after the project's issues are done and its daemon has stopped for the last time on this release, before its earlier image is pinned, with `<PROJECT>` replaced by the project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
A state row carries that key alone in place of an issue key, which the same predicate reads.
The block touches no table the way back in the migration's header touches, so it runs before or after that way back:

```sql
-- The controller's notices one project still has queued of a pod a role of the deployment waits for.
delete from outbox
where kind = 'controller_notice' and payload->>'kind' = 'pod-wait-held'
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The role of the running step on each issue of the catch-ups one project still has queued.
update outbox set payload = jsonb_set(payload, '{catch_up,issues}', (
    select jsonb_agg(listed.entry - 'stepRole' order by listed.place)
    from jsonb_array_elements(payload->'catch_up'->'issues') with ordinality as listed(entry, place)))
where kind = 'notice' and jsonb_path_exists(payload, '$.catch_up.issues[*].stepRole')
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The work one project still has queued for a role of the deployment.
delete from outbox
where (kind in ('phase_ended', 'hook_prompt', 'update_ask')
    or (kind = 'supervise' and (payload->>'op' <> 'start' or coalesce(payload->>'phase', '') = ''))
    or (kind = 'merge_forward' and payload->>'step' in ('hold', 'landed')))
  and payload->>'role' not in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger')
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The hook prompts one project still has queued of a move that leaves or reaches step.
delete from outbox
where kind = 'hook_prompt' and (payload->>'from' = 'step' or payload->>'to' = 'step')
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The state events one project still has queued that name the role of a running step or a claim
-- of a role of the deployment.
delete from outbox
where kind = 'state_change' and exists (
    select 1 from jsonb_array_elements(payload->'changes') as moved(change)
    where moved.change->>'field' = 'stepRole'
      or (moved.change->>'field' = 'claim'
        and moved.change->>'role' not in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger')))
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The conflict notices one project still has queued to the claim of a role of the deployment.
delete from outbox
where kind = 'role_message' and payload ? 'conflict'
  and substring(payload->>'role' from '^legion-[a-z0-9]+-[a-z0-9]+-[0-9]+-(.+)$')
    not in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger')
  and split_part(issue, '-', 1) = '<PROJECT>';
```

This block is the one source of its statements.
`internal/store`'s `TestTheDeploymentRolesWayBackLeavesWhatTheReleaseBeforeReads` runs it over queued rows of two projects, from the copy `internal/store/deployment_roles_way_back_extract.txt`, reads each row of the project that rolls back with `refusedBeforeTheRoles`, a model written from the code of the release before this one that refuses a row this release queues wherever that release's decode refuses it or its outbox fails it at every attempt, and reads each of the other project's as this release left it; `internal/textcheck`'s `TestTheDeploymentRolesWayBackExtractIsTheGuidesBlock` holds that copy to this block, so change the two in one commit.
Each statement names the project, so a daemon of another project left on this release keeps its rows.

20261205150818_merge_forward_own adds the key `own` to each `pull_requests.merge_forward` ask the earlier release recorded in implementing, the mark that the ask was made at the task's implementation step, and touches none of the six, so the block holds over it; the earlier release reads that column leniently and ignores the key, and a rollback to a release before it runs [its way back](#rolling-back-the-release-that-marks-an-ask-to-merge-forward-made-at-the-tasks-implementation-step) after 20261211010000_claim_launched_definition's and before 20261205150814_plan_roles's, the last paragraph of its migration's header.
Its first statement deletes each queued `merge_forward` row of the step `ask` or `withdrawn`, and each queued `phase_ended` row whose dropped merge forward (`mergeForward`) names a role, where that role is none of Legion's six: this release asks the agent of a step of the type implementation whose role the deployment or the plan defines, and tells it of a withdrawal (`record.MergeForwardReaches`), and the earlier release refuses such a row at every attempt, since its check of a decoded row sends the ask and the dropped merge forward to the implementer or the merger alone and the withdrawal to the implementer alone, and no refusal ends a `merge_forward` or `phase_ended` row, so each would retry for ever; each deleted row costs its agent that message.
Its second statement clears `pull_requests.merge_forward` of each pull request that has not merged where the ask it records, an ask of the head the pull request stands at that neither landed nor was withdrawn, names a role none of Legion's six: on an open pull request, and on a closed one once it reopens, since a close and a reopen keep the ask, the earlier release queues that ask again at each ready of the role's claim, which its check refuses, so the ready fails, and while the ask is owed it asks no other role for the head, the merger in merging among them, and holds the worker the ask's hold reaches.
It keeps such a role's landed, withdrawn and older head's asks, which the earlier release neither asks again nor refuses, so a queued `landed` or `hold` row of that pull request and the merger's sentence that a landed merge forward needs no new review stay as they were; it keeps the ask of a merged pull request too, which the earlier release never reopens.
The clear costs all the column records of the pull request's merge forwards, the ask and the merge forwards that landed before it: the earlier release neither asks that role again nor holds a worker for it, no longer refuses a completion at a head one of those merge forwards replaced, and ends undelivered a queued `hold` or `landed` row of that pull request.
At the next read that finds the head still conflicting, or at the task's next move, the earlier release decides the conflict by its own rule: it asks the implementer before merging, or the merger in merging, only where the task's steps name the implementer at or before where the task stands, and where it asks nobody it tells the conflict to the worker of the phase the issue stands in, or to the owning architect in accepting and at a step of a role the deployment defines.
Its third statement deletes its version row alone, so that the roll-forward marks again each ask recorded in implementing in between.

## Rolling back the release that marks an ask to merge forward made at the task's implementation step

Run this way back after [launched definition](20261211010000_claim_launched_definition.md), before [plan roles](20261205150814_plan_roles.md), [step commits](20261208143936_step_commits.md), [status write identities](20261207052802_status_write_ids.md), [workspace no reader](20261207034849_workspace_no_reader.md), [sign-off wake](20261206053940_sign_off_wake.md), [release claims](20261203182606_release_suspends_claims.md) and the older releases' ways back, each where recorded and absent from the target release.
Stop every daemon using the database and run it with `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1` before the earlier image starts.
The migration's header carries the same transaction:

```sql
begin;
delete from outbox where (kind = 'merge_forward' and payload->>'step' in ('ask', 'withdrawn')
    and payload->>'role' not in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger'))
  or (kind = 'phase_ended'
    and payload->'mergeForward'->>'role' not in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger'));
update pull_requests set merge_forward = null
  where merge_forward->>'role' not in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger')
  and state <> 'merged' and merge_forward->>'head' = head_sha
  and coalesce(merge_forward->>'landed', '') = '' and coalesce(merge_forward->>'withdrawn', '') <> 'true';
delete from schema_version where version = 20261205150818;
commit;
```

# 20261225052556_close_request_status_rows

## Rolling back the release that asks Dispatch to close an issue

This release asks Dispatch's verified close (`POST /api/v2/issues/{key}/close`), which closes an issue only where Dispatch's own rules allow it, where the release before writes done itself.
An issue whose close request is in flight stays at its phase, and leaves the workflow only when Dispatch's `issue.closed` reaches the daemon.
The release before takes an issue out of the workflow when it queues its own done.
It keeps an issue in the workflow when Dispatch's done came from the daemon's own write while its record still had the issue in the workflow (`closeRootWriteAhead` in `packages/daemon/internal/workflow/close_root.go` of that release).
So a close request still in flight at the rollback can leave an issue in the workflow of the release before while Dispatch shows it done.

Run each read below as [Reaching the daemon's database by hand](../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand) says, in a read-only transaction:

```sh
PGPASSFILE=<pgpass file> PGOPTIONS='-c default_transaction_read_only=on' psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

`<PROJECT>` is the project's key, the part of each of its issue keys before the hyphen.

## Before the daemons stop

With this release still running, read what the project's outbox still holds of its close requests:

```sql
select count(*) filter (where kind = 'dispatch_status' and payload->>'kind' = 'close') as close_requests,
  count(*) filter (where kind = 'notice' and payload->>'kind' = 'close-refused') as close_refusals
from outbox
where split_part(issue, '-', 1) = '<PROJECT>';
```

`close_requests` counts the queued close requests: rows of kind `dispatch_status` whose payload's `kind` is `close` (`record.CloseRequest`).
The release before runs such a row as a plain status write of done, not as a verified close.
`close_refusals` counts the notices of a refused close not yet sent to the issue's architect.
The release before knows no notice kind `close-refused` (`record.validNoticeKinds` there), so it fails such a row at every attempt.

While either count is not 0, keep this release running and read again.
The outbox asks Dispatch to close the issue of each close request.
Where Dispatch closes the issue, this release takes the close from Dispatch's `issue.closed`, and the issue leaves the workflow.
Where Dispatch refuses, the outbox queues a `close-refused` notice to the issue's architect and sends it.

Once both counts are 0, follow [the rollback procedure](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).
With every daemon stopped, before the ways back, read the counts again.
Where `close_requests` is not 0, start this release again and go back to the first read.
Where only `close_refusals` is not 0, delete those notices, which the release before cannot send:

```sql
delete from outbox
where kind = 'notice' and payload->>'kind' = 'close-refused' and split_part(issue, '-', 1) = '<PROJECT>';
```

The architect of each such issue then gets no notice that Dispatch refused its close, and the issue stays open in Dispatch.

## After the earlier release starts

An issue can still be in the workflow of the release before while Dispatch shows it done.
That happens where a close request was still queued at the rollback, or where Dispatch's `issue.closed` of a close this release asked for had not reached this release before it stopped.
The release before keeps such an issue at its phase.
Its status repair passes over an issue that Dispatch shows done (`correctStatuses` in `packages/daemon/internal/workflow/status_repair.go` of that release), so nothing takes the issue out of the workflow.

Find these issues once the release before has started.
At its boot it reads each issue of the project from Dispatch (`workflowRuntime.reconcile` there) and takes Dispatch's done, so the read lists each such issue from then on:

```sql
select key, phase, status
from issues
where split_part(key, '-', 1) = '<PROJECT>'
  and dispatch_status = 'done'
  and status not in ('triage', 'icebox', 'backlog', 'done')
  and phase <> 'done'
order by key;
```

`dispatch_status` is the status the daemon last took from Dispatch.
The two conditions after it are the rule of the release before for an issue in the workflow (`record.InWorkflow` there): a status other than triage, icebox, backlog and done, and a phase other than done.

Release each issue the read lists:

1. A person, signed in to Dispatch as themselves, sets the issue to `icebox`.
   Do not write it from an agent session: the release before can set a session's status on a running issue back (`sessionStatusWrite` there).

2. Read the issue: `select status, dispatch_status from issues where key = '<KEY>'`.
   Once both read `icebox`, the release before has taken the write and taken the issue out of the workflow.

3. The person sets the issue to `done`.

A `done` alone does not release the issue: Dispatch already shows done, and the release before keeps an issue whose Dispatch status it already holds (`dispatchIssue` there).
Use `icebox`, not `backlog`: where the release before already holds the issue at done, a person's `backlog` can record that the issue's work never merged (`closedHistoryMove` there).

In the release before, the `icebox` ends the issue's run and suspends its roles, as a person's `icebox` does on any issue in the workflow (`leave` there).
The `done` then ends each open defect of the issue that a person may end (`doneOnClosed` there), and Dispatch shows the close as the person's, not as a verified close.

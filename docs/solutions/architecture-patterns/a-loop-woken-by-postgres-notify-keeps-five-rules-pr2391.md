---
title: "A loop woken by Postgres NOTIFY keeps five rules"
category: architecture-patterns
tags:
  - postgres
  - listen-notify
  - background-loops
  - multi-process
date: 2026-10-29
status: active
module: packages/envoy/internal/dispatch
---

# A loop woken by Postgres NOTIFY keeps five rules

Extends docs/solutions/architecture-patterns/turning-a-full-scan-loop-into-a-change-feed-and-a-deadline-queue.md.

1. Send the NOTIFY from a trigger or from the SQL function every writer already calls, so writes
   by the previous release during a rolling deploy, and operator commands, wake the loop too.
2. Send it only from transactions that already notify. A notifying transaction takes Postgres's
   notify-queue lock at commit; a NOTIFY added to a transaction that took none adds that lock to
   it. List each new site and the notify its transaction already carries, and name exceptions.
3. Hold passes to the period of the timer the wake replaces (`duty.WokenLoop.MinGap`), so a busy
   database never runs the loop more often than before.
4. Wake every subscriber after each successful LISTEN, the first included, and run a pass at boot
   without waiting for the listener: Postgres does not replay a notification sent while nothing
   listened (`pglisten.Hub`).
5. A leased loop whose lease is held elsewhere retries until a pass of its own runs: the holder's
   pass may have read before the change that woke this process (`duty.RunWoken`).

Give each new permanent LISTEN connection a place in the per-process connection count
(`store.permanentListeners`, mirrored by `infra/gcp` `dispatchConnectionsPerPod`).

## Sites that notify where they did not before

These transactions notify without an earlier notify of their own, exceptions to rule 2:

- A step's or a plan's write that sets a field (`api.commitRecordWrite`, for `writeIssueStep` and
  `putIssuePlanFrom`): the insert of its `step.recorded` or `plan.recorded` event notifies
  `dispatch_events` at its commit (`0107_events_notify`).
- The merge bot's record of a group (`mergebotstore.Store.recordGroupOnce`): its
  `merge_bot.group_recorded` on each project that names the repository, through the same trigger.
- The merge window's completed pass and its change of the stack lending (`mergewindow`'s
  `finishPass` and `storeStackLending`): `merge_window.stack_lending_changed` on each project that
  names the repository, through the same trigger.
- A session's tie to its person (`access.TieSession`): `dispatch_session_access_changed`
  (`events.SessionAccessChannel`) where it writes a tie, the first of a session to its person.
- A command-bar run's create (`goingrun.Create`, through POST /api/v2/going-runs):
  `dispatch_going_runs` (`goingrun.RunsChannel`) with the run's id.
- A command-bar run's end (`goingrun`'s `endRun`, through `Stop`, `Finish` and `Recover`):
  `dispatch_going_runs` with the run's id; and each append of a run's frames (`appendFrames`,
  through `Step`, `Append` and `endRun`): `dispatch_going_run_events` (`goingrun.EventsChannel`).
- A delivery intent's insert: `dispatch_delivery_intents`, from the statement trigger
  `delivery_intents_notify` (migration `20261222210717_delivery_intents`), once for each statement
  that inserts intents. A comment's create or edit with a mention, a targeted message and a
  broadcast insert theirs beside an event whose insert notifies `dispatch_events` already; a
  Retry of a mention or of a message (`api.commitRetryIntent`, `api.insertDeliveryIntentTx`) and
  the outbox's adoption of an attempt an earlier build left
  (`outbox.(*Outbox).adoptAttempt`) append no event, so each of those adds the notify lock: once
  for each Retry a person asks for, and once for each attempt an earlier build left.
- A relay's settle (`api.settleRelayIntent`): `dispatch_delivery_settled`
  (`model.DeliverySettledChannel`) with the intent's id, once for each intent it settles. A settle
  that appends the attempt's receipt notifies `dispatch_events` already; one that settles the
  intent alone - a post gone, an attempt another sender settled, a mention a later attempt
  delivered - adds the notify lock, once for each such intent.

A deploy's write (`delivery.RecordDeploy`, `RecordProductionDeploys`) appends `deploy.written` in a
transaction that notifies its fan-out already (`notifyDeployFanOut`), so it is no exception.

## Evidence

Pull request sjawhar/legion#2391 moved the embedding queue, reference excerpts, suggestion
outcomes, edit notices and the delivery settings poll onto these rules. The notify sites are
migrations `0151_embeddings_notify`, `0153_refs_excerpts_owed_notify`,
`0156_delivery_settings_notify` and `0157_document_edit_notices_notify`, each in a transaction
that already notifies (`0107_events_notify` or `0100_delivery_changes`). Two head processes made
3.34 statements per second each at idle against 4.50 before, with every changed loop at zero; the
reviewer's round confirmed each notify site and that no loop runs more often than its timer did.

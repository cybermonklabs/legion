## Outcome

Dispatch sends each event to the recipients that its write recorded, and to no session or role beside them.
The publisher looks nobody up any more, so a route or claim that changes after the write can no longer change who gets the event.

## Why

Two paths chose the recipients of an event: the write, and the lookups at publishing time for an event whose write had recorded none.
Every server records them from `legion-envoy-v102.7.0` on, so the second path only costs reads and keeps two answers to one question.

## Change

- The lookups at publishing time go, for every event type, with the queries, tests and models that only they used.
- The setting `DISPATCH_RECIPIENTS_AT_COMMIT` goes. A server that still has it set starts as before and logs that the setting does nothing.
- The mark that a write leaves (`event_recipients_written`) stays, and no condition guards it. A later change takes it out.
- A migration gives each waiting `controller.feed` its mark and its one recipient, the project's controller role. The function that stores a feed now always writes both.
- The same migration warns, with their ids, of other events that wait with no recorded recipients, and goes on. It cannot complete them, because their rows name only those whom an earlier try reached. It does not stop for them either: nothing ends such an event by its age, so a stop could hold a database back for good.
- The publisher logs one line for each event that it publishes without recorded recipients. That covers those events, and what an older server writes after the migration.
- A repeated start of an issue, more than a day after the first, now answers that it is no longer known who was told. Until now it answered that nobody was.
- The rollback floor and the pinned previous release rise to `legion-envoy-v102.7.0`. An older Dispatch can write events without their recipients, and after this change nobody looks them up any more.
- The older build of the release-one two-build tests (`RELEASE_ONE_BASE_COMMIT`) rises to the same release, for the same reason: the build pinned until now records no recipients unless it is told to.

**It lands after #21129, whose branch it stands on, and once production runs #21168 (`legion-envoy-v102.7.0`): an event that an older server wrote without a mark would reach nobody but its own topic.**

Before the merge, this query should answer 0 in production:

```sql
select count(*) from event_delivery_outstanding o
where not o.feed and not exists (select from event_recipients_written w where w.event_id = o.id);
```

## Proven by

On #21129's head 492c2450e9d8:

- At 1a29f1aa6a2f the Dispatch build is green, and 29 store tests and 242 events tests pass (run 20270102T073542Z-1a29f1aa6a2f-174b). One outbox test did not compile there, so no outbox test ran and vet failed (run 20270102T073551Z-1a29f1aa6a2f-a925). The head 8af77fbfa39f corrects that test, takes the generated API description from the first of these runs and raises `RELEASE_ONE_BASE_COMMIT`. No run has shown it green yet.

On the earlier base, `main` at 7c57df478e94, before the join:

- Vet is green in five tag sets at 840684a5a5c7 (run 20270102T065243Z-840684a5a5c7-eefc).
- At the same commit 38 of 38 targets pass: the outbox, events and answers tests (run 20270102T071819Z-840684a5a5c7-b7a0), and the publish-order models, the dead-code checks and the checks of generated files (run 20270102T070714Z-840684a5a5c7-796e).
- At f95d02f9c01a 16 of 20 further targets pass (run 20270102T062407Z-f95d02f9c01a-216a). One failure was an edit of this change in a test, corrected since. One was a test of `main` that broke a unique index, and #21129's head has the correction. Two timed out (`outbox_role_orders_messages_test` and `outbox_role_orders_before_follower_lost_test`), and the cause is not known.

## Not proven

- No run has measured how long an unmarked event waits in production. Nothing in the code limits it, except for a role's copy, which ends 72 hours after its first try.
- A transaction that is open while the migration runs, and that stored a feed with the older function for an event without a mark, leaves that feed without a recipient. The log line names it.
- A half-done unsubscribe request is not in the queue, so the migration does not name it. If an older server wrote it, it tells only its owner's topic when it completes. The log line names it.

## Contract

No route, field or status changes. The description of `GET /api/v1/agents/{session_id}/answers` no longer names the setting.

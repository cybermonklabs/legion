---
title: Rewrite and Define
---
## Rewrite and Define

To investigate today's Rewrite failures, query the latest run of each ask:

```sql
select ask_id, state, reason, asked_by->>'id' as person, started_at, heartbeat_at, finished_at
from ask_rewrites
where started_at >= current_date and started_at < current_date + interval '1 day'
order by started_at;
```

A row that still reads `rewriting` is a run that stopped, or whose heartbeat writes fail, if its `heartbeat_at` is not before `started_at` and is more than 15 s old.
Such a run writes nothing after that: no heartbeat renews it, and its rewrite, its failure and its side question are refused, so the ask keeps its words and a read keeps giving the run as failed, with the reason "the rewrite did not finish".
A press then starts a new run, which joins the stopped run's side question where that question is still waiting.
One exception remains: a write or a heartbeat that tested the run's heartbeat before it lapsed still lands when it commits, so a read between that test and that commit can give the run as failed just before the write or the renewed heartbeat shows.

A run writes its outcome, its rewrite or its failure, only once its side question is stored with the run's row naming it, or is known not to go.
A run that must wait logs `dispatch: a rewrite waits for its side question before it writes its outcome` at INFO, with `ask` and `run`, right before it waits.
The wait ends at the run's bound, five minutes from its start: the run then logs `dispatch: a rewrite writes its outcome before its side question settled: its bound passed` at WARN and writes its outcome.
A side question that would be stored after its run's outcome rolls back, and the run logs `dispatch: a rewrite's side question was not stored: its run had ended` at INFO.

### Define completion and recovery

An unknown or uncoded proxy `5xx` does not establish that Dispatch refused the Define: its process may have committed the definition before its answer was lost.
The browser's `DEFINE_BOUND_MS` is shorter than the server's `DefineBound`, to leave time to draw the end of a Define within that bound.
A read from an older server without a state cannot finish a request that was already pending.
The write that settles a side question runs on the server's lifetime, because the Define's deadline can end the send.
A side question whose send got no answer from Envoy is tried again beside the model's call, after 1, 2, 4 and 8 seconds and then every 10, under the same key, until the minute for its answer is over.
The sweep does that for a question that a stopped process left, once in each pass.
A question that was never sent is told once, in the warning `dispatch: a definition's side question was never sent`, with the session and the reason.

The write that takes the run of a Define goes on when its request ends, so an attempt that is counted is also run when the page closes or drops its stream at that moment.
That write ends with the server's own stop, or after 5 s without the database's answer, so the new run's first heartbeat comes before its claim expires.
If the write fails, a keyed repeat still answers the pending definition, and the stream or the sweep tries again.

For a provider error status, Define omits the provider's response text because it can contain an address or credential.

### One pacer per deployment

A quota-floor refusal beside invalid `DISPATCH_REVIEWER_RULES` must hold under every allowed rule set, because the operator can fix either setting.
Rewrite and Define need quota above their shortest prompt and whole reply reservation, because each call also includes the request's text.


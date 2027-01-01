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


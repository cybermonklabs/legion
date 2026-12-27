---
title: Rewrite and Define
---
## Rewrite and Define

To investigate today's Rewrite failures, query the latest run of each ask:

```sql
select ask_id, state, reason, asked_by->>'id' as person, started_at, finished_at
from ask_rewrites
where started_at >= current_date and started_at < current_date + interval '1 day'
order by started_at;
```

### Define completion and recovery

An unknown or uncoded proxy `5xx` does not establish that Dispatch refused the Define: its process may have committed the definition before its answer was lost.
The browser's `DEFINE_BOUND_MS` is shorter than the server's `DefineBound`, to leave time to draw the end of a Define within that bound.
Post-send bookkeeping uses the server lifetime so a Define deadline does not prevent recording whether its side question was sent.

For a provider error status, Define omits the provider's response text because it can contain an address or credential.

### One pacer per deployment

A quota-floor refusal beside invalid `DISPATCH_REVIEWER_RULES` must hold under every allowed rule set, because the operator can fix either setting.
Rewrite and Define need quota above their shortest prompt and whole reply reservation, because each call also includes the request's text.
A call held back by its own caller's ceiling does not hold the deployment's other callers back in the deployment's queue, though the charge it already took still counts until it settles.
A request that names a test model this server does not serve is refused rather than answered by the deployment's own model, but a Define that stopped resumes on the deployment's own model.


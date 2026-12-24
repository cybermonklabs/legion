---
title: Rewrite and Define
---
## Rewrite and Define

The latest Rewrite run of each ask, where that run started today, with why a failed one failed (`ask_rewrites` keeps one row for each ask, which the ask's next run replaces):

```sql
select ask_id, state, reason, asked_by->>'id' as person, started_at, finished_at
from ask_rewrites
where started_at >= current_date and started_at < current_date + interval '1 day'
order by started_at;
```

### Define completion and recovery

An unknown or uncoded proxy `5xx` does not establish that Dispatch refused the Define: its process may have committed the definition before its answer was lost.

A Define whose model call ends with a provider error status gives a failure that names the final status's number and its HTTP words, and never the provider's own text, which can hold its address or a credential.

### One pacer per deployment

Beside a refused setting, config check and `migrate` refuse a model group's ceiling or its deployment's quota only where it is too small to serve any call, whatever value fixes the refused setting, since the operator may change either setting.


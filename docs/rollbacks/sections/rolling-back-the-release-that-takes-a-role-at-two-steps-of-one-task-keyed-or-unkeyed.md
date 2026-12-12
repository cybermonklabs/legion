# Rolling back the release that takes a role at two steps of one task, keyed or unkeyed

This release takes repeated steps of a role.
Steps of one key run as one agent, as in `implementer:a reviewer implementer:a`; unkeyed steps have distinct agents, as in `implementer reviewer implementer`, whose last step runs as `implementer-2`.
It adds no migration.
It adds eight moves back to the 28 the earlier public plan checks took: the five step-phase self-pairs (`planning-planning`, `implementing-implementing`, `testing-testing`, `reviewing-reviewing`, `accepting-accepting`) and `implementing-testing`, `implementing-reviewing`, `implementing-accepting` (`plan.CanMoveBack`).

**1. Settle every stored plan the earlier release refuses.**
An issue reopened under the earlier release reruns its stored plan without revalidation (`CarryPlan`), so reaching `done` alone does not settle it.
List affected tasks in every generation of the project:

```sql
select distinct a.issue, a.task, t.state
from plan_steps a
join plan_steps b on b.issue = a.issue and b.generation = a.generation and b.task = a.task
  and b.position > a.position and b.role = a.role
join plan_tasks t on t.issue = a.issue and t.generation = a.generation and t.task = a.task
where split_part(a.issue, '-', 1) = '<PROJECT>';
```

For a task not `done` or `left`, have its architect stop it with `stop_task`, then register a later plan version that names each role once.
A running task refuses a change to its steps until stopped (`PLAN_REFUSED`, `plan/blocks.go`).
A `done` or `left` task refuses a new plan (`TASK_DONE`); hold its issue from reopening until the roll forward.
Roll back only when every listed task is `done` or `left`, and each listed issue is held from reopening.
Under the earlier release, a self-pair hook prompt makes a move fail `FACT_APPLY_FAILED` on every retry: its outbox cannot encode that pair.
The three new non-self pairs were already in its `MovePairs`, so its outbox can deliver their prompts.

**2. Give the earlier release a configuration it takes.**
Remove the eight new moves above from hook `moves` lists.
A list left empty is refused; remove that hook or write `moves: any`.
Rewrite every `default_steps` that repeats a role so it names each once.
Run the earlier image's `legion config check --config <path>` before pinning it.
The former `legion start --check-config` flag is refused by both releases.

**3. Remove self-pair prompts the earlier outbox cannot decode.**
With the daemon stopped, before pinning the earlier image:

```sql
delete from outbox where kind = 'hook_prompt' and split_part(issue, '-', 1) = '<PROJECT>'
  and payload->>'from' = payload->>'to';
```

That release retries an undecodable `hook_prompt` on its backoff; it does not discard it permanently (`permanentRefusal` in `internal/daemon/outbox.go`).
A deleted prompt's words reach no worker.
The three non-self pairs stay, since the earlier outbox takes them.
These statements affect only the named project on the shared database, so another project's daemon can stay on this release.

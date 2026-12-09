---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on: [contracts, envoy-listener, dispatch-github, dispatch-duty, dispatch-events, dispatch-model, dispatch-refs, dispatch-store]
paths: [packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow, packages/envoy/internal/dispatch/mergebot, packages/envoy/internal/dispatch/prclose]
---

The merge bot's staging step builds and records a group's commit, records a push
intent, sends that exact SHA to `automation/merge-bot/<staging>/<n>`, finds its push
run by exact ref, and judges attempt 1. Each step applies at most eight transitions
and reads the persisted state again after each. A stopped process can repeat a
build, push or ref deletion safely. The worker's staging implementation and the
outer mode wiring are separate consumers of these contracts.
Missing or skipped mandatory gates keep the run incomplete, so an unrelated
failure cannot turn unobserved required work into permission to land.

Staging persistence serializes transitions on the parent row, checks the newest
push and run, and commits departures with the verdict. Reads return the database
clock with the state; push intents precede sends and each cancelled work is counted
once per push. The unique partial index permits one active staging per repository.
Completed staging refs remain for six hours before deletion. Off and print modes
return before the staging step's external calls.

Recovery admits only the newest sent push's numbered ref for that staging.
Cancelled jobs and failed jobs with no failed step restart the same commit on
the next ref immediately, even while other jobs run. Without an explained test
failure, failed consumers join the cancelled work; the aggregate `ci-ok` failure
does not. An explained test failure leaves attribution to the cause rules.
Each work's third cancellation ends the staging with the sorted work names on
every departure, without excluding those heads. A push with no run after ten
minutes counts as cancelled `start` work. The merge-group cancel worker admits
only `refs/heads/gh-readonly-queue/` refs, disjoint from staging push refs.

Only graph-reached failures name departing members. Unknown causes split groups;
stacked chains stay whole at the split boundary nearest half the member count,
with the earlier boundary on a tie. Stored exclusions apply to a number and head,
so a changed head remains eligible. Permanently empty split halves are passed
over. Beyond-size members require a fresh matching head read; when those reads
temporarily supply no member, the latest group runs without consuming the half.
Group records retain each member's lower layer, including across process restarts.
The retry lookup takes the original failed run's id and preserved attempt start
time, unchanged across staging retries. The store keeps the full first-failure context.

The retry reader decodes the public main record in one file. Its shared selection
orders producer-bound publications by source cutoff, not upload time. An incomplete,
unsupported or failed highest-cutoff publication denies permission; no older record
stands in. Historical readers bound publication upload times by their as-of instant.
Target permission requires the exact input key, a confirmation no later than the
original failed attempt's start, and a run outside the confirmation's exclusions.
A retry also requires a known, complete cause, confirmed keys for every reached
target, and no previously retried target. Its push stores the original target,
key and responsible members. A later green run admits that failure only with
complete executed-target evidence showing an uncached passed spawn at the same
key. Unadmitted pairs remain failures alongside the retry's own failed targets.
The record reader is off unless explicitly enabled; off performs no artifact read.

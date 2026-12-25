# Alert rules

`delivery.rules.yaml` holds the rule expression of each alert on the listener's registration and consumer series, on the delivery probe's series and on fan-out's mark series.
`docs/architecture.md` ("Delivery and traffic series", "Registration refusals") describes each series of the listener and the probe; fan-out serves its mark series from `internal/fanout/service` (`marks_series.go`), and INFRA-8633's fan-out serves `envoy_fanout_partition_lag_seconds`.
Each rule names its threshold as a parameter, with its production value and the reason for that value, so a test sets a threshold while the expression stays one.
The cluster deployment builds its alert policies from this file, and a load harness's rule evaluator reads the same file at a named commit: both can import `github.com/sjawhar/envoy/alertrules`, which loads and renders it.

## The rules file

```yaml
rules:
  - name: envoy_session_without_consumer
    summary: A session has had no consumer on its listener for 10 minutes.
    expr: sum(envoy_sessions_without_consumer) > ${sessions}
    for: 10m
    params:
      sessions:
        value: 0
        reason: A session's next registration, about 103 s away, makes its consumer, so one still missing after 10 minutes is a fault.
```

The file holds one list, `rules`, and each rule has every one of these fields but `owner`, which is optional:

| Field | What it holds |
| --- | --- |
| `name` | The alert's name |
| `owner` | Optional policy owner; exactly the seventeen catch-up rules carry `catchup`, and the render writes it as an annotation |
| `summary` | One line a person reads when the alert fires |
| `expr` | A PromQL expression with `${<parameter>}` for thresholds and the reserved stack placeholders `${project_id}`, `${cluster}`, `${namespace}` and `${catchup_deployment}`; other dollars, such as `$1` or a regular expression's end anchor, stay as written |
| `for` | How long the expression must hold before the alert fires, as a Prometheus duration; `0s` fires at the first evaluation that holds |
| `params` | Each parameter by its name, with `value`, its production value, a number, and `reason`, why production uses that value |
| `owner` | The owner whose runbook answers the alert, rendered as the `owner` annotation; left out where no owner is named, and never blank |

The file is one YAML document.
`alertrules` refuses unknown placeholders, unused parameters, reserved stack names used as parameters, empty parameter reasons, and content after the one document.
It also refuses a parameter named `for` and an `owner` that is present but blank.

Every expression except `EnvoySessionHoldOver15Minutes` aggregates away the scrape's `pod` and `instance` labels.
That session-hold rule checks each fan-out replica alone so one stalled replica cannot be hidden by another.
Every catch-up and fan-out selector uses equality matchers for project, cluster and namespace.
An absence-capable rule on catch-up's own series joins `and on ()` to its Deployment's presence, including at zero replicas.
The empty matching list is required because Managed Prometheus does not preserve selector labels on absence results.
The broker's `iat` absence term and the session-hold rule take no catch-up Deployment join.
A rule on the probe reads a stopped probe in a way that holds with staleness, as a plain Prometheus and promtool mark a series that is gone, and without it, as a managed Prometheus that keeps the last sample for its lookback reads one.

## The render

`alertrules` renders the file as one Prometheus rule group, `envoy_delivery`, each rule an alerting rule: `alert` is the rule's `name`, `expr` its expression with each parameter placeholder replaced by its parameter's value, `for` its `for`, `summary` an annotation, and `owner`, where the rule names one, an annotation too.
It renders with the production values, or with a caller's values for some parameters, `alertrules.Values` keyed by rule name and then by parameter name, since two rules name a parameter `count`.
A caller's `Values` also sets a rule's `for` under the key `alertrules.For`, in seconds, so a test configuration shortens a rule's hour as it shortens a threshold; it renders as a Prometheus duration in hours, minutes, seconds and milliseconds, and no parameter may be named `for`.
It refuses a value for a rule or a parameter the file does not have, so a value for one rule's parameter never sets another's, and a `for` that is negative or no whole number of milliseconds.
`File.Render(alertrules.Values)` substitutes threshold values and preserves all four stack placeholders.
`File.RenderForStack(alertrules.Values, alertrules.Stack)` also fills those placeholders.
Stack values must be nonempty literal quoted label values, without quotes, backslashes, controls or placeholder syntax.

The production render is `delivery.rules.rendered.yaml`, with threshold values filled and stack placeholders intact.
The promtool render is `delivery.rules.test-stack.yaml`, with `test-project`, `test-cluster`, `test-namespace` and `test-catchup`.
`TestTheCommittedRenderIsAFreshRender` holds both equal to fresh renders.
From the repository root, this command writes both:

```bash
go -C packages/envoy test -count=1 -run '^TestTheCommittedRenderIsAFreshRender$' ./alertrules/ -update
```

## The rules and their production values

| Rule | Expression | `for` | Parameter and production value | Reason |
| --- | --- | --- | --- | --- |
| `envoy_registration_refused` | `sum by (cause) (increase(envoy_registrations_refused_total[10m])) > ${count}` | `0s` | `count`: 100 | About twice the 55 refusals in 10 minutes (0.091 a second) of the one refusal cause measured on the in-cluster listener before this counter, until a 7-day reading of the counter by cause revises it |
| `envoy_session_without_consumer` | `sum(envoy_sessions_without_consumer) > ${sessions}` | `10m` | `sessions`: 0 | A session's next registration, about 103 s away by the same measurement, makes its consumer, so one still missing after 10 minutes is a fault |
| `envoy_session_consumer_restart` | `sum(increase(envoy_session_consumer_restarts_total{reason=~"lost\|repair"}[10m])) > ${count}` | `0s` | `count`: 5 | The rule fires when the 10-minute increase that `increase()` estimates, with its extrapolation, is above 5; 5 is more than twice the busiest window of a 7-day reading of the production listeners' own log lines for these two events in Cloud Logging, from 2026-12-03T15:00Z to 2026-12-10T15:00Z, which held 25 in all (5 `lost`, 20 `repair`), never more than 2 in one 10-minute window, and none in 986 of the 1,008 windows; the reading is a proxy of the counter's rate, not a bound on it, since the `lost` line marks the relay finding the consumer missing, while the count comes when a later registration makes the consumer again, so losses found in separate windows can count in one window, and the `repair` line and its count sit together; a 7-day reading of the new counter revises the value; the rule leaves `redeliver` out, since a relay's restart recreates its consumer whenever a message it delivered still awaits an acknowledgement, as a paused relay's rewind out of its probe does, which is routine for a session that stalls |
| `envoy_probe_delivery_overdue` | `sum by (path) (increase(envoy_probe_overdue_messages_total[2m])) > ${messages}` | `0s` | `messages`: 0 | One probe message with no receipt 60 s after its send, by the probe's own clock, is a stop of delivery; the counter keeps a message whose receipt came at 62 s, which the gauge `envoy_probe_overdue_messages` would lower between two 10-second scrapes, and the probe serves it at 0 for each path from its start, so the first overdue message is an increase |
| `envoy_probe_stopped` | `time() - max by (path) (max_over_time(envoy_probe_last_send_timestamp_seconds{path=~"direct\|role"}[10m])) > ${seconds} or absent_over_time(envoy_probe_last_send_timestamp_seconds{path=~"direct\|role"}[10m])` | `0s` | `seconds`: 120 | The 2 minutes in which the probe may send nothing; the 10-minute range keeps the samples from before a failed scrape, the absent clause fires for a probe whose process ended, and a probe whose sends the listener refuses has no accepted send, so it fires too |
| `envoy_marks_copy_unhandled_hour` | `max(envoy_marks_copy_unhandled_age_seconds) > ${seconds}` or its guard | `0s` | `seconds`: 3600 | Fan-out wakes a marked session's owner when a copy waits and again each re-wake interval, and a running owner resumes the agent that handles it, so a copy unhandled for an hour, or a copy age read still pending an hour after its partition's activation, is an owner that is stopped or that reads its wakes and does not resume its agent |
| `envoy_marks_restored_untouched` | `sum(envoy_marks_restored_untouched) > ${records}` or its guard | `60m` | `records`: 0 | A running owner reads the restore wake within seconds, so any restored standing record untouched by an owner's mark or end for the restored-record window, the 60 minutes of the `for`, belongs to an owner that is down or gone, or is a record whose end (b) or move back a loss of both stores lost (the spec's Decision 4, rule (3)); a Cloud Monitoring PromQL condition takes its duration in whole minutes |
| `envoy_marks_reconcile_held` | `sum(envoy_marks_reconcile_held) > ${held} or sum(envoy_marks_held_sessions) > ${held}` or the guard of either | `1h` | `held`: 0 | While a reconcile hold or a held session stands, fan-out takes no end that it holds, so any one that has stood an hour needs an operator; the copy rules have one rule for both, and either series fires it where the other is absent |
| `envoy_marks_guard_failing` | `max(envoy_marks_start_guard_failing) > ${failing}` or its guard | `5m` | `failing`: 0 | The series is 1 while a partition's start guard has its probe of `envoy_session_marks` refused, and the partition applies no mark meanwhile |
| `envoy_marks_fanout_lag` | `L(X) > ${seconds} or L(E) > ${seconds} or count(count by (partition) (last_over_time(X[24h]))) < max(last_over_time(envoy_marks_partitions_configured[24h])) or absent_over_time(X[24h])`, with X, E and L below | `0s` | `seconds`: 172800 | 48 hours, so that an operator can act before catch-up's keep of a retired context's head, 72 to 74 hours, runs out, after which an own-retirement end (c) that fan-out has not reached will not apply and its mark stands (R5, R18) |

The table gives each expression for reading; the rules file holds its exact text.

The probe sends each path every 15 seconds and judges an overdue message by its own clock, so a receipt that arrives before 60 seconds never fires `envoy_probe_delivery_overdue`, whatever the phase of the scrape.
With a scrape of at most 10 seconds and an evaluation every 30 seconds, a stop of delivery on one path or on both fires within 15 + 60 + 10 + 30 = 115 seconds.
`envoy_probe_stopped` compares each path's last send time with the time of the evaluation, and fires within 120 + 30 = 150 seconds of a stop just after a send, whether the probe's process still runs or has ended.
Neither probe rule has a `for`, since a wait there would add to these bounds.

The stopped-probe rule selects `{path=~"direct|role"}` in both of its selectors, the two paths the probe sends.
The probe's series take their `path` label from a fixed list, and a fixed list always holds `other` (`internal/metrics`), so the probe also serves `envoy_probe_last_send_timestamp_seconds{path="other"}` at 0 from its start, a series no send ever moves.
Read with no selector, that series is a last send at the epoch, more than 120 s before any evaluation, and the rule would fire for `other` however well both real paths send.
The selector in the absent clause keeps that zero-valued series from counting as a probe that is present.
The other probe rule needs no selector: `other`'s overdue counter stays at 0, so its increase is never above 0.

### The mark rules

Each mark rule carries the annotation `owner: marks`, and its runbook is below ("Runbooks of the mark rules").
Every selector of each mark rule, each guard's and each of `envoy_marks_fanout_lag`'s terms included, selects `project_id="${project_id}"`, `cluster="${cluster}"` and `namespace="${namespace}"` by `=`, and the rules name no other stack placeholder.
So a stack's policy reads its own fan-out's series alone: another namespace's or project's series neither fire it nor keep a guard of it quiet.
The forms in the table above and below leave these matchers out for reading.
Each rule but `envoy_marks_fanout_lag` reads each of its series X with its own guard term, `max(absent_over_time(X[10m]) and on () count_over_time(X[20h]))`: it fires where X has had no sample for 10 minutes, twenty of fan-out's 30-second scrapes, and stood within the last 20 hours, since an absent series is unknown, never 0, and stays quiet where X never stood.
The guard has no number to compare, and its `and` is under an aggregation, as `TestEveryRuleAggregatesAwayTargetLabels` requires.
The guard holds for the rule's `for` as its comparison does.

`envoy_marks_fanout_lag` takes no guard.
X is INFRA-8633's `envoy_fanout_partition_lag_seconds` and E fan-out's `envoy_marks_ends_lag_seconds`, both labelled `partition` in one form.
For each of them, N = `max_over_time(timestamp(X)[24h55m:1m])` is the time of each series' newest sample within the look-back, and L(X) = `max by (partition) (last_over_time(X[24h55m]) + time() - N and (N == on (partition) group_left max by (partition) (N)))` is each partition's lag from its newest report, whichever owner sent it, the lag that report gave plus the time since it; two reports as new count the higher, and a series that a replaced owner left behind counts for nothing once a newer report of its partition exists.
The silence term fires once one partition has not reported for 24 hours while others report, against the partition count each replica serves, and the absence term once no partition has reported for 24 hours, so a fan-out that serves nothing keeps it firing past the look-back.
The ranges are 24 hours 55 minutes, so the subquery's inner look-back of up to 5 minutes stays inside the 25 hours that generally available alerting evaluates every 30 seconds; where a partition's newest report is older than the look-back, the silence and absence terms fire instead, from 24 hours, which is early, never late.
The subquery's one-minute step can hold a live report up to a minute and a scrape older than its sample, so a reporting partition's lag reads up to 90 seconds high between whole minutes: early, never late.
The absence term fires on a stack with no fan-out too, so INFRA-9520 installs this rule's policy only on stacks whose render deploys fan-out.

## Runbooks of the mark rules

Each mark rule's alert carries `owner: marks`. The owner, a session controller that marks its agents' sessions, is the one that the stack's committed owner-serves file names. The operator's end of a mark is INFRA-7057's end command, which puts `end.<owner>.<sid>.op` in `envoy_session_ends` by compare-and-set; an operator ends a mark only where its owner is gone, as for any operator's end (R5).

### envoy_marks_copy_unhandled_hour

A copy has waited an hour at a marked session with no handling, or a copy age read has stayed pending an hour after its partition's activation, or fan-out has served no `envoy_marks_copy_unhandled_age_seconds` for 10 minutes.

1. Where the series has gone, look for fan-out itself: its replicas, its scrape and `envoy-fanout-target-down`.
2. Find the session's owner, from the owner-serves file, and whether it runs. A stopped owner is woken by the stored wake when it starts; start it.
3. An owner that runs and reads its wakes, but does not resume the agent that handles the copy, is the owner's fault: ask its owner. The copy keeps its 72 hours from its own storage, so act before they pass.
4. A copy age read still pending after a start or a takeover reads as the time since that activation: look at the partition's activation in fan-out's log.

### envoy_marks_restored_untouched

Restored standing records that no owner's mark or end has touched since the restore wake have stood for the restored-record window, 60 minutes, or fan-out has served no count for 10 minutes. A running owner reads the restore wake within seconds, so a record still untouched after the window is one of these (the spec's Decision 4, rule (3)):

1. Its owner is down: start the owner again, and it reads the restore wake and marks or ends the record.
2. Its owner is gone: an operator ends its marks by (b).
3. It is a record whose end (b) or move back a loss of both stores lost: ask its owner to end it; where the owner is gone, an operator ends it by (b) through the end command's compare-and-set put, which a plain put cannot replace.

### envoy_marks_reconcile_held

A reconcile hold, by identity key or by partition and step (`reconcile_put`, `planted_key` or `fence`), or a held session, has stood for an hour, or fan-out has served neither series for 10 minutes.
While the reconcile's gate holds, fan-out takes no end, so an own-retirement end (c) whose retired heads catch-up collects before the gate opens will not apply. INFRA-8633's lag gauge reads 0 meanwhile, since copies go on, while `envoy_marks_fanout_lag` rises from the partition's lag on ends.

1. For a view that a reconcile's write-back left pending, or that a later start or takeover set again from `pending`: start the owner again so that it retries the same N, or, where the owner is gone, end that N by the operator's `.op` key. Fan-out logs each such view's session, owner, actor UID, binding generation and N when it first counts it; the end command takes that N as `--mark <N>`, with the logged actor UID and binding generation.
2. For a session held because its `mark.<sid>` does not decode, or a hold that names an identity record of `envoy_session_marks`, ask INFRA-7052 for its repair of `envoy_session_marks`.
3. For `planted_key`, a mark-family key that reached `envoy_fanout` before INFRA-7057's containment cut, a setting of `none` that meets a `mark.*` record, or a failed marks-on read: INFRA-7052's held purge is the only remover of a planted key; fan-out removes none.
4. For `fence`, a refused `fanout-fence` put: read the refusal in fan-out's log.

### envoy_marks_guard_failing

A partition's start guard has had its `STREAM.INFO` of `KV_envoy_session_marks` refused for 5 minutes, and the partition applies no mark meanwhile, or fan-out has served no guard series for 10 minutes. The series' `last_answer` label names the guards' last answer.

1. Read the refusal in fan-out's log, and check that `envoy_session_marks` exists with its fixed settings and that fan-out's account holds INFRA-7057's grant of that read.
2. Once the guard's probe is answered, the partition applies the marks it held.

### envoy_marks_fanout_lag

A partition's lag, or its lag on ends, counted from its newest report plus the time since, has passed 48 hours, or a partition, or the whole of fan-out, has not reported for 24 hours.
An own-retirement end (c) that fan-out has not reached before catch-up collects the retired heads will not apply, and such a mark then stands.

1. Find why the partition does not move: a stopped fan-out, a held source, or, where the lag on ends rises while INFRA-8633's lag gauge reads 0, a hold on ends (`envoy_marks_reconcile_held`).
2. Where catch-up's keep may run out first, ask each owner to end the marks of its agents that no longer exist, since only the owner knows that.
3. An operator ends a mark by its `.op` key only where its owner is gone, as for any operator's end (R5).

## The rule tests

`delivery.rules.test.yaml` names `delivery.rules.test-stack.yaml` in `rule_files` and runs under `promtool test rules`, from this directory.
Its `evaluation_interval` is 30 s, and it gives the probe's input samples every 10 s, the listener's every 60 s and fan-out's every 30 s, in groups of their own; each input series carries the scrape's target labels, `pod` and `instance`, and each of fan-out's carries the test stack's `project_id`, `cluster` and `namespace`, but where a group gives another stack's series beside it.
For each rule it gives an input past the production threshold, whose alert fires, and an input at the threshold, whose alert list is empty.
Each catch-up rule also has three stack cases, with the broker's counter at 0 in each: the listener's Deployment alone, catch-up's series in another namespace, and catch-up's series and Deployment under another `project_id`; no catch-up rule fires in any of them.
The session-hold rule stays silent with a hold at 901 seconds in another namespace, cluster or project beside the stack's own at 600, and fires at 901 with no catch-up Deployment.
The peer rule, the one catch-up rule that can match on absence, fires with catch-up's Deployment present and its gauge absent, present only in another namespace or project, or at 0 replicas, and stays silent with the Deployment only in another namespace.
The missing-key rule fires on a gauge held at 1 for 15 minutes, past the 10-minute range of the longest increase rule, and resolves when it falls to 0; it fires with two replicas' gauges at 1 and 0; a count of the holding-latch case on one of two replicas fires it with both gauges at 0 and is resolved 5 minutes after the count; and a count of a refused case resolves when the gauge falls a minute later, while the missing-key counter's rise still stands in a 5-minute range.
A group shows where its input stands with a `promql_expr_test` of the expression the rule compares with its threshold, at the evaluation its `alert_rule_test` names: refusals of one cause at 110 and at 100, a session without its consumer at 1 and at 0, `lost` and `repair` restarts that sum to 6 and to 5 beside far more `redeliver` restarts, overdue messages at 2 and at 0, and a last send 150 s and 120 s old.
Each alert that fires is listed at the evaluation it fires at, and an empty alert list at each evaluation before it.
For the probe it gives a message with no receipt 60 s after its send, on one path and on both, with the stop just after a receipt, which fires 104 s after the stop; receipts that come 62 s after each send, which fire, since the overdue counter keeps each such message while the overdue gauge reads 0 at every scrape; a probe that stops sending while it runs, with the stop just after a send, which fires 150 s after the stop; a probe whose series go stale, which fires in the same 150 s; a probe whose series end with no staleness marker, which the last-send clause fires for until the 10-minute range holds no sample of its paths, and only the absent clause after that, so a rule without the absent clause fails that case alone; and receipts that come 58 s after each send, which fire nothing.
That last group also serves `other` at 0 beside the two healthy paths, and requires no stopped-probe alert.

For each of the four guarded mark rules it gives an input past the threshold, which fires, and one at it, which does not; a series that stood and went, whose guard fires the alert 10 minutes after its last sample and the rule's `for` later; and, in one group, series that never stood, which fire nothing.
For `envoy_marks_reconcile_held` it fires on each series alone, with the other absent, and stays quiet for a hold and a held session under the hour.
For each of them it also gives our series that stood and went beside another namespace's series past the threshold, and beside another project's: the other stack's series neither fire the alert before our guard does nor keep our guard quiet, so the alert fires when it fires for ours alone.
Two groups give another namespace's and another project's series of all four rules, past each threshold and then gone, beside ours that never stood: neither their values nor their history within 20 hours fire an alert.
`envoy_marks_fanout_lag`'s groups are the rule tests at production values that `marks-v-long-stop` states, each its own group, and the groups of ours beside another stack, after the comment line that opens them.
`TestTheLagRuleTestsAreAFreshGeneration` (`packages/envoy/alertrules`) writes them from its table under `-update` and holds them equal to a fresh generation without it, as `TestTheCommittedRenderIsAFreshRender` holds the render: `go test -run '^TestTheLagRuleTestsAreAFreshGeneration$' ./alertrules/ -update`, from `packages/envoy`.
A group that fires lists an empty alert list at every 30-second evaluation before it, 2,181 of them for a fan-out stopped 18 hours and 2,900 for one stopped 24 hours.
They give a reporting partition at 49 hours of lag, which fires, at exactly 48 hours and at 47 hours, which do not; a fan-out that stops at 30 hours of lag, which fires at the first evaluation past 18 hours after its last report and not at exactly 18 hours or at 17; one that stops at 0 lag with every fan-out series, which fires 24 hours after its last report and not at 23, and still fires at 30 and at 48 hours; one partition silent at 0 lag while the other reports, which fires the same way; a takeover whose old owner's last report gave 49 hours and whose new owner's gives 1 hour, which does not fire once the new report is the newest; a finished takeover at lag 0, which does not fire at 24.5 or 30 hours; a partition at 0 lag and a lag on ends of 49 hours, which fires, of exactly 48 and of 47, which do not; one that reports a lag on ends of 30 hours and stops, which fires at the first evaluation past 18 hours later; and an old owner's last lag on ends of 49 hours after which the new owner reports 0, which does not fire.
Beside another namespace's fan-out, and beside another project's, they give ours stopped at a last report of 49 hours of lag while the other reports partition 0 at 0 lag on, its report the newer from 11 minutes, and partition 1 at 49 hours of lag and of lag on ends under a partition count of 2: our partition 0 fires from the first evaluation and on past 11 minutes, alone.
The absence term's alert carries the test stack's `project_id`, `cluster` and `namespace` in promtool, which `absent_over_time` takes from its selector's equality matchers.
Beside another namespace's fan-out that reports, and beside another project's, they give ours stopped at 0 lag with every series, whose absence fires the alert at 24h10m, and our partition 1 silent while our partition 0 reports, beside the other's partition 1 that reports under a partition count of 3, whose silence fires it at 24h10m: the other stack's series neither quiet our absence or silence term nor fire the silence term before.
`delivery.rules.test-horizon.yaml` holds the groups that check the rule far past their start, also written by `TestTheLagRuleTestsAreAFreshGeneration`: there one partition silent at 0 lag while the other reports still fires at 30 and at 48 hours, while its 30-second group holds the alert to 24h10m and not 23h10m.
Its `evaluation_interval` is 5 minutes, and its series are stepped at 5 minutes: a rule whose `for` is 0s fires at an evaluation whatever the evaluations before it, so a check 48 hours on needs 579 evaluations, not 5,781.
The rule, its ranges and its threshold are those of the test stack's render; only the test's cadence differs, and the check module's group checks read `delivery.rules.test.yaml` alone.
The 30-second group of one partition silent gives the reporting partition and the partition count from 23h only: at 23h10m and at 24h10m the rule's 24-hour ranges read them as they read reports from 0, every evaluation from 23h to 24h10m has both partitions' reports in range, and before 23h no partition count stands, so the group's 2,901 evaluations carry little data (about 30 s in the pod against 42-52 s with reports from 0).
The groups at exactly 48 hours of a reporting partition list whole minutes, where the subquery reads the newest report at its own time.

### The parts

promtool evaluates the rules every 30 s from 0 to a group's last evaluation, and each evaluation of `envoy_marks_fanout_lag` runs its six subqueries of 24 hours 55 minutes, so a lag group's time follows its span, from under a second for one of 10 minutes to the most for the groups that run to 48 hours.
So the rule tests run in parts, each a Bazel target of its own: `rule-test-parts.txt` names each part, its rule-test file, and the regular expression of promtool's `--run` (promtool 3.16.0) that selects its groups of that file by name.
Part `rules`, every group of the listener, the probe and the four guarded mark rules but those of ours beside another stack, runs in `//packages/envoy/alerts:test_rules`, and each other part in `:test_rules_<part>`, its name in `BUILD.bazel`'s `RULE_TEST_PARTS`: the lag rule's groups, and `guarded_beside_other_stack`, the four guarded rules' groups whose case starts "our", ours beside another stack's series, which run up to 80 minutes each and would add about half again to `test_rules`' promtool time.
`TestEveryRuleTestGroupRunsInOnePart` holds each group to exactly one part, and `test_rules` fails where `RULE_TEST_PARTS` and the file name other parts, so a new group or part needs its line, and a new part its target.

## promtool

The rule tests run under promtool from the Prometheus release `v3.16.0`: the archive `prometheus-3.16.0.linux-amd64.tar.gz` from `https://github.com/prometheus/prometheus/releases/download/v3.16.0/`, whose SHA-256 is `68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34` (the release's `sha256sums.txt`).
The pin lives in two places that move together: the `promtool` row of `.github/ci-tools.yaml`, from which Bazel fetches the promtool CI runs (`MODULE.bazel`'s `promtool_linux_amd64`), and `test-rules.sh`.
The rules test refuses a promtool that answers another version than `test-rules.sh`'s `PROMTOOL_VERSION=`, so a row at another version fails it in CI.
The expression test parses with the PromQL parser of the same release (below), and `TestThePromQLParserIsTheReleaseOfThePromtoolRow` holds the parser's module version at `v0.<minor+300>.<patch>` of the row's version, `v0.316.0` for `v3.16.0`.

## The check module

`check/` is a Go module of its own, `github.com/sjawhar/envoy/alerts/check`, with its own `go.mod` and `go.sum`.
Its tests read the rules file and render it afresh with `alertrules` for the test stack, `alertrules.RenderForStack` with the stack of `delivery.rules.test-stack.yaml`, so they hold the source and not only the committed render, and parse each rendered expression with `github.com/prometheus/prometheus/promql/parser` at `v0.316.0`.
They read the rule tests, the promtool row of `.github/ci-tools.yaml`, and the series that each program serves, by its list in `programs` with its scrape interval: the listener's and the probe's (`cmd/listener/testdata/served-series.txt` and `cmd/envoy-probe/testdata/served-series.txt`, which `TestTheListenerServesEverySeriesOfItsList` and `TestTheProbeServesEverySeriesOfItsList` write under `-update`) and fan-out's, scraped every 30 s (`internal/fanout/service/testdata/served-series.txt`, which `TestTheServiceServesEverySeriesOfItsList` writes), by their paths in the tree.
A series a rule reads that its program does not serve yet is listed in `waitingSeries` with the piece it waits on: INFRA-8633's `envoy_fanout_partition_lag_seconds`, read as fan-out's.
The tests are:

- `TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter`: each sample name an expression selects is served by a program, and the test names each one it misses; a histogram's `# TYPE` family contributes only its `_bucket`, `_sum` and `_count` sample names, never the bare family name. Each number an expression compares with is a parameter, found by a second render that gives each parameter a marker value, and the production render compares with that parameter's production value; a comparison of two series, such as `envoy_marks_fanout_lag`'s silence term, has no number and is no threshold. Its check that a program serves each of `waitingSeries` is a subtest skipped with the piece it waits on, and the test fails once a program's list holds that series, so that its entry goes.

- `TestEveryRuleAggregatesAwayTargetLabels`: no result of an expression keeps `pod` or `instance`. It reads only the forms the rules write (`sum`, `min`, `max`, `avg`, `count` or `group` by labels that name neither, whatever they aggregate, `absent` and `absent_over_time` of a selector, `time()` and numbers, and an operation of two operands that each keep neither label: `or`, `and on ()`, a comparison of two aggregations, and an operation of a vector with a scalar), and refuses any other form as one it cannot show to drop them. A row for each form the mark rules write, and one beside it where a target label survives, shows what it reads and refuses.

- `TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot`: the rule tests above, on the test stack's render, each group of one program's series at that program's interval; for each threshold a `promql_expr_test` of the compared expression past the production value where the alert fires, after an empty alert list at every evaluation before, and one at the production value where the alert list is empty.

- `TestThePromQLParserIsTheReleaseOfThePromtoolRow`: the parser the test binary links is the release of the promtool row's version.

- `TestEveryJoinOnAnAbsenceMatchesOnAnEmptyLabelList` checks every vector/vector operation except `or`, including nested absence operands. Scalar operations require no vector matching.

- `TestEveryIncreaseACatchupRuleReadsIsServedAtZeroFromTheStart` requires each of catch-up's series that a catch-up rule reads through `increase()` to have a sample at 0 from catch-up's start that the rule's selector matches, the scrape's labels set aside: `increase()` sees no rise in a series whose first sample is already 1. `TestTheStartCheckNamesAnIncreaseWithNoMatchingStartSample` exercises it on fixtures.

- `TestTheAggregationCheckRefusesAJoinedComparisonThatKeepsPod`, `TestTheAggregationCheckExemptsOnlyTheSessionHoldRuleThatCarriesTheField`, `TestTheOneProgramCheckAppliesToEveryRuleWithoutTheField` and `TestTheOneProgramCheckUsesTheOwnerField` exercise the checks on independent YAML fixtures.

- `TestTheAbsenceJoinCheckReadsNestedOperandsAndIgnoresScalars`, `TestTheStackCheckRequiresExactSelectorsAndTheCatchupDeployment` and `TestTheSeriesCheckUsesOnlyTheOwnersDeclaredSources` exercise invalid joins, selectors and series.

- `TestEveryCatchupRuleHasARunbookHeading` and `TestTheReadMissRunbookNamesARefusedItemByItsLogLine` keep the policy links and the refused-item diagnosis available.

- `TestTheScriptRunsEveryTestOfThisModule` requires every check-module test in the runner's `CHECKS`.

The parser cannot enter the envoy module.
Prometheus `v0.316.0` requires later versions of modules the envoy module shares, `github.com/Microsoft/go-winio`, `github.com/docker/go-connections` and `github.com/klauspost/compress` among them, and Go's version selection would raise each of them in every envoy, daemon and infra binary.
So the check module requires the parser, and `github.com/sjawhar/envoy` with `replace github.com/sjawhar/envoy => ../..`, and repeats envoy's `replace` of `github.com/reearth/ygo`, since a `replace` acts only in the main module.
It compiles `alertrules`, the standard-library-only `listenerwire/native` contracts, the parser and the parser's dependencies; no parser dependency enters an Envoy server.
It is in no `go.work`, so its commands run with `GOWORK=off`.
`alertrules` itself is in the envoy module: it loads, refuses and renders with the standard library and the YAML package envoy already requires, and its tests run with the envoy module's.

## Running the checks

From the repository root, `bash packages/envoy/alerts/test-rules.sh` runs every check: it checks the committed renders and the lag rule's generated groups, runs the check module's five tests by name, then runs `promtool check rules` on both renders and `promtool test rules` on every group of the rule tests.
With arguments it runs what a Bazel target runs: `--checks` the checks before `promtool test rules`, `--part <part>` the groups of one part, and `--targets <part>,...` refuses parts that are not those of `rule-test-parts.txt`.
It runs the `promtool` on `PATH` where that promtool answers exactly version 3.16.0, the script's `PROMTOOL_VERSION`.
Otherwise it fetches the archive into a directory of its own under `$TMPDIR`, checks its SHA-256 against `PROMTOOL_SHA256` before it takes anything out of it, runs the promtool inside, and removes that directory when it ends; that archive is built for linux-amd64, so another machine needs the pinned promtool on `PATH`.
The owner and stack tests of `alertrules` run with that package's other tests, `go -C packages/envoy test -count=1 ./alertrules/`.
The check module's tests alone run with:

```bash
GOWORK=off go -C packages/envoy/alerts/check test -count=1 -run '^(TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter|TestEveryRuleAggregatesAwayTargetLabels|TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot|TestEveryRuleTestGroupRunsInOnePart|TestThePromQLParserIsTheReleaseOfThePromtoolRow)$' .
```

In CI, `//packages/envoy/alerts:test_rules` and each `:test_rules_<part>`, the script's Bazel targets, run on an x86_64 test leg, which their tag `x86_64` chooses.
There they take the promtool row's release as data, which `MODULE.bazel`'s `promtool_linux_amd64` fetches from either source the row names and holds to the row's digest, and the script runs that promtool, named by `PROMTOOL_RUNFILE`, and fetches nothing.
`test_rules` runs the checks and part `rules` from the checkout; each other part runs in the sandbox, from its runfiles, since it reads only the render, the rule tests and the parts.

# Alert rules

`delivery.rules.yaml` holds the rule expression of each alert on the listener's registration and consumer series, on the delivery probe's series, on the read service's, and on the role service's series of role mail.
`cmd/role-service/README.md` describes the series of the role service.
`docs/architecture.md` ("Delivery and traffic series", "Registration refusals") describes each series.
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
| `summary` | One line a person reads when the alert fires |
| `expr` | A PromQL expression with a placeholder `${<parameter>}` for each threshold, where `<parameter>` is a key of the rule's `params`; any other `$`, a regular expression's `$` anchor or `label_replace`'s `$1`, stays as written |
| `for` | How long the expression must hold before the alert fires, as a Prometheus duration; `0s` fires at the first evaluation that holds |
| `params` | Each parameter by its name, with `value`, its production value, a number, and `reason`, why production uses that value |
| `owner` | The owner whose runbook answers the alert, rendered as the `owner` annotation; an omitted or YAML-null value names no annotation, while an explicitly empty or whitespace-only string is refused |

The file is one YAML document.
`alertrules` refuses a file in which a placeholder names no parameter of its rule, a parameter is used by no placeholder of its rule, a parameter's `reason` is empty, or an `owner` string is explicitly empty or whitespace-only, and a file with anything after its one document.

Every expression aggregates away the labels of the scrape's target (`pod`, `instance`), so one alert stands for the whole fleet.
A rule on the probe reads a stopped probe in a way that holds with staleness, as a plain Prometheus and promtool mark a series that is gone, and without it, as a managed Prometheus that keeps the last sample for its lookback reads one.

## The render

`alertrules` renders the file as one Prometheus rule group, `envoy_delivery`, each rule an alerting rule: `alert` is the rule's `name`, `expr` its expression with each placeholder replaced by its parameter's value, `for` its `for`, `summary` an annotation, and `owner`, where the rule names one, an annotation too.
It renders with the production values, or with a caller's values for some parameters, `alertrules.Values` keyed by rule name and then by parameter name, since two rules name a parameter `count`.
It refuses a value for a rule or a parameter the file does not have, so a value for one rule's parameter never sets another's.
The render with the production values is committed beside the file as `delivery.rules.rendered.yaml`.
`TestTheCommittedRenderIsAFreshRender` (`packages/envoy/alertrules`) holds it equal to a fresh render, so a change to the rules file commits its render in the same change; `go test -run '^TestTheCommittedRenderIsAFreshRender$' ./alertrules/ -update`, from `packages/envoy`, writes it.

## The rules and their production values

| Rule | Expression | `for` | Parameter and production value | Reason |
| --- | --- | --- | --- | --- |
| `envoy_registration_refused` | `sum by (cause) (increase(envoy_registrations_refused_total[10m])) > ${count}` | `0s` | `count`: 100 | About twice the 55 refusals in 10 minutes (0.091 a second) of the one refusal cause measured on the in-cluster listener before this counter, until a 7-day reading of the counter by cause revises it |
| `envoy_session_without_consumer` | `sum(envoy_sessions_without_consumer) > ${sessions}` | `10m` | `sessions`: 0 | A session's next registration, about 103 s away by the same measurement, makes its consumer, so one still missing after 10 minutes is a fault |
| `envoy_session_consumer_restart` | `sum(increase(envoy_session_consumer_restarts_total{reason=~"lost\|repair"}[10m])) > ${count}` | `0s` | `count`: 5 | The rule fires when the 10-minute increase that `increase()` estimates, with its extrapolation, is above 5; 5 is more than twice the busiest window of a 7-day reading of the production listeners' own log lines for these two events in Cloud Logging, from 2026-12-03T15:00Z to 2026-12-10T15:00Z, which held 25 in all (5 `lost`, 20 `repair`), never more than 2 in one 10-minute window, and none in 986 of the 1,008 windows; the reading is a proxy of the counter's rate, not a bound on it, since the `lost` line marks the relay finding the consumer missing, while the count comes when a later registration makes the consumer again, so losses found in separate windows can count in one window, and the `repair` line and its count sit together; a 7-day reading of the new counter revises the value; the rule leaves `redeliver` out, since a relay's restart recreates its consumer whenever a message it delivered still awaits an acknowledgement, as a paused relay's rewind out of its probe does, which is routine for a session that stalls |
| `envoy_probe_delivery_overdue` | `sum by (path) (increase(envoy_probe_overdue_messages_total[2m])) > ${messages}` | `0s` | `messages`: 0 | One probe message with no receipt 60 s after its send, by the probe's own clock, is a stop of delivery; the counter keeps a message whose receipt came at 62 s, which the gauge `envoy_probe_overdue_messages` would lower between two 10-second scrapes, and the probe serves it at 0 for each path from its start, so the first overdue message is an increase |
| `envoy_probe_stopped` | `time() - max by (path) (max_over_time(envoy_probe_last_send_timestamp_seconds{path=~"direct\|role"}[10m])) > ${seconds} or absent_over_time(envoy_probe_last_send_timestamp_seconds{path=~"direct\|role"}[10m])` | `0s` | `seconds`: 120 | The 2 minutes in which the probe may send nothing; the 10-minute range keeps the samples from before a failed scrape, the absent clause fires for a probe whose process ended, and a probe whose sends the listener refuses has no accepted send, so it fires too |
| `envoy_suspended_role_mail_waits` | `max(envoy_role_service_suspended_oldest_unread_seconds) > ${seconds}` | `0s` | `seconds`: 3600 | The owner of a suspended agent hears within two seconds that role mail waits, and starts the agent; a message that has waited an hour shows an owner that does not; it ends unread after 72 hours, so people have almost three days left |
| `envoy_role_message_unplaced` | `sum(increase(envoy_role_service_unplaced_messages_total[10m])) > ${messages}` | `0s` | `messages`: 0 | Such a message is a fault of the program that wrote it or of the rule that reads it; without the alert its sender hears of it only when it ends, after 72 hours |
| `envoy_role_group_records_apart` | `min(envoy_role_service_group_records_whole) < ${whole}` | `5m` | `whole`: 1 | The service writes the record that counts into the store that lacks it in each minute pass, so 5 minutes without that show a store that is missing, gives no answer or refuses the write; every role goes on meanwhile |
| `envoy_catchup_away` | `time() - max(max_over_time(envoy_catchup_own_record_timestamp_seconds[10m]) or 0 * (kube_deployment_spec_replicas{deployment=~".+-catchup"} > ${replicas})) > ${seconds}` | `0s` | `seconds`: 90; `replicas`: 0 | A record that is older than 90 seconds counts as a break (`presence.ServiceRecord`), and each replica writes one every 15 seconds; with a scrape every 30 seconds it looks at most about 60 seconds old in good times, that is 15 until the next write, 30 until the scrape that shows it, and the rest for a slow write and the next evaluation; after a restart of the NATS server that all replicas are on it looks at most about 90 seconds old, since a replica attends for 41 seconds before it writes again; the 10-minute range keeps the samples from before a failed scrape, and without any sample in it, a Deployment that is meant to run counts as one whose last record is from the epoch, so the rule fires for as long as the service is away; a Deployment that asks for no replica, or none at all, is no fault |
| `envoy_catchup_heartbeats_refused` | `(sum(increase(envoy_catchup_heartbeats_total{outcome=~"unavailable\|no_place\|not_sent\|bad_request\|no_request_id"}[5m])) + sum(increase(envoy_catchup_heartbeats_dropped_total[5m])) + sum(increase(envoy_catchup_answers_refused_total[5m]))) / (sum(increase(envoy_catchup_heartbeats_total[5m])) + sum(increase(envoy_catchup_heartbeats_dropped_total[5m])) > ${heartbeats}) > ${ratio}` | `0s` | `ratio`: 0.05; `heartbeats`: 19 | A session that hears nothing or `unavailable` asks again within seconds, so single refusals cost nothing, and above 5 percent the store is slow or full, the limit of writes at one time is too small, or a library sends what the service does not understand, and each of its sessions then looks gone; a library reaches the sessions one by one, so a higher ratio would hide the first of them; a ratio of fewer than 20 heartbeats would fire for one that failed |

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

### Role mail at a suspended agent

`envoy_suspended_role_mail_waits` names `marks` as its owner, since what it finds is a fault of the program that suspends agents, the owner of the suspend marks.
Look first whether that owner reads the answers under `roles.<owner>.<session>` in the bucket `envoy_role_succession`, and whether it starts the agent.
Each replica of the role service gives the age that its own last minute pass found, so the rule takes the highest.
It has no `for`: the age is a time of the store and does not jump.

### A role message that nobody gets

`envoy_role_message_unplaced` fires when the role service has stored a message whose projects it cannot read.
No reader may see such a message, so it lies in its mailbox until it ends after 72 hours.
The error line in the service's log, "a role message is stored whose projects cannot be read, so nobody gets it", names the role, the copy, the event and the caller, and never the text.
Look at that caller's program and at `frameprojects.Read`, correct the one that is wrong, and have the caller send the message again under a new id.

### The two records of a group

`envoy_role_group_records_apart` fires when `envoy_role_groups` and `envoy_role_groups_copy` have not held the same records for 5 minutes.
Every role goes on by the store that is left, but nothing stands behind it any more.
The error line in the service's log, "one of the two stores of the groups' records cannot be opened, and the other one alone counts" or "a store did not have the latest record of a group", says which one it is.
Make a missing bucket again, empty: the next minute pass fills it.
`cmd/role-service/README.md`, "Which side serves a role", says what to do where two records name different sides.

## The read service's rules

Both rules have the owner `catchup`.

### envoy_catchup_away

The rule also fires while the first replica of a first deploy starts, until that replica has written the record, about 41 seconds after its start.
After a planned stop of all replicas it fires for up to 10 minutes, for as long as the old times of the record are in its range.
The Deployment's series comes from kube-state-metrics, and its name ends in `-catchup`.
While the alert fires, a missing or old presence of a session of the native path is unknown, and the sessions keep asking.
It can fire although the service is up, where a NATS server hangs with all replicas on it: they need up to 15 seconds to find that, and attend for 41 seconds on another server before they write again.
A slow store fires it too: while heartbeats find no place, no replica writes the record.
After 90 seconds of that the record counts anew, so every absence stays unknown until 300 seconds after the store has recovered.
Look at `/readyz` of each replica, and in its log for `catch-up does not write its own record`, which names the reason (`cmd/catchup/README.md`).

### envoy_catchup_heartbeats_refused

Look at `envoy_catchup_heartbeats_total` by `outcome`.
`no_place` with a high `envoy_catchup_write_seconds` is a slow store, `unavailable` one that refuses or does not confirm.
Many `bad_request` at once mean that a library is newer than the service: it sends a `protocol` number that the service does not know, and its sessions look gone while they work.
Roll the service forward.
`no_request_id` is a heartbeat with no valid `request_id`, which gets no answer; for both, the log names the session and the reason (`catch-up refuses a heartbeat`).
With `envoy_catchup_answers_refused_total` above 0, the answering login lacks its right to publish answers, and the log says so once: the presences are stored, and no session hears of it.

## The rule tests

`delivery.rules.test.yaml` names `delivery.rules.rendered.yaml` in its `rule_files` and runs under `promtool test rules`, from this directory.
Its `evaluation_interval` is 30 s, and it gives the probe's input samples every 10 s, the read service's every 30 s, and the listener's and the role service's every 60 s, in groups of their own; each input series carries the scrape's target labels, `pod` and `instance`.
For each rule it gives an input past the production threshold, whose alert fires, and an input at the threshold, whose alert list is empty.
A group shows where its input stands with a `promql_expr_test` of the expression the rule compares with its threshold, at the evaluation its `alert_rule_test` names: refusals of one cause at 110 and at 100, a session without its consumer at 1 and at 0, `lost` and `repair` restarts that sum to 6 and to 5 beside far more `redeliver` restarts, overdue messages at 2 and at 0, a last send 150 s and 120 s old, and a role message 3,660 s and 3,600 s old.
Each alert that fires is listed at the evaluation it fires at, and an empty alert list at each evaluation before it.
For the probe it gives a message with no receipt 60 s after its send, on one path and on both, with the stop just after a receipt, which fires 104 s after the stop; receipts that come 62 s after each send, which fire, since the overdue counter keeps each such message while the overdue gauge reads 0 at every scrape; a probe that stops sending while it runs, with the stop just after a send, which fires 150 s after the stop; a probe whose series go stale, which fires in the same 150 s; a probe whose series end with no staleness marker, which the last-send clause fires for until the 10-minute range holds no sample of its paths, and only the absent clause after that, so a rule without the absent clause fails that case alone; and receipts that come 58 s after each send, which fire nothing.
That last group also serves `other` at 0 beside the two healthy paths, and requires no stopped-probe alert.

## promtool

The rule tests run under promtool from the Prometheus release `v3.16.0`: the archive `prometheus-3.16.0.linux-amd64.tar.gz` from `https://github.com/prometheus/prometheus/releases/download/v3.16.0/`, whose SHA-256 is `68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34` (the release's `sha256sums.txt`).
The pin lives in two places that move together: the `promtool` row of `.github/ci-tools.yaml`, from which Bazel fetches the promtool CI runs (`MODULE.bazel`'s `promtool_linux_amd64`), and `test-rules.sh`.
The rules test refuses a promtool that answers another version than `test-rules.sh`'s `PROMTOOL_VERSION=`, so a row at another version fails it in CI.
The expression test parses with the PromQL parser of the same release (below), and `TestThePromQLParserIsTheReleaseOfThePromtoolRow` holds the parser's module version at `v0.<minor+300>.<patch>` of the row's version, `v0.316.0` for `v3.16.0`.

## The check module

`check/` is a Go module of its own, `github.com/sjawhar/envoy/alerts/check`, with its own `go.mod` and `go.sum`.
Its tests read the rules file and render it afresh with `alertrules`, so they hold the source and not only the committed render, and parse each rendered expression with `github.com/prometheus/prometheus/promql/parser` at `v0.316.0`.
They read the rule tests, the promtool row of `.github/ci-tools.yaml`, and the series that the listener, the probe, the read service and the role service serve, with the read service's outcomes (`testdata/served-series.txt` of `cmd/listener`, `cmd/envoy-probe`, `cmd/catchup` and `internal/roleservice/server`, which `TestTheListenerServesEverySeriesOfItsList`, `TestTheProbeServesEverySeriesOfItsList`, `TestTheProgramServesItsHealthAndEverySeriesOfItsListAndStops` and `TestTheRoleServiceServesEverySeriesOfItsList` write under `-update`) by their paths in the tree:

- `TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter`: each sample name an expression selects is served by the listener, the probe, the read service or the role service, or is `kube_deployment_spec_replicas`, and the test names each one it misses; a histogram's `# TYPE` family contributes only its `_bucket`, `_sum` and `_count` sample names, never the bare family name.
  Each value of `outcome` that an expression or an input series of the rule tests names is one that the program serves, so a rule cannot go blind where an outcome is renamed.
  Each number an expression compares with is a parameter, found by a second render that gives each parameter a marker value, and the production render compares with that parameter's production value.

- `TestEveryRuleAggregatesAwayTargetLabels`: no result of an expression keeps `pod` or `instance`.
  It reads only the forms the rules write (`sum`, `min`, `max`, `avg`, `count` or `group` by labels that name neither, `absent` and `absent_over_time` of a selector, `time()` and numbers, and an operation of two such forms, whose result carries no label that neither side has), and refuses any other form as one it cannot show to drop them.

- `TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot`: the rule tests above, each group of one program's series at that program's interval; for each threshold a `promql_expr_test` of the compared expression past the production value where the alert fires, after an empty alert list at every evaluation before, and one at the production value where the alert list is empty.

- `TestThePromQLParserIsTheReleaseOfThePromtoolRow`: the parser the test binary links is the release of the promtool row's version.

The parser cannot enter the envoy module.
Prometheus `v0.316.0` requires later versions of modules the envoy module shares, `github.com/Microsoft/go-winio`, `github.com/docker/go-connections` and `github.com/klauspost/compress` among them, and Go's version selection would raise each of them in every envoy, daemon and infra binary.
So the check module requires the parser, and `github.com/sjawhar/envoy` with `replace github.com/sjawhar/envoy => ../..`, and repeats envoy's `replace` of `github.com/reearth/ygo`, since a `replace` acts only in the main module.
It compiles only `alertrules`, the parser and the packages the parser imports, so the versions its own graph selects reach no other binary, and the envoy, daemon and infra modules require nothing new.
It is in no `go.work`, so its commands run with `GOWORK=off`.
`alertrules` itself is in the envoy module: it loads, refuses and renders with the standard library and the YAML package envoy already requires, and its tests run with the envoy module's.

## Running the checks

From the repository root, `bash packages/envoy/alerts/test-rules.sh` runs every check: it checks the committed render, runs the check module's four tests by name, then runs `promtool check rules` on the render and `promtool test rules` on the rule tests.
It runs the `promtool` on `PATH` where that promtool answers exactly version 3.16.0, the script's `PROMTOOL_VERSION`.
Otherwise it fetches the archive into a directory of its own under `$TMPDIR`, checks its SHA-256 against `PROMTOOL_SHA256` before it takes anything out of it, runs the promtool inside, and removes that directory when it ends; that archive is built for linux-amd64, so another machine needs the pinned promtool on `PATH`.
The check module's tests alone run with:

```bash
GOWORK=off go -C packages/envoy/alerts/check test -count=1 -run '^(TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter|TestEveryRuleAggregatesAwayTargetLabels|TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot|TestThePromQLParserIsTheReleaseOfThePromtoolRow)$' .
```

In CI, Bazel runs `//packages/envoy/alerts:test_rules` on Linux x86_64 with the declared promtool and a prebuilt expression test binary.
A build action compiles the binary with the repository's declared Go software development kit, `check/go.mod`, and an offline module proxy built from `check/go.sum`.
The Go linker records the selected module release in the binary, so the same release check runs in CI and in the standalone module.
The shell test reads the rule files and served-series lists from its Bazel inputs; it does not invoke Go or fetch tools.
`//packages/envoy/alertrules:alertrules_test` checks that the committed render is current whenever either rule file or the renderer changes.

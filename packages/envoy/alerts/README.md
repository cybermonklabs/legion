# Alert rules

`delivery.rules.yaml` holds the rule expression of each alert on the listener's registration and consumer series and on the delivery probe's series.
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

The file holds one list, `rules`, and each rule has every one of these fields:

| Field | What it holds |
| --- | --- |
| `name` | The alert's name |
| `summary` | One line a person reads when the alert fires |
| `expr` | A PromQL expression with a placeholder `${<parameter>}` for each threshold, where `<parameter>` is a key of the rule's `params` |
| `for` | How long the expression must hold before the alert fires, as a Prometheus duration; `0s` fires at the first evaluation that holds |
| `params` | Each parameter by its name, with `value`, its production value, a number, and `reason`, why production uses that value |

`alertrules` refuses a file in which a placeholder names no parameter of its rule, a parameter is used by no placeholder of its rule, or a parameter's `reason` is empty.

Every expression aggregates away the labels of the scrape's target (`pod`, `instance`), so one alert stands for the whole fleet.
A rule on the probe reads a stopped probe in a way that holds with staleness, as a plain Prometheus and promtool mark a series that is gone, and without it, as a managed Prometheus that keeps the last sample for its lookback reads one.

## The render

`alertrules` renders the file as one Prometheus rule group, each rule an alerting rule: `alert` is the rule's `name`, `expr` its expression with each placeholder replaced by its parameter's value, `for` its `for`, and `summary` an annotation.
It renders with the production values, or with a caller's values for some parameters, and refuses a value for a parameter the file does not have.
The render with the production values is committed beside the file as `delivery.rules.rendered.yaml`.
`TestTheCommittedRenderIsAFreshRender` (`packages/envoy/alertrules`) holds it equal to a fresh render, so a change to the rules file commits its render in the same change.

## The rules and their production values

| Rule | Expression | `for` | Parameter and production value | Reason |
| --- | --- | --- | --- | --- |
| `envoy_registration_refused` | `sum by (cause) (increase(envoy_registrations_refused_total[10m])) > ${count}` | `0s` | `count`: 100 | About twice the 55 refusals in 10 minutes (0.091 a second) of the one refusal cause measured on the in-cluster listener before this counter, until a 7-day reading of the counter by cause revises it |
| `envoy_session_without_consumer` | `sum(envoy_sessions_without_consumer) > ${sessions}` | `10m` | `sessions`: 0 | A session's next registration, about 103 s away by the same measurement, makes its consumer, so one still missing after 10 minutes is a fault |
| `envoy_session_consumer_restart` | `sum(increase(envoy_session_consumer_restarts_total{reason=~"lost\|repair"}[10m])) > ${count}` | `0s` | `count`: 50 | A placeholder that no reading supports yet, kept until a reading of the new counter sets it; the rule leaves `redeliver` out, since a paused relay recreates its consumer about every 5 seconds at first, which is the routine work of every stalled session |
| `envoy_probe_delivery_overdue` | `sum by (path) (increase(envoy_probe_overdue_messages_total[2m])) > ${messages}` | `0s` | `messages`: 0 | One probe message with no receipt 60 s after its send, by the probe's own clock, is a stop of delivery; the counter keeps a message whose receipt came at 62 s, which the gauge `envoy_probe_overdue_messages` would lower between two 10-second scrapes, and the probe serves it at 0 for each path from its start, so the first overdue message is an increase |
| `envoy_probe_stopped` | `time() - max by (path) (max_over_time(envoy_probe_last_send_timestamp_seconds{path=~"direct\|role"}[10m])) > ${seconds} or absent_over_time(envoy_probe_last_send_timestamp_seconds{path=~"direct\|role"}[10m])` | `0s` | `seconds`: 120 | The 2 minutes in which the probe may send nothing; the 10-minute range keeps the samples from before a failed scrape, the absent clause fires for a probe whose process ended, and a probe whose sends the listener refuses has no accepted send, so it fires too |

The table gives each expression for reading; the rules file holds its exact text.

The probe sends each path every 15 seconds and judges an overdue message by its own clock, so a receipt that arrives before 60 seconds never fires `envoy_probe_delivery_overdue`, whatever the phase of the scrape.
With a scrape of at most 10 seconds and an evaluation every 30 seconds, a stop of delivery on one path or on both fires within 15 + 60 + 10 + 30 = 115 seconds.
`envoy_probe_stopped` compares each path's last send time with the time of the evaluation, and fires within 120 + 30 = 150 seconds of a stop just after a send, whether the probe's process still runs or has ended.
Neither probe rule has a `for`, since a wait there would add to these bounds.

The stopped-probe rule selects `direct` and `role`, the two paths the probe sends.
Fixed-label gauges also expose an unused `other` series at zero, which must not trigger a stopped-probe alert.

## The rule tests

`delivery.rules.test.yaml` names `delivery.rules.rendered.yaml` in its `rule_files` and runs under `promtool test rules`, from this directory.
Its `evaluation_interval` is 30 s, and it gives the probe's input samples every 10 s and the listener's every 60 s, in groups of their own.
For each rule of a count it gives an input above the production threshold, whose alert fires, and an input at the threshold, whose alert list is empty, and `TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot` holds that each rule has both.
Each alert that fires is listed at the evaluation it fires at, and an empty alert list at each evaluation before it.
For the probe it gives a message with no receipt 60 s after its send, on one path and on both, with the stop just after a receipt; a probe that stops sending while it runs, with the stop just after a send; a probe whose series go stale, and one whose series are absent from the rule's 10-minute range; and receipts that come 58 s after each send, which fire nothing.
The tests also keep `other` at zero while both real paths send normally, and require no stopped-probe alert.

## promtool

The rule tests run under promtool from the Prometheus release `v3.16.0`: the archive `prometheus-3.16.0.linux-amd64.tar.gz` from `https://github.com/prometheus/prometheus/releases/download/v3.16.0/`, whose SHA-256 is `68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34` (the release's `sha256sums.txt`).
The pin lives in two places that move together: the `promtool` row of `.github/ci-tools.yaml`, which CI installs through `.github/actions/install-promtool`, and `test-rules.sh`.
`.github/scripts/check-ci-tools.sh` holds the row's version and digest equal to the script's.
The expression test parses with the PromQL parser of the same release (below), and `TestThePromQLParserIsTheReleaseOfThePromtoolRow` holds the parser's module version at `v0.<minor+300>.<patch>` of the row's version, `v0.316.0` for `v3.16.0`.

## The check module

`check/` is a Go module of its own, `github.com/sjawhar/envoy/alerts/check`, with its own `go.mod` and `go.sum`.
Its tests parse each rendered expression with `github.com/prometheus/prometheus/promql/parser` at `v0.316.0`, and read the rules file, the committed render, the rule tests and the series that the listener and the probe serve (`cmd/listener/testdata/served-series.txt` and `cmd/envoy-probe/testdata/served-series.txt`, which `TestTheListenerServesEverySeriesOfItsList` and `TestTheProbeServesEverySeriesOfItsList` write under `-update`) by their paths in the tree:

- `TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter`: each series an expression names is served by the listener or the probe, and the test names each one it misses; each threshold is a parameter with its production value.

- `TestEveryRuleAggregatesAwayTargetLabels`: no expression keeps `pod` or `instance`.

- `TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot`: the rule tests above.

- `TestThePromQLParserIsTheReleaseOfThePromtoolRow`: the parser and promtool are one release.

The parser cannot enter the envoy module.
Prometheus `v0.316.0` requires later versions of modules the envoy module shares, `github.com/Microsoft/go-winio`, `github.com/docker/go-connections` and `github.com/klauspost/compress` among them, and Go's version selection would raise each of them in every envoy, daemon and infra binary.
So the check module requires the parser, and `github.com/sjawhar/envoy` with `replace github.com/sjawhar/envoy => ../..`, and repeats envoy's `replace` of `github.com/reearth/ygo`, since a `replace` acts only in the main module.
It compiles only `alertrules` and the parser, so the versions its own graph selects reach no other binary, and the envoy, daemon and infra modules require nothing new.
It is in no `go.work`, so its commands run with `GOWORK=off`.
`alertrules` itself is in the envoy module: it loads, refuses and renders with the standard library and the YAML package envoy already requires, and its tests run with the envoy module's.

## Running the checks

From the repository root, `bash packages/envoy/alerts/test-rules.sh` runs every check: it fetches the promtool archive into a directory of its own under `$TMPDIR` and checks its digest, checks the committed render, runs the check module's four tests by name, then runs `promtool check rules` on the render and `promtool test rules` on the rule tests.
The check module's tests alone run with:

```bash
GOWORK=off go -C packages/envoy/alerts/check test -count=1 -run '^(TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter|TestEveryRuleAggregatesAwayTargetLabels|TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot|TestThePromQLParserIsTheReleaseOfThePromtoolRow)$' .
```

In CI the `envoy-go-checks` job, which runs in the merge queue, installs promtool from its row and runs `test-rules.sh`.

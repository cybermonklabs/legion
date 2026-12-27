# Alert rules

`delivery.rules.yaml` holds the rule expression of each alert on four programs' series:

- the listener's registration and consumer series, and its two counters of withheld frames;

- the delivery probe's series;

- Dispatch's count of admitted floor probes, `envoy_dispatch_listener_floor_probes_admitted_total`;

- the floor census's series.

`docs/architecture.md` ("Delivery and traffic series", "Registration refusals") describes the listener's and the probe's series, `cmd/dispatch/doc.go` Dispatch's, and `cmd/envoy-floor-census/README.md` the census's.
Each rule names its threshold as a parameter, with its production value and the reason for that value, so a test sets a threshold while the expression stays one.
The cluster deployment builds its alert policies from this file, and a load harness's rule evaluator reads the same file at a named commit: both can import `github.com/sjawhar/envoy/alertrules`, which loads and renders it.

## The rules file

```yaml
hubs: [hub.example:4222]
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

The file holds two lists, `hubs` and `rules`.
`hubs` is described under [A rule on one hub](#a-rule-on-one-hub).
Each rule has every one of these fields but `owner`, which is optional:

| Field | What it holds |
| --- | --- |
| `name` | The alert's name |
| `summary` | One line a person reads when the alert fires |
| `expr` | A PromQL expression with a placeholder `${<parameter>}` for each threshold, where `<parameter>` is a key of the rule's `params`, and with `${hub}` for the hub's name in a rule on one hub; any other `$`, a regular expression's `$` anchor or `label_replace`'s `$1`, stays as written |
| `for` | How long the expression must hold before the alert fires, as a Prometheus duration; `0s` fires at the first evaluation that holds |
| `params` | Each parameter by its name, with `value`, its production value, a number, and `reason`, why production uses that value |
| `owner` | The owner whose runbook answers the alert, rendered as the `owner` annotation; an omitted or YAML-null value names no annotation, while an explicitly empty or whitespace-only string is refused |

The file is one YAML document.
`alertrules` refuses a file in which a placeholder names no parameter of its rule, a parameter is used by no placeholder of its rule, a parameter's `reason` is empty, or an `owner` string is explicitly empty or whitespace-only, a file whose rule names `${hub}` where `hubs` lists none, a hub listed twice or one that an expression cannot quote, and a file with anything after its one document.

Every expression aggregates away the labels of the scrape's target (`pod`, `instance`), so one alert stands for the whole fleet.
The two rules on withheld frames keep `job`, the name of the scrape, so that their alert names the listener deployment that withheld as well as the reason.
A rule on the probe reads a stopped probe in a way that holds with staleness, as a plain Prometheus and promtool mark a series that is gone, and without it, as a managed Prometheus that keeps the last sample for its lookback reads one.

### A rule on one hub

A series that is not served has no labels, so a rule can name a hub that serves none only where the rule itself holds the hub's name.
A rule whose expression names `${hub}` is such a rule: it is rendered once for each hub, and each render reads that hub's series alone, so another hub's series never answers for it.

The file's `hubs` holds an example's hub, the one the committed render and the rule tests are of.
A deployment sets its own hubs before it renders, `file.Hubs = []string{…}`, each the hub's `ENVOY_FLOOR_CENSUS_HUB`, and a render with no hub is refused.
The renders of one rule share their alert's name, so a deployment that names a policy after its alert renders one hub at a time.

## The render

`alertrules` renders the file as one Prometheus rule group, `envoy_delivery`, each rule an alerting rule, or one for each hub where the rule is on one hub: `alert` is the rule's `name`, `expr` its expression with each placeholder replaced by its parameter's value, `for` its `for`, `summary` an annotation, and `owner`, where the rule names one, an annotation too.
A deployment that renders the rules must set `Hubs` to its own hubs first: the file's list is an example, and a rule rendered for it watches a hub that does not exist and none of yours ([A rule on one hub](#a-rule-on-one-hub)).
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
| `envoy_edge_frame_withheld` | `sum by (job, reason) ((envoy_edge_github_withheld_total unless envoy_edge_github_withheld_total offset 10m) or increase(envoy_edge_github_withheld_total[10m])) > ${frames}` | `0s` | `frames`: 0 | Each withheld frame is one that its session never gets; a series with no sample 10 minutes ago counts whole and each older one counts its increase |
| `envoy_private_frame_withheld` | `sum by (job, reason) ((envoy_private_frames_withheld_total{reason!="private_project_not_named"} unless envoy_private_frames_withheld_total{reason!="private_project_not_named"} offset 10m) or increase(envoy_private_frames_withheld_total{reason!="private_project_not_named"}[10m])) > ${frames}` | `0s` | `frames`: 0 | A frame of a private project that the session's token does not name is withheld by design, so the rule leaves `private_project_not_named` out; every other reason is a frame that the listener could not place in a project |
| `envoy_listener_floor_probe_admitted` | `(max by (hub, build) (envoy_floor_census_callout_build) and on (hub) sum by (hub) (<probes>) > ${probes}) or on (hub) sum by (hub) (<probes>) > ${probes}`, where `<probes>` is `(envoy_dispatch_listener_floor_probes_admitted_total unless envoy_dispatch_listener_floor_probes_admitted_total offset 10m) or increase(envoy_dispatch_listener_floor_probes_admitted_total[10m])` | `0s` | `probes`: 0 | A callout at the floor admits no probe; Dispatch probes at its start and every 5 minutes, so the 10-minute range holds a probe while the callout keeps admitting them |
| `envoy_listener_below_floor` | `max by (hub, build) (envoy_floor_census_listener_below_floor) > ${connections}` | `0s` | `connections`: 0 | The callout refuses a listener connection that names no marker, or one below the floor, so one that a hub still holds connected before its callout had the floor |
| `envoy_floor_census_stopped`, once for each hub | `time() - max by (hub) (max_over_time(envoy_floor_census_last_complete_timestamp_seconds{hub="${hub}"}[15m])) > ${seconds} or absent_over_time(envoy_floor_census_last_complete_timestamp_seconds{hub="${hub}"}[15m])` | `0s` | `seconds`: 900 | Three censuses, one every 5 minutes |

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

A withheld frame or an admitted probe can be the first that its series ever counts, and `increase()` over a series that begins at 1 is 0.
So the two rules on withheld frames and the one on admitted probes count a series with no sample 10 minutes ago whole, and an older one by its increase, and the first frame or probe fires.
A series whose scrapes failed for more than 15 minutes counts whole again when it comes back, so an old count can fire once more.

`envoy_listener_floor_probe_admitted` takes the callout's build from the floor census, since Dispatch cannot see it, and fires once for each build that the census reads on the hub, so two builds of a rolling callout are both named.
Where the census serves no build for the hub, its last clause fires with the hub alone.
Both programs name the hub by its host and port, as `NATS_URLS` writes them in Dispatch and `ENVOY_FLOOR_CENSUS_HUB` in the census, and the two must be equal.

The deployment renders `envoy_listener_below_floor` for a hub once the auth callout there has the listener protocol floor.
An incomplete census clears nothing that an earlier one found, so that alert holds through one.

`envoy_floor_census_stopped` is a rule on one hub, and its alert names that hub.
It fires for a census that never completes, one that no longer does, one whose process ended, and a hub that serves no census at all, also while another hub's census is current.
The census serves its last complete time at 0 until its first complete census, so the alert of a new hub fires until that one is taken.
The 15-minute range keeps the last complete census of a process that restarted, whose own series begins at 0.
Once a process has ended, the last-complete clause fires until the range holds no sample of it, and the absent clause after that, with the same labels, so the two are one alert.

## The rule tests

`delivery.rules.test.yaml` names `delivery.rules.rendered.yaml` in its `rule_files` and runs under `promtool test rules`, from this directory.
Its `evaluation_interval` is 30 s, and it gives the probe's input samples every 10 s, and the listener's, Dispatch's and the floor census's every 60 s; each input series carries the scrape's target labels, `pod` and `instance`.
For each rule it gives an input past the production threshold, whose alert fires, and an input at the threshold, whose alert list is empty.
A group shows where its input stands with a `promql_expr_test` of the expression the rule compares with its threshold, at the evaluation its `alert_rule_test` names: refusals of one cause at 110 and at 100, a session without its consumer at 1 and at 0, `lost` and `repair` restarts that sum to 6 and to 5 beside far more `redeliver` restarts, overdue messages at 2 and at 0, and a last send 150 s and 120 s old.
Each alert that fires is listed at the evaluation it fires at, and an empty alert list at each evaluation before it.
For the probe it gives a message with no receipt 60 s after its send, on one path and on both, with the stop just after a receipt, which fires 104 s after the stop; receipts that come 62 s after each send, which fire, since the overdue counter keeps each such message while the overdue gauge reads 0 at every scrape; a probe that stops sending while it runs, with the stop just after a send, which fires 150 s after the stop; a probe whose series go stale, which fires in the same 150 s; a probe whose series end with no staleness marker, which the last-send clause fires for until the 10-minute range holds no sample of its paths, and only the absent clause after that, so a rule without the absent clause fails that case alone; and receipts that come 58 s after each send, which fire nothing.
That last group also serves `other` at 0 beside the two healthy paths, and requires no stopped-probe alert.
For each of the three rules that a first count fires, it gives a series that starts at 1 after no series at all: the alert fires at that sample, and for a withheld frame it ends 10 minutes later and fires again at the next one.
For the private rule it withholds frames under `private_project_not_named` all along, which fire nothing.
For the admitted probe it gives a hub on which the census reads two builds of the callout, a hub whose build the census does not read beside one whose build it does, and no census at all.
For the census it gives one that stops completing beside another hub's that does; one that never completes and whose process then ends, which the last-complete clause fires for until the 15-minute range holds no sample and the absent clause after that; no series at all, which fires at the first evaluation; and another hub's current series alone, which fires for the hub that has none.

## promtool

The rule tests run under promtool from the Prometheus release `v3.16.0`: the archive `prometheus-3.16.0.linux-amd64.tar.gz` from `https://github.com/prometheus/prometheus/releases/download/v3.16.0/`, whose SHA-256 is `68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34` (the release's `sha256sums.txt`).
The pin lives in two places that move together: the `promtool` row of `.github/ci-tools.yaml`, from which Bazel fetches the promtool CI runs (`MODULE.bazel`'s `promtool_linux_amd64`), and `test-rules.sh`.
The rules test refuses a promtool that answers another version than `test-rules.sh`'s `PROMTOOL_VERSION=`, so a row at another version fails it in CI.
The expression test parses with the PromQL parser of the same release (below), and `TestThePromQLParserIsTheReleaseOfThePromtoolRow` holds the parser's module version at `v0.<minor+300>.<patch>` of the row's version, `v0.316.0` for `v3.16.0`.

## The check module

`check/` is a Go module of its own, `github.com/sjawhar/envoy/alerts/check`, with its own `go.mod` and `go.sum`.
Its tests read the rules file and render it afresh with `alertrules`, so they hold the source and not only the committed render, and parse each rendered expression with `github.com/prometheus/prometheus/promql/parser` at `v0.316.0`.
They read the rule tests, the promtool row of `.github/ci-tools.yaml`, and the lists of the series that each program serves, by their paths in the tree:

| Program | List | Test that holds it |
| --- | --- | --- |
| The listener | `cmd/listener/testdata/served-series.txt`, every series | `TestTheListenerServesEverySeriesOfItsList`, which writes it under `-update` |
| The delivery probe | `cmd/envoy-probe/testdata/served-series.txt`, every series | `TestTheProbeServesEverySeriesOfItsList`, which writes it under `-update` |
| The floor census | `cmd/envoy-floor-census/testdata/served-series.txt`, every series | `TestTheFloorCensusServesEverySeriesOfItsList`, which writes it under `-update` |
| Dispatch | `cmd/dispatch/testdata/alert-series.txt`, the series that a rule here reads, written by hand | `TestDispatchServesTheSeriesItsAlertsRead` |

The tests:

- `TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter`: each sample name an expression selects is on one of the lists above, and the test names each one it misses; a histogram's `# TYPE` family contributes only its `_bucket`, `_sum` and `_count` sample names, never the bare family name.
  Each number an expression compares with is a parameter, found by a second render that gives each parameter a marker value, and the production render compares with that parameter's production value.

- `TestEveryRuleAggregatesAwayTargetLabels`: no result of an expression keeps `pod` or `instance`.
  It reads only the forms the rules write (`sum`, `min`, `max`, `avg`, `count` or `group` by labels that name neither, `absent` and `absent_over_time` of a selector, `time()` and numbers, an operation of a vector with a scalar, `or`, and the left side of `and` and `unless`, whose labels alone their result carries), and refuses any other form as one it cannot show to drop them.

- `TestASetOperationKeepsTheTargetLabelsOfTheSideItsResultCarries`: that reading refuses an `and`, an `unless` or an `or` whose result keeps `pod` or `instance`, and a `group_left`.

- `TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot`: the rule tests above, each group at the scrape interval of every program whose series it gives; for each threshold a `promql_expr_test` of the compared expression past the production value where the alert fires, after an empty alert list at every evaluation before, and one at the production value where the alert list is empty.

- `TestThePromQLParserIsTheReleaseOfThePromtoolRow`: the parser the test binary links is the release of the promtool row's version.

The parser cannot enter the envoy module.
Prometheus `v0.316.0` requires later versions of modules the envoy module shares, `github.com/Microsoft/go-winio`, `github.com/docker/go-connections` and `github.com/klauspost/compress` among them, and Go's version selection would raise each of them in every envoy, daemon and infra binary.
So the check module requires the parser, and `github.com/sjawhar/envoy` with `replace github.com/sjawhar/envoy => ../..`, and repeats envoy's `replace` of `github.com/reearth/ygo`, since a `replace` acts only in the main module.
It compiles only `alertrules`, the parser and the packages the parser imports, so the versions its own graph selects reach no other binary, and the envoy, daemon and infra modules require nothing new.
It is in no `go.work`, so its commands run with `GOWORK=off`.
`alertrules` itself is in the envoy module: it loads, refuses and renders with the standard library and the YAML package envoy already requires, and its tests run with the envoy module's.

## Running the checks

From the repository root, `bash packages/envoy/alerts/test-rules.sh` runs every check: it checks the committed render, runs the check module's five tests by name, then runs `promtool check rules` on the render and `promtool test rules` on the rule tests.
It runs the `promtool` on `PATH` where that promtool answers exactly version 3.16.0, the script's `PROMTOOL_VERSION`.
Otherwise it fetches the archive into a directory of its own under `$TMPDIR`, checks its SHA-256 against `PROMTOOL_SHA256` before it takes anything out of it, runs the promtool inside, and removes that directory when it ends; that archive is built for linux-amd64, so another machine needs the pinned promtool on `PATH`.
The check module's tests alone run with:

```bash
GOWORK=off go -C packages/envoy/alerts/check test -count=1 -run '^(TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter|TestEveryRuleAggregatesAwayTargetLabels|TestASetOperationKeepsTheTargetLabelsOfTheSideItsResultCarries|TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot|TestThePromQLParserIsTheReleaseOfThePromtoolRow)$' .
```

In CI, Bazel runs `//packages/envoy/alerts:test_rules` on Linux x86_64 with the declared promtool and a prebuilt expression test binary.
A build action compiles the binary with the repository's declared Go software development kit, `check/go.mod`, and an offline module proxy built from `check/go.sum`.
The Go linker records the selected module release in the binary, so the same release check runs in CI and in the standalone module.
The shell test reads the rule files and the series lists from its Bazel inputs; it does not invoke Go or fetch tools.
`//packages/envoy/alertrules:alertrules_test` checks that the committed render is current whenever either rule file or the renderer changes.

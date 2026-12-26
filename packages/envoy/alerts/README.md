# Alert rules

`delivery.rules.yaml` holds five listener and delivery-probe rules and eighteen catch-up-owned rules.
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
| `owner` | The owner whose runbook answers the alert, rendered as the `owner` annotation; exactly the eighteen catch-up rules carry `catchup`; an omitted or YAML-null value names no annotation, while an explicitly empty or whitespace-only string is refused |
| `summary` | One line a person reads when the alert fires |
| `expr` | A PromQL expression with `${<parameter>}` for thresholds and the reserved stack placeholders `${project_id}`, `${cluster}`, `${namespace}` and `${catchup_deployment}`; other dollars, such as `$1` or a regular expression's end anchor, stay as written |
| `for` | How long the expression must hold; catch-up-owned durations must be whole minutes, including `0s` for the first matching evaluation |
| `params` | Each parameter by its name, with `value`, its production value, a number, and `reason`, why production uses that value |

The file is one YAML document.
`alertrules` refuses unknown placeholders, unused parameters, reserved stack names used as parameters, empty parameter reasons, explicitly empty or whitespace-only owner strings, and content after the one document.

Every expression except `EnvoySessionHoldOver15Minutes` aggregates away the scrape's `pod` and `instance` labels.
That session-hold rule checks each fan-out replica alone so one stalled replica cannot be hidden by another.
Every catch-up and fan-out selector uses equality matchers for project, cluster and namespace.
An absence-capable rule on catch-up's own series joins `and on ()` to its Deployment's presence, including at zero replicas.
The empty matching list is required because Managed Prometheus does not preserve selector labels on absence results.
The broker's `iat` absence term and the session-hold rule take no catch-up Deployment join.
A rule on the probe reads a stopped probe in a way that holds with staleness, as a plain Prometheus and promtool mark a series that is gone, and without it, as a managed Prometheus that keeps the last sample for its lookback reads one.

## The render

`alertrules` renders one group, `envoy_delivery`, without an `interval`; the policies evaluate every 30 seconds.
Each rule writes its name as `alert`, its expanded expression as `expr`, its duration as `for`, and its `summary` and optional `owner` as annotations.
`File.Render(alertrules.Values)` substitutes threshold values and preserves all four stack placeholders.
It renders with the production values, or with a caller's values for some parameters, `alertrules.Values` keyed by rule name and then by parameter name, since two rules name a parameter `count`.
`File.RenderForStack(alertrules.Values, alertrules.Stack)` also fills those placeholders.
Stack values must be nonempty literal quoted label values, without quotes, backslashes, controls or placeholder syntax.
It refuses a value for a rule or a parameter the file does not have, so a value for one rule's parameter never sets another's.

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

## The rule tests

`delivery.rules.test.yaml` names `delivery.rules.test-stack.yaml` in `rule_files` and runs under `promtool test rules`.
Evaluations are 30 seconds apart; listener inputs remain 60 seconds apart and probe inputs 10 seconds apart.
Catch-up groups use 30-second inputs and may combine catch-up, broker, fan-out and Deployment series.
For each rule it gives an input past the production threshold, whose alert fires, and an input at the threshold, whose alert list is empty.
Each catch-up rule also has three stack cases, with the broker's counter at 0 in each: the listener's Deployment alone, catch-up's series in another namespace, and catch-up's series and Deployment under another `project_id`; no catch-up rule fires in any of them.
The session-hold rule stays silent with a hold at 901 seconds in another namespace, cluster or project beside the stack's own at 600, and fires at 901 with no catch-up Deployment.
The peer rule, the one catch-up rule that can match on absence, fires with catch-up's Deployment present and its gauge absent, present only in another namespace or project, or at 0 replicas, and stays silent with the Deployment only in another namespace.
Its stale-read cases repeat a healthy inactivity value while the last-read timestamp stands still: 60 seconds is quiet, 61 seconds fires, and one replica that keeps reading prevents that alert.
The missing-key rule fires on a gauge held at 1 for 15 minutes, past the 10-minute range of the longest increase rule, and resolves when it falls to 0; it fires with two replicas' gauges at 1 and 0; a count of the holding-latch case on one of two replicas fires it with both gauges at 0 and is resolved 5 minutes after the count; and a count of a refused case resolves when the gauge falls a minute later, while the missing-key counter's rise still stands in a 5-minute range.
A group shows where its input stands with a `promql_expr_test` of the expression the rule compares with its threshold, at the evaluation its `alert_rule_test` names: refusals of one cause at 110 and at 100, a session without its consumer at 1 and at 0, `lost` and `repair` restarts that sum to 6 and to 5 beside far more `redeliver` restarts, overdue messages at 2 and at 0, and a last send 150 s and 120 s old.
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
Unowned rules use only the listener and probe served-series lists.
Catch-up-owned rules use `internal/catchup/testdata/served-series.txt`, `internal/cipher/natscallout/testdata/served-series.txt`, the contracts' `native.FanoutHoldSecondsSeries` and `native.FanoutHoldOldestAgeSeries`, and `kube_deployment_spec_replicas`, which kube-state-metrics serves.
Catch-up's list also holds each counter and histogram sample that catch-up serves from its start, each at 0.

- `TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter` checks the owner-specific series sources and every rule's threshold parameters; a histogram's `# TYPE` family contributes only its `_bucket`, `_sum` and `_count` sample names, never the bare family name.
  Each number an expression compares with is a parameter, found by a second render that gives each parameter a marker value, and the production render compares with that parameter's production value.

- `TestEveryRuleAggregatesAwayTargetLabels` refuses expressions whose results may retain `pod` or `instance`.
  Only the session-hold rule with `owner: catchup` is exempt; a join alone grants no exemption.
  It reads only the forms the rules write (`sum`, `min`, `max`, `avg`, `count` or `group` by labels that name neither, `absent` and `absent_over_time` of a selector, `time()` and numbers, an operation of a vector with a scalar, and `or`), and refuses any other form as one it cannot show to drop them.

- `TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot` pairs each threshold with firing and exact-threshold quiet cases on the test-stack render. Groups testing only unowned rules must still contain one program's series at its scrape interval, regardless of the alert's name.

- `TestThePromQLParserIsTheReleaseOfThePromtoolRow`: the parser the test binary links is the release of the promtool row's version.

- `TestEveryJoinOnAnAbsenceMatchesOnAnEmptyLabelList` checks every vector/vector operation except `or`, including nested absence operands. Scalar operations require no vector matching.

- `TestEveryIncreaseACatchupRuleReadsIsServedAtZeroFromTheStart` requires each of catch-up's series that a catch-up rule reads through `increase()` to have a sample at 0 from catch-up's start that the rule's selector matches, the scrape's labels set aside: `increase()` sees no rise in a series whose first sample is already 1. `TestTheStartCheckNamesAnIncreaseWithNoMatchingStartSample` exercises it on fixtures.

- `TestTheAggregationCheckRefusesAJoinedComparisonThatKeepsPod`, `TestTheAggregationCheckExemptsOnlyTheSessionHoldRuleThatCarriesTheField`, `TestTheOneProgramCheckAppliesToEveryRuleWithoutTheField` and `TestTheOneProgramCheckUsesTheOwnerField` exercise the checks on independent YAML fixtures.

- `TestTheAbsenceJoinCheckReadsNestedOperandsAndIgnoresScalars`, `TestTheStackCheckRequiresExactSelectorsAndTheCatchupDeployment` and `TestTheSeriesCheckUsesOnlyTheOwnersDeclaredSources` exercise invalid joins, selectors and series.

- `TestEveryCatchupRuleHasARunbookHeading` keeps the policy links available.

- `TestTheScriptRunsEveryTestOfThisModule` requires every check-module test in the runner's `CHECKS`.

The parser cannot enter the envoy module.
Prometheus `v0.316.0` requires later versions of modules the envoy module shares, `github.com/Microsoft/go-winio`, `github.com/docker/go-connections` and `github.com/klauspost/compress` among them, and Go's version selection would raise each of them in every envoy, daemon and infra binary.
So the check module requires the parser, and `github.com/sjawhar/envoy` with `replace github.com/sjawhar/envoy => ../..`, and repeats envoy's `replace` of `github.com/reearth/ygo`, since a `replace` acts only in the main module.
It compiles `alertrules`, the standard-library-only `listenerwire/native` contracts, the parser and the parser's dependencies; no parser dependency enters an Envoy server.
It is in no `go.work`, so its commands run with `GOWORK=off`.
`alertrules` itself is in the envoy module: it loads, refuses and renders with the standard library and the YAML package envoy already requires, and its tests run with the envoy module's.

## Running the checks

From the repository root, `bash packages/envoy/alerts/test-rules.sh` runs every check: it checks both committed renders, runs each check-module test named in `CHECKS`, then runs `promtool check rules` on both renders and `promtool test rules` on the rule tests.
It runs the `promtool` on `PATH` where that promtool answers exactly version 3.16.0, the script's `PROMTOOL_VERSION`.
Otherwise it fetches the archive into a directory of its own under `$TMPDIR`, checks its SHA-256 against `PROMTOOL_SHA256` before it takes anything out of it, runs the promtool inside, and removes that directory when it ends; that archive is built for linux-amd64, so another machine needs the pinned promtool on `PATH`.
The owner and stack tests of `alertrules` run with that package's other tests, `go -C packages/envoy test -count=1 ./alertrules/`.
The check module's tests alone run with:

```bash
GOWORK=off go -C packages/envoy/alerts/check test -count=1 -run '^(TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter|TestEveryRuleAggregatesAwayTargetLabels|TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot|TestThePromQLParserIsTheReleaseOfThePromtoolRow|TestEveryJoinOnAnAbsenceMatchesOnAnEmptyLabelList|TestEveryCatchupSelectorUsesExactStackMatchersAndAbsenceUsesItsDeployment|TestEveryIncreaseACatchupRuleReadsIsServedAtZeroFromTheStart|TestTheAggregationCheckRefusesAJoinedComparisonThatKeepsPod|TestTheAggregationCheckExemptsOnlyTheSessionHoldRuleThatCarriesTheField|TestTheOneProgramCheckAppliesToEveryRuleWithoutTheField|TestTheOneProgramCheckUsesTheOwnerField|TestTheAbsenceJoinCheckReadsNestedOperandsAndIgnoresScalars|TestTheStackCheckRequiresExactSelectorsAndTheCatchupDeployment|TestTheStartCheckNamesAnIncreaseWithNoMatchingStartSample|TestEveryCatchupRuleHasARunbookHeading|TestTheScriptRunsEveryTestOfThisModule|TestTheSeriesCheckUsesOnlyTheOwnersDeclaredSources)$' .
```

In CI, Bazel runs `//packages/envoy/alerts:test_rules` on Linux x86_64 with the declared promtool and a prebuilt expression test binary.
A build action compiles the binary with the repository's declared Go software development kit, `check/go.mod`, and an offline module proxy built from `check/go.sum`.
The Go linker records the selected module release in the binary, so the same release check runs in CI and in the standalone module.
The shell test reads the rule files and served-series lists from its Bazel inputs; it does not invoke Go or fetch tools.
`//packages/envoy/alertrules:alertrules_test` checks that the committed render is current whenever either rule file or the renderer changes.

## Catch-up rules and runbooks

The eighteen rules below carry `owner: catchup`.
Their parameter values and reasons live beside their expressions in `delivery.rules.yaml`.
The two log-based policies, `EnvoyCatchupBudgetOverchargeLogged` and `hub-file-store-errors`, are declared by the deployment, not by this rules file.
Use the incident's project, cluster and namespace for every metric and log query.

### envoy_catchup_read_refusals

The threshold is more than 1% refused stored reads divided by admitted reads of the same caller `kind` over ten minutes.
Inspect `envoy_catchup_stored_read_refusals_total` by `kind` and `reason`, and compare admitted reads, held slots and the replica's readiness.
`rate` means no admission remained; `in_flight` means the same context already had a read on that replica.
Restore slot ownership or the failing dependency before increasing load.

### envoy_catchup_no_slot

No replica has held a slot for one minute, unless every replica waits for Dispatch's step or fan-out's ownership with a passing hub check and no bad confirmation record read.
Read `envoy_catchup_slots_held` and `envoy_catchup_start_waiting` on every replica.
Only those two start waits suppress the alert; a wait on recovery records, a failed recovery read or a bad confirmation record does not.
Inspect hub-check verdicts, the pinned connection, lease renewals and the start checks for Dispatch's native removal step, fan-out ownership and the context bucket's recovery records.
Repair the refusing dependency or restore serving replicas; do not mark a hub refusal as a start wait.

### EnvoyCatchupCollectionPassUnfinished

One collection pass reached its hour unfinished.
Inspect the collector's progress and the context or storage request where it stopped.
The pass continues to its end; repair the blocking read or write rather than restarting it repeatedly.
Check stream health and context-hold incidents before changing collection capacity.

### EnvoySessionHoldOver15Minutes

One fan-out replica reports a session hold above 900 seconds.
The rule reads `envoy_fanout_hold_seconds`, not oldest owed mail, and fires even if catch-up's Deployment is absent.
Find the held session and its presence, then inspect fan-out's hold reason, context record and catch-up readiness.
Restore the dependency that prevents the hold from ending.
A low value on another replica does not clear this incident.

### EnvoyCatchupContextHoldOverdue

The rule fires on one overdue second read, one completed hold above 150 seconds, or one held attempt with any outcome but `landed` or `cancelled`, such as `timed_out`, `connection_ended`, `hold_lost` or `failed`, within five minutes.
An outcome that a later release adds pages until this rule names it among the expected endings.
Find the context's hold nonce and the holder's logs.
Inspect the pinned connection, its hub-check verdict, the head write and its landing proof.
Repair the failed connection or storage operation before retrying the context.
Do not delete a live hold merely to clear the metric.

### EnvoyCatchupBudgetOvercharge

An increase with kind `refund_unknown` or `refund_dropped` means a refund may have left a context overcharged.
Query catch-up container logs for `jsonPayload.msg="budget refund lost"` and `jsonPayload.kind=~"refund_unknown|refund_dropped"`.
The line names `sid`, `ctx`, `charge` and `nonce`, the last sent refund write.
Use those fields to inspect the context's byte-budget record and that write's outcome.
Repair the storage or drain fault and reconcile the refund through the supported context recovery procedure; do not credit an uncertain write twice.
The log-based `EnvoyCatchupBudgetOverchargeLogged` policy covers a refund lost just before exit, before a scrape can count it.

### EnvoyCatchupRetirementRecordFault

A collection pass found a retirement's own record gone from ENVOY_NOTIFICATIONS before its age.
Records leave by age, oldest first, so a store fault removed it.
The pass sees the fault in one of two ways.
Either the bucket's source still holds there a record at or above the retirement's position and an earlier one, or the stream lists no record of the head at all although the head is younger than 72 hours, the source has passed it and neither stream was restored since its write.
A replica counts one retirement's fault once, however many hourly passes meet it.
It keeps that in memory, so another replica, or one that restarted, can count the same fault again: two increases can be one fault.
Query catch-up container logs for `catch-up's collection pass found a retirement's own record gone from ENVOY_NOTIFICATIONS before its age`.
The line names `session`, `context`, and the `origin` and `revision` of the retirement's commit in `envoy_context_records`.
Treat it as stream damage: preserve the stream, sequence and server evidence, inspect hub file-store logs, and use the stream damage procedure of `envoy_catchup_stream_lost_messages`.
The retired context needs no repair: a pass collects its head once the next record of the source that dates it, or the head itself where none does, is more than 72 hours old.
A record that landed late behind a stalled source and was then lost is not counted where the head is already over 72 hours old and no earlier record is held, since no read can tell that from an age-out.

### EnvoyCatchupDeadLetterBadRequest

Catch-up refused a dead letter `bad_request`, since its body did not decode as the contracts' `CatchupDeadLetterRequest`.
The library that sent it gives up on the refusal, so the refused message has no dead letter and its sender gets no notice.
Query catch-up container logs for `catch-up refused a dead letter bad_request`.
The line names `session`, `context` and `reason`, which says what the body lacks or holds.
Find the client library's release in that session's host, and compare its contracts with the request that this release of catch-up decodes: an older library that sends no `mailbox_stream_id` or no `stored_at` is one such mismatch.
Repair or roll back the side that departs from the contracts.
The library logs the sequence and the reason of each refusal it gave up on, which is the record of the lost dead letter.
A rise of `copy_not_found` in the same series pages nobody: catch-up read the request and found no copy that the context was sent and has not passed.

### envoy_catchup_lease_store_refused

One sending-lease event has `event="store_refused"`.
Read the lease log for its connection and the storage refusal.
Check the witness, the pinned connection and the current ENVOY_CONTROL identity.
Restore a passing sending connection; never reuse an expired or unwitnessed one.

### envoy_catchup_iat_offset

The broker counted a `catchup-answer` authentication whose issued-at offset exceeded three seconds, or no counter sample was stored for 600 seconds.
Inspect the broker's request log for the server and distinguish a clock offset from request transit or queue delay.
For absence, inspect the exporter, scrape target, collector, network path and metric export filter.
The rise uses 120 seconds, four 30-second scrapes and at least two evaluations plus one scrape.
An entire broker's missing path alerts even without catch-up's Deployment.
One pod's missing samples while another is stored, and samples too sparse to observe a rise, are not detected.
cipherd's `iat` policy is in cipherd's own project, so its operators, not catch-up's, read its series and logs.

### envoy_catchup_peer_inactive

The largest ENVOY_NOTIFICATIONS peer inactivity exceeded 60 seconds, no replica has completed a successful leader read for more than 60 seconds, or the inactivity gauge has no sample in its 60-second range.
The rule is enabled by catch-up Deployment presence, including at zero replicas.
Read `envoy_catchup_notifications_peer_inactive_seconds` beside `envoy_catchup_notifications_peer_last_read_timestamp_seconds`.
The timestamp changes only on a successful leader read; repeated scrapes of a cached number do not advance it.
The rule takes the newest read timestamp over all replicas, so one replica that still reads prevents a stale-read alert.
Check each peer's process and node, raft connectivity, leader STREAM.INFO reads and catch-up's scrape path.
Restore peer progress or the observation path; a cached scrape must not be mistaken for a fresh leader read.

### envoy_catchup_clock_offset

The largest absolute replica offset, less half that witness's round trip, exceeded 0.5 seconds.
Compare `envoy_catchup_clock_offset_seconds` and `envoy_catchup_witness_round_trip_seconds` for the same replica.
Inspect chronyd, node restarts or blackouts, the witness's leader-read stored time and its send/acknowledgement interval.
Correct the clock or timing fault through node operations; do not infer stored time from a publish acknowledgement.
The measure compares the replica with the hub leader, not with real time, so shared drift is not detected.

### envoy_catchup_context_cap_refusal

One registration was refused `too_many_contexts`.
Inspect the session's slot record and retained contexts, including pending retirement or landing work.
Resolve the context lifecycle fault or retire contexts through their normal operation.
Do not discard context records to make space.

### envoy_catchup_read_miss_persisting

A second read still missed a record, or a stored item could not be framed.
Use the reader label and the log's stream, subject and sequence to locate the block.
For the shared request queue, move its leader or recreate the queue; session libraries ask again, so recreating that queue loses no mail.
The line `catch-up ends a read before a stored item its frame builder refuses` identifies a refused item.
It records `stream`, `subject`, `seq`, `headers` with every header value, and the refusal.
An unsupported kind written by a newer release is not a damaged record.
Deploy a release that frames the item; the read stops before it, returns `unavailable`, and retries without passing it or inventing a gap.
For a damaged record or a persisting storage fault, inspect hub file-store logs and use the stream damage procedure below.

### envoy_catchup_stream_lost_messages

ENVOY_NOTIFICATIONS or ENVOY_MAILBOXES reports nonzero `state.lost`.
Treat either as stream damage and preserve the affected stream, sequence and server evidence.
Use the [INFRA-7052 stream restore procedure](https://dispatch.tail12ec1c.ts.net/issues/INFRA-7052).
The restore gives the stream a new identity; `stream_replaced` gaps then tell recipients.
Do not hide the loss by resetting the gauge or manually advancing positions.

### envoy_catchup_undecided_copy_wait

A merged or inherited read has repeatedly met one undecided GitHub copy for more than 720 seconds on a replica.
The rule takes the largest replica wait and excludes `read="own"`.
The wait's log line names context, project and cause.
Read the current cause: `control_empty` means an aged-out ENVOY_CONTROL pass subject; `identity` means a restore waiting for fan-out's first pass or an authority record above `restored_through`; `stale` means an authority writer stores no fresh pass or a project line is below the revision already applied; `no_line` means fan-out's Dispatch read failed to provide visibility.
Repair that missing input and inspect the next fan-out pass; a wait may change cause without restarting.
The wait ends within 72 hours, when retention removes the copy if no earlier decision or floor movement ends it.
An incident can remain open for up to fifteen minutes after another replica sends the copy.

### EnvoyCatchupTransferLatchWrittenBack

A committing registration of a moved session wrote back the session's activation latch from its `activated` transfer key, since the slot record held no latch or one below the place of the session's newest move in its transition chain.
Its possible causes are a restore of `envoy_context_records` that `envoy_transfers` did not share, a restore of `envoy_transfers` to before an operator's or a fault's delete of the session's transfer key after the collector deleted the session's slot record, and an operator's write or a fault.
So the rule fires at the first write-back even when no follow was lost.
The error log line names the session, the transfer and its place, and `confirmed=false` where the commit's answer was lost.
Confirm which of the two restores ran, and its recovery records; where neither ran, find the operator's write or the fault that took the latch.
With `confirmed=true` the write-back repaired the latch, so later tail reads name the transfer in `session_transfer`.
With `confirmed=false` the batch drew no answer and may not be stored: read the session's slot record at its stream's leader.
Until it holds a latch at or above the transfer's place, tail reads do not name this transfer in `session_transfer`, and the session's next registration writes the latch back again and counts again.

### EnvoyCatchupTransferKeyMissing

The rule fires while `envoy_catchup_transfer_key_missing_held` is above 0 on any replica, or on any increase of `envoy_catchup_transfer_key_latch_place_total` on any replica over 5 minutes, and resolves when neither holds.
A registration of a moved session whose key in `envoy_transfers` is missing, names another transfer than the session's newest move from `legacy` to `native` or another session, is `open` and would activate at another place than that move's place in the chain, or is `activated` at another place than that move's place, records a sighting in its replica's memory and counts nothing; an `open` key that would not activate, under a latch at or above the chain's place or naming another source stream than `ENVOY_NOTIFICATIONS`' identity now, is no mismatch.
A confirming read 25 seconds later, of the chain as it then stands and of the key and the slot record's latch each at its stream's leader, counts the sighting in `envoy_catchup_transfer_key_missing_total` only where the same mismatch still stands for the same newest move, and writes the error log line.
That line names the session, the newest move's `transfer_id` and `place`, what the key holds (`key_held`, `key_transfer_id`, `key_session`, `key_state`, `key_place`) and the latch as the read found it (`latch_held`, `latch_transfer_id`, `latch_place`).
A count of a refused case, one that a registration answers `transfer_pending`, holds the session's share of the gauge until a confirming read clears it.
A count of the holding-latch case, an `activated` key naming the newest move's transfer at another place than the chain's under a latch at or above the chain's place, holds no share, leaves the registrations ordinary and raises `envoy_catchup_transfer_key_latch_place_total`.
Normal running raises none of them: the move tool writes a moved session's transfer key `prepared` before it appends the transition and never deletes it, and a newer move replaces the key before its own transition.
So a count means a restore of `envoy_transfers` or of the transition chain, an operator's write to the key, or a fault.

First re-read the session's transfer key and the latch in its slot record, each at its stream's leader, through catch-up's guard reads.
Check the alerts on `envoy_unreadable_subject_total`, on `envoy_catchup_read_misses_total` with outcome `persisting`, and the hub's alert when a server disables JetStream or logs a critical storage write error, and confirm from the error log line that its transfer id is still the session's newest move.
If a re-read fails, one that finds the key listed but unreadable included, repair nothing yet and run these steps again 25 seconds later.
If the re-read shows no mismatch, or the logged transfer id is no longer the newest move, repair nothing.
While one of those alerts fires, repair nothing yet and run these steps again once it resolves.
Then act by what the key holds, and first by the session it names.

For a key whose `key_session` is another session than the line's `session`, whatever its state, its transfer id, its place and the latch, treat the key as missing: it is a refused case, since every registration of the line's session is answered `transfer_pending`, so neither case of an `activated` or `open` key below applies.
Record what the key holds, find the operator's write or the fault that caused it, and run the move tool's recovery for the line's session, found through the transfer id in the line, never for the session that the key names.

For an `activated` key of the line's session, naming the newest move's transfer, at another place than the chain's, under a latch at or above the chain's place, record the session and what its key holds, find the operator's write or the fault that caused it, and move nothing back: the registrations stay ordinary, and the wrong place acts only at a later write-back, which the place check refuses and which then falls into a refused case, whose gauge holds the page.
Under a holding latch the alert pages once at each replica's count: a replica that restarted, or one that the session's registrations newly reach, counts it again, and the alert fires again unless it is already firing; each page resolves within the rule's 5-minute range.

For an `activated` key whose latch is absent or below the chain's place, at another place than the chain's, an `open` key at another place, a missing key or a key with another transfer id, run the move tool's recovery, which moves the session back, found through the transfer id that its transition's reason names; for an `open` key the activation deadline moves the session back in any case.
The move back sets the session's `envoy_interests` row itself, so the runbook corrects no row of its own.
For a refused case the page stays open until the mismatch is repaired, and closes at the confirming read after the repair, which the session's next registration or the replica's read of a held sighting every 10 minutes makes.
A restart of the replicas that hold the sighting also closes the page; a mismatch that still stands pages again at the session's next registration and the confirming read after it, so re-read the key before you take a closed page as the repair.

### hub-file-store-errors

The hub log contains `loadBlock error` or `indexCacheBuf corrupt`.
Treat the affected stream as damaged even if catch-up's counters are quiet.
Preserve server, stream, block and sequence evidence and use the [INFRA-7052 stream restore procedure](https://dispatch.tail12ec1c.ts.net/issues/INFRA-7052).
The restore's new stream identity produces `stream_replaced` gaps for recipients; a successful second read does not prove the store undamaged.

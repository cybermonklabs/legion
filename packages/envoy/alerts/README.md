# Alert rules

`delivery.rules.yaml` holds the rule expression of each alert on the listener's registration and consumer series, on the delivery probe's series and on fan-out's series of the marks.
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
| `envoy_marks_copy_unhandled_hour` | `max(envoy_marks_mail_waits_seconds) > ${seconds}` | `0s` | `seconds`: 3600 | The owner of a suspended agent reads fan-out's answer within seconds and starts the agent, which handles its mail within minutes; an hour is an agent that does not start or an owner that does not run |
| `envoy_marks_owner_incomplete` | `max by (owner) (envoy_marks_owner_incomplete) > ${incomplete}` | `10m` | `incomplete`: 0 | After a loss of the store of marks an owner writes its marks again in its first pass, within a minute; until it has, each of its sessions keeps its roles |

The table gives each expression for reading; the rules file holds its exact text.

Fan-out serves each `envoy_marks_` series at 0 where no mark stands or no mail waits.
It serves `envoy_marks_owner_incomplete` only while it can read the store of marks, so a process that cannot read it does not keep the alert up.
No stack runs fan-out yet, so these series are absent everywhere, and no rule fires for that.
No rule fires on a mark's age alone, since a long suspend is normal.

## What to do when a marks rule fires

An owner is a runtime that suspends agents, such as a Legion daemon.
Its mark on a session says that the session's agent is suspended.
`envoy-infra fanout marks end --help` and `envoy-infra fanout marks complete --help` say all that the two commands below do.

### envoy_marks_copy_unhandled_hour

Mail has waited for a suspended agent for an hour.
Its owner is down, or it runs and does not start the agent.
Mail is kept for 72 hours after it was sent, and is lost then.

1. Find the agent, with a user of the hub that may read the bucket.
   Each line is a suspended agent with waiting mail, and names the owner and the session as `mail.<owner>.<session>`.
   The one with the oldest `since` made the alert fire.
   The command goes on until you stop it.

   ```sh
   nats kv watch envoy_fanout 'mail.>' | grep '"state":"waits"'
   ```

2. If the owner is down, bring it back.
   It finds the waiting mail when it starts, and starts the agent.

3. If the owner runs, look in its log for the session: it tries to start the agent and fails, or no machine has room.

4. If the owner is gone for good, end the mark, and then say that the owner is gone.
   The second command is for all sessions of the owner: step 3 of [the next alert](#envoy_marks_owner_incomplete) says what it does.
   The end alone is not always enough, since an answer to an earlier mark of the session stays.
   This starts no agent: the mail then waits until somebody opens the session, and another session can take its roles.

   ```sh
   envoy-infra fanout marks end --servers <urls> --token-file <path> <owner> <session>
   envoy-infra fanout marks complete --owner-is-gone --servers <urls> --token-file <path> <owner>
   ```

### envoy_marks_owner_incomplete

The owner in the `owner` label has not put its marks right in the present store of marks for 10 minutes.
That happens after a loss of the store.
Until the owner has done it, nobody knows which of its sessions are suspended, so each of them keeps its roles, a crashed one too.
The alert does not say how many roles that is.

1. Bring the owner back, and do nothing else.
   It needs one pass, and the alert ends with it.

2. If the owner runs, look in its log: a write to the store fails, or one of its own records cannot be read.

3. Only if the owner never comes back, close the wait for it:

   ```sh
   envoy-infra fanout marks complete --owner-is-gone --servers <urls> --token-file <path> <owner>
   ```

   From then on, a session of this owner without a mark counts as not suspended.
   So a suspended agent whose mark was lost can lose its role to another session, and nothing tells any more of mail that waits for it.
   The command prints each mark that still stands.
   `envoy-infra fanout marks end` ends those.

## The probe's rules

### envoy_probe_delivery_overdue

The alert's `path` says what had no receipt: `direct`, a message to the probe's session, or `role`, a message to its role.
The probe counts only a message the listener accepted, so a listener that is down or refuses the probe's sends fires `envoy_probe_stopped` and never this rule.
It can fire while other sessions get their messages: the probe takes its messages over one hub connection of its own, so a fault of that connection fires it on both paths.
`role` alone fires where the listener lost the probe's role claim: a role message then finds no holder until the probe's next heartbeat, at most 90 seconds later, claims the role again.
A receipt that came late counts as one that never came, and the alert closes 2 minutes after the last such message.
Look first at the probe's standard output: an `overdue` line names the message, and a later `receipt` line of the same `id` shows a delay and not a loss.
Then look at the probe's log on standard error for `the listener lost the role claim`, for a registration that was refused or not answered, and for its hub connection.
If the probe's log shows none of these, look at the listener's log at the message's `sent_at`.

### envoy_probe_stopped

The alert's `path` is the one whose last accepted send is more than 2 minutes old; an alert with no `path` means that no scrape of the last 10 minutes holds the series.
The rule also fires while the probe is deployed for the first time, and closes once the listener has accepted a send on each path.
Only an accepted send moves the series, so a listener that is down or refuses the probe's sends fires it although the probe runs.
A probe that cannot start fires it: the process exits 1 where a session's first trade at the broker fails, or where it cannot connect to the hub.
A scrape that fails for 2 minutes fires it although the probe sends.
Look first at whether the probe's pod runs; the last line of an ended probe on standard error names why it ended.
If the pod runs, each `send` line on its standard output has the send's `result`, with the listener's answer or the failure in `detail`.
If those sends are `accepted`, look at the scrape.

## The rule tests

`delivery.rules.test.yaml` names `delivery.rules.rendered.yaml` in its `rule_files` and runs under `promtool test rules`, from this directory.
Its `evaluation_interval` is 30 s, and it gives the probe's input samples every 10 s and those of the listener and of fan-out every 60 s, in groups of their own; each input series carries the scrape's target labels, `pod` and `instance`.
For each rule it gives an input past the production threshold, whose alert fires, and an input at the threshold, whose alert list is empty.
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
They read the rule tests, the promtool row of `.github/ci-tools.yaml`, and the series that the listener, the probe and fan-out's marks serve (`cmd/listener/testdata/served-series.txt`, `cmd/envoy-probe/testdata/served-series.txt` and `internal/fanout/marks/testdata/served-series.txt`, which `TestTheListenerServesEverySeriesOfItsList` and `TestTheProbeServesEverySeriesOfItsList` write under `-update` and `TestTheMarksServeEverySeriesOfTheirList` reads) by their paths in the tree:

- `TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter`: each sample name an expression selects is served by the listener, the probe or fan-out's marks, and the test names each one it misses; a histogram's `# TYPE` family contributes only its `_bucket`, `_sum` and `_count` sample names, never the bare family name.
  Each number an expression compares with is a parameter, found by a second render that gives each parameter a marker value, and the production render compares with that parameter's production value.

- `TestEveryRuleAggregatesAwayTargetLabels`: no result of an expression keeps `pod` or `instance`.
  It reads only the forms the rules write (`sum`, `min`, `max`, `avg`, `count` or `group` by labels that name neither, `absent` and `absent_over_time` of a selector, `time()` and numbers, an operation of a vector with a scalar, and `or`), and refuses any other form as one it cannot show to drop them.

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

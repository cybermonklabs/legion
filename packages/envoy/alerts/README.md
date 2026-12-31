# Alert rules

`delivery.rules.yaml` holds the rule expression of each alert on the listener's registration and consumer series, on the delivery probe's series and on the read service's.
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
| `envoy_catchup_away` | `time() - max(max_over_time(envoy_catchup_own_record_timestamp_seconds[10m]) or 0 * (kube_deployment_spec_replicas{deployment=~".+-catchup"} > ${replicas})) > ${seconds}` | `0s` | `seconds`: 90; `replicas`: 0 | A record that is older than 90 seconds counts as a break (`presence.ServiceRecord`), and each replica writes one every 15 seconds; with a scrape every 30 seconds it looks at most about 60 seconds old in good times, that is 15 until the next write, 30 until the scrape that shows it, and the rest for a slow write and the next evaluation; after a restart of the NATS server that all replicas are on it looks at most about 90 seconds old, since a replica attends for 41 seconds before it writes again; the 10-minute range keeps the samples from before a failed scrape, and without any sample in it, a Deployment that is meant to run counts as one whose last record is from the epoch, so the rule fires for as long as the service is away; a Deployment that asks for no replica, or none at all, is no fault |
| `envoy_catchup_lists_uncompared` | `max(envoy_catchup_lists_uncompared) > ${sessions}` | `10m` | `sessions`: 0 | The service tries such a list again every 5 seconds, so a store that was away for a moment does not show for 10 minutes, and what is left then is a value that this build cannot read; only the replica that holds the duty counts, so the 10 minutes can begin anew where another one takes it over |
| `envoy_catchup_replaced_unread` | `sum(increase(envoy_catchup_cases_total{case="replaced_unread"}[5m])) > ${cases}` | `10m` | `cases`: 5 | A session whose mail is unknown asks again after at most 38 seconds, so a fault that lasts is counted at least 7 times in 5 minutes; single reads that fail stay below that, and a store that was away for 4 minutes shows for less than 10 |
| `envoy_catchup_mail_waits` | `max(envoy_catchup_oldest_owed_seconds) > ${seconds}` | `0s` | `seconds`: 900 | A host hears of new mail in its next heartbeat and gets it within seconds; the service counts a copy only from its second look on, at least 60 seconds after the first, so a session that comes back to old mail and gets it does not show, and the rule needs no time of its own; a copy that a host has does not count, nor one that waits behind 16 which the host has not confirmed |
| `envoy_catchup_heartbeats_refused` | `(sum(increase(envoy_catchup_heartbeats_total{outcome=~"unavailable\|no_place\|not_sent\|bad_request\|no_request_id"}[5m])) + sum(increase(envoy_catchup_heartbeats_dropped_total[5m])) + sum(increase(envoy_catchup_answers_refused_total[5m]))) / (sum(increase(envoy_catchup_heartbeats_total[5m])) + sum(increase(envoy_catchup_heartbeats_dropped_total[5m])) > ${heartbeats}) > ${ratio}` | `0s` | `ratio`: 0.05; `heartbeats`: 19 | A session that hears nothing or `unavailable` asks again within seconds, so single refusals cost nothing, and above 5 percent the store is slow or full, the limit of writes at one time is too small, or a library sends what the service does not understand, and each of its sessions then looks gone; a library reaches the sessions one by one, so a higher ratio would hide the first of them; a ratio of fewer than 20 heartbeats would fire for one that failed |
| `envoy_catchup_lists_failed` | `(young_or_increase(envoy_catchup_calls_total{call="list",outcome=~"unavailable\|not_sent\|no_request_id"}[5m]) + young_or_increase(envoy_catchup_calls_dropped_total[5m]) + sum(increase(envoy_catchup_answers_refused_total[5m]))) / (young_or_increase(envoy_catchup_calls_total{call="list"}[5m]) + young_or_increase(envoy_catchup_calls_dropped_total[5m]) > ${calls}) > ${ratio}` | `0s` | `ratio`: 0.05; `calls`: 19 | A session that hears `unavailable` or nothing asks again within seconds, so single failures cost nothing; above 5 percent a store is slow or refuses, the service has no place for the calls, or the server refuses its answers; a ratio of fewer than 20 calls would fire for one that failed |
| `envoy_catchup_mail_failed` | The expression of `envoy_catchup_lists_failed` with `call="mail"` and `outcome=~"unavailable\|no_known_end\|not_sent\|no_request_id"` | `0s` | `ratio`: 0.05; `calls`: 19 | A session that hears `unavailable` or nothing asks again after at most 38 seconds, so single failures cost nothing; above 5 percent a store is slow or refuses, the service does not know when its answering login ends, it has no place for the calls, or the server refuses its answers; a page that says when to ask again is no failure; a ratio of fewer than 20 calls would fire for one that failed |
| `envoy_catchup_receipts_failed`, `envoy_catchup_refusals_failed` | The same with `call="receipt"` and `call="refuse"`, and `outcome=~"unavailable\|too_high\|gaps_full\|not_sent\|no_request_id"` | `0s` | `ratio`: 0.05; `calls`: 19 | As for `mail`; `too_high` is an `unavailable` for a copy that fan-out's row does not name yet, and above 5 percent the rows are behind the mailboxes |
| `envoy_catchup_list_foreign`, `envoy_catchup_list_passed_over`, `envoy_catchup_list_number_too_high`, `envoy_catchup_number_went_back`, `envoy_catchup_move_unknown`, `envoy_catchup_handover_old`, `envoy_catchup_value_too_large`, `envoy_catchup_copy_beside_chain`, `envoy_catchup_copy_damaged`, `envoy_catchup_copy_too_young` | `young_or_increase(envoy_catchup_cases_total{case="…"}[10m]) > ${cases}`, with the rule's name after `envoy_catchup_` as the `case` | `0s` | `cases`: 0 | Each of them is a fault that one case shows |
| `envoy_catchup_place_wrong` | The same with `case="place_wrong"` | `1m` | `cases`: 0 | Nothing repairs such a record by itself, and the service counts it at each receipt; a session with little mail sends the next one hours later, so one count shows for 10 minutes |
| `envoy_catchup_build_refused`, `envoy_catchup_store_settings` | `sum(increase(envoy_catchup_cases_total{case="…"}[90s])) > ${cases}`, with the rule's name after `envoy_catchup_` as the `case` | `1m` | `cases`: 0 | One refusal can come from a reconnect or from the topology step at work; a session that is refused asks again after at most 38 seconds, so a fault that lasts is counted anew in at least every second scrape, and a single count shows for 30 seconds only |
| `envoy_catchup_newest_not_there` | `sum(increase(envoy_catchup_cases_total{case="newest_not_there"}[90s])) > ${cases}` | `1m` | `cases`: 0 | The service can have read a mailbox that was behind the row for a moment; a session whose page waits asks again after at most 38 seconds, so a fault that lasts is counted anew in at least every second scrape, and a single count shows for 30 seconds only |
| `envoy_catchup_server_not_asked` | The same with `case="server_not_asked"` | `2m` | `cases`: 0 | A server that starts again is back within 2 minutes, and after 10 minutes the copy counts as lost |

In the table, `young_or_increase(c[5m])` stands for `sum(last_over_time(c[5m]) unless c offset 5m or increase(c[5m]))`.
A series that did not exist 5 minutes ago counts from 0 there, since `increase()` sees nothing of what its first sample holds: a replica can count a case, or refuse a whole wave of sign-ins, before its first scrape.
One case stays unseen: a container that starts again in the same pod keeps its series, so if the first scrape after that shows the same number as the last one before it, `increase()` sees no change.
The table gives each expression for reading; the rules file holds its exact text.

## The probe's rules

The cluster deployment's alert policies link to these headings.

### envoy_probe_delivery_overdue

The alert's `path` says what had no receipt: `direct`, a message to the probe's session, or `role`, a message to its role.
The probe counts only a message the listener accepted, so a listener that is down or refuses the probe's sends fires `envoy_probe_stopped`.
A listener that goes down with an accepted message undelivered can fire both rules.
It can fire while other sessions get their messages: the probe takes its messages over one hub connection of its own, so a fault of that connection fires it on both paths.
`role` alone fires where the listener lost the probe's role claim: a role message then finds no holder until a heartbeat of the probe reads that the claim is lost and claims the role again.
A heartbeat comes every 90 seconds, and one whose read the listener does not answer leaves the claim to the next.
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
If the pod runs, each `send` line on its standard output has the send's `result`, and one that was not accepted has the listener's answer or the failure in `detail`.
If those sends are `accepted`, look at the scrape.

## The read service's rules

Each of these rules has the owner `catchup`.

### envoy_catchup_away

The rule also fires while the first replica of a first deploy starts, until that replica has written the record, about 41 seconds after its start.
After a planned stop of all replicas it fires for up to 10 minutes, for as long as the old times of the record are in its range.
The Deployment's series comes from kube-state-metrics, and its name ends in `-catchup`.
While the alert fires, a missing or old presence of a session of the native path is unknown, and the sessions keep asking.
It can fire although the service is up, where a NATS server hangs with all replicas on it: they need up to 15 seconds to find that, and attend for 41 seconds on another server before they write again.
A slow store fires it too: while heartbeats find no place, no replica writes the record.
After 90 seconds of that the record counts anew, so every absence stays unknown until 300 seconds after the store has recovered.
With `ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS=on` it also fires while the service is up and no session's heartbeat arrives.
With that setting and one agent beside the probe, the record can look up to 88 seconds old while nothing is wrong, so a slow write of the agent's presence can be enough to fire it.
Look at `/readyz` of each replica, and in its log for `catch-up does not write its own record`, which names the reason (`cmd/catchup/README.md`).

### envoy_catchup_lists_uncompared

After a new log, or a new store of the records, one replica compares the list of each session with the log.
A session whose list it could not compare hears `unavailable` for each call that rests on this comparison, or on the value that cannot be read, and it asks again.
The series counts these sessions.
Look in the log of the replica that has `envoy_catchup_duty_held{duty="lists"}` at 1 for `catch-up could not compare the lists of some sessions and tries again`, which names their number and the first error.
Up to 100 of them stand by name in the field `open` of the key `duty.lists` in `envoy_session_records`: those without a copy of their list as soon as `uncopied_for` there names the present stores, and all of them once `done_for` does.
All other sessions then count as compared.
With more than 100 a store is at fault and not a value: the key names nobody, no session counts as compared, and new sessions are refused too.
Put the value right, or roll the service forward where a newer build wrote it.
The next try, 5 seconds later, then takes the session off the count.

### envoy_catchup_replaced_unread

A session that replaced others hears in each heartbeat which of them still have mail for it.
If one of them cannot be read, the answer calls the whole mail part unknown, and it does so until that one can be read again.
The presence of the session stands, and its `list` calls are answered.
Look in the log for `catch-up has found what an operator has to know` with the `case` `replaced_unread`: it names the newer session, one a minute for each replica, and in `left_out` how many findings had no line since the last one.
The sessions that it replaced stand in the field `unfinished` of its key `session.<session>` in `envoy_session_records`.
One of their keys `list.<session>` or `session.<session>` there, or their row in `envoy_fanout`, holds a value that this build cannot read.
Put the value right, or roll the service forward where a newer build wrote it.
If every value can be read, the store is slow, or the session replaced more others than the service can read in 4 seconds.
A replaced session that has no key `list.<session>` and stands in the field `open` of `duty.lists` counts as unread too: see [`envoy_catchup_lists_uncompared`](#envoy_catchup_lists_uncompared).

### envoy_catchup_mail_waits

A session is owed a copy that no program of it has, although one of its programs could take it, and the session still sends heartbeats.
Look in the log of each replica for `a session's mail waits although its host could take it`: it names the `session`, the `mailbox` in which the copy lies (its own, or that of a session that it replaced), the copy's number `seq`, and in `stored_at` when the log stored the message.
Each session has such a line at most every 10 minutes for each replica.
Then look at whether the session asks for its mail, in `envoy_catchup_calls_total{call="mail"}` by `outcome`.
`page_waits_for_old` means that it asks, and that the service holds the copy back: a right for it cannot be read, as where the Slack channels of a private project are not known, or the copy has more than 100,000 newer ones behind it, for which no reader is built yet.
`unavailable` has [an alert of its own](#envoy_catchup_mail_failed).
Where no call comes at all, the fault is the session's library or its host: look in the log of that host.
The mail stands in `ENVOY_MAILBOXES` for 72 hours.
While a replica writes `catch-up could not see for how long a session's mail has waited`, its series keeps the value of the last look that could read all.

### envoy_catchup_heartbeats_refused

Look at `envoy_catchup_heartbeats_total` by `outcome`.
`no_place` with a high `envoy_catchup_write_seconds` is a slow store, `unavailable` one that refuses or does not confirm.
Many `bad_request` at once mean that a library is newer than the service: it sends a `protocol` number that the service does not know, and its sessions look gone while they work.
Roll the service forward.
`no_request_id` is a heartbeat with no valid `request_id`, which gets no answer; for both, the log names the session and the reason (`catch-up refuses a heartbeat`).
With `envoy_catchup_answers_refused_total` above 0, the answering login lacks its right to publish answers, and the log says so once: the presences are stored, and no session hears of it.

### envoy_catchup_lists_failed

A session says by the call `list` what it follows, at its start and with each change.
While the alert fires, sessions cannot sign in or change what they follow; the lists that are stored go on to count.
Look at `envoy_catchup_calls_total` by `outcome`.
`unavailable` is a store that is slow or refuses, a move that is not finished, or one of the cases below, which then has an alert of its own.
`envoy_catchup_calls_dropped_total` rises where a replica does not take the calls as fast as they come.
`not_sent` is an answer for which there was no connection, and `no_request_id` a call with no valid `request_id`, which gets no answer.
With `envoy_catchup_answers_refused_total` above 0, [the heartbeats' alert](#envoy_catchup_heartbeats_refused) fires too, and says what to do.
`bad_request` and `list_too_large` do not count here: the session is told, and asking again would not help it.

### envoy_catchup_mail_failed

A session asks by the call `mail` for the mail that it lacks.
While the alert fires, sessions get their mail late; it stands in `ENVOY_MAILBOXES` for 72 hours.
Look at `envoy_catchup_calls_total{call="mail"}` by `outcome`; `unavailable`, `not_sent` and `no_request_id` mean what they mean [for the lists](#envoy_catchup_lists_failed).
`no_known_end` is a call that came while the service did not know when its answering login ends, and it sends no mail then: look at whether the hub lets `catchup-answer` ask `$SYS.REQ.USER.INFO`.
`page_waits_for_row` and `page_waits_for_old` do not count here: such a page says when to ask again.
`envoy_catchup_calls_dropped_total` and `envoy_catchup_answers_refused_total` do not say which call it was, so where they rise the alerts of all four calls can fire together.

### envoy_catchup_receipts_failed

A session says by the call `receipt` up to where it has handled its mail.
While the alert fires, handled mail can come twice, and none is passed over.
Look at `envoy_catchup_calls_total{call="receipt"}` by `outcome`; what [the mail's alert](#envoy_catchup_mail_failed) says of the other outcomes holds here too.
`too_high` is a receipt for a copy that fan-out's row does not name yet, and the row comes up to a second after the copy.
With many of these and little else, look at how far fan-out is behind.
`gaps_full` is a record that holds 32 losses which the session has not confirmed yet, so it has no room for one more.

### envoy_catchup_refusals_failed

A session turns down by the call `refuse` a copy that its host can never take.
While the alert fires, such a copy comes again and holds up the session's place.
The outcomes mean what they mean [for the receipts](#envoy_catchup_receipts_failed).
`not_here` does not count: the copy has ended, or it is not this session's.

### envoy_catchup_list_foreign

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
Somebody else wrote the entry, or the store of the records came back older than the log.
The service takes the entry over, or writes its own list again where the entry is an older one, and notes for the session that mail may be missing.
Look at who may publish `notifications.envoy.list.>`: only `catchup-store` should.

### envoy_catchup_list_passed_over

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
Its mail goes by the list before, until fan-out has read the new one.
The service writes the list again, at most once an hour for one session, and notes that mail may be missing.
If the alert comes again after an hour, look at fan-out: it passes over lists.

### envoy_catchup_list_number_too_high

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
The service passes over that number and notes at a sign-in that mail may be missing, so the session goes on.
Look at the program of that session and at the list number that its host has saved.

### envoy_catchup_number_went_back

A store that has lost messages without a new identity shows this: a server came back with older files, or somebody restored the stream by hand.
Look at the streams `ENVOY_NOTIFICATIONS`, `ENVOY_MAILBOXES` and `KV_envoy_session_records`, and at what was done to the hub just before.

### envoy_catchup_build_refused

The service asks for the build of the NATS server before it takes a list or answers for mail, and `natsversion` names the builds that it takes.
While the alert fires, every `list` is answered `unavailable` and every heartbeat calls the mail unknown.
Presences are written, and the lists are renewed.
The replica answers `/readyz` with 503, so a rollout stops.
Roll the hub forward to a build that `natsversion` takes, or the service back.
The service counts at each request, so the alert is silent while no session asks.

### envoy_catchup_store_settings

`topology/session_records.go` holds the declared settings of `envoy_session_records`.
Every `list` is answered `unavailable` and every heartbeat calls the mail unknown, as on a refused build, and here the lists are not renewed either.
A list ends 72 hours after its last write, so put the settings right before that.

### envoy_catchup_move_unknown

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
Its record of the move between the old mail path and this one says `unknown`, or it is gone although the session's list or its sign-in names a move.
That session hears `unavailable` until somebody writes the record.

### envoy_catchup_handover_old

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
It is the replaced session, and its handover was last written more than 48 hours ago although the session that it leads to is there.
The service counts it where it cannot write the handover once more, so one count is enough to act on: less than a day is left.
It does not count each failure after that one, since a write that was cut off makes the handover look young.
A session that comes back after more than 48 hours raises nothing, since its handover is written in the next run.
Look at why the renewals did not come: at `envoy_catchup_duty_last_run_timestamp_seconds{duty="renewal"}`, which moves every 5 minutes, and at the lines `catch-up could not renew some lists`.
A handover ends 72 hours after its last write, and after that nobody reads the mail of the replaced session.

### envoy_catchup_value_too_large

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
A value of `envoy_session_records` has at most 393,216 bytes with its headers.
The write was not made, and the session hears `unavailable`.

### envoy_catchup_copy_beside_chain

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
Each copy of a session's mail names the one before it, and here a later copy passes one by.
The session is told that mail may be missing, and goes on.
Look at fan-out, which writes the copies, at the time at which this one was stored.

### envoy_catchup_copy_damaged

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
No server of `ENVOY_MAILBOXES` has given a readable copy, or one of them could not be asked for 10 minutes.
The session is told that mail may be missing, and goes on.
Look at the servers that hold the stream, at their disks, and at whether each replica is current.

### envoy_catchup_copy_too_young

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
A copy ends 72 hours after it was stored, and this one lies below the first number of `ENVOY_MAILBOXES` although it is younger than 71 hours, or although nothing shows its age.
The session's mail waits: until that age where the time is known, else for 10 minutes.
Then the session is told that mail may be missing.
Look at who removed messages from the stream, and at its settings.
On a hub that stored no mail for more than an hour, a copy that ended by its age can show this too.

### envoy_catchup_place_wrong

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
The place in its record lies above every copy of its mail, so the service would take new mail for handled.
Nothing sets a place back by itself.
Look at whether `envoy_fanout` or `ENVOY_MAILBOXES` came back older than `envoy_session_records`.
The service counts at each receipt, so the alert is silent while the session sends none.

### envoy_catchup_newest_not_there

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
Fan-out's row names a newest copy, and at that number the mailboxes hold none of this session.
The session gets all that still stands, and then its mail waits until its next copy comes.
After a recovery of the mailboxes this is right for a session of which 256 copies or more were lost.
Else one of `envoy_fanout` and `ENVOY_MAILBOXES` came back older than the other.

### envoy_catchup_server_not_asked

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
The leader has no readable copy, and another server that can have one gives no answer.
Look at the servers that hold `ENVOY_MAILBOXES`, and bring back the one that is away.
10 minutes after the first question the copy counts as lost, the session is told, and [its own alert](#envoy_catchup_copy_damaged) fires.

## The rule tests

`delivery.rules.test.yaml` names `delivery.rules.rendered.yaml` in its `rule_files` and runs under `promtool test rules`, from this directory.
Its `evaluation_interval` is 30 s, and it gives the probe's input samples every 10 s, the read service's every 30 s and the listener's every 60 s, in groups of their own; each input series carries the scrape's target labels, `pod` and `instance`.
For each rule it gives an input past the production threshold, whose alert fires, and an input at the threshold, whose alert list is empty.
A group shows where its input stands with a `promql_expr_test` of the expression the rule compares with its threshold, at the evaluation its `alert_rule_test` names: refusals of one cause at 110 and at 100, a session without its consumer at 1 and at 0, a list that could not be compared at 1 for 10 minutes and three of them that go back to 0 after nine and a half, `lost` and `repair` restarts that sum to 6 and to 5 beside far more `redeliver` restarts, overdue messages at 2 and at 0, and a last send 150 s and 120 s old.
Each alert that fires is listed at the evaluation it fires at, and an empty alert list at each evaluation before it.
For the probe it gives a message with no receipt 60 s after its send, on one path and on both, with the stop just after a receipt, which fires 104 s after the stop; receipts that come 62 s after each send, which fire, since the overdue counter keeps each such message while the overdue gauge reads 0 at every scrape; a probe that stops sending while it runs, with the stop just after a send, which fires 150 s after the stop; a probe whose series go stale, which fires in the same 150 s; a probe whose series end with no staleness marker, which the last-send clause fires for until the 10-minute range holds no sample of its paths, and only the absent clause after that, so a rule without the absent clause fails that case alone; and receipts that come 58 s after each send, which fire nothing.
That last group also serves `other` at 0 beside the two healthy paths, and requires no stopped-probe alert.
For each kind of the read service's calls it also gives answers that are no failure, and a start at which each new replica has refused calls before its first scrape and none after it, which fires at the second scrape.
For each case that fires at once it gives the first case of a running replica, which ends the alert after 10 minutes, and one that a new replica has counted before its first scrape, beside another case that is counted all the time.
For `place_wrong` it gives the same two, which fire a minute later, and receipts that come before their rows, which stay silent.
For each of the others that have to last it gives a single count, which stays silent, one session that is counted once a minute, and a new replica that counts from before its first scrape.

## promtool

The rule tests run under promtool from the Prometheus release `v3.16.0`: the archive `prometheus-3.16.0.linux-amd64.tar.gz` from `https://github.com/prometheus/prometheus/releases/download/v3.16.0/`, whose SHA-256 is `68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34` (the release's `sha256sums.txt`).
The pin lives in two places that move together: the `promtool` row of `.github/ci-tools.yaml`, from which Bazel fetches the promtool CI runs (`MODULE.bazel`'s `promtool_linux_amd64`), and `test-rules.sh`.
The rules test refuses a promtool that answers another version than `test-rules.sh`'s `PROMTOOL_VERSION=`, so a row at another version fails it in CI.
The expression test parses with the PromQL parser of the same release (below), and `TestThePromQLParserIsTheReleaseOfThePromtoolRow` holds the parser's module version at `v0.<minor+300>.<patch>` of the row's version, `v0.316.0` for `v3.16.0`.

## The check module

`check/` is a Go module of its own, `github.com/sjawhar/envoy/alerts/check`, with its own `go.mod` and `go.sum`.
Its tests read the rules file and render it afresh with `alertrules`, so they hold the source and not only the committed render, and parse each rendered expression with `github.com/prometheus/prometheus/promql/parser` at `v0.316.0`.
They read the rule tests, the promtool row of `.github/ci-tools.yaml`, and the series that the listener, the probe and the read service serve, with the read service's outcomes (`testdata/served-series.txt` of `cmd/listener`, `cmd/envoy-probe` and `cmd/catchup`, which `TestTheListenerServesEverySeriesOfItsList`, `TestTheProbeServesEverySeriesOfItsList` and `TestTheProgramServesItsHealthAndEverySeriesOfItsListAndStops` write under `-update`) by their paths in the tree:

- `TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter`: each sample name an expression selects is served by the listener, the probe or the read service, or is `kube_deployment_spec_replicas`, and the test names each one it misses; a histogram's `# TYPE` family contributes only its `_bucket`, `_sum` and `_count` sample names, never the bare family name.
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

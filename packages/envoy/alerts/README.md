# Alert rules

`delivery.rules.yaml` holds the rule expression of each alert on the listener's registration and consumer series, on the delivery probe's series, on the read service's, on the role service's, and on fan-out's.
`docs/architecture.md` ("Delivery and traffic series", "Registration refusals") describes the listener's and probe's series; `cmd/catchup/README.md` describes the read service's, `cmd/role-service/README.md` the role service's, and `cmd/fanout/README.md` fan-out's.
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
| `envoy_registration_refused` | `sum by (cause) (increase(envoy_registrations_refused_total{cause!="path_elsewhere"}[10m])) > ${count}` | `0s` | `count`: 100 | About twice the 55 refusals in 10 minutes (0.091 a second) of the one refusal cause measured on the in-cluster listener before this counter, until a 7-day reading of the counter by cause revises it. The rule leaves out `path_elsewhere`, which is the right answer to a session that moves or has moved; `envoy_session_move_program_left_behind` watches those |
| `envoy_session_without_consumer` | `sum(envoy_sessions_without_consumer) > ${sessions}` | `10m` | `sessions`: 0 | A session's next registration, about 103 s away by the same measurement, makes its consumer, so one still missing after 10 minutes is a fault |
| `envoy_session_consumer_restart` | `sum(increase(envoy_session_consumer_restarts_total{reason=~"lost\|repair"}[10m])) > ${count}` | `0s` | `count`: 5 | The rule fires when the 10-minute increase that `increase()` estimates, with its extrapolation, is above 5; 5 is more than twice the busiest window of a 7-day reading of the production listeners' own log lines for these two events in Cloud Logging, from 2026-12-03T15:00Z to 2026-12-10T15:00Z, which held 25 in all (5 `lost`, 20 `repair`), never more than 2 in one 10-minute window, and none in 986 of the 1,008 windows; that maximum describes those seven days only; `lost` counts a consumer found after the relay, or a registration this listener served, had found none, and `repair` one that the listener's repair made; the `lost` line marks only the relay finding none, so the reading is a proxy of the counter's rate, not a bound on it; the counter of an earlier build, which counted `lost` only where a registration made the consumer, read from 2026-12-25T03:57Z to 2026-12-27T14:34Z, peaked at 47 and at 4, each during a fault of the consumer calls, and at 1 in every other minute; the rule leaves `other` out, which rose by 447 in one window of the larger fault and also takes each consumer that something else than this listener replaced; a 7-day reading of this build's counter revises the value; the rule leaves `redeliver` out, since it counts a consumer that a relay's own restart replaced while messages awaited an acknowledgement, because another pull request waited on it, as at a move between listeners, its filter changed, or it was past the stream's end |
| `envoy_session_move_unfinished` | `time() - min(last_over_time(envoy_session_moves_oldest_unfinished_timestamp_seconds[5m]) > ${none}) > ${seconds}` | `0s` | `none`: 0; `seconds`: 1800 | A session's move that goes well takes about 13 minutes; the wait for old logins may take 15 minutes more, and so may the delete of the old consumer. The gauge is 0 while no record is open, says unknown, cannot be read or owes the end of the session's list on the new path |
| `envoy_session_move_went_back` | `time() - max(last_over_time(envoy_session_moves_last_way_back_timestamp_seconds[5m]) > ${none}) < ${seconds}` | `0s` | `none`: 0; `seconds`: 3600 | A move to the new path did not hold, so a person looks at why. A move to the old path that an operator ordered does not count. The hour counts from the time in the record, so the alert clears by itself and does not fire again when a listener starts. The gauge is 0 while no record names a move that went back |
| `envoy_session_move_scan_stopped` | `time() - min((envoy_session_moves_last_complete_scan_timestamp_seconds > ${none} or envoy_session_moves_listener_start_timestamp_seconds) unless (envoy_session_moves_bucket_missing > ${present} unless on() max(max_over_time(envoy_session_moves_last_complete_scan_timestamp_seconds[7d])) > ${none})) > ${seconds}` | `0s` | `none`: 0; `present`: 0; `seconds`: 600 | A listener looks every 20 seconds, so 10 minutes are 30 looks without a complete one, and until the next one a listener that starts anew can serve a session that has moved. A listener without a complete look counts from its start. On a hub without a bucket for the records it is silent, unless some listener has shown a complete look within seven days |
| `envoy_session_move_program_left_behind` | `max(last_over_time(envoy_session_moves_late_old_path_sessions[5m])) > ${sessions}` | `0s` | `sessions`: 0 | The listener counts a session only where its program asked for the old path within the last 5 minutes, and more than 30 minutes after the hub stored the closed record of the session's move to the new path. So one such session is a fault, and a batch of any size in which each program changes over in time counts as none |
| `envoy_probe_delivery_overdue` | `sum by (path) (increase(envoy_probe_overdue_messages_total[2m])) > ${messages}` | `0s` | `messages`: 0 | One probe message with no receipt 60 s after its send, by the probe's own clock, is a stop of delivery; the counter keeps a message whose receipt came at 62 s, which the gauge `envoy_probe_overdue_messages` would lower between two 10-second scrapes, and the probe serves it at 0 for each path from its start, so the first overdue message is an increase |
| `envoy_probe_stopped` | `time() - max by (path) (max_over_time(envoy_probe_last_send_timestamp_seconds{path=~"direct\|role\|native_session"}[10m])) > ${seconds} or absent_over_time(envoy_probe_last_send_timestamp_seconds{path=~"direct\|role"}[10m])` | `0s` | `seconds`: 120 | The 2 minutes in which the probe may send nothing; the 10-minute range keeps the samples from before a failed scrape, the absent clause fires for a probe whose process ended, and a probe whose sends the listener refuses has no accepted send, so it fires too; a probe without a third session serves no `native_session` series, so that path neither fires nor counts as absent; with one, that path's gauge starts at the time at which the probe started, so the first deploy of the session does not fire |
| `envoy_probe_native_heartbeat_unanswered` | `time() - min(last_over_time(envoy_probe_native_heartbeat_missing_since_timestamp_seconds[30s]) > ${standing}) > ${seconds}` | `0s` | `standing`: 0; `seconds`: 80 | The gauge is 0 while the session's last heartbeat stands, and otherwise the send time of its first heartbeat with no answer, or the moment from which it could send none; 80 s and one evaluation of 30 s end 110 s after that heartbeat, inside 2 minutes, and leave the read service about 70 s to answer one of the session's next tries, which are at most 40 s apart; the 30-second range outlasts a failed scrape, and ends a series that has gone without a staleness marker |
| `envoy_role_message_unplaced` | `sum(increase(envoy_role_service_unplaced_messages_total[10m])) > ${messages}` | `0s` | `messages`: 0 | Such a message is a fault of the program that wrote it or of the rule that reads it; without the alert its sender hears of it only when it ends, after 72 hours |
| `envoy_role_group_stores_differ` | `max(envoy_role_service_group_stores_differ) > ${differ}` | `5m` | `differ`: 0 | The minute pass writes the record that counts into the other store, and the next scrape comes within a minute, so a difference that still stands after 5 minutes needs a person; the roles go on with one store meanwhile, and only the loss of both stops them |
| `envoy_role_no_listener` | `(max(last_over_time(envoy_listener_role_pass_subscribed[2m])) < ${listeners} or max(absent_over_time(envoy_listener_role_pass_subscribed[2m]))) and on() sum(kube_deployment_spec_replicas{deployment=~".+-role-service"}) > ${wanted}` | `3m` | `listeners`: 1; `wanted`: 0 | One listener that takes the sends is enough, and the listener beside Dispatch never takes one; the 3 minutes pass over a listener that restarts or signs in again; the 2-minute range outlasts a failed scrape, and ends a series that has gone without a staleness marker; where the role service's Deployment asks for no replica, or there is none, nobody hands a send over |
| `envoy_role_no_service` | The same with `envoy_role_service_ready` and `${copies}` | `3m` | `copies`: 1; `wanted`: 0 | One ready copy answers every caller, and the 3 minutes pass over a copy that restarts alone |
| `envoy_role_sends_all_fail` | `sum by (caller_kind) (round(increase(envoy_role_service_sends_total[10m]))) > ${sends} unless on(caller_kind) sum by (caller_kind) (increase(envoy_role_service_sends_total{outcome!~"unavailable\|error",reason!="forbidden_caller"}[10m])) > ${results}` | `0s` | `sends`: 4; `results`: 0 | A few sends can fail while a listener or a store restarts, and the callers repeat them; five in 10 minutes without one result are a fault of the way that this kind of caller takes; a refusal is a result too, except `forbidden_caller`, which each send of a caller without the right to send gets |
| `envoy_role_group_listeners_differ` | `max by (group) (max by (group, pod, instance) (envoy_listener_role_group_number)) - min by (group) (max by (group, pod, instance) (envoy_listener_role_group_number)) > ${differ}` | `1m` | `differ`: 0 | Each listener reads the record about every two seconds, so within a scrape or two all of them show one number; one that stays behind follows an old value |
| `envoy_role_group_stopped` | `max by (group) (envoy_listener_role_group_stopped) > ${stopped}` | `1m` | `stopped`: 0 | The gauge is 1 while no record of the group counts for the listener; one scrape can meet a listener before its first read, and the minute passes over it |
| `envoy_role_cutoff_unread` | `max(envoy_listener_role_cutoff_unread_seconds) > ${seconds}` | `0s` | `seconds`: 60 | The gauge is the time between the first and the last failed read with no successful one between them, so one read that fails is 0, and a store whose leader moves answers again within seconds |
| `envoy_catchup_away` | `time() - max(max_over_time(envoy_catchup_own_record_timestamp_seconds[10m]) or 0 * (kube_deployment_spec_replicas{deployment=~".+-catchup"} > ${replicas})) > ${seconds}` | `0s` | `seconds`: 90; `replicas`: 0 | A record that is older than 90 seconds counts as a break (`presence.ServiceRecord`), and each replica writes one every 15 seconds; with a scrape every 30 seconds it looks at most about 60 seconds old in good times, that is 15 until the next write, 30 until the scrape that shows it, and the rest for a slow write and the next evaluation; after a restart of the NATS server that all replicas are on it looks at most about 90 seconds old, since a replica attends for 41 seconds before it writes again; the 10-minute range keeps the samples from before a failed scrape, and without any sample in it, a Deployment that is meant to run counts as one whose last record is from the epoch, so the rule fires for as long as the service is away; a Deployment that asks for no replica, or none at all, is no fault |
| `envoy_catchup_lists_uncompared` | `max(envoy_catchup_lists_uncompared) > ${sessions}` | `10m` | `sessions`: 0 | The service tries such a list again every 5 seconds, so a store that was away for a moment does not show for 10 minutes, and what is left then is a value that this build cannot read; only the replica that holds the duty counts, so the 10 minutes can begin anew where another one takes it over |
| `envoy_catchup_renewal_late` | `time() - max(max_over_time(envoy_catchup_duty_last_run_timestamp_seconds{duty="renewal"}[10m]) or 0 * (kube_deployment_spec_replicas{deployment=~".+-catchup"} > ${replicas})) > ${seconds}` | `10m` | `seconds`: 3600; `replicas`: 0 | A pass comes every 5 minutes, and it has to come within the hour for which a presence stands, since after that nobody can tell when a session left; the newest pass of all replicas counts, since one of them renews for all; the 10-minute range keeps the samples from before a failed scrape; without any sample in it, a Deployment that asks for a replica counts as one whose last pass is from the epoch; after a start of all replicas each one shows 0 until the first pass has ended, so the condition has to hold for 10 minutes |
| `envoy_catchup_replaced_unread` | `sum(increase(envoy_catchup_cases_total{case="replaced_unread"}[5m])) > ${cases}` | `10m` | `cases`: 5 | A session whose mail is unknown asks again after at most 38 seconds, so a fault that lasts is counted at least 7 times in 5 minutes; single reads that fail stay below that, and a store that was away for 4 minutes shows for less than 10 |
| `envoy_catchup_mail_waits` | `max(envoy_catchup_oldest_owed_seconds) > ${seconds}` | `0s` | `seconds`: 900 | A host hears of new mail in its next heartbeat and gets it within seconds; the service counts a copy only from its second look on, at least 60 seconds after the first, so a session that comes back to old mail and gets it does not show, and the rule needs no time of its own; a copy that a host has does not count, nor one that waits behind 16 which the host has not confirmed |
| `envoy_catchup_heartbeats_refused` | `(sum(increase(envoy_catchup_heartbeats_total{outcome=~"unavailable\|no_place\|not_sent\|bad_request\|no_request_id"}[5m])) + sum(increase(envoy_catchup_heartbeats_dropped_total[5m])) + sum(increase(envoy_catchup_answers_refused_total[5m]))) / (sum(increase(envoy_catchup_heartbeats_total[5m])) + sum(increase(envoy_catchup_heartbeats_dropped_total[5m])) > ${heartbeats}) > ${ratio}` | `0s` | `ratio`: 0.05; `heartbeats`: 19 | A session that hears nothing or `unavailable` asks again within seconds, so single refusals cost nothing, and above 5 percent the store is slow or full, the limit of writes at one time is too small, or a library sends what the service does not understand, and each of its sessions then looks gone; a library reaches the sessions one by one, so a higher ratio would hide the first of them; a ratio of fewer than 20 heartbeats would fire for one that failed |
| `envoy_catchup_lists_failed` | `(young_or_increase(envoy_catchup_calls_total{call="list",outcome=~"unavailable\|no_place\|no_group\|not_sent\|no_request_id"}[5m]) + young_or_increase(envoy_catchup_calls_dropped_total[5m]) + sum(increase(envoy_catchup_answers_refused_total[5m]))) / (young_or_increase(envoy_catchup_calls_total{call="list",outcome!~"ended\|end_unavailable"}[5m]) + young_or_increase(envoy_catchup_calls_dropped_total[5m]) > ${calls}) > ${ratio}` | `0s` | `ratio`: 0.05; `calls`: 19 | A session that hears `unavailable` or nothing asks again within seconds, so single failures cost nothing; above 5 percent a store is slow or refuses, the service has no place for the calls, or the server refuses its answers; a ratio of fewer than 20 calls would fire for one that failed |
| `envoy_catchup_mail_failed` | The expression of `envoy_catchup_lists_failed` with `call="mail"` and `outcome=~"unavailable\|no_known_end\|not_sent\|no_request_id"` | `0s` | `ratio`: 0.05; `calls`: 19 | A session that hears `unavailable` or nothing asks again after at most 38 seconds, so single failures cost nothing; above 5 percent a store is slow or refuses, the service does not know when its answering login ends, it has no place for the calls, or the server refuses its answers; a page that says when to ask again is no failure; a ratio of fewer than 20 calls would fire for one that failed |
| `envoy_catchup_receipts_failed`, `envoy_catchup_refusals_failed` | The same with `call="receipt"` and `call="refuse"`, and `outcome=~"unavailable\|too_high\|not_sent\|no_request_id"` | `0s` | `ratio`: 0.05; `calls`: 19 | As for `mail`; `too_high` is an `unavailable` for a copy that fan-out's row does not name yet, and above 5 percent the rows are behind the mailboxes |
| `envoy_catchup_reads_failed` | The expression of `envoy_catchup_lists_failed` with `call="read"` and `outcome=~"unavailable\|no_known_end\|not_sent\|no_request_id"` | `0s` | `ratio`: 0.05; `calls`: 19 | A session that hears `unavailable` or nothing asks again within seconds, so single failures cost nothing; above 5 percent the log or a store is slow or refuses, the service does not know when its answering login ends, it has no place for the calls, or the server refuses its answers; a search for which no reader was free is no failure; a ratio of fewer than 20 calls would fire for one that failed |
| `envoy_catchup_list_foreign`, `envoy_catchup_list_passed_over`, `envoy_catchup_list_number_too_high`, `envoy_catchup_number_went_back`, `envoy_catchup_move_unknown`, `envoy_catchup_handover_old`, `envoy_catchup_value_too_large`, `envoy_catchup_copy_beside_chain`, `envoy_catchup_copy_damaged`, `envoy_catchup_copy_too_young` | `young_or_increase(envoy_catchup_cases_total{case="…"}[10m]) > ${cases}`, with the rule's name after `envoy_catchup_` as the `case` | `0s` | `cases`: 0 | Each of them is a fault that one case shows |
| `envoy_catchup_place_wrong` | The same with `case="place_wrong"` | `1m` | `cases`: 0 | Nothing repairs such a record by itself, and the service counts it at each receipt; a session with little mail sends the next one hours later, so one count shows for 10 minutes |
| `envoy_catchup_list_old` | `young_or_increase(envoy_catchup_cases_total{case="list_old"}[8m]) > ${cases}` | `10m` | `cases`: 0 | A list is renewed every 6 hours, so at 48 hours several renewals of it have failed, and a day is left to put that right; a pass comes every 5 minutes and counts such a list each time, so the 8 minutes join the cases of two passes, also where the second case comes a little later in its pass, and the cases of one pass alone show for less than 10 minutes |
| `envoy_catchup_build_refused`, `envoy_catchup_store_settings` | `sum(increase(envoy_catchup_cases_total{case="…"}[90s])) > ${cases}`, with the rule's name after `envoy_catchup_` as the `case` | `1m` | `cases`: 0 | One refusal can come from a reconnect or from the topology step at work; a session that is refused asks again after at most 38 seconds, so a fault that lasts is counted anew in at least every second scrape, and a single count shows for 30 seconds only |
| `envoy_catchup_newest_not_there` | `sum(increase(envoy_catchup_cases_total{case="newest_not_there"}[90s])) > ${cases}` | `1m` | `cases`: 0 | The service can have read a mailbox that was behind the row for a moment; a session whose page waits asks again after at most 38 seconds, so a fault that lasts is counted anew in at least every second scrape, and a single count shows for 30 seconds only |
| `envoy_catchup_server_not_asked` | The same with `case="server_not_asked"` | `2m` | `cases`: 0 | A server that starts again is back within 2 minutes, and after 10 minutes the copy counts as lost |
| `envoy_catchup_reader_silent` | The same with `case="reader_silent"` | `2m` | `cases`: 0 | A server that starts again, or a consumer whose lead moves, is back within 2 minutes, and the replica that reads old mail asks at least every 30 seconds whether the consumer is there |
| `envoy_fanout_away` | `sum by (deployment) (kube_deployment_status_replicas_available{deployment=~".+-fanout"}) < ${replicas} and sum by (deployment) (kube_deployment_spec_replicas{deployment=~".+-fanout"}) > ${wanted}` | `2m` | `replicas`: 1; `wanted`: 0 | One ready replica takes all the slices, so below one nothing is copied. A replica counts once it has been ready for 30 seconds. The 2 minutes leave a single replica the time to move to another node. A Deployment that asks for no replica, or none at all, is no fault |
| `envoy_fanout_replicas_short` | `sum by (deployment) (kube_deployment_spec_replicas{deployment=~".+-fanout"}) - sum by (deployment) (kube_deployment_status_replicas_available{deployment=~".+-fanout"}) > ${missing}` | `10m` | `missing`: 0 | A rollout takes no ready replica away before the next one is ready, so none is missing in good times. The 10 minutes leave a replica the time to get a new node. The others carry its slices meanwhile |
| `envoy_fanout_hub_refused` | `max by (login) (envoy_fanout_hub_refused) > ${refused}` | `1m` | `refused`: 0 | The gauge says how the last try to connect ended, and while it is 1 a try comes every second, so what lasts for a minute is the build of a server and no reconnect |
| `envoy_fanout_hub_unlisted` | `max by (servers) (envoy_fanout_hub_unlisted) > ${unlisted}` | `1m` | `unlisted`: 0 | The gauge changes only when fan-out opens its next connections, at most every 10 minutes, so it says what build the servers run and no passing fault |
| `envoy_fanout_slice_untaken` | `max by (partition) (envoy_fanout_slice_untaken) > ${refused}` | `1m` | `refused`: 0 | A process raises the gauge only after 15 seconds of refused tries, and lowers it once the slice has an owner, so what then lasts for a minute does not end by itself |
| `envoy_fanout_ownership_lost` | `sum by (partition) (round(increase(envoy_fanout_ownership_lost_total[15m]))) > ${claims}` | `0s` | `claims`: 3 | A planned restart takes the three NATS servers down one after another, and each time the claims can end once, where the leader of the bucket is away for more than 5 seconds. A stop of a process gives its claims back and counts none; the rounding takes away what `increase` adds to the true number where its counter starts above 0 |
| `envoy_fanout_stopped` | `max by (partition, cause) (last_over_time(envoy_fanout_partition_stopped{cause!="hub_refused"}[1m])) > ${stands}` | `1m` | `stands`: 0 | A lost message and wrong settings of the log end by a person alone, and a look at the stores gets its answer within seconds, also where a leader moves; the gauge shows the cause whether or not new mail comes; a refused build of a server has a rule of its own; a slice that changes hands leaves no value for some seconds, so the last value counts for a minute |
| `envoy_fanout_late` | `max by (partition) (last_over_time(envoy_fanout_partition_late_seconds[1m])) > ${seconds}` | `2m` | `seconds`: 2 | A copy is due within 2 seconds of its message; a message that the slice has not read counts too, so a slice that stands still raises the value; the 2 minutes leave out a takeover, which is done within 15 seconds; the range of a minute outlasts a failed scrape, and ends the value of a process that no longer owns the slice |
| `envoy_fanout_unreported` | `(count(max by (partition) (last_over_time(envoy_fanout_partition_late_seconds[1m]))) < ${slices} or max(absent_over_time(envoy_fanout_partition_late_seconds[1m]))) and on() sum(kube_deployment_spec_replicas{deployment=~".+-fanout"}) > ${wanted}` | `1m` | `slices`: 8; `wanted`: 0 | Each slice reports every 15 seconds, unless no process owns it or its owner cannot tell what it owes; the range and the minute of the rule make 2 minutes; the absent clause fires where no slice reports, also where none ever has; a Deployment that asks for no replica, or none at all, is no fault |
| `envoy_fanout_lag` | `max by (partition) (last_over_time(envoy_fanout_partition_lag_seconds[1m])) > ${seconds}` | `0s` | `seconds`: 172800 | Mail ends after 72 hours, so a day is left to put right what holds it; the value counts the sessions whose copies wait, which the value of late copies leaves out |
| `envoy_fanout_lag_unreported` | `(count(max by (partition) (last_over_time(envoy_fanout_partition_lag_seconds[1d]))) < ${slices} or absent_over_time(envoy_fanout_partition_lag_seconds[1d])) and on() sum(kube_deployment_spec_replicas{deployment=~".+-fanout"}) > ${wanted}` | `0s` | `slices`: 8; `wanted`: 0 | Mail that was not yet 48 hours old at a slice's last report ends 24 hours later, so after a day without a report some of it can be lost unseen; a Deployment that asks for no replica, or none at all, is no fault |
| `envoy_fanout_fault` | `sum by (partition, fault)` of `young_or_increase(envoy_fanout_partition_faults_total[10m]) > ${faults}` | `0s` | `faults`: 0 | None of these faults happens in good order, and some happen once and are over, as a lost place at a takeover, so a single one shows for 10 minutes |
| `envoy_fanout_quiet_copies_held_down` | `max(envoy_fanout_quiet_copies_setting - envoy_fanout_quiet_copies_limit) > ${copies}` | `10m` | `copies`: 0 | The limit is the setting, or one where the build of the mailboxes' server does not keep each subject's newest number in memory, so a setting of one is never held down; a process takes the limit anew with each connection, which lasts 10 minutes at most |

In the table, `young_or_increase(c[5m])` stands for `sum(last_over_time(c[5m]) unless c offset 5m or increase(c[5m]))`.
A series that did not exist 5 minutes ago counts from 0 there, since `increase()` sees nothing of what its first sample holds: a replica can count a case, or refuse a whole wave of sign-ins, before its first scrape.
One case stays unseen: a container that starts again in the same pod keeps its series, so if the first scrape after that shows the same number as the last one before it, `increase()` sees no change.
The table gives each expression for reading; the rules file holds its exact text.

## The probe's rules

The cluster deployment's alert policies link to these headings.

### envoy_probe_delivery_overdue

The alert's `path` says what had no receipt: `direct`, a message to the probe's session, `role`, a message to its role, or `native_session`, a message to the session of `ENVOY_PROBE_NATIVE_SESSION_ID`.
The probe counts only a message the listener accepted, so a listener that is down or refuses the probe's sends fires `envoy_probe_stopped`.
A listener that goes down with an accepted message undelivered can fire both rules.
It can fire while other sessions get their messages: the probe takes its messages over one hub connection of its own, so a fault of that connection fires it on `direct` and `role`.
`role` alone fires where the listener lost the probe's role claim: a role message then finds no holder until a heartbeat of the probe reads that the claim is lost and claims the role again.
A heartbeat comes every 90 seconds, and one whose read the listener does not answer leaves the claim to the next.
`native_session` has a connection of its own, on the mail path that the broker names for that session.
It can also fire while that session moves from one mail path to the other: a move that takes longer than 60 seconds holds the mail of the session for as long.
A receipt that came late counts as one that never came, and the alert closes 2 minutes after the last such message.
Look first at the probe's standard output: an `overdue` line names the message, and a later `receipt` line of the same `id` shows a delay and not a loss.
For `native_session`, the last line with `"event":"native"` says whether that session is on the native path, and the one with `"event":"topics"` which topics it follows there.
Then look at the probe's log on standard error for `the listener lost the role claim`, for a registration that was refused or not answered, and for its hub connection.
If the probe's log shows none of these, look at the listener's log at the message's `sent_at`.

### envoy_probe_stopped

The alert's `path` is the one whose last accepted send is more than 2 minutes old; an alert with no `path` means that no scrape of the last 10 minutes holds the series.
The rule also fires while the probe is deployed for the first time, and closes once the listener has accepted a send on each path.
It does not fire for the first deploy of the third session, whose gauge starts at the time at which the probe started.
Taking the third session away fires the rule for about 8 minutes, since the rule looks back 10 minutes and the series of `native_session` has ended.
Going back to an image whose probe sends that session no messages does the same.
Only an accepted send moves the series, so a listener that is down or refuses the probe's sends fires it although the probe runs.
A probe that cannot start fires it: the process exits 1 where a session's first trade at the broker fails, or where it cannot connect to the hub.
A scrape that fails for 2 minutes fires it although the probe sends.
Look first at whether the probe's pod runs; the last line of an ended probe on standard error names why it ended.
If the pod runs, each `send` line on its standard output has the send's `result`, and one that was not accepted has the listener's answer or the failure in `detail`.
If those sends are `accepted`, look at the scrape.

### envoy_probe_native_heartbeat_unanswered

Since the time that the gauge holds, no answer has said that the presence of the probe's session on the native path stands.
The cause is the read service, or something the probe needs to reach it: the broker, the hub or the probe's own settings.
The session sends a heartbeat every 90 seconds, so the first one with no answer can come that long after the read service stops, and the rule fires within 110 seconds of it.
It also fires at the first deploy of `ENVOY_PROBE_NATIVE_SESSION_ID` where the broker does not admit that id for the probe's machine, or where it offers the native path before a read service answers.

Look first at the probe's last line with `"event":"native"` on its standard output.
Its `result` and `code` say what the last heartbeat, connection or sign-in showed, and `detail` gives the error (`cmd/envoy-probe/README.md`, "Standard output").
The hub in this table is the servers that this session dials: those of `NATIVE_NATS_URLS`, or of `NATS_URLS` where that is empty.

| `result` and `code` | Where to look |
| --- | --- |
| `lost`, `unanswered` | The read service: whether a replica runs, and whether it is connected to the hub |
| `lost`, `connection` | The hub, and the way from the probe to it; one such line about every ten minutes with `stands` right after it is the end of a login, and no fault |
| `lost`, `sign_in` | The broker: it gave the probe no usable answer |
| `lost`, `unreadable` | The builds of the read service and of the probe: one does not understand the other |
| `refused`, `unavailable` | The read service runs, and cannot write presences now |
| `refused`, `authorization_violation` | The log of the auth service, which names why it refused the login |
| `refused`, `another_list` | The session's list of projects has changed, and a login with the older list still counts; this ends by itself at most 12 minutes after that login began, and after that the log of the auth service says why it goes on |
| `refused`, `not_printed` | The log of the broker: its word for the refusal is not in the form of a code, so the probe does not print it |
| `refused`, any other code | The word is the broker's or the read service's own; the log of the one that `detail` names says why |

`envoy_probe_native_heartbeats_total` by `result` shows whether heartbeats go out at all: where none of its values grows, the session has no connection or no sign-in.

The rule's silence is no proof that the read service answers:

- A probe without the setting serves no `envoy_probe_native_` series.

- A session that the broker does not offer the native path has the two counters and no sample of the gauge, and its last line says `not_offered`.
  Once a stack has moved that session to the native path, this is a fault that no rule reports.

- The probe hears of a move of its session only at its next token request, at most half a token's life later: 7.5 minutes by default.
  Until then the gauge has no sample.

- Each restart of the probe starts the 80 seconds again, so a probe that restarts more often than that raises no such alert.

- For a probe that has ended or that no scrape reaches, the gauge has no fresh sample; `envoy_probe_stopped` reports that.

A heartbeat that stands says nothing of mail.
`envoy_probe_delivery_overdue` with the `path` `native_session` watches the messages to this session.

## The role service's rules

### envoy_role_message_unplaced

`envoy_role_message_unplaced` fires when the role service has stored a message whose projects it cannot read.
No reader may see such a message, so it lies in its mailbox until it ends after 72 hours.
The error line in the service's log, "a role message is stored whose projects cannot be read, so nobody gets it", names the role, the copy, the event and the caller, and never the text.
Look at that caller's program and at `frameprojects.Read`, correct the one that is wrong, and have the caller send the message again under a new id.

### envoy_role_group_stores_differ

`envoy_role_group_stores_differ` fires when the buckets `envoy_role_groups` and `envoy_role_groups_copy` have not held the same good record of each group for 5 minutes, or nobody has served a group that long.
Where one bucket is enough, the roles go on with it.
The log of the role service names the bucket, the key and why, and `cmd/role-service/README.md` ("The two buckets of the groups' records") says what to do for each case.

### envoy_role_no_listener

`envoy_role_no_listener` fires when for 3 minutes no listener has taken the sends that the role service hands over.
A message for a role that the listeners serve gets no further then: the service answers `unavailable` with the reason `no_listener`, and the caller repeats the send.
Look at `envoy_listener_role_pass_subscribed` of each listener.
One at 1 is enough, and the listener beside Dispatch and an edge listener are at 0 at all times.

- Where another listener is at 0, the last line of its log that begins with `role pass` says why.
  After `role pass refused`, bring the auth service to a release that gives the grant: the listener takes the sends within 15 minutes of that, or at once after a restart.

- Where no listener serves the series, look at whether the scrape reaches them: the messages can still arrive then.

The rule fires only where the Deployment of the role service, whose name ends in `-role-service`, asks for a replica.
That number comes from kube-state-metrics, and without its series neither this rule nor `envoy_role_no_service` ever fires.

### envoy_role_no_service

`envoy_role_no_service` fires when for 3 minutes no copy of the role service has been ready.
No call and no send is served then.
The last value of a copy that has ended counts for 2 minutes, so after the end of every copy the alert comes about 5 minutes after the last scrape.
The rule also fires in a first deploy whose first copy takes more than 3 minutes to get ready.

- Where a pod does not start, its events name the reason.

- Where it runs, the body of its `/readyz` names what it waits for: NATS, a subscription that NATS refused, the build of a NATS server, or a store.
  `cmd/role-service/README.md`, "HTTP routes", says what to do.

- Where a pod is ready, look at whether the scrape reaches it.

A copy that has started stays ready when it loses its stores: `envoy_role_sends_all_fail` shows that.
Like `envoy_role_no_listener`, the rule fires only where the Deployment asks for a replica.

### envoy_role_sends_all_fail

`envoy_role_sends_all_fail` fires when the role service has counted more than 4 sends of one `caller_kind` in 10 minutes, and none of them had a result.
A send without a result is `unavailable`, is an `error`, or is refused with the reason `forbidden_caller`.
Each other refusal is a result: the service read the role and decided.
`sum by (outcome, reason) (increase(envoy_role_service_sends_total{caller_kind="<kind>"}[10m]))`, with the alert's kind, shows the reasons, and the table in `cmd/role-service/README.md`, "Metrics", says what to do for each.

The rule reads each kind for itself, because the sends of one kind that succeed can hide that every send of another one fails.
It does not see one caller whose sends all fail while another of the same kind has results.
A kind that makes fewer than five sends in 10 minutes does not fire it either.
`increase()` extrapolates, so it can take four sends for five just after a copy has started.
The kind `unknown` has no result at all, so five requests whose subject names no caller fire the alert.
A send that never reaches the service counts nowhere, so no rule here sees a caller whose sends the hub refuses.

## The read service's rules

Each of these rules has the owner `catchup`.

### envoy_role_group_listeners_differ

`envoy_role_group_listeners_differ` fires when two listeners have shown different numbers of the record of one group of roles for a minute.
Each number is that of the record that says who serves the group, and it rises at each write.
The rule takes the highest number of each listener as its newest: the side is a label, so a listener that follows a move starts a new series, and the one before it still counts for 5 minutes.
The listener with the lower number follows an old record: it can serve roles that have moved to the role service, or hand on roles that it should serve.
But where the one with the higher number has `envoy_listener_role_group_stopped` at 1, the record under that number is gone from both buckets, and a listener that started later follows an older one.
A record under a higher number ends that: `cmd/role-service/README.md`, "The two buckets of the groups' records".
Read `envoy_listener_role_group_store` of that listener, which names what each of the two buckets last said to it, and its lines `listener has no record that says who serves a group of roles`.
A server that a listener is connected to and that no longer hears from the others answers with old values: compare `envoy_listener_role_group_read_age_seconds`, and restart that listener once the server is back.
While a group is on the service and its stores are gone, restart no listener.

The listener beside Dispatch reads these records too, and can run in a namespace of its own.
A deployment that adds a matcher on `namespace` to the rules has to admit the namespace of each listener: otherwise neither this rule nor `envoy_role_group_stopped` sees that listener.

The series of a listener that has ended also counts for 5 minutes, so a move right after a rollout can fire the alert until it has gone.

### envoy_role_group_stopped

`envoy_role_group_stopped` fires when a listener has had no record that counts for one group of roles for a minute.
Meanwhile it answers each claim, release, send and lookup for a role of the group with "try again".
`envoy_role_group_listeners_differ` can stay silent then, since it compares numbers and not whether a record counts.
A listener that serves every role itself does not fire it: on a hub without the role service's stores, and before their installation is finished, the gauge is 0, and with a fixed key of the hub it has no sample.
The gauge stays 0 while the meta leader of a hub without those stores is silent, but a listener that starts in that time has never heard that there are none, and fires the alert until the leader is back.
The alert names no cause, because the series of a cause that has ended would hold it for 5 minutes more.
Three places name the cause:

- The listener's log line `listener has no record that says who serves a group of roles`, in its `cause`.

- `envoy_listener_role_try_again_total`, by `cause`.

- `envoy_listener_role_group_store`, with what each of the two buckets last said.

What ends it depends on the cause, and `cmd/role-service/README.md`, "The two buckets of the groups' records", has the steps:

- `key_missing`, `older_value` and `values_contradict` end with a record under a higher `number`.

- `newer_version` ends with the release that wrote the record.

- `key_unreadable` and `stores_lost` end once a bucket answers with a record again, and on a hub without a role service once NATS's meta leader answers.

While a group is on the service and its stores are gone, restart no listener.

### envoy_role_cutoff_unread

`envoy_role_cutoff_unread` fires when a listener has failed for more than a minute to read a cutoff, the value that ends its writing for a group of roles that moves.
Until it can read the cutoff, it answers each call for a role of the group with "try again", since it can't know whether it still may write.
A sender hears "try again" as well, so no message is lost without a word to its sender.

The listener's log line `listener cannot read a cutoff of a group's move` names the cutoff in `cutoff` and the store's answer in `error`:

- A cutoff that begins with `$KV.` is in the bucket of role claims, and any other one is in the stream `ENVOY_NOTIFICATIONS`.

- An error about permissions says that the listener's sign-in lacks the right to read it, which a release of the auth service brings.

- An error about time says that the store's leader doesn't answer: look at the NATS servers.

The gauge falls to 0 at the next read that succeeds.
It falls to 0 too when no call has needed that cutoff for 5 minutes, so read the log line `listener can read the cutoff of a group's move again` before you take the fault as over.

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
A session whose list it could not compare, or whose name it could not give back to the session that replaced it, hears `unavailable` for each call that rests on this comparison, or on the value that cannot be read, and it asks again.
The series counts these sessions.
Look in the log of the replica that has `envoy_catchup_duty_held{duty="lists"}` at 1 for `catch-up could not compare the lists of some sessions and tries again`, which names their number and the first error.
Up to 100 of them stand by name in the field `open` of the key `duty.lists` in `envoy_session_records`: those without a copy of their list as soon as `uncopied_for` there names the present stores, and all of them once `done_for` does.
All other sessions then count as compared.
With more than 100 a store is at fault and not a value: the key names nobody, no session counts as compared, and new sessions are refused too.
Put the value right, or roll the service forward where a newer build wrote it.
The next try, 5 seconds later, then takes the session off the count.

### envoy_catchup_renewal_late

Deploy this rule to a stack only once `envoy_session_records` stands there.
Without that store no replica can take the duty `renewal`, each one serves 0, and the alert fires for as long as that lasts, although the service [may run that way](../cmd/catchup/README.md#what-a-session-follows).

One replica renews the lists of all sessions, in a pass every 5 minutes that writes each list again once it is 6 hours old.
A list ends 72 hours after its last write, so where the passes went well until they stopped, the first list ends about 64 hours after the alert.
Where no replica serves the series any more, the alert fires about 20 minutes after the last scrape, long after [`envoy_catchup_away`](#envoy_catchup_away): bring the service back first.

Look at `envoy_catchup_duty_held{duty="renewal"}` of each replica:

- No replica has it at 1: the log line `catch-up cannot tell who holds a duty` names the error, once when it begins.
  Look at the store `envoy_session_records`, and at its settings ([`envoy_catchup_store_settings`](#envoy_catchup_store_settings)).
- One replica has it at 1: `catch-up begins the work of a duty again` in its log, with the `duty` `renewal`, names the error that ended a pass.
  Without that line a pass is still under way, and the store is slow: each list has up to 10 seconds, 16 of them at a time.
- It moves from replica to replica: `catch-up has lost a duty` names the reason.

The time moves at the end of a pass that came to every list, also where it could renew none of them.
It does not move where the log takes nothing: a pass ends early once the log has refused or not answered 64 tries since the last entry that it took, and the next one begins on time.
So the alert fires too where that lasts for an hour, and then names no list.

The log line `catch-up could not renew some lists and tries again in the next pass` tells of writes that fail from the first pass on.
It has the number of lists that failed in `failed`, the first error in `error`, and in `not_tried` the number of lists to which the pass did not come.
`not_tried` is above 0 only where the pass ended early: look then at the stream `ENVOY_NOTIFICATIONS`, as for [`envoy_catchup_list_old`](#envoy_catchup_list_old).
Where fewer than 64 lists have to be renewed, a log that takes nothing ends no pass early, so the time moves.
Only that line tells of it then, until `envoy_catchup_list_old` fires once such a list is 48 hours old.
A list that fails by itself ends no pass either: its copy cannot be read, it is too large, or somebody else was first.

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
A list that is just being written, or that changes at each of three readings, counts too.
That is over within seconds, unless the log refuses each entry, as a full one does.

### envoy_catchup_mail_waits

A session is owed a copy that no program of it has, although one of its programs could take it, and the session still sends heartbeats.
Look in the log of each replica for `a session's mail waits although its host could take it`: it names the `session`, the `mailbox` in which the copy lies (its own, or that of a session that it replaced), the copy's number `seq`, and in `stored_at` when the log stored the message.
Each session has such a line at most every 10 minutes for each replica.
Then look at whether the session asks for its mail, in `envoy_catchup_calls_total{call="mail"}` by `outcome`.
`page_waits_for_old` means that it asks, and that the service holds the copy back: a right for it cannot be read, as where the Slack channels of a private project are not known, or the copy has more than 100,000 newer ones behind it, so the reader of old mail has to bring it.
For that reader see [`envoy_catchup_reader_silent`](#envoy_catchup_reader_silent), and `envoy-admin session report` says for what this session's mail waits.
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
`no_place` is a sign-in that got no place among those that a replica carries out at one time, or that found none of the 120 reads that all of them have together; `no_group` is one that waited too long for the numbers of the log around its list.
Both mean that more sessions sign in at one time than the replicas can take.
`envoy_catchup_calls_dropped_total` rises where a replica does not take the calls as fast as they come.
`not_sent` is an answer for which there was no connection, and `no_request_id` a call with no valid `request_id`, which gets no answer.
With `envoy_catchup_answers_refused_total` above 0, [the heartbeats' alert](#envoy_catchup_heartbeats_refused) fires too, and says what to do.
`bad_request` and `list_too_large` do not count here: the session is told, and asking again would not help it.
`ended` and `end_unavailable` do not count either, not even as calls: a program that stops sends the end of its list up to eight times within 2 seconds, so a few of them would outnumber all others.

### envoy_catchup_mail_failed

A session asks by the call `mail` for the mail that it lacks.
While the alert fires, sessions get their mail late; it stands in `ENVOY_MAILBOXES` for 72 hours.
Look at `envoy_catchup_calls_total{call="mail"}` by `outcome`; `unavailable`, `not_sent` and `no_request_id` mean what they mean [for the lists](#envoy_catchup_lists_failed).
`no_known_end` is a call that came while the service did not know when its answering login ends, and it sends no mail then: look at whether the hub lets `catchup-answer` ask `$SYS.REQ.USER.INFO`.
`page_waits_for_row` and `page_waits_for_old` do not count here: such a page says when to ask again.
`envoy_catchup_calls_dropped_total` and `envoy_catchup_answers_refused_total` do not say which call it was, so where they rise the alerts of all five calls can fire together.

### envoy_catchup_receipts_failed

A session says by the call `receipt` up to where it has handled its mail.
While the alert fires, handled mail can come twice, and none is passed over.
Look at `envoy_catchup_calls_total{call="receipt"}` by `outcome`; what [the mail's alert](#envoy_catchup_mail_failed) says of the other outcomes holds here too.
`too_high` is a receipt for a copy that fan-out's row does not name yet, and the row comes up to a second after the copy.
With many of these and little else, look at how far fan-out is behind.

### envoy_catchup_refusals_failed

A session turns down by the call `refuse` a copy that its host can never take.
While the alert fires, such a copy comes again and holds up the session's place.
The outcomes mean what they mean [for the receipts](#envoy_catchup_receipts_failed).
`not_here` does not count: the copy has ended, or it is not this session's.

### envoy_catchup_reads_failed

A session asks by the call `read` for messages that the log holds: those of a topic, or one CI event by its number.
While the alert fires, sessions cannot look back; their mail goes on.
Look at `envoy_catchup_calls_total{call="read"}` by `outcome`; what [the mail's alert](#envoy_catchup_mail_failed) says of the outcomes holds here too.
`unavailable` is also a search that did not get past its first number within 15 seconds: look at `envoy_catchup_text_seconds{call="read"}` and at how busy the leader of `ENVOY_NOTIFICATIONS` is.
`busy` does not count: each of the twelve readers of the log was in use, or the session had a search, or a CI event by its number, under way.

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
It is the replaced session, and its handover was last written more than 48 hours ago although it has to stand: the session that it leads to is there, or its last entry still stands and it can come back for the mail.
The service counts it right before it writes the handover once more.
Look at why the renewals before did not come: at `envoy_catchup_duty_last_run_timestamp_seconds{duty="renewal"}`, which moves every 5 minutes, and at the lines `catch-up could not renew some lists`.
A handover ends 72 hours after its last write, and after that nobody reads the mail of the replaced session.

### envoy_catchup_value_too_large

The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
A value for `envoy_session_records` was larger than its kind may be.
`session.<session>` may have 344,064 bytes, `replaced.<session>` 300,000, `list.<session>` 258,048, `duty.<name>` 24,576, and `look.<session>` and `compare.<name>` 4,096 each.
The write was not made, and the session hears `unavailable`.

### envoy_catchup_list_old

The log last took the list of at least one session more than 48 hours ago, and two passes one after the other could not renew it.
A list ends 72 hours after the log took it, so less than a day is left.
The log names one session a minute for each replica, and in `left_out` how many findings had no line since the last one.
The reason stands in another line, `catch-up could not renew some lists and tries again in the next pass`, with the number of lists that failed, the first error, and in `not_tried` the number of lists to which the pass did not come since the log took nothing.
Where all lists fail, look at the stream `ENVOY_NOTIFICATIONS`: whether it is full, whether it has a leader, and whether `catchup-store` may write to it.
Where only a few fail, look at the keys `list.<session>` and `session.<session>` of the named session in `envoy_session_records`.

A list that somebody else has just written or is writing does not count.
A key `list.<session>` that this build cannot read does not count either, since nothing says how old its list is: only the line with the first error tells of it.
Without a pass nothing counts, and [`envoy_catchup_renewal_late`](#envoy_catchup_renewal_late) fires.
One pass alone can fire the rule where it counts such lists for more than 2 minutes.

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

### envoy_catchup_reader_silent

The log has the reason in `error`, and in `left_out` how many findings had no line since the last one.
The replica that reads old mail got no answer from the consumer `catchup-old-mail` of `ENVOY_MAILBOXES`, or that consumer is not there.
Or another replica had no word from the one that reads: `error` then begins with `ask the replica that reads old mail`. Where the hub refuses that question, bring the auth service to a release that knows it.
Where no replica has `ENVOY_CATCHUP_OLD_MAIL_GIB`, none reads: each says so in one line at its start, and [the order of the rollout](../cmd/catchup/README.md#order-of-the-rollout) names what comes before that setting.
Sessions with old mail hear that they have to ask again. All newer mail goes on, and nothing is lost.
Where the consumer is missing, run the topology step, which makes it.
Else look at the servers that hold `ENVOY_MAILBOXES`: without two of the three the consumer has no lead.
A report of a session that waits for old mail has `reader_silent` only where the replica that reads old mail answers it. From another replica it has `old_copy` in `unread` alone.

## Fan-out's rules

Each of these rules has the owner `fanout`.
Fan-out copies each message of the log into the mailboxes of the sessions that it is for, so a fault here delays mail.
It loses none while the log still holds the message, which is for 72 hours.
The two rules on replicas read the series that kube-state-metrics serves of a Deployment whose name ends in `-fanout`, as the component [`gcp:Fanout`](../infra/README.md#gcpfanout) names it.

### envoy_fanout_away

No session of the native path gets mail, and Dispatch gets no answer to its question who follows a topic.
The rule also fires while the first replica of a first deploy gets ready, where that takes longer than 2 minutes.

Look first at whether the pods run.

- Where a pod does not start, its events name the reason: no node with room for it, an image that the cluster cannot pull, or a token volume without its ServiceAccount.
- Where it starts and ends at once, the last line of its log names the setting that the program refuses (`fan-out settings refused`).
- Where it runs, the body of its `/readyz` names the login that is not open and the refusal.

| What `/readyz` says | Where to look |
| --- | --- |
| The build of the server is refused | [`envoy_fanout_hub_refused`](#envoy_fanout_hub_refused) |
| An authorization refusal of `fanout` or `fanout-answer` | The log of the auth service, which names why. `BROKER_NATS_SERVICES` needs an entry for each of the two, with fan-out's ServiceAccount |
| `no servers available for connection` | The hub, and whether its network policy admits fan-out's namespace |

A replica that is ready again goes on where the slices stored their places, so nothing has to be sent again by hand.

### envoy_fanout_replicas_short

The replicas that are left carry all slices, so mail still arrives.
One more fault can stop it, so bring the missing replica back before you take a node or a NATS server down.

Look at the pod that is not ready, as for [`envoy_fanout_away`](#envoy_fanout_away).
During a rollout the missing one can be the new pod: the old ones stay until it is ready, so a build or a setting that never gets ready stops the rollout and takes nothing away.
Roll that change back.
A pod that waits for a node needs one on which no other replica runs.

### envoy_fanout_hub_refused

The alert's `login` says which of the two logins met the server: `fanout` copies the mail, and `fanout-answer` answers Dispatch.
The rule in `natsversion` refuses this build for fan-out, since it can lose or repeat mail there.
The slices copy on until 5 seconds before their present connections end, at most 10 minutes after the login.
Then each slice stores its place and stands still, so nothing is lost, and mail waits.

The log line `fan-out opened no connection and tries again` has the refused build in `error`, and the body of `/readyz` names it too.
Roll that server forward to a build that `natsversion` takes, or back to the one that it had.
Do not roll fan-out back to an older build for this: that one may not know of the fault for which the server is refused.

### envoy_fanout_hub_unlisted

Mail goes on, so nothing has to be stopped or rolled back.
The alert's `servers` says which servers run the build: those of the `log` or those of the `mailboxes`.
The log line that ends with `and fan-out goes on` has its version and commit.

Two things can be worse until the build is listed.
A build without the repair reads a whole block for each old message.
And fan-out writes only one copy for quiet sessions at a time, whatever `quietCopies` allows, until the build of the mailboxes' servers is listed with `newest-number-in-memory`.

`hubRule` in `packages/envoy/natsversion/hubbuild.go` holds the list.
Where the build has the repair, add its version and commit to `Patched` and its members to `Marks`, and release fan-out with that.
`Hold`, `General` and `Minimum` stay as they are: each of them makes fan-out refuse every build that isn't listed.
Where the build doesn't have the repair, roll the servers forward to one that has it.

On two setups the alert is expected until a public release of NATS has the repairs: on one machine (`deploy/compose/single-node.compose.yml`), and on AWS with the public `nats:2.15.4` as `natsImage`.
Nothing has to be done there.

### envoy_fanout_slice_untaken

The alert's `partition` is the slice, from 0 to 7.
About one session in eight belongs to it, and these get no mail until a process owns the slice.
Another process would meet the same refusal, so a restart does not help.

The log line `no process can take a slice of fan-out` has the cause in `error`.
It is about the key `owner.<slice>` of the bucket `envoy_fanout`:

- The bucket refuses the write: look at whether the bucket has a leader and room, and at whether the login `fanout` may write to it.
- The key cannot be read: its value is damaged or comes from a newer build.
  Roll fan-out forward where a newer build wrote it.
  Otherwise stop all replicas, delete the key and start them: the key says only who owns the slice, and the slice goes on from its place.

### envoy_fanout_ownership_lost

A process that loses its claim stops the slice at once, and a process that takes it goes on from the stored place.
No mail is lost by that, but the slice stands still for some seconds each time.

Look at `envoy_fanout_ownership_lost_total` of the alert's `partition` by `reason`, which the log line `fan-out lost its claim on a slice` has too:

| `reason` | What it says | Where to look |
| --- | --- | --- |
| `liveness_unproven`, `liveness_gone` | The process could not write its key in `envoy_fanout_liveness` for 5 seconds | The leader of that bucket, the connections to the hub, and whether the process gets its CPU |
| `another_process`, `another_revision`, `no_owner` | The owner key has another value than the process wrote | Whether somebody else writes to `envoy_fanout`, or restored it from an older copy |
| `process_idle` | The process got no answer to its tries to take a slice, and ended itself | The leader of `envoy_fanout`, and the log of the process |
| `number_lowered` | The store refuses the process a lower number than it has seen | What was done to `envoy_fanout` just before: it came back with older data |

Claims on all slices that end at once point at the hub or at one process, and a single slice that goes on losing its claim points at its key.

### envoy_fanout_stopped

The alert's `partition` is the slice, from 0 to 7, and about one session in eight belongs to it.
The slice stands still for the alert's `cause`, also while no new mail comes:

- `sign_note`: a NATS server lost stored messages of `ENVOY_NOTIFICATIONS`, the log, or of `ENVOY_MAILBOXES`.
  The key `sign.<slice>` in the bucket `envoy_fanout` names the store and the number of the message, and every slice stands still while one such note stands, so the alert comes for all eight.
  Run `envoy-infra fanout sign`, which asks each server for the noted message and ends the note once all of them show it: [A lost message stops fan-out](../infra/README.md#a-lost-message-stops-fan-out) has the command and what to do about a server that does not.
- `settings`: the settings of `ENVOY_NOTIFICATIONS` let somebody remove messages before they are old, and the slice does not begin.
  The log line `fanout: the log's settings let it lose messages, so the slice waits` names the setting.
  Compare the stream with its declared settings and put that one right, and the slice goes on by itself.
- `loss_look`: fan-out asks whether the log or the mailboxes lost messages, and gets no answer.
  It asks again by itself, and goes on with the first answer.
  Look at whether `ENVOY_NOTIFICATIONS`, `ENVOY_MAILBOXES` and `KV_envoy_fanout` have a leader, and at the log lines of the slice, which name what it cannot read.
  Copies can go on meanwhile, but the slice's place waits.

No mail is lost by the stop itself, and mail waits in the log for 72 hours.

### envoy_fanout_late

The alert's `partition` is the slice, from 0 to 7, and about one session in eight belongs to it.
Mail of these sessions waits, and none is lost.

Where the slice stands still, [`envoy_fanout_stopped`](#envoy_fanout_stopped) or [`envoy_fanout_hub_refused`](#envoy_fanout_hub_refused) fires too.
Follow that.

Where it does not stand still, it is slow:

- All slices at once point at the NATS servers: a full or slow disk, or a stream without a leader.
- The slices of one process alone point at that process: whether it gets its CPU.

A slow slice sets single sessions aside, so that it can go on for all others, and their mail comes later.
`envoy_fanout_partition_sessions_set_aside_total` counts them by what made the slice do so ([the causes](../internal/fanout/metrics/README.md)).

### envoy_fanout_unreported

Fewer than 8 slices report how late their copies are, and nobody can say whether the sessions of the missing ones get their mail.
`max by (partition) (envoy_fanout_partition_late_seconds)` shows the slices that report.

- Where a slice has no owner, [`envoy_fanout_slice_untaken`](#envoy_fanout_slice_untaken) or [`envoy_fanout_away`](#envoy_fanout_away) fires too. Follow those.
- Where it has one, that process cannot learn from the log's servers whether it has read everything. Look at whether the stream `ENVOY_NOTIFICATIONS` has a leader, and at the connections to its servers.
- Where no slice reports and the pods are ready, look at whether the scrape reaches them.

The rule does not fire where fan-out's Deployment asks for no replica, or where there is none.

### envoy_fanout_lag

Some session of the slice in `partition` has waited for its mail for 48 hours.
Mail that is 72 hours old ends, and the session gets a notice of the gap in its place, so there is a day left.

- Where [`envoy_fanout_late`](#envoy_fanout_late) fires too, the whole slice stands still. Follow that.
- Otherwise single sessions wait. Their keys `behind.<slice>.<session>` in the bucket `envoy_fanout` say since when and why.

### envoy_fanout_lag_unreported

For a day, a slice has not reported how old its owed mail is.
Follow [`envoy_fanout_unreported`](#envoy_fanout_unreported), which has fired for almost as long.
Mail of that slice can end before anybody sees it, so look also at [`envoy_fanout_lag`](#envoy_fanout_lag) as soon as the slice reports again.

### envoy_fanout_fault

The slice in `partition` met something that never happens in good order.
The rule fires for a single case, and ends 10 minutes after the last one.
Each log line named below carries the slice, and the session or the number where there is one.

| `fault` | What it means for the sessions | What to do |
| --- | --- | --- |
| `form_refused` | A row, a mark or a place cannot be written or read, because its own form refuses it. An unreadable place or mark stops the whole slice. A value that cannot be written leaves the slice's place where it is, and mail goes on. An unreadable row counts as missing, and is written anew with the session's next copy | The log line `is not readable` or `does not fit its stored form` names the key and the field. If a newer build wrote the value, roll fan-out forward. If this build cannot write its own value, that is a fault of the program: roll back to the build before, within the 72 hours for which the log holds the mail |
| `older_row` | None misses mail: the slice writes its own, newer row back whole | Somebody wrote to `envoy_fanout` beside the slice, or the bucket came back from an older copy. Find out who did, and stop it. Look at whether `place_lost` or a note of a loss comes too |
| `place_lost` | Each of the slice's own sessions gets a gap, unless an older gap spares it. Messages can still be missing of which no agent was told: when only the lost place named a message that the log has lost, and that message was for a session of another slice, or a gap less than a day old spares its session. | Look at what removed the key `place.<slice>` from `envoy_fanout`: a delete by hand, or a bucket that was lost or made again. Nothing has to be put back, since the slice has started at the log's first message |
| `damaged_copy` | The mailboxes' leader gave out no entry at a number in twenty tries. The session of that entry misses a copy, and nobody can tell which session it is | The log line `gives out no entry at a number` has the number as `copy`. Ask each server of `ENVOY_MAILBOXES` for it. If another server still has it, move the leader there |
| `copy_not_found` | The session's mailbox holds a later message and no copy of this one. The session gets a `copy_missing` gap in its place | The log line `holds a later message and no copy of this one` has the session and the number in the log. Look at what removed the copy from `ENVOY_MAILBOXES`, and send the message again if it mattered |
| `copy_impossible` | Each session that the message was for gets a `copy_missing` gap in its place. The slice goes on | The log line `no copy can be made of a message` has the number in the log, and the refused part in `error`. Repair the sender |
| `no_border` | An instruction or a control for an agent was not copied, and the agent was not told | Set `instructionsFrom` of [`gcp:Fanout`](../infra/README.md#gcpfanout). Then send the instruction again: what was passed over is not copied later |

### envoy_fanout_quiet_copies_held_down

All mail arrives.
After a busy moment, the first copies for sessions that had none for a while go out one after another, so they can be late.

The build of a server that holds `ENVOY_MAILBOXES` does not keep each subject's newest number in memory, so each such copy makes the server read its disk.
The log line `the server of the mailboxes does not keep each subject's newest number in memory` names the build.
Roll the servers forward to a build whose mark in `natsversion` has the member `newest-number-in-memory`; fan-out takes the setting with its next connection, within 10 minutes.
Where no build is listed with it, or the roll has to wait, set `quietCopies` of [`gcp:Fanout`](../infra/README.md#gcpfanout) to 1, which ends the alert and changes nothing else.

## The rule tests

`delivery.rules.test.yaml` names `delivery.rules.rendered.yaml` in its `rule_files` and runs under `promtool test rules`, from this directory.
Its `evaluation_interval` is 30 s, and it gives the probe's input samples every 10 s, the read service's, fan-out's and a Deployment's every 30 s, and the listener's and the role service's every 60 s, in groups of their own; each input series carries the scrape's target labels, `pod` and `instance`.
`fanout-day.rules.test.yaml` plays the whole day after a slice's last report with an `evaluation_interval` of 30 minutes, since promtool evaluates every rule at each step and has one step for a whole file.
For each rule it gives an input past the production threshold, whose alert fires, and an input at the threshold, whose alert list is empty.
A group shows where its input stands with a `promql_expr_test` of the expression the rule compares with its threshold, at the evaluation its `alert_rule_test` names: refusals of one cause at 110 and at 100, a session without its consumer at 1 and at 0, a list that could not be compared at 1 for 10 minutes and three of them that go back to 0 after nine and a half, `lost` and `repair` restarts that sum to 6 and to 5 beside far more `redeliver` restarts, overdue messages at 2 and at 0, a last send 150 s and 120 s old, and a heartbeat with no answer 110 s and 80 s old.
Each alert that fires is listed at the evaluation it fires at, and an empty alert list at each evaluation before it.
For the probe it gives a message with no receipt 60 s after its send, on one path and on both, with the stop just after a receipt, which fires 104 s after the stop; receipts that come 62 s after each send, which fire, since the overdue counter keeps each such message while the overdue gauge reads 0 at every scrape; a probe that stops sending while it runs, with the stop just after a send, which fires 150 s after the stop; a probe whose series go stale, which fires in the same 150 s; a probe whose series end with no staleness marker, which the last-send clause fires for until the 10-minute range holds no sample of its paths, and only the absent clause after that, so a rule without the absent clause fails that case alone; and receipts that come 58 s after each send, which fire nothing.
That last group also serves `other` at 0 beside the two healthy paths, and requires no stopped-probe alert.
For the messages to the probe's third session it gives a listener that accepts none of them from the start, which fires the stopped-probe rule for `native_session` alone; messages that it accepts and that never arrive, which fire the overdue rule for that path alone; and healthy ones, which fire nothing; the groups above serve no such path, as a probe without a third session does.
For the probe's session on the native path it gives heartbeats that get no answer from one on, at the phase that fires last, 110 s after the first of them, and a sign-in that never comes; and, each with no alert, heartbeats that are all answered with a scrape between a send and its answer, an answer that comes again after 68 s, a probe that serves no sample of the gauge, and samples that end without a staleness marker while a heartbeat has no answer.
For the renewal of the lists it gives, from a `start_timestamp` on, since a time of 0 is an hour old only an hour after the epoch: passes that stop, 60 minutes old with no alert and firing ten and a half minutes later, beside a fresh run of the other duty; both replicas that end, which only the Deployment's series fires for once the range is empty; and a first pass that does not end, as on a hub without `envoy_session_records`.
With no alert it gives scrapes that fail for 15 minutes after another replica has taken the duty, a start of all replicas whose first pass ends just before the 10 minutes are over, and stacks without the Deployment or with one that asks for no replica.
For each kind of the read service's calls it also gives answers that are no failure, and a start at which each new replica has refused calls before its first scrape and none after it, which fires at the second scrape.
For each case that fires at once it gives the first case of a running replica, which ends the alert after 10 minutes, and one that a new replica has counted before its first scrape, beside another case that is counted all the time.
For `place_wrong` it gives the same two, which fire a minute later, and receipts that come before their rows, which stay silent.
For each of the two that have to last a minute it gives a single refusal, which stays silent, one session that is refused once a minute, and a new replica that refuses from before its first scrape.
For the two rules on who takes a role send it gives: two listeners that end their hand-overs, and two copies of the service that are not ready, beside a Deployment that asks for two; two copies that end without a staleness marker, which fire 5 minutes after their last sample; and a Deployment whose processes serve no series, which the absent clause alone fires for.
With no alert it gives one listener and one copy that restart and are back at the third minute, one of two listeners and one of two copies that stay away, and stacks without the Deployment or with one that asks for no replica, also beside a listener that takes no send.
For the sends of one kind it gives five of Dispatch without a result beside agents that have some, which fire for Dispatch alone; five of daemons on two copies for three reasons; and, with no alert, ten failures with one result, and four sends of a copy that has counted before, which `increase()` alone would take for more than four.
For fan-out it gives a count of ready replicas of 0, 1 and 2 where the Deployment asks for two, and a Deployment that asks for none; for a refused build and for a slice that nobody can take, one that lasts and one that ends within the minute; and four lost claims on a slice within two and a half minutes, by two processes and for two reasons, beside the three of a restart of three NATS servers.
For a fault of a slice it gives the first one of a running process, which ends the alert after 10 minutes, and one that a new process has counted before its first scrape.
For the quiet copies it gives one of two processes that keeps to a single copy for 10 minutes, and a limit that is lifted just before.
For the lists that could not be renewed it gives cases of two passes 7 minutes apart, and of two passes of which the second runs in a new replica that counts before its first scrape, which both fire 10 minutes after the first case, and single cases 15 minutes apart, which stay silent.
For each of the others that have to last it gives a single count, which stays silent, one session that is counted once a minute, and a new replica that counts from before its first scrape.

## promtool

The rule tests run under promtool from the Prometheus release `v3.16.0`: the archive `prometheus-3.16.0.linux-amd64.tar.gz` from `https://github.com/prometheus/prometheus/releases/download/v3.16.0/`, whose SHA-256 is `68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34` (the release's `sha256sums.txt`).
The pin lives in two places that move together: the `promtool` row of `.github/ci-tools.yaml`, from which Bazel fetches the promtool CI runs (`bazel/tools/tools.MODULE.bazel`'s `promtool_linux_amd64`), and `test-rules.sh`.
The rules test refuses a promtool that answers another version than `test-rules.sh`'s `PROMTOOL_VERSION=`, so a row at another version fails it in CI.
The expression test parses with the PromQL parser of the same release (below), and `TestThePromQLParserIsTheReleaseOfThePromtoolRow` holds the parser's module version at `v0.<minor+300>.<patch>` of the row's version, `v0.316.0` for `v3.16.0`.

## The check module

`check/` is a Go module of its own, `github.com/sjawhar/envoy/alerts/check`, with its own `go.mod` and `go.sum`.
Its tests read the rules file and render it afresh with `alertrules`, so they hold the source and not only the committed render, and parse each rendered expression with `github.com/prometheus/prometheus/promql/parser` at `v0.316.0`.
They read the rule tests, the promtool row of `.github/ci-tools.yaml`, and the series that the listener, the probe, the read service, the role service and fan-out serve, by their paths in the tree: `testdata/served-series.txt` of `cmd/listener`, `cmd/envoy-probe`, `cmd/catchup`, `internal/roleservice/server` and `cmd/fanout`.
`TestTheListenerServesEverySeriesOfItsList`, `TestTheProbeServesEverySeriesOfItsList`, `TestTheProgramServesItsHealthAndEverySeriesOfItsListAndStops`, `TestTheRoleServiceServesEverySeriesOfItsList` and `TestTheProgramCopiesOnTwoSetsOfServers` write them under `-update` from the program's own `/metrics`: each `# TYPE` line, and the name and labels of each sample that carries labels.

- `TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter`: each selector names its series by exactly one `__name__` matcher, an equality, each sample name an expression selects is served by the listener, the probe, the read service, the role service or fan-out, or is `kube_deployment_spec_replicas` or `kube_deployment_status_replicas_available`, and the test names each one it misses; a histogram's `# TYPE` family contributes only its `_bucket`, `_sum` and `_count` sample names, never the bare family name.
  Each value a label matcher of a selector selects or excludes is that label's value on a listed sample of the series, a sample without the label reading as empty: an equality or inequality matcher names its one value, and a regular expression the values `labels.Matcher.SetMatches` lists for it, `lost` and `repair` for `reason=~"lost|repair"`.
  A matcher on a label the scrape adds rather than the process (`project_id`, `location`, `cluster`, `namespace`, `job`, `instance` and `pod`, Managed Prometheus's target labels) is not read against the lists, which hold the process's own labels only.
  No list holds the labels of these two, which kube-state-metrics serves: a matcher of them may name `deployment` or a label that the scrape adds, whose values the test does not read, and the test refuses every other label.
  The test names each matcher whose value no listed sample carries, so a value renamed in code fails it once the served-series test writes its list again, and refuses a regular expression whose values that cannot list, such as `.+`.
  Each value of `outcome` that an input series of the rule tests names is one that a listed sample of the series carries, so a rule cannot go blind where an outcome is renamed.
  Each number an expression compares with is a parameter, found by a second render that gives each parameter a marker value, and the production render compares with that parameter's production value.

- `TestEveryRuleAggregatesAwayTargetLabels`: no result of an expression keeps `pod` or `instance`.
  It reads only the forms the rules write (`sum`, `min`, `max`, `avg`, `count` or `group` by labels that name neither, `absent` and `absent_over_time` of a selector, `time()` and numbers, and an operation of two such forms, whose result carries no label that neither side has), and refuses any other form as one it cannot show to drop them.
  In a rule with a `for` it also refuses an `absent` or `absent_over_time` beside `or` that no aggregation takes the labels from.
  A stack adds `project_id`, `cluster` and `namespace` to each selector, and such a function copies them into its result, so an alert that changes from one side of the `or` to the other would start its `for` again.

- `TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot`: the rule tests above, each group of one program's series at that program's interval; for each threshold a `promql_expr_test` of the compared expression past the production value where the alert fires, after an empty alert list at every evaluation before, and one at the production value where the alert list is empty.

- `TestThePromQLParserIsTheReleaseOfThePromtoolRow`: the parser the test binary links is the release of the promtool row's version.

The parser cannot enter the envoy module.
Prometheus `v0.316.0` requires later versions of modules the envoy module shares, `github.com/Microsoft/go-winio`, `github.com/docker/go-connections` and `github.com/klauspost/compress` among them, and Go's version selection would raise each of them in every envoy, daemon and infra binary.
So the check module requires the parser, and `github.com/sjawhar/envoy` with `replace github.com/sjawhar/envoy => ../..`.
It compiles only `alertrules`, the parser and the packages the parser imports, so the versions its own graph selects reach no other binary, and the envoy, daemon and infra modules require nothing new.
It is in no `go.work`, so its commands run with `GOWORK=off`.
`//bazel/go:check_go_work_sum` fails when `GOWORK=off go mod tidy -diff` would change its `go.mod` or `go.sum`, as it does for each module of the root `go.work` that commits a `go.sum`.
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

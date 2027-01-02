# Session mail

`envoy-admin session report` asks the read service what waits for one session and why.
`envoy-admin session give-again` asks it to mark handled messages for delivery again.
`envoy-admin session set-place` asks it to repair a session's record whose place is wrong.
All three use the operator's login; none reads a mailbox or edits a store.
The read service and the rights for these requests must be deployed before these commands can answer.

## Read a report

```sh
envoy-admin session report session-example --servers tls://hub.example.test:4222 --token-file /run/operator/token
```

`--token-file` names the operator's platform identity token for the hub's sign-in service.
Keep the token in its file, and use the operator identity configured by the deployment.
`--servers` takes `nats`, `tls`, `ws` and `wss` URLs with a host and with no credential or query.
Use `tls` or `wss` unless the link to the hub is encrypted already: with `nats` the token is encrypted only where the hub demands it, and with `ws` never.
The command waits 15 seconds for each answer.
No answer is an error, not an empty mailbox.

Read `unread` first: it names facts the service could not read.
A missing field is unknown, never zero.
`waiting` and `oldest` also stay unknown when the stored place belongs to another mailbox identity or `place_wrong` holds, even with an empty `unread` list.
`waiting` counts the mailbox numbers above the place, excluding expired, refused and confirmed-lost copies.
They can include copies hidden by rights and entries for a gap.
`at least` means the place is below the newest 256 copies that fan-out's row lists, so more may wait.
`log_may_hold_more: true` means mail may remain in the log without a mailbox copy yet.
The oldest copy is the oldest that may go out, with its time when the service has fetched it.
Where fan-out's row does not reach down to it and the service has not fetched it, `oldest` is absent.
An `old_copy` entry in `unread` says why either is missing, or that a stretch in `given_again` waits for such a copy, and calls for another report after 30 seconds.

`at_host` lists the message ids and numbers of copies that the host has and has not confirmed.
Some of them can be handled already, behind one that is still open.
A copy with only `session` and `seq` could not be read just now.
`refused_above_place` lists refusals above the place; older refusals are absent from this report.
Their records remain on the dead-letter subject for 72 hours, which this command does not read.
`withheld_newest` and `passed_unseen` identify copies withheld by the session's rights.
The command prints no message text, topic or sender, including from unexpected answer fields.
`given_again` lists progress through each mailbox's open stretch; `next` is its next number, and an empty list means none is open.
`fanout` lists each involved slice with its sessions, since a replaced session's copies are made in that session's slice.
`late` counts unconfirmed late copies.
Each long list shows at most 256 entries, and the field whose name ends in `left_out` beside it counts the others; of the gaps the losses come first.
`reasons_left_out` appears only where reasons that speak of other sessions are left out.
Each gap can have fan-out's `reason`; an unknown word is printed unchanged.
An empty list of reasons means nothing holds mail back only while `unread` is empty too.
`not_known_here` means no store knows this name.
Reasons for a replaced mailbox keep its `session`.
A reason whose `seq` is at or below the handled place speaks of the stretch in `given_again`, and appears only where no waiting mail of that mailbox is held up.
A request with a missing or wrong rights header cannot appear in `reasons`, since nothing of it is stored; the service's log names it.

| Reason | Meaning and next action |
| --- | --- |
| `away` | No heartbeat for 300 seconds. Without `since`, it stopped by itself or more than an hour ago. Check the runtime that owns the session, then repeat the report after it starts. |
| `replaced` | Mail goes to the session in `by`; run the report for it. Without `by`, the chain leads nowhere and mail remains here. With `record` in `unread`, a missing `by` says only that the chain could not be read. |
| `old_path` | Its move record says that it went back to the path `legacy`, on which nothing delivers mail. Each of its calls for mail gets `unavailable`. [Give the agent a new session](#give-an-agent-a-new-session). |
| `moving` | Its move record is open, and no program closes it. Each of its calls for mail gets `unavailable`. [Give the agent a new session](#give-an-agent-a-new-session). |
| `move_unknown` | Its move record says `unknown`, or is missing although its list or its sign-in names a move. Each of its calls for mail gets `unavailable`. [Give the agent a new session](#give-an-agent-a-new-session). |
| `no_list` | No topic list counts. `direct_mail` says whether direct mail is still copied. Check the session's sign-in and list requests. |
| `list_writing` | Its list is being written or restored. After a loss, `log_behind` says how many messages the log must still store before the list can return; any stored message counts. Repeat the report after the service finishes. |
| `fanout_still` | The slice says it stopped, or has not written its place for 60 seconds despite later mail. Without `why`, no owner runs or it hangs. Otherwise read `why` and check the slice's health and damage alarm. `mailboxes_full` calls for the store's capacity procedure. |
| `fanout_behind` | The slice's lag is above 60 seconds. Compare successive reports and inspect the slice. |
| `session_behind` | Fan-out put this session aside. Check its reported `log_seq`, `lag_ms` and `since`, and the oldest waiting time. |
| `newest_not_there` | The row names a copy above the store's last number or belonging to another session. Follow the damage alarm's recovery procedure. |
| `right_unread` | A right needed for the next copy cannot be read. Restore that read before judging the copy. |
| `copy_unread` | The next copy cannot be read and a server still must be asked. Follow `server_not_asked` below if it persists. |
| `copy_too_young` | A missing copy is younger than 71 hours; a server may have lost files. Stop fan-out and follow the store's loss-recovery procedure. |
| `hidden_by_rights` | Rights hide everything that waits. Review the session's current rights through their owner. |
| `no_mail_program` | A program runs for this session, but none reads session mail. Start its supported mail-reading program. |
| `no_connection_end` | The service cannot learn when its connection ends and withholds text. Restore that connection-lifecycle check. |
| `old_mail` | The reader of old copies must fetch the next copy. Repeat the report after 30 seconds. |
| `reader_silent` | The consumer of the reader of old copies gives no answer or is not there. Only the replica that reads old copies can say so; a report from another one has `old_copy` in `unread` alone. Follow [`envoy_catchup_reader_silent`](../alerts/README.md#envoy_catchup_reader_silent). |
| `host_busy` | The host already has every waiting copy and has not confirmed them all; some can be handled already, behind an open one. Check its work before giving anything again. |
| `own_mail_waits` | Its own mail waits behind the named replaced session, for at most one minute from the handover. Repeat the report after that session's mail is handed out. |
| `list_unchecked` | The records have a new identity and the copied list has not been compared with the log. Wait for the service's comparison, then repeat the report. |
| `whole_list_wanted` | The log and records lost the newest list and the program has not sent its whole list. Check the session's running library, then repeat the report after it signs in. |
| `no_row` | A list stands but fan-out has no row for it. Check the slice and repeat the report. |
| `gap_not_written` | A gap is owed but its record cannot be written, so no page goes out. Restore the session-record writes before retrying the report. |
| `newer_record` | The named session's record is newer than this service understands. Run a compatible read-service build. |
| `look_open` | The service waits for mail of the named session while it is still live; other mail goes on. Repeat the report after that session ends. |
| `place_wrong` | The record of the session named in the reason is wrong. [Set its place](#set-a-wrong-place) with that session's id. |
| `build_refused` | The hub's build is refused. Deploy the supported hub build before mail can go out. |
| `store_settings` | The session-record store has undeclared settings. Correct them through the store's provisioner. |
| Any other word | Keep the exact word with the session id when investigating. A new reason does not make this command discard the report. |

## Give handled mail again

```sh
envoy-admin session give-again session-example --since 2026-12-28T00:00:00Z --servers tls://hub.example.test:4222 --token-file /run/operator/token
```

`--since` is an RFC 3339 time for when the log stored the messages.
An earlier time is limited by the service to the last 72 hours.
The service marks one stretch, from `from` through `to`, whose upper bound is the handled place.
It reads no copy to do so, and the range length is never a count of messages that will be delivered.
The answer's `given_at` identifies this request.
`ends_open: true` says the new stretch replaced an unfinished earlier request.

`--mailbox session-before` selects a session this session replaced, for mail that came from it.
That stretch runs from behind the earlier session's own handled place to the place this successor reached for it.
`nothing` means no copy was handled.
On `replaced`, report on the named successor; `not_replaced` means the selected mailbox does not lead here.
`old_path` means that its move record says it went back to the path `legacy`.
A try that gets one of these four answers, or `not_known_here`, has marked nothing.
The stretch belongs to its mailbox: if the session is replaced, the next one in the chain gets the rest.
If `--mailbox` names a replaced session that wakes, the stretch ends because that session reads from its own place.

The copies come in order of their numbers, behind mail that was missed.
Copies older than the newest 256 wait for the reader of old copies.
Each is judged against present rights when delivered, and can be skipped for its age, the requested time, project removal or being an old daemon instruction.
A right that cannot be read makes the stretch wait, and so does a copy that no server has shown to be gone.
The report gives the reason, with a `seq` at or below the handled place; the mail above that place goes out all the same.
A stretch ends 72 hours after it was marked, whatever it still waits for: none of its copies is left by then.
There is no batch size or paging flag.

After `marked`, the command reads a report and prints `given_again.next`, and `away` when it holds.
Such a session gets the copies only at its next start while they remain, within the 72-hour retention.
If that report fails, or presence could not be read, the successful mark stays in output and the present state is unknown.
The command exits with a failed report's error; that error does not undo the mark.

If a give-again request has no answer, it may have taken effect.
The command prints its `request_id` before it sends the request, so the id stays on the screen when the command is killed.
In that case, repeat the same arguments with `--request-id` and that id.
Where the answer was lost, cut off, invalid, from a later version or `unavailable`, the command also prints the full command that repeats the same request.
It prints that for each repeat that fails, too.
A try that the command calls refused, for another reason than `unavailable`, or not sent has marked nothing.
That is true of this try alone: an earlier try with the same id may have marked the stretch.
So keep the id until the service answers a try.
While the id remains the mailbox's last id, it returns the same marking answer and begins nothing, even after the stretch finishes.
Leaving `--request-id` out is a new wish: it gets a new id and can start the stretch anew.
Only the mailbox's last id is remembered; an older id counts as a new wish.
The command never repeats a request automatically.

## Set a wrong place

```sh
envoy-admin session set-place session-example --servers tls://hub.example.test:4222 --token-file /run/operator/token
```

Use it only where the report has `place_wrong`, and for the session that the reason names, which can be a replaced one.
A place is wrong when it lies above every copy of its mailbox, so the session would wait for numbers that new copies reach only much later.

| Answer | Meaning and next action |
| --- | --- |
| `set` | The place now stands just below the first copy that is still stored. Everything that is still stored comes again, and the agent is told once that mail may be missing. |
| `right` | The place is not wrong now, so this try wrote nothing. A repeat after a lost answer gets this too. To show handled mail again, use give-again. |
| `not_there` | Fan-out names a copy that is gone and has not ended by age, so the store has lost something. This try wrote nothing. Follow the store's loss-recovery procedure first. |
| `not_known_here` | No store knows this name. This try wrote nothing. |

If a set-place request has no answer, the place may have been set.
The command says so, and the same command again tells how the place stands.
It needs no request id: a place that is right by then stays as it is.

## Give an agent a new session

A move record stands in the bucket `envoy_transfers` and has no end of life.
Where it keeps a session from its mail, nothing repairs it, so the agent goes on in another session.

1. Run `envoy-admin session report` for the old session and keep the output.
2. Start a new session for the agent.
   A new session has no move record.
3. Tell the agent that mail can be missing, and since when: the report names the oldest copy that waits.
4. Change nothing in the old session's record or path.

## Alarms

These are the session-mail service's alarm conditions.
Their rules arrive with the services that measure them.
For an alarm that names a session, first run `envoy-admin session report` for that id with the operator connection flags above.
For a fleet alarm, use an affected session from the service's logs.

| Alarm | What it means | Action after the report |
| --- | --- | --- |
| No presences are written | The service's own record is older than 90 seconds, or no replica reports its age. | Restore the service's presence writes. A report timeout is evidence of no answer only. |
| Too many heartbeats are refused | More than 5% of at least 20 heartbeats in 5 minutes fail. | Check sign-in, the hub and the service's refusal reasons. |
| Too many calls for mail fail | More than 5% of at least 20 calls of one kind in 5 minutes fail. | Check that call's service, rights and hub. A wait for old mail with a retry time does not count. |
| A session's mail waits | Its oldest owed copy is over 15 minutes old while its host is free. | Follow the report's reasons and compare the oldest time with the copies in `at_host`, which the host has not confirmed. |
| `place_wrong` | The wrong place persists for 1 minute. | [Set the place](#set-a-wrong-place) of the session that the reason names. Do not edit the record or use give-again as repair. |
| `newest_not_there` | The row's newest copy is above the store's last number for a minute, or the leader twice shows another session's copy there. | Stop fan-out and follow the store's loss-recovery procedure. |
| `list_foreign` | A newer unknown list entry stands in the log. | Check the list writer and store identities; follow recovery if writes were lost. |
| `list_passed_over` | Fan-out passed a list that remains in the log. | Check the slice and the service's repeated list write. Do not replace a list by hand. |
| `copy_too_young` | A copy below the retained first number is younger than 71 hours. | Stop fan-out and follow the store's loss-recovery procedure. |
| `copy_damaged`, `copy_beside_chain` | No server has a copy, or a copy is outside its chain. | Follow the store's damage procedure. An interior mailbox hole affects that copy; a hole in the log stops fan-out. |
| `server_not_asked` | For 2 minutes a server needed for a copy could not be asked. | Restore access to that server and repeat the report. Do not declare the copy absent. |
| `number_went_back` | A store returned a lower number under the same identity. | Stop fan-out and follow the store's loss-recovery procedure. |
| `reader_silent` | An old-mail request has no answer or its consumer is missing for 2 minutes. | Restore the old-mail reader and its consumer through their owner. |
| `build_refused` | The service cannot accept or read the hub build for 1 minute. | Deploy a supported hub build. |
| `store_settings` | The session-record store has undeclared settings for 1 minute. | Correct the settings through the provisioner. |
| `move_unknown` | A session's move record says `unknown`, or is missing although its list or its sign-in names a move. | [Give the agent a new session](#give-an-agent-a-new-session). |
| `value_too_large` | A session's record, or the names of the sessions it replaced, would no longer fit into one value. The write was not made, and the call was told to try again. | Keep the session id and its report for the read service's repair. A repeated call fails the same way while the value is too large. Do not edit the record. |
| `renewal_late` | No pass has gone through all lists for more than an hour, or no replica reports one: the passes stand still, or the log takes nothing. Every list ends after three days without these passes. | Restore the read service, its access to `envoy_session_records`, and the log's writes. The alarm ends with the next pass that goes through. |
| `list_old` | A list that must be renewed could not be, and the log last took it more than 48 hours ago. | Restore the log's writes within a day. Do not write a list by hand. |
| `handover_old` | A required handover has not been renewed for more than 48 hours. | Check the read service's list renewal, then report on the successor. |
| A fan-out slice stands still or falls behind | The log advances but that slice does not keep up. | Compare `fanout` in successive reports; clear damage or capacity problems before restarting. |
| A store reaches 70% or 90% | Retained data approaches its declared capacity. | Follow the store's capacity procedure before `mailboxes_full` stops new copies. |

## After a restore or a loss

Use the deployment's store-recovery procedure and its writer hold; these commands perform no restore.
Every recovery that may lose confirmed writes gives the restored stores new identities before readers resume.
Keep the hold until the required store checks and identity changes finish.
Never let two empty-disk servers outvote the server that still has the writes.
An empty-disk server joins automatically only while both others are up and current; admitting it by hand otherwise can lose confirmed messages.

1. Restore mailboxes and fan-out's bucket together. Their places return together, and fan-out copies what the log still holds. Hosts hide ids they already handled and confirm them again.
2. After a log restore, compare numbers only with that log's identity. The read service writes the newest lists from its copy again. Sessions hear a gap; repeated copies are expected.
3. After restoring session records, wait for the service to confirm their lists against fan-out. Until then `unknown` or retry is expected. Hosts and libraries restore their replaced-session links, and handled mail may return.
4. After restoring the private-project list, keep readers out and remove `synced`. Review the whole restored list, add missing private projects, and let Dispatch write the complete list and `synced` last before project mail resumes. A database restore never makes a project public by comparison.
5. Run reports for affected sessions. Check `unread`, store identities, oldest waiting times, gaps and unfinished ids. A copy absent from a read is not proof of expiry or loss. Do not use give-again until the stores are readable and their recovery is complete.

A session registered after a backup and ended before its restore can disappear from all records.
Later direct mail to it then has no mailbox and no recipient; a successor can miss it.
A session still running registers again at its next heartbeat.
[A session's mail path](../infra/docs/nats-hub.md#a-sessions-mail-path) says how to set the paths again after a restore of their database.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | A report or marking result was read successfully, or the place is set or right. |
| 1 | The request was refused or was not sent, give-again could not mark the stretch, or set-place answered `not_there` or `not_known_here`. |
| 2 | Arguments are wrong; no service request was sent. |
| 3 | The request was sent, but no answer came: the wait ended, or the connection was lost. A give-again or a set-place may have taken effect. |
| 4 | The answer was cut off, incomplete or invalid. |
| 5 | The answer uses a status this build does not know; use a compatible command build. |

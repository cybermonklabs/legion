# Moving a session to the native path, and back

`envoy-admin session move` moves one session from the listener's path to the native one.
With `--to legacy` it takes the session back, as ["The way back"](#the-way-back) says.
It takes the session's place in the log and its topics along.
While a move is open nobody serves the session, and its mail is kept.
On the way back, a program that is still connected to the native path is served there until its logins end.

## Before a session is offered the native path

A session without a stored path goes to the path that its token names at its first sign-in at the hub.
If that is the native one, it goes there without a move, also while a listener serves it.
A listener that serves a session therefore has the old path stored for it, with each registration and each heartbeat.

- Every listener that serves sessions must run the release that does so, and every copy of the sign-in service must take it from each of them.
  A copy from before that release passes over it in silence.
  A listener whose account lacks the right counts it on `envoy_listener_serves_untold_total`, so that metric must stay 0.

- Offer a session the native path only once its path is stored: `GET /v1/nats/sessions/<session>/path` answers `legacy` and not `none`.
  This holds until new sessions begin on the native path by themselves.

- The session's program must reach the listener with the session's own token, and not with a shared one (`ENVOY_TOKEN`).
  A request with a shared token stores no path.
  For such a session the listener looks only every five minutes whether it has signed in on the native path, so both paths can serve it for that long and its mail can come twice.
  Where the command answers `no_path`, a registration with the session's own token ends that too, and not only a sign-in.

## Before a move

The command needs the platform identity token of the tool that moves sessions, which only an administrator can get.
The hub gives that login the grant `natsgrant.SessionMove`, and the sign-in service admits it by its `session-move` entry.
The sign-in service must offer the native path to the session, and the session's program must have said that it can run it.
The records of moves (`KV_envoy_transfers`) must exist, and the listeners must be able to read them.
On the servers that hold the log, `envoy-infra topology apply` makes that store once each auth service that answers them runs a release that declares it.
Every running listener of the stack must have the release in which the listener heeds these records: without it nobody deletes the old consumer, and the move goes back or stays open.
Before a session that follows `notifications.envoy.github_rate.…` moves, the stack must run a release whose mail service delivers that lane.
Open no move while the alarm for a listener's scan of these records fires: a listener that has not seen the record of a session can make a consumer for it beside the new side.

First run the command with `--check`.
It writes nothing, and it prints everything that stands against the move or `could start`.
It also asks the hub whether the login may write the records, with a write that the hub never stores.

```sh
envoy-admin session move session-example --to native --check \
  --servers tls://hub.example.test:4222 \
  --sign-in-url https://sign-in.example.test \
  --token-file /run/session-move/token
```

A session that holds a role stays until the role service serves that role.
Name such roles with `--served-roles`, with commas between them, or write `all` where the role service serves every role.
The flag belongs to one run, so give it again when you run the same command again.

A session that follows a controller's notice lane stays while the log holds messages on that lane.
Each count holds only for the moment of its read, and nothing stops a daemon that goes on writing to the lane during the move.
So first upgrade each daemon that writes to it, and then wait until its messages have expired.

## Several moves at the same time

Move at most 100 sessions at the same time, each with its own run of the command.

Write the ids of the sessions in a file, one for each line, and start the runs together:

```bash
mapfile -t sessions <sessions.txt
runs=$(mktemp -d)
for n in "${!sessions[@]}"; do
  echo "$runs/$n.progress has the progress of ${sessions[n]}"
done
for n in "${!sessions[@]}"; do
  (
    envoy-admin session move --to native \
      --servers tls://hub.example.test:4222 \
      --sign-in-url https://sign-in.example.test \
      --token-file /run/session-move/token \
      -- "${sessions[n]}" >"$runs/$n.result" 2>"$runs/$n.progress" </dev/null
    echo "${sessions[n]} ended with $?" >"$runs/$n.end"
    cat "$runs/$n.result" >>"$runs/$n.end"
    cat "$runs/$n.end"
  ) &
done
wait
```

This first prints which file has the progress of each session, and then the exit code and the result of each run as soon as it ends.
A session without an exit code still moves, and a move can wait without a limit for the delete of the old consumer.
Its file says what the run waits for, and for a wrong call, which ends with 2, what was wrong.
Act on the exit code and the result as ["How it ends"](#how-it-ends) says.
For 75 that is mostly to run the same command again.
A run can end with 0 and still leave a topic behind, and no later run of the command prints that topic again.

After the end of its move, a session's program can still ask the listener for the old path, until it has changed to the new one.
Each time the listener refuses it with `path_elsewhere`, or with `path_too_old` where the program cannot take its mail on the new path.
If a program still does so more than 30 minutes after the end of the move, the alarm `envoy_session_move_program_left_behind` fires: the program gets no mail.
Start the agent's program again.
["Alarms"](#alarms) says how to find the session.

## A move

Run the same command without `--check`.
Progress goes to stderr, and the result to stdout.

1. The command writes the open record.
   From then on the listeners stop serving the session.

2. It asks the sign-in service for the native path, and waits up to 12 minutes until the session's old logins have ended.

3. It reads the place and the topics, and stores both in the record.
   From then on the move goes only forward.

4. A listener deletes the old consumer, and the command closes the record.
   Where the listener does not take the consumer for the session's own, it keeps it, and the progress names the cause.

The output lists the topics that the new path refuses.
A name with other characters than those of an ordinary topic stands in quotes, and each character outside plain ASCII is written as an escape.
The new side starts after the place that the output names.
`place: unknown` means that no server record gave the place: the new side starts at the oldest kept message, and messages may be missing.

Where the hub names an end of the log before the session's place, the command waits about 2 minutes, with `--check` too, and says so.
A server of the hub can answer with an old state of the log, and only later answers show whether the log lost messages.
If it did lose them, the output says `place: unknown`.

With three copies of the log, a server can move the old consumer past messages on its topics without a delivery, for example on a topic that the session added later.
Then the new side starts right before the first of them, so the session can get messages from before it followed that topic.
If the hub lost messages and the log has grown past the session's place since, the output does not say that messages are missing.

You can stop the command at any time, and run the same command again: it goes on from the record.
Before it ends, a stopped run reads the record once more and says what stands there.
A second run takes over from the first one, which then ends and names it.

## The way back

`--to legacy` takes a session from the native path back to the old one.
The session goes on from the place up to which the native path has settled all of its mail.
It needs a hub with one account or with [the layout `native`](../infra/docs/nats-hub.md#the-layout-of-new-servers): with the other layouts the read service answers no session, so none is on the native path.

Before you take the first session of a stack back:

- Every running listener of the stack must have the release that brings `--to legacy`.
  An earlier one does not take a session back.

- The service that admits logins at the hub must have that release too.
  Otherwise the hub refuses the command's reads of fan-out's store and of the session's record, and the command refuses with `no_right`.

- Every copy of the read service must be 98.0.0 or later and answer `move_end`.

- Where the native path has servers of its own, they must have restarted once with that release's accounts, which bring one for the tool.

First run the command with `--check`, which writes nothing and ends with `could go back` or with the reasons against it:

```sh
envoy-admin session move session-example --to legacy --check \
  --servers tls://hub.example.test:4222 \
  --native-servers tls://native.example.test:4222 \
  --sign-in-url https://sign-in.example.test \
  --token-file /run/session-move/token
```

`--native-servers` names the servers of the native path where it has its own.
Without the flag the command looks for everything at `--servers`.

Then run it without `--check`:

1. The command writes the open record, and asks the sign-in service for the old path.

2. It waits up to 12 minutes until the session's logins for the native path have ended.

3. It reads where the native path stopped, and stores the place and the topics.
   Where it cannot read the stores of the native path, it tries for 15 minutes, and then goes on without them.
   With `--without-stores` it goes on at once.
   Then the result can say `place: unknown`.
   Where it cannot read the log, it waits.

4. It asks the read service to end the session's list, counts what stays behind, and closes the record.
   From then on the listeners serve the session.

5. It waits up to 30 minutes until the session's consumer stands again, which a listener makes once the session's program is connected.
   Then it compares whether the native path had read everything in the log.

The result says `handed back`, and these lines can stand below it:

| Line | What it says | What to do |
| --- | --- | --- |
| `place: unknown` | Nothing gave the place, so the old path starts at an earlier one or at the oldest kept message. Mail can come again, and messages may be missing. | Nothing: the agent is told. |
| `messages may be missing since …` | The native path lost mail of the session, or may have. | Nothing: the agent is told. |
| `topics: nobody knows any longer …` | The list of the session's topics has left the log, such as after an absence of more than 72 hours. The old path serves the topics from before the move to the native path. | Nothing: the agent is told to check its topics. |
| `topics: legacy does not bring …` | The session follows a topic that the old path brings to no session, such as `notifications.>`. The agent no longer follows it after the way back, and all its other topics go along. | Nothing: the agent is told to follow narrower topics. |
| `stays behind: …` | Unread mail that the old path does not bring, such as the agent's own on topics that it no longer follows, or the mail of its subagents or of sessions that it replaced. | Tell the person for whom the session works, if that mail matters. |
| `its mail went to …` | Another session has taken over its mail on the native path. | Nothing. |
| `owed: the end of its list on native` | The read service has not ended the list yet. | Run the same command again. |
| `owed: whether fan-out had read all` | The comparison is still missing. | Run the same command again before the time in the line. After it, the agent hears that messages may be missing. |

Where the servers of the native path cannot be read, the command refuses with `stores_unread` or `count_unread`.
Add `--without-stores` to take the session back all the same.
The command then knows only what the log says, so it can name less of what stays behind, and the agent may hear that messages are missing.
The log itself must be readable.

## How it ends

| Exit code | The first words | Who serves the session | What to do |
| --- | --- | --- | --- |
| 0 | `handed over` | The native path. | Nothing, unless a line `left behind` stands below it. The same command again prints the same first line. |
| 0 | `handed back`, `legacy serves` | The old path. | Nothing, unless a line below it says so. |
| 0 | `could start`, `could go back`, `open`, `could write` | The answer of a dry run. | Run the command without `--check`. |
| 0 | `written anew` | The old path. | Offer the session the native path, and then move it. |
| 1 | `refused` | The side that the line names. This call wrote nothing. Where the line says that a move can be open, nobody may serve the session. | Act on the reasons below it. |
| 1 | `given up` | The side that the line names. The sign-in service refused the change. | Act on the reason, and run the command again. |
| 1 | `went back` | The old path. | Act on the reason, and run the command again. |
| 2 | A wrong call | As before. | Correct the call. |
| 75 | `handed back`, with a line `owed` | The old path. | Run the same command again. |
| 75 | `handed back`, with the line `nobody could read whether its list on native has still ended` | The old path. | Run the same command again. |
| 75 | `still open` | The side that the line names, or nobody. | Act on the reason if one is there, and run the same command again. |
| 75 | `taken over` | The side that the line names. | Read the output of the run that it names. |
| 75 | `stopped` | As before. The record was read, and no move is open. | Run the same command again. |
| 75 | `not known` | Perhaps nobody: the record could not be read, or it does not show the last write. | Act on the reasons, and run the same command again. It says whether a move is open. With `later_version`, only the version of the command that wrote the record says so. |

A line `left behind` names a topic that the native path does not bring, and in brackets the reason from the table below.
It stands only where the old path of the stack ended during the move, so that the session could not go back.
Act on the reason, and then let the session follow the topic again.
Only the run that stored the place names these topics.

A move to the native path turns back by itself where it cannot read the place and the topics for 15 minutes, where the log was replaced, and where a topic or a role came in that stands against the move.

## Alarms

| Alarm | What it says | What to do |
| --- | --- | --- |
| `envoy_session_move_unfinished` | For more than 30 minutes a move has stood open, a record has not said which side serves its session, or a session that came back still owes the end of its list on the native path. | The listener's log names the session, in the line `the record of a session's moves holds the session back` or `a session came back, and the end of its list on the new path is still owed`. Run the same command again, and act on its reasons. |
| `envoy_session_move_went_back` | In the last hour a move to the native path went back to the old path. A move to the old path that somebody ordered does not count. | Read the reason in the output of the run. Move no other session until you know that the reason is not theirs too. |
| `envoy_session_move_scan_stopped` | A listener has not read all records for more than 10 minutes. | Open no move. Look at the listener's log for the cause: the hub, the listener's right to the records, or a record that the store does not return. |
| `envoy_session_move_program_left_behind` | A program of a session has asked for the old path within the last 5 minutes, although the session's move to the native path ended more than 30 minutes ago. It gets no mail. | The listener's log names the session, in the line `a program of a session still asks for the old path, long after the session's move to the new path ended`. Start the agent's program again. If the alarm stays on after that, the program is too old for the native path: install its newest release, and start it again. |

## Reasons

| Reason | What to do |
| --- | --- |
| `not_offered` | Offer the native path to the session in the stack's settings. |
| `program_too_old` | Start or update the session's program. A move to the native path that turns back stays open until the program can run the old path. |
| `no_path` | The session has never signed in, or not for a long time. Let it sign in. |
| `old_path_ended` | The stack has ended the old path, so no session goes back to it. |
| `session_ended` | There is nothing to move. A session that never moved gets the native path at its next connection, where its program can run it and new sessions get that path. One that had gone back to the old path gets no new one: start a new session in its place. |
| `sign_in_too_old` | Update the sign-in service. |
| `not_operator` | Give the login its `session-move` entry at the sign-in service. |
| `service_ended` | An operator has ended this pod or its account's tokens. Run the command in another pod or with a newer token. |
| `no_right` | Give the login the grant `natsgrant.SessionMove` at the hub. |
| `no_hub` | The hub did not answer or refused the login, so the record was not read. Check `--servers` and the token, and run the command again. |
| `record_unread` | The hub did not answer the read of the record. Run the command again. If it stays, look at the hub. |
| `write_unanswered` | The hub did not answer the write of the record, and the write can still go through. Run the command again. |
| `no_records` | Make the bucket of the records with the deployment's provisioner. |
| `record_not_returned`, `record_gone` | The store is damaged. Recover it before you move a session. |
| `damaged_record` | Do what the line says. Only the record of a session that has never moved can be written anew. For any other session, go on with ["A record that cannot be repaired"](#a-record-that-cannot-be-repaired). |
| `unknown_record`, `record_disagrees` | A recovery is not finished, the session's record is missing, or its path was changed without this command. Go on with ["A record that cannot be repaired"](#a-record-that-cannot-be-repaired). |
| `no_recorded_move` | Where the first line says that the path that you asked for serves the session, there is nothing to do: the session is there already. Where the first line says that the sign-in service names one path and the record another, go on with ["A record that cannot be repaired"](#a-record-that-cannot-be-repaired). |
| `record_readable`, `no_record` | The record is not damaged. Run the command without `--rewrite-record`. |
| `later_version` | Use the version of the command that wrote the record. |
| `list_too_large` | Let the session follow fewer topics. |
| `only_old_path` | Wait until the native path brings the topic, or let the session stop following it. |
| `holds_role` | Name the role with `--served-roles` once the role service serves it. Where the line says that `--served-roles` cannot name a role, let the session stop following that topic. |
| `controller_lane` | Upgrade the daemon that writes the lane, and wait until its messages have expired. |
| `topics_unread` | The session's row of topics is missing or damaged, and its old path has ended, so the move stays open. Repair the row that the line names, and run the same command again. |
| `consumer_changes`, `old_side_unread` | Run the command again. If it stays, look at the listener and the hub. |
| `other_path`, `path_disagrees` | Another request has changed the session's path. Set the path that the line names, as "Setting a path by hand" says, and run the same command again. |
| `stores_unread`, `count_unread` | Look at the servers of the native path and at `--native-servers`, and run the command again. To go back all the same, add `--without-stores`. |
| `mail_on_the_way` | Run the command again at the time in the line, and first let the agent read its unread direct messages. Until then fan-out can still bring the session the mail that waited for its first sign-in, and the native path goes on serving it. The old path starts at the first list of a session that began on `native`, so waiting mail that the agent has not read stays behind, and the agent hears that some may be missing. So take back a session that began on `native` only if it has to leave the native path, and only after its agent has read its unread direct messages or you have given them to it. A session that came from `legacy` can go back at any time. With `--without-stores` the session goes back at once, and that mail stays behind too. In a log that has lost its end the agent can get it twice instead. |
| `log_unread` | Look at the hub that `--servers` names, and run the command again. Without the log nobody knows where the old path starts. |
| `bad_request` | Use the version of the command that belongs to the read service. |
| `id_too_long`, `id_has_slash` | The old path cannot carry this session's id. The session stays on the native path. |
| `log_replaced` | The log was restored during the move. Run the command again. |
| Another word | The command has no advice for it: most come from the sign-in service. Keep the output, and give it with your question. |

## Setting a path by hand

Do this only where the command asks for it.
The operator's entry of the sign-in service may send these requests, each with the platform token of its login.
[The hub's page](../infra/docs/nats-hub.md#a-sessions-mail-path) describes them in full.

1. Read the session's `path` and `link` with `GET /v1/nats/sessions/<session>/path`.

2. Send `PUT` to the same address, here for the native path:

   ```json
   {"transfer": "<id>", "from": "legacy", "to": "native", "after": "<link>"}
   ```

   `transfer` is a new id of 32 lower-case hexadecimal characters, such as `openssl rand -hex 16` gives, and `after` is the `link` that you have read.
   For the old path, exchange `legacy` and `native`.

3. After `change_open`, wait until 12 minutes have passed since the last change, and send the same request again.
   After `other_path`, begin again with the first step and a new id.

4. Where the command names two paths, do this for each of them in turn.

5. Run the same command again.

## A damaged record

A damaged record says nothing about who serves the session, so the listeners make nothing new for it.
The record of a session that has never moved can be written anew:

1. End each run of the command for the session.

2. Take the session out of the offer of the native path, and wait until no pod of the sign-in service has the old offer.

3. Run the command with `--rewrite-record`.
   It moves nothing, and writes that the old path serves the session.

4. Offer the session the native path again.

## A record that cannot be repaired

No command repairs these records yet: one with `unknown_record` or `record_disagrees`, one with `no_recorded_move` where the sign-in service names another path than the record, and a damaged one of a session that has moved.
Give the agent a new session instead:

1. Run [`envoy-admin session report`](session-mail.md#read-a-report) for the old session, and keep the output.
   It says what waits for the agent, and with `oldest` since when.

2. Start a new session for the agent.
   It has no record of a move, so nothing of the old record holds it up.
   The agent loses its conversation.

3. Tell the new session that mail may be missing, and since when.
   Where the report gives no time, name the last time at which the agent is known to have got mail.

4. Change nothing in the old session's record or path.

Where the old record cannot be read, says `unknown` or holds an open move, the alarm `envoy_session_move_unfinished` goes on for it.
While it does, it does not fire anew for another session, so look in the listener's log for the sessions that it names.

## After a restore of the sign-in service's database

The restore loses each change of a path since the backup.
[The hub's page](../infra/docs/nats-hub.md#a-sessions-mail-path) has the steps, under "After a restore of the database that holds the paths", and a table that says for each session which request to send.
No command sends these requests yet: the operator sends them by hand, one for each session that the table names.

A way back that was open at the restore names the old `link` in its record, and the sign-in service refuses that one for good.
The same command still takes this session back:

1. Set the session's path by the hub page's table.
   Skip that page's step for open records: this record needs no new `link`.

2. Run the same command again once all steps of that page are done.
   If the sign-in service had changed the path before the restore, the command goes on to the end.
   Else it says `given up` with the reason `other_path`, and closes the record.
   Run it once more then, and the session goes back.

Give this agent a new session, as the section above says, only if the command refuses with `record_disagrees` after that.

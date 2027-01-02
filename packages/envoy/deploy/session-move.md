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

Move at most three sessions at the same time, each with its own run of the command.
A session counts from the start of its move until its program has changed to the new path, which can be later than the end of the move.
For that long the session's client goes on asking the listener for its old path, and each time the listener refuses it with `path_elsewhere`.
That is about 27 refusals in 10 minutes for one session, and the alarm `envoy_registration_refused` fires above 100 for one cause: three sessions stay below it, and four do not.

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

### Where the agent does not answer afterwards

Write to the agent once the move is over.
If it has not answered after five minutes, read [the report](session-mail.md#read-a-report) of its session:

```sh
envoy-admin session report session-example \
  --servers tls://native.example.test:4222 \
  --token-file /run/operator/token
```

`--servers` names the servers of the native path here, where it has its own.
With the address of the old ones, the command says `the read service does not answer` and ends with 3, though the service runs.
The token is the operator's, and not the one of the tool that moves sessions.

| The report says | What it means | What to do |
| --- | --- | --- |
| `no_list` | The native path has no list of the agent's topics, so it makes no copies of their mail. So `waiting: 0` says nothing about that mail, and `log_may_hold_more: true` is the sign that some can wait. | Start the agent once more. If it has not answered five minutes later either, take the session [back](#the-way-back). |
| `nothing holds it back`, with mail that waits | The read service has the mail, and the agent does not fetch it or does not get the answer. | The same. |
| `old_mail`, whatever stands beside it | More than 256 messages wait for the agent, or the next one has become old, and the agent gets none of them until the replica that reads [old mail](../cmd/catchup/README.md#old-mail) has read on. | Do not start the agent again, since that does not help. `envoy_catchup_duty_held{duty="backlog"}` has to be 1 in one replica of the read service. Where it is 0 in each, give a replica `ENVOY_CATCHUP_OLD_MAIL_GIB` and the memory for it, and the mail goes on by itself. If the agent still has no mail after 15 minutes, take the session [back](#the-way-back). |

A session that has not moved also shows `no_list`, and there it means nothing.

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
| 0 | `could start`, `could go back`, `open` | The answer of a dry run. | Run the command without `--check`. |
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

## Reasons

| Reason | What to do |
| --- | --- |
| `not_offered` | Offer the native path to the session in the stack's settings. |
| `program_too_old` | Start or update the session's program. A move to the native path that turns back stays open until the program can run the old path. |
| `no_path` | The session has never signed in, or not for a long time. Let it sign in. |
| `sign_in_too_old` | Update the sign-in service. |
| `not_operator` | Give the login its `session-move` entry at the sign-in service. |
| `service_ended` | An operator has ended this pod or its account's tokens. Run the command in another pod or with a newer token. |
| `no_right` | Give the login the grant `natsgrant.SessionMove` at the hub. |
| `no_hub` | The hub did not answer or refused the login, so the record was not read. Check `--servers` and the token, and run the command again. |
| `record_unread` | The hub did not answer a read of the record or a write to it. Run the command again. If it stays, look at the hub. |
| `write_unanswered` | The hub did not answer the write of the record, and the write can still go through. Run the command again. |
| `no_records` | Make the bucket of the records with the deployment's provisioner. |
| `record_not_returned` | The store is damaged. Recover it before you move a session. |
| `record_gone` | The store is damaged. Recover it, and then [repair the record](#repairing-a-record). |
| `damaged_record`, `unknown_record`, `record_disagrees` | The record does not say which side serves the session. [Repair it](#repairing-a-record). |
| `no_recorded_move` | Where the first line says that the path that you asked for serves the session, there is nothing to do: the session is there already. Where the first line says that the sign-in service names one path and the record another, [repair the record](#repairing-a-record). |
| `later_version` | Use the version of the command that wrote the record. |
| `list_too_large` | Let the session follow fewer topics. |
| `only_old_path` | Wait until the native path brings the topic, or let the session stop following it. |
| `holds_role` | Name the role with `--served-roles` once the role service serves it. Where the line says that `--served-roles` cannot name a role, let the session stop following that topic. |
| `controller_lane` | Upgrade the daemon that writes the lane, and wait until its messages have expired. |
| `topics_unread` | The session's row of topics is missing or damaged, and its old path has ended, so the move stays open. Repair the row that the line names, and run the same command again. |
| `consumer_changes`, `old_side_unread` | Run the command again. If it stays, look at the listener and the hub. |
| `other_path`, `path_disagrees` | Another request has changed the session's path. Set the path that the line names, as "Setting a path by hand" says, and run the same command again. |
| `stores_unread`, `count_unread` | Look at the servers of the native path and at `--native-servers`, and run the command again. To go back all the same, add `--without-stores`. |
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

## Repairing a record

`envoy-admin session repair` makes a session serve again whose record is damaged or missing, says `unknown`, or is behind the sign-in service.
The path that the sign-in service names serves the session afterwards, and its agent keeps its conversation.
The command takes no side of its own: no flag names one, and none forces one.

It needs two tokens.
`--token-file` is the one of the tool, as for a move.
`--operator-token-file` is the one of the operator's entry at the sign-in service, since only the operator gives a path a new link.
With the new link, each request of an earlier run is void.
Each run asks for it once, and ends where it would need another one.

1. End each run of the command for the session.

2. Run the repair with `--check`, which writes nothing:

   ```sh
   envoy-admin session repair session-example --check \
     --servers tls://hub.example.test:4222 \
     --native-servers tls://native.example.test:4222 \
     --sign-in-url https://sign-in.example.test \
     --token-file /run/session-move/token \
     --operator-token-file /run/operator/token
   ```

   `--native-servers` and `--served-roles` mean the same as for a move.
   Add `--old-path-ended` once the stack has ended the listener's path.

3. Run the same command without `--check`.

Where the record shows that one side has the session's place already, the repair ends at once with `It goes on where it was.`
Else it goes on as a move, with the same steps and the same waits, and it only goes forward: where a move would turn back, it stays open and names the reason.
Its result has the same lines as the one of a move.

| Exit code | The first words | What to do |
| --- | --- | --- |
| 0 | `in order` | Nothing: the record is good, and nothing was written. |
| 0 | `would repair` | The answer of a dry run. Run the command without `--check`. |
| 0 | `repaired` | Nothing, unless a line below it tells you to tell the agent. |
| 1 | `would repair`, with `It would stay open for a person` | Act on the reasons below it first, such as with `--served-roles`. |
| 1 | `refused` | Act on the reason below it. The line says whether the path may have a new link and whether a record was written. |
| 75 | `still open`, `stopped`, `not known`, `taken over` | As [for a move](#how-it-ends), with the repair as the same command. |

Two lines ask you for an act:

```text
a letter about its way back may never have been sent. Tell its agent that messages may be missing
its mail on legacy does not come along. Tell its agent that messages may be missing
```

With the first, the session came back to the old path before, and nobody can tell whether its agent heard what stayed behind.
With the second, the session got the native path without a move, or gets it when it comes back since the old one has ended, while the old one could still have unread mail for it.
The same line comes with the label `tell` while the command runs, before it writes anything.
So keep the output of a run that ended early: once the record is good, the same command says `in order` and no longer names the line.
Send the agent a direct message that messages may be missing, with the time of its way back if you know it.

A way back that no store names any more can also be lost for a session that the native path serves now.
No line says so.
Its agent hears of it from its own program, if that program notices a change of the path by itself, and only for what happened since its first sign-in with such a program.

These reasons come from a repair alone:

| Reason | What to do |
| --- | --- |
| `sign_in_is_behind` | The record or the log names a later change than the sign-in service. That service was restored, so [give the paths back](#after-the-loss-of-the-sign-in-services-database) first. |
| `sign_in_unread` | The sign-in service does not answer, or it names no path because it is in the mode after a restore. In that mode, [give the paths back](#after-the-loss-of-the-sign-in-services-database) first. Else run the command again. |
| `path_unknown` | Run the release of the sign-in service that wrote the path. |
| `old_path_ended` | The newest change goes to the old path, which has ended, so nobody knows what came after. [Set the session aside](#setting-a-session-aside). |
| `list_damaged` | Use the newest version of the command, or recover the log. |
| `link_unanswered` | The answer to the request for a new link was lost or unclear, so the path may have one. Run the command with `--check`, which writes nothing, and then without it. |
| `other_path` | Another request changed the path while the repair ran. Do the same as after `link_unanswered`. |
| `other_runs` | End each other run for the session, and run the command again. |
| `not_as_listed` | The path or its link is another one than `--at-path` and `--at-link-sha256` name. The first line says what was written. Read both again and decide again, as [below](#repairing-from-a-list). |

### Repairing from a list

Where somebody decides on a repair first and a Job runs it later, give the command the path that the session had at that moment, and the SHA-256 of that path's link:

```sh
envoy-admin session repair session-example --at-path native --at-link-sha256 <sum> …
```

Never write the link itself on the list.
This prints the path and the sum, and not the link:

```sh
curl -fsS -H @<(printf 'Authorization: Bearer %s' "$(cat /run/session-move/token)") \
  https://sign-in.example.test/v1/nats/sessions/session-example/path |
  jq -r '.path, .link' | { read -r path; read -r link; echo "$path $(printf %s "$link" | sha256sum)"; }
```

A session whose `path` is `none` has no link, so nothing repairs it from a list.

Each time the run reads the path, it compares the path and the link's sum with the listed ones.
Then it sends exactly the link that it has read, and the sign-in service compares that one with the stored link in the transaction that writes the new one.
So one list gives a session one new link at most, also where the Job starts again after a lost answer or while its first request is still under way.
A session whose record is good ends as `in order`, whatever the list names.

After any other end than `repaired` or `in order`, run only `--check`, which takes the same two flags.
If the session still needs a repair, read its path and its sum again and put it on a new list.
No output of the command names a link.

## After the loss of the sign-in service's database

The sign-in service comes back with an empty database, and nobody loads a backup into it.
It then knows no change of a path any more, so a session that had moved would go to the old path, away from its unread mail.
`envoy-admin session repair --all` gives each moved session its path and its number back.
It takes them from the records and from the lists in the log.

1. Follow [the hub's page](../infra/docs/nats-hub.md#a-sessions-mail-path), "After a restore of the database that holds the paths", up to the step that sets the paths.
   That ends each run of the command, and brings every pod of the sign-in service into the mode after a restore.
   In that mode nobody signs in.

2. Run the command with `--check`, and read how many sessions get which path:

   ```sh
   envoy-admin session repair --all --check \
     --servers tls://hub.example.test:4222 \
     --native-servers tls://native.example.test:4222 \
     --sign-in-url https://sign-in.example.test \
     --token-file /run/session-move/token \
     --operator-token-file /run/operator/token
   ```

   Add `--old-path-ended` to this and each later run where the stack has ended the listener's path.

3. Run the same command without `--check`, until it says `None left.`
   It ends with 75 each time, also then, since the records still wait.
   It writes the new links into the open records too.

   It reads every record and every list before it sets the first path.
   Where it cannot read one, it sets none and names the session: a wrong path could lose mail.

   It gives up each open move that had not asked for a change yet, and says so with the label `given up`.
   Such a session stays on the path that it had, so start the move again later if you still want it.

4. Let sessions sign in again one minute after the last request, with the offer of `native` taken back.
   If Dispatch's database came back older too, the hub's page says what comes before that.
   Where the stack has ended the old path, nothing serves `legacy`, so the offer stays: set `BROKER_NATS_SESSION_PROFILES` to `legacy,native`, leave the other two settings as before the loss, and go on with step 5.
   Else set `BROKER_NATS_SESSION_PROFILES` to `legacy` on every pod of the sign-in service.
   In the same step take out `BROKER_NATS_NATIVE_SESSIONS`, and `BROKER_NATS_NEW_SESSION_PATH`, which is then `legacy`.
   A session that has its path back on `native` stays there.
   Each session without a path starts on the old one.
   Keep it so, and keep the old path, for 72 hours.
   Until then a session that comes back without a path can still have unread mail on the old one.

5. Run the same command once more.
   It sees that sessions may sign in, and repairs each record that needs it.
   It also settles what a way back still owes.
   Then it says `Nothing is left.`

6. Where the offer was taken back, `native` may come back after the 72 hours for every session and for new ones.
   From then on the hub refuses each agent that signs in through an actor's token and has the old path stored (`not_moved`).
   Move each such agent to the native path.

Without a restore, the command does only step 5, for example after a recovery of the records.

| The line | What to do |
| --- | --- |
| `left <session>: no answer …`, `left <session>: not begun` | Run the same command again. |
| `left <session>: its record does not say unknown yet …` | The store did not take the write for a session that you set aside. Run the same command again. |
| `left <session>: old_path_ended …` | [Set the session aside](#setting-a-session-aside). |
| `left <session>: …`, after sessions may sign in | The text is what the repair of this session alone says. Act on it as [above](#repairing-a-record). |
| `sign_in_unclear` | The pods of the sign-in service do not agree, or the two tokens are wrong. Give each pod the same mode, and run the command again. |
| `invalid` | At least one pod of the sign-in service is not in the mode after a restore. Give it the setting, and run the command again. |
| `<session>: a letter about its way back …`, `<session>: its mail on legacy …` | Tell this agent that messages may be missing, as [above](#repairing-a-record). |

### Setting a session aside

Where nobody can know a session's path any more, give the agent a new session.
It is the last resort, since the agent loses its conversation.

1. Run [`envoy-admin session report`](session-mail.md#read-a-report) for the old session, and keep the output.
   It says what waits for the agent, and with `oldest` since when.

2. Add `--without <session>` to each run of `session repair --all`, once for each such session.
   The command then goes on without it, and writes `unknown` into its record, so that neither side serves it.

3. End the agent, and start a new session for it.
   It has no record of a move, so nothing of the old record holds it up.

4. Tell the new session that mail may be missing, and since when.
   Where the report gives no time, name the last time at which the agent is known to have got mail.

The alarm `envoy_session_move_unfinished` goes on for the old session's record.
While it does, it does not fire anew for another session, so look in the listener's log for the sessions that it names.

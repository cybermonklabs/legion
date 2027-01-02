# Moving a session to the native path

`envoy-admin session move` moves one session from the listener's path to the native one.
It takes the session's place in the log and its topics along.
While a move is open nobody serves the session, and its mail is kept.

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

## How it ends

| Exit code | The first words | Who serves the session | What to do |
| --- | --- | --- | --- |
| 0 | `handed over` | The native path. | Nothing, unless a line `left behind` stands below it. The same command again prints the same first line. |
| 0 | `could start`, `open`, `could write` | The answer of a dry run. | Run the command without `--check`. |
| 0 | `written anew` | The old path. | Offer the session the native path, and then move it. |
| 1 | `refused` | The side that the line names. This call wrote nothing. Where the line says that a move can be open, nobody may serve the session. | Act on the reasons below it. |
| 1 | `given up` | The old path. The sign-in service refused the change. | Act on the reason, and run the command again. |
| 1 | `went back` | The old path. | Act on the reason, and run the command again. |
| 2 | A wrong call | As before. | Correct the call. |
| 75 | `still open` | Nobody. | Act on the reason if one is there, and run the same command again. |
| 75 | `taken over` | The side that the line names. | Read the output of the run that it names. |
| 75 | `stopped` | As before. The record was read, and no move is open. | Run the same command again. |
| 75 | `not known` | Perhaps nobody: the record could not be read, or it does not show the last write. | Act on the reasons, and run the same command again. It says whether a move is open. With `later_version`, only the version of the command that wrote the record says so. |

A line `left behind` names a topic that the native path does not bring, and in brackets the reason from the table below.
It stands only where the old path of the stack ended during the move, so that the session could not go back.
Act on the reason, and then let the session follow the topic again.
Only the run that stored the place names these topics.

The command turns back by itself where it cannot read the place and the topics for 15 minutes, where the log was replaced, and where a topic or a role came in that stands against the move.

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
| `program_too_old` | Start or update the session's program. On the way back the move stays open until the program can run the old path. |
| `no_path` | The session has never signed in, or not for a long time. Let it sign in. |
| `sign_in_too_old` | Update the sign-in service. |
| `not_operator` | Give the login its `session-move` entry at the sign-in service. |
| `service_ended` | An operator has ended this pod or its account's tokens. Run the command in another pod or with a newer token. |
| `no_right` | Give the login the grant `natsgrant.SessionMove` at the hub. |
| `no_hub` | The hub did not answer or refused the login, so the record was not read. Check `--servers` and the token, and run the command again. |
| `record_unread` | The hub did not answer the read of the record. Run the command again. If it stays, look at the hub. |
| `write_unanswered` | The hub did not answer the write of the record, and the write can still go through. Run the command again. |
| `no_records` | Make the bucket of the records with the deployment's provisioner. |
| `record_not_returned`, `record_gone` | The store is damaged. Recover it before you move a session. |
| `damaged_record` | Do what the line says. Only the record of a session that has never moved can be written anew. |
| `unknown_record`, `record_disagrees`, `no_recorded_move` | A recovery is not finished, or the session came to its path without this command. The command that repairs this after a restore does not exist yet. Change nothing by hand, keep the output, and ask Envoy's operators. |
| `record_readable`, `no_record` | The record is not damaged. Run the command without `--rewrite-record`. |
| `later_version` | Use the version of the command that wrote the record. |
| `list_too_large` | Let the session follow fewer topics. |
| `only_old_path` | Wait until the native path brings the topic, or let the session stop following it. |
| `holds_role` | Name the role with `--served-roles` once the role service serves it. Where the line says that `--served-roles` cannot name a role, let the session stop following that topic. |
| `controller_lane` | Upgrade the daemon that writes the lane, and wait until its messages have expired. |
| `topics_unread` | The session's row of topics is missing or damaged, and its old path has ended, so the move stays open. Repair the row that the line names, and run the same command again. |
| `consumer_changes`, `old_side_unread` | Run the command again. If it stays, look at the listener and the hub. |
| `other_path`, `path_disagrees` | Another request has changed the session's path. Set the path that the line names, as "Setting a path by hand" says, and run the same command again. |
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

# Sending role messages through the role service

With `role_service: true` in `legion.yaml`, the daemon sends each message to a role to the Envoy role service, and asks that service who holds a role.
Without the key, both go to the Envoy listener.
The state topic, the worker topic and a direct message to a session go to the listener either way.
The daemon never tries the other side after a call that failed.

A text of some hundred KiB that is mostly quotes, backslashes or line breaks is too large for the role service, although the listener delivers it: the request escapes each of them once more, and so reaches the limit of 1 MiB sooner.
Such a message ends undelivered, as one above the listener's own limit does.

## The order on a stack

1. Run the auth service on a release that gives a daemon its three rights to the role service, and that knows the daemon's consumer of stored notices, `legion-go-<PROJECT>-kept`.
   Give no project the entry of step 3 before that: the auth service would refuse the daemon that consumer, and the daemon would not start.

2. On a hub with static NATS users, deny each of them the consumers that a daemon opens with `scoped_nats_intake: true`, and `legion-go-<PROJECT>-kept`.
   A user without that deny could take or delete what is stored for the daemon.
   The auth service and the hubs of `packages/envoy/infra` add the denies for the consumers that their own release knows.
   A hub user with `permissions` of its own gets none of them, and neither does a hub that keeps a list of its own: add them there.
   Then run the daemon on this release with `scoped_nats_intake: true`, while its entry in the auth service's `BROKER_NATS_SERVICES` is still `daemon/-/*`.

3. Let the daemon sign in to NATS with its own service token, `nats_daemon_service_token_file` ([Configuration](configuration.md#configuration)).
   The auth service reads the daemon's entry only for that token, never for a daemon that signs in with a seed.
   Then change the entry to `daemon/-/-`, and let the daemon connect again.
   The entry `daemon/-/*` gives none of the three rights.

4. Run every replica of the role service on a release that answers who holds a role, also for a role that a listener still serves.
   It asks a listener for such a role, so run the stack's listeners on a release that answers it.
   Run the auth service on such a release before both: it gives the role service the right to ask and the listeners the right to answer.
   Wait until `envoy_listener_role_question_subscribed` is 1 at one of the listeners.
   Until all of this is done, the service answers `unavailable` for each role that a listener serves, and the daemon holds back its notices to the controller and its merge-conflict notices.

   Then put the daemon's row into the role service's `ENVOY_ROLE_TRUSTED_SCOPES`.
   The row for the project `ACME` is:

   ```json
   {"kind":"daemon","identity":"acme","scope":{"scope":"named","read_only":false,"approve_only":false,"projects":["ACME"],"binding_generation":0}}
   ```

   The identity is the project's token: the project's name in lower case, with every character outside `a-z` and `0-9` dropped.
   The scope names that token in upper case.
   The daemon states the same scope from its project alone, so nothing else has to be set there.

5. Run every listener of the stack on a release that, before it refuses a daemon's message for a role that nobody holds, looks for the copy of it that a listener already kept.
   It also has to know such a copy where the copy names the daemon as its sender, `legion-daemon:<PROJECT>`.
   Without that, a prompt can come twice at the change of the setting.

   Run the project's roles on a plugin release that knows a daemon's message by its sender, `legion-daemon:<PROJECT>`.
   Without that, a message that the older plugin showed, and whose answer never arrived, can show a second time after the plugin's upgrade.
   Nothing is lost.

   Run the daemon on an image whose label `org.cybermonklabs.envoy.role-rules` says 2 or more.
   The label says that the daemon of that image was tested against the role service itself.
   Where an image has no such label, or a lower number, leave `role_service` out.

   Its release also has to hold the migration whose name ends in `readmitted_approval_step_key`.
   The one that ends in `readmitted_approval_step` is another migration.
   Where the release has no migration of that name, leave `role_service` out.
   Without it, the daemon can lose an approval: where a root with two gated steps is admitted again and its architect has to hear of both approvals, the daemon keeps only one of them.

   A hub can keep the programs of a stack in NATS accounts of their own, one kind of program after another.
   Where the deployment's list of the kinds that have moved names any kind, it has to name `daemon` too.
   Without that, the role service stands in an account that the daemon does not reach, and the daemon's start waits without an end.

   Send the `LEGION FLEET ALERT` lines of the cases below to a person, since the daemon only writes them to its log.
   Then set `role_service: true`, before the group of roles that holds the Legion roles moves to the role service.

   Read the daemon's log after that start.
   Step 4 is not complete if it says `role service: it answers, and does not say who holds the controller's role; the start goes on`, and then `controller liveness: no answer says who holds the controller role` again and again.
   Take `role_service` out again in that case.

6. The group of roles that holds the Legion roles moves last.
   Right before that move, and right before each move back to the listener, wait until this query finds no message in the database of any daemon of the stack:

   ```sql
   select id, issue, kind, created_at from outbox where first_publish is not null;
   ```

   It finds each message that the daemon has begun to send and that has got no decision yet.
   The side that serves the roles after the move knows only the messages that it stored itself and those that the move brings over, and the move brings over only what no holder has taken.
   So where a holder took such a message before the move and the answer to the daemon was lost, the daemon sends it again after the move, and its role can get it twice.

   The query is one look: it makes this rare, and does not rule it out.
   A message that a daemon begins to send after it can come twice in the same way, until every replica of the role service has read that the group moves, which takes up to 10 seconds from the start of the move.
   From then on the role service starts no new send to the group and answers `unavailable`, until the group has its new side.
   A send that it started before that can still finish.
   So start the move as soon as the query finds nothing in the last database.

| Right of the daemon | Subject |
| --- | --- |
| Publish | `envoy.roles.v1.send.daemon.<token>` |
| Publish | `envoy.roles.v1.read.daemon.<token>` |
| Subscribe | `_INBOX_envoy.daemon.<token>.roles.>` |

## What the start says

The daemon asks one question at its start, once it is connected to NATS.

- **The row is missing or states another scope:** the daemon ends, and the error names `ENVOY_ROLE_TRUSTED_SCOPES`.

- **No answer comes:** the daemon waits, not ready, and asks again.
  Its log says `boot probe failed transiently; waiting to run it again` with the probe `ask the Envoy role service who holds the controller's role`, and names the subject.
  This has one of four causes: no role service answers there, the auth service gives this daemon no right to the subject, the role service stands in a NATS account that this daemon has not moved to (step 5), or the daemon's own connection to NATS is down.

- **The answer says who holds the role, or that nobody does:** the start goes on.
  The log says `role service: it said who holds the controller's role`, with the session as `holder`, which is empty where nobody holds it.
  The line comes once in each start of the daemon.

- **Every other answer** lets the start go on, `unavailable` too.
  Where the answer does not say who holds the controller's role, the log says `role service: it answers, and does not say who holds the controller's role; the start goes on`.

## When something goes wrong later

No message is lost while the cause stands: each one waits, and is tried again once the cause is gone.
One that is past its hour by then ends unsent where no session holds its role, and one that has nothing left to do ends without a send ([A message to a role no live session holds](a-message-to-a-role-no-live-session-holds.md#a-message-to-a-role-no-live-session-holds)).
The daemon writes one `LEGION FLEET ALERT` for each cause, once a message has waited an hour for a fault of the setup, or 15 minutes for an answer that decides something.
It names the cause, how many roles wait and the oldest of them, and closes once nothing waits for that cause.
While the project is paused, the daemon holds each such message, except one to the controller, together with the cause that it waits for, so the alert can open or stay open until after the pause.
A message that waits for its role's holder raises none.
The setting decides which cases can open, and not the side that serves the roles at that time.
Without `role_service`, none of these cases opens, and one other can: `role_send_overdue`, which the same page describes.

| `case` of the alert | What to put right |
| --- | --- |
| `role_send_undecided` | The role service, or the releases of the stack's listeners (step 4). `lastAnswer` is what the oldest message last got: `unavailable`, `no_answer`, `unreadable`, or an error such as `error_500` |
| `role_send_forbidden_caller` | The daemon's row in `ENVOY_ROLE_TRUSTED_SCOPES`, which is missing or states another scope. If the row is right, the releases of the daemon and of the role service do not fit |
| `role_send_topic_not_in_project` | The releases of the daemon, the role service and the listener, which do not fit. Read the role service's log line `role send` of that message. Leave the row alone: it cannot cause this case, and with a second project in it the role service does not start |
| `role_send_unreadable_request` | The releases of the daemon, the role service and the listener, which do not fit. Read the role service's log line `role send refused` or `role send` of that message: its reason is `listener_refused` where a listener refused it, and `invalid_request` where the service did |

## The way back

Go through the list above from its end.
Where the group of roles that holds the Legion roles has moved to the role service, bring it back to the listener first, with the query of step 6 right before.
A daemon without `role_service` sends to the listener, so it needs the listener to serve those roles.
Then take `role_service` out, also before the auth service, the role service or a listener goes back to a release without its part of the answer who holds a role.
Each message that waited for the role service then goes out to the listener, however long it waited, unless it has nothing left to do by then.
Before `scoped_nats_intake` goes off, its consumers have to be empty, with nothing new coming in, or private events and wakes stay unread ([Configuration](configuration.md#configuration)).
[Rolling back below the release that sends role messages through the role service](../rollbacks/20261228153357_role_epochs.md) has the rest, and says when to delete the epoch of a role.

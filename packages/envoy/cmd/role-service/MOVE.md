# Move a group of roles

`envoy-role-service move` gives a group of roles to the role service, or back to the listeners.
It takes the unread messages and the holders along.
This page is for the person who starts it, and needs no other knowledge of Envoy.

## The words on this page

- **Role:** a name such as `ACME.reviewer` that agents send messages to.
  One session at a time holds it and reads them.

- **Group:** every role is in one of two groups.
  The small group is a list of roles, and the other one, `rest`, is all roles that are not in that list.

- **Side:** who serves a group, which is the listeners or the role service.
  A listener is the Envoy program that keeps the messages of sessions, and a stack has several.
  The role service is a program of its own (its [guide](README.md)).

- **The group's record:** the note that says which side serves the group.
  It is in two stores, `envoy_role_groups` and `envoy_role_groups_copy`.

- **Stack:** one installation of Envoy with its NATS servers.
  Some stacks have a second set of NATS servers for the role service alone.

## What happens in a move

1. The command looks at the servers, and writes into the group's record that a move has begun.

2. It copies the unread messages and the holders to the new side.
   The old side goes on serving.

3. It stops the group.
   Each call about one of its roles now hears "try again", and the callers do so by themselves.

4. It copies what has come since, and opens the group at the new side.

5. Ten minutes later it looks once more for messages that still came to the old side, and brings them over.
   Then it takes the note of the move out of the record.

A move takes a little over ten minutes, nearly all of it for the last look.
The way back takes about two minutes more, which the command waits before it copies anything.
While a start copies messages, it says at most once a minute since when it has been copying and how many messages are left.
If it has copied for ten minutes and the number does not fall, no role is stopped yet: you can break the call off and start it again at a quieter time.
If the stop takes too long, or a write gets no answer, the command lets the old side go on and tries again a minute later.
It gives up after three stops.
If the command itself is ended during a stop, a replica of the role service lets the old side go on ("If the group stays stopped").

## Before you start

Move the small group first, and the group `rest` once the small one has run well on the role service.
Roles whose names begin with `legion-` go with `rest`: the command refuses to take the small group to the role service while its list holds one.

Look at these points first.
The command cannot see them.
**The first three are arguments of the call:** each says that you have looked, and the move to the role service does not start without them.
A group that is at the role service already needs none of them: the same call then only ends a move that is not finished.

| Argument | What has to be true | How to look |
| --- | --- | --- |
| `--confirm-login-level-4` | The login level of each NATS server is 4 or higher. Below it, other programs may write into the stores of the move | The server's `/varz` shows it as `metadata."envoy-login-level"` ([The login level](../../infra/docs/nats-hub.md#the-login-level)) |
| `--confirm-refuse-by-holder` | Each replica of the role service lets a listener refuse a message only while the holder of the role claimed it through a listener. Else an old client can refuse the mail of the agent that took the role over | The release notes of the image that each replica runs |
| `--confirm-tokens-540-seconds` | An access token lives for 540 seconds at most | `BROKER_ACCESS_TOKEN_SECONDS` of the auth service is unset, or 540 or less |

The command prints these points, and you need no argument for them:

- No rollout of a listener, of the role service or of Dispatch runs, and none starts during the move.

- On a stack with a Dispatch, it sends its role messages to the role service (`DISPATCH_ROLE_DELIVERY=service`), and writes none into the log itself.

- Each replica of the role service, each listener and each Dispatch runs a release that passes over the records of a move in the stores.

- The listener runs that hands messages of the role service to clients that still read from a listener.
  It marks each one with the header `Envoy-Role-Copy`.

- On a production stack each NATS server writes a message to its disk before it confirms it (`sync_interval: always`).

- On a stack with two sets of servers, each listener knows what to do when a store shows that a move has stopped the group, and both records of the group are gone.

- If sessions can lose a project on this stack, the auth service knows the address of Dispatch (`BROKER_PROJECT_ACCESS_URL`).

For the way back to the listeners there is nothing to confirm.
But compare the three servers before it too.

### Compare the three servers

**Do this before each move, in both directions.**
A comparison after the move is too late: by then the command has deleted what it brought over, so the three servers can hold the same number of messages although one of them still lacks a file.

A server that has lost a file of a stream does not say so, and the other servers do not repair it.
While it leads the stream, the messages of that file are hidden from every reader.
The command then reports no fault and leaves them behind.

Where your deployment has a tool that compares the copies of the three servers, run it for each set of servers, and go on only once it has found nothing.
Without one, do it by hand:

1. Read what each server holds of these streams:

   - `ENVOY_NOTIFICATIONS`, the listeners' log,

   - `ENVOY_ROLE_MAILBOXES_0` to `_3`, the role mail of the role service,

   - `KV_envoy_roles` and `KV_envoy_role_leases`, which say who holds each role on either side.
     If such a record is hidden, its role has no holder after the move, and no alarm tells of it.

   `stores` under [Before step 1](../../infra/docs/nats-hub.md#before-step-1-save-what-each-server-holds) prints one line for each server.
   The metrics `nats_stream_total_messages`, `nats_stream_first_seq` and `nats_stream_last_seq` have the same numbers.

2. In `ENVOY_NOTIFICATIONS` nobody deletes a single message, so each server shows a gap by itself.
   Take its last number less its first number, add 1, and take its number of messages away.
   The result has to be 0 on each of the three.

3. In the other streams single messages are deleted, so only a comparison shows a gap.
   Compare two servers that have the **same last number**: they have to hold the same number of messages.
   The servers are read at slightly different moments, so the numbers of a busy stream often differ for a moment with no fault.
   Read such a stream again, up to ten times, until each server was equal to another one once.

4. Search the log of each server since its last start for `could not locate msg block` and for `loadBlock error`.

**If a server shows a gap, or stays below the others, or its log has one of these lines, start no move, and restart no server.**
While a server with a gap leads the stream, it hands its gap on: a server that comes back after a while takes over what the leader has, and loses its own good copies.
More than one server can have a gap, each in another place, so a server with fewer messages can still hold the only copy of one.
A person who may give a server a new disk therefore decides which server leads and which one gets the disk.
Then compare again before you move a group.

Equal numbers do not prove that every message can be read:

- A file that is there and damaged counts in full.
  Only the line `loadBlock error` in the log shows it, and only after somebody has read there.

- A gap that has reached all three servers shows no difference any more.
  Only in `ENVOY_NOTIFICATIONS` the calculation of step 2 still shows it.
  The messages in it are gone.

- If the lost file was the oldest one, the first number moves with it.
  Then that server has a higher first number than the others, and the calculation of step 2 says 0.

## The Job

Run the command in the cluster of the stack, where it reaches every NATS server by its own address.
It is in the Envoy image, and the image has to be the one that the role service runs, or a newer one.
It needs an identity of its own.
The auth service's `BROKER_NATS_SERVICES` needs the entry `role-move/-/*=<account>` for that identity, and no other program uses it.

Save this as `move.yaml`, and replace each value in angle brackets:

```yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: envoy-role-move
spec:
  backoffLimit: 0
  activeDeadlineSeconds: 1800
  template:
    spec:
      restartPolicy: Never
      serviceAccountName: <the service account of this command>
      containers:
        - name: move
          image: <the Envoy image>
          command: ["/usr/local/bin/envoy-role-service"]
          args:
            - move
            - --group=small
            - --to=service
            - --confirm-login-level-4
            - --confirm-refuse-by-holder
            - --confirm-tokens-540-seconds
          env:
            - {name: NATS_URLS, value: "nats://<the service of the NATS servers>:4222"}
            - {name: NATS_SERVER_ADDRESSES, value: "<name>=<host>:4222,<name>=<host>:4222,<name>=<host>:4222"}
            - {name: NATIVE_NATS_SERVER_ADDRESSES, value: "none"}
            - {name: ENVOY_ALLOW_REMOTE_NATS, value: "1"}
            - {name: NATS_SERVICE_TOKEN_FILE, value: "/var/run/secrets/envoy-nats/token"}
            - {name: ENVOY_MESSAGE_ID_KEY_FILE, value: "/var/run/secrets/envoy-message-id/key"}
            - {name: ENVOY_DISPATCH_IDENTITY, value: "<the machine id of Dispatch, or none>"}
          volumeMounts:
            - {name: token, mountPath: /var/run/secrets/envoy-nats, readOnly: true}
            - {name: message-id-key, mountPath: /var/run/secrets/envoy-message-id, readOnly: true}
      volumes:
        - name: token
          projected:
            sources:
              - serviceAccountToken: {path: token, audience: "<the audience that the auth service asks for>"}
        - name: message-id-key
          secret:
            secretName: <the secret with the key for message ids>
```

| Setting | What it holds |
| --- | --- |
| `NATS_URLS` | The stack's NATS servers, as every Envoy program has them, without a password |
| `NATIVE_NATS_URLS` | The second set of servers, in the same form. Leave it out on a stack that has one set |
| `NATS_SERVER_ADDRESSES` | **Every** server of the first set with its `server_name` and its own address. An address that leads to any of the servers is wrong here |
| `NATIVE_NATS_SERVER_ADDRESSES` | The same for the second set, or the word `none`. The servers of the two sets need different names, and the command refuses a name that stands in both |
| `ENVOY_ALLOW_REMOTE_NATS` | `1`, since the servers run on other machines |
| `NATS_SERVICE_TOKEN_FILE` | The token of the command's identity. `NATS_SERVICE_GOOGLE_AUDIENCE` stands in its place where the identity is one of Google |
| `ENVOY_MESSAGE_ID_KEY_FILE` | The key for message ids, the same one that the listeners have |
| `ENVOY_DISPATCH_IDENTITY` | The name under which Dispatch signs in at the role service: `<machine id>` in the entry `dispatch/<machine id>/*=<account>` of the auth service's `BROKER_NATS_SERVICES`. On a stack without a Dispatch it is the word `none`. **Take it from that entry.** With a wrong name, a message that Dispatch repeats after the move reaches its role twice, and nothing else shows the mistake. The command prints the name in its first lines |

Start it, and read what it prints:

```sh
kubectl apply --filename move.yaml
kubectl logs --follow --pod-running-timeout=5m job/envoy-role-move
```

Take the Job away when you have read the result, above all before anybody moves the group back: the same Job would move the group once more.

```sh
kubectl delete job envoy-role-move
```

### When a connection is lost

**The command starts anew by itself** if it loses a connection, cannot make one, or hears no answer that it needs.
It closes everything, waits ten seconds, signs in again and goes on from where the move was.
Its log says each time why.
A new Job is not needed for that, so `backoffLimit` is 0.

A missing answer on the very first try ends it with code 4, since a wrong setting can be the cause.
For two things it waits on the first try too, so read its first lines:

- **A connection that it cannot make.**
  The line names the setting with the servers' addresses and the one with the token.

- **The store `envoy_role_groups`.**
  If it is lost for good, go on with "When the first store of the records is lost".

It starts anew for 27 minutes at most, and then ends with code 1.
The half hour of `activeDeadlineSeconds` leaves it the time for its last line.

## The result

The line that begins with `result=` says how the command ended.
It is the last one, unless a connection breaks at the very end: then a line about that can follow.
A program can read it, and finds it by that word and not by its place.
Its form stays as it is:

```text
result=moved group=small side=service unfinished=no exit=0
```

`side` is the side that serves the group now, `moving` while the group is stopped, or `unknown`.
`unfinished=yes` says that a move has begun and has not come to its end.

| Exit code | `result` | What it means | What to do |
| --- | --- | --- | --- |
| 0 | `moved` | The group is at the side that you named | Nothing, unless a line before speaks of a list that is not kept ("Two lists of the small group") or of a session to ask ("A session to ask about its role") |
| 0 | `already` | It was there before, and nothing was written | Nothing |
| 1 | `unfinished` | The command was ended from outside, or its 27 minutes were over. The lines before say what it waited for | Look whether the servers run, and start the same call again. It goes on from where it was. For a stopped group, read "If the group stays stopped" |
| 2 | `bad_call` | An argument, a setting or a file is wrong. The line before says which one. No server was asked | Correct the Job |
| 3 | `not_confirmed` | An argument of "Before you start" is missing, and the group is not at the role service yet, or a store gave no answer. A line near the end says where the group is, as for code 4 | Look at that point, and add the argument. For a stopped group, read "If the group stays stopped" |
| 4 | `blocked` | Something stands in the way. A line near the end says where the group is by its records: served by its old side, served by the new one if the move had opened that already, or stopped. If one store cannot be read, the line goes by the other one and says so, and `side` is `unknown`. If no record counts, it says that nobody can say | Find each line in "What can stand in the way", then start the same call again. For a stopped group, read "If the group stays stopped" |
| 5 | `superseded` | Another run of the command, or a person, wrote the group's record meanwhile | Look at the status. Let the other run go on |
| 6 | `three_stops` | The command stopped the group three times and had to let the old side go on. The group is served | Read the cause of each in the lines before, take it away, and start the same call again |
| 7 | `operator` | The records do not say who serves the group | "When the records do not say who serves the group" |
| 8 | `later_release` | A newer release of the command has written the record, or this release cannot move a group | Use the image of the newer release |

**If a move ends without `moved` or `already`, start the same call again** once you have done what the table says.

After `three_stops`, messages can wait on the side that does not serve: senders stored them there while it was open for a moment.
Nobody reads them there, and the same call brings them together once it ends with `moved`.
A call to the side that serves leaves them where they are, and its log says how many they are.

Two runs at once do no harm.
The servers take a change of the record only from a run that has read the last one, so one run goes on and the other ends with code 5.

## The status

`move --group=small --status` shows how the group stands, and writes nothing.
Use the Job with `name: envoy-role-move-status` and these arguments, and the same settings:

```yaml
          args: [move, --group=small, --status]
```

It prints:

- what each of the two stores says: the side and the number of its record, where the higher number is the newer record,

- whether a move is open, and since when,

- while a move is open, how many unread messages and holders the new side does not have yet,

- while none is open, how many unread messages wait on the side that does not serve.
  The same call as before brings them together once it ends with `moved`.

It ends with code 1 if it could not read a part, and names that part.
A count is missing then: it prints no number that it does not know.

Between two looks these metrics show the same: `envoy_role_service_group_side` says which side each record names, and `envoy_listener_role_try_again_total` counts the calls that the listeners sent away, under the cause `moving` for a stopped group.

## If the group stays stopped

Each move stops the group for a moment.
If the command ends in that moment, a replica of the role service lets the group go on at its old side within seconds.
It does so while the store `envoy_role_groups` answers, and does not need the second store, `envoy_role_groups_copy`.

While no replica runs, or that first store does not answer, the group stays stopped, and each call about its roles hears "try again":

- **No replica runs.**
  Start one.
  The same `move` call ends the stop too, once both stores answer.

- **The first store does not answer.**
  Bring it back.
  If it is lost for good, go on with "When the first store of the records is lost".

## What can stand in the way

The command names everything that it finds at once.
It looks before it writes anything, and once more right before it stops the group.
What it finds ends the command with code 4, except for a missing answer after the command has started anew by itself.

| The line speaks of | What to do |
| --- | --- |
| A server that does not say which build it runs, or calls itself by another name | Correct the address or the name in the two settings with the servers' addresses, or repair that server |
| A build that this release does not know | Give the server a build that the command accepts ([The hub's nats-server build](../../README.md#the-hubs-nats-server-build)). Other builds take a write whose condition they could not check, so a message could be lost or come twice |
| A list of connections that is not whole | One server gave no answer, or one answered that no setting names. Repair or name it, since an old listener can hang on it |
| A listener that does not say which rules it knows, or says fewer than a move needs | Replace it by one of the present release, or stop it. This counts for the listener beside Dispatch too |
| A listener with `role-keys=no` | It signs in without a credential of its own, and serves every role whatever the record says. Give it one, or stop it |
| No connection of a listener at all | The settings name the servers of another stack |
| A store that is on the servers of the notification log and belongs on the second set | A replica of the role service would give out roles from it. Find out who made it, move no group, and take the store away once nothing uses it |
| A store that this login may not ask for, or may not write | The auth service has no entry of the kind `role-move` for this identity, or an older release |
| The store of the known sessions, `KV_envoy_known_sessions` | Make it, or wait until its servers have a leader again. No group moves without it, also not back: only it says which person is behind a session that holds a role |
| The list of the private projects, `KV_envoy_private_projects` | Make it, or wait until its servers have a leader again. Without it the notice that a message ended unread can miss its sender. On the way back this is only a warning |
| A message of Dispatch, though `ENVOY_DISPATCH_IDENTITY` says that the stack has none | Put the name into that setting under which Dispatch signs in, and start the Job again. While a move is open, the command waits until its time is over: end that Job yourself |
| A role of Legion | Take it out of the small group's list: `envoy-role-service change-group --group small --roles <all other roles of the list>` |
| A role's record without an epoch or without the time of its claim | Let the holder claim the role again |
| Unread messages that cannot be read, with a stream and two numbers | Bring back the server that has them, or restore the stream |
| A native session that holds a role | This is only on the way back: the listeners cannot serve such a session. Let it release the role, or wait until it has ended |
| A message that the leading server cannot read | "The way back past a message that cannot be read" |
| A store or a side that gives no answer | Wait until the servers have a leader for it again. Once the command has started anew by itself, it waits for that without you |
| A store that refused a write | The line has the store's reason. Take it away, and start the same call again: it goes on from where the move was |
| The clock | The clock of the machine and that of the servers differ. Correct the one that is wrong |

### Two lists of the small group

The two stores can name different roles for the small group under one number.
If one of these records comes from a move, its list counts.
The command goes on with that list, and names the other one, which it does not keep.
If the other list is the right one, write it again after the move:

```sh
envoy-role-service change-group --group small --roles ACME.reviewer,ACME.tester
```

`change-group` takes another list only while both groups are at one side and no move is open.
So wait until the group `rest` has followed, or until the small group has gone back.
It also waits while the two groups have different places in the listeners' log and the later place is less than 72 hours old, as it is after a move.
Its refusal names the time from which it takes the list, so run it again then.
Until then the list that the command went on with counts.

If neither record comes from a move, the command ends with code 4 and prints both lists.
Only a person can say which one is right: write that one with the `change-group` line that the command prints.

### A session to ask about its role

While the two stores hold different records of a group, both sides can give out its roles.
The next move compares the sides, and can find a role that a session holds at one side and that the other side has as released.
It can also find a role that a session holds at the role service and that the listeners do not know.

The session keeps the role, since nobody can say whether it was given up.
The command names the role and the session when it finds them, and once more in its last lines.

**Ask that session whether it still holds the role.**
If it does, there is nothing to do.
If it does not, let it release the role.

## The way back

The group goes back to the listeners with the same Job and these arguments:

```yaml
          args: [move, --group=small, --to=listener]
```

It needs no confirmation.
An old listener, an unknown build or a missing list of the private projects does not hold it back, since one of them can be the reason to go back.
It prints them as a warning.
The store of the known sessions does hold it back: without it the command ends with code 4 and names it.

**First the group goes back, and only then Dispatch's setting.**
While the roles are at the role service and `DISPATCH_ROLE_DELIVERY` is `listener`, no comment to a role reaches its agent.
So leave `DISPATCH_ROLE_DELIVERY=service` until the way back has ended with `moved`.
An older release of Dispatch that you go back to after a move has to run with `service` too.

Move the group back **before** you start an older release of the role service that does not know how a move notes the end of a message.
Such a release cannot read those notes, and holds the messages back.
The release notes say which releases know them, and "Move to the role service, and back" in the [guide](README.md#move-to-the-role-service-and-back) has the order for everything else.

### The way back past a message that cannot be read

The role service keeps its messages in four stores of its own, `ENVOY_ROLE_MAILBOXES_0` to `_3`, each on three servers.
One of the three leads a store, and the command reads the store from that one alone.
If the leader cannot read a message, the command does not stop the group: the group stays at the role service and works there.
The command ends with code 4 and prints a line for each such message, with its store, its role, its message id and its sender:

```text
ENVOY_ROLE_MAILBOXES_2: the copy <id> for the role ACME.tester, which is the message "<message id>" of the sender "<session>"
```

**Another server can still have what the leader has lost, so let another one lead that store.**
Give it the lead with a token of the login `stepdown`, and start the Job again:

```sh
nats req --server "$NATIVE_NATS_URLS" --inbox-prefix _INBOX_envoy_stepdown \
  '$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_ROLE_MAILBOXES_2' '{"placement":{"preferred":"<server>"}}'
```

The lead can change again by itself during the move.
The command then stops again if the new leader cannot read a message, and the group stays at the role service.

If none of the three can read every message of the store, this release has no way back past that message.
Repair the store first, as your deployment's guide for a server that lost files says.

#### A store on one server alone

On a stack for tests, a store can stand on one server.
If that server cannot read a message, nobody has it any more, and **a message that you leave behind reaches nobody.**
The command ends with code 4 as well, and prints one line of JSON that names all such messages.
It tells the sender and the holder of the role that the message ended unread, as far as they are known.

To leave the messages behind, save that line as a file, and give it back:

```sh
kubectl logs job/envoy-role-move | grep '^{"role_move_leave"' > leave.json
kubectl create configmap envoy-role-move-leave --from-file=leave.json
```

Then start the Job again with one more argument and the file:

```yaml
          args: [move, --group=small, --to=listener, --leave=/leave/leave.json]
          volumeMounts:
            - {name: leave, mountPath: /leave, readOnly: true}
      volumes:
        - name: leave
          configMap:
            name: envoy-role-move-leave
```

Keep the other two volumes as they are.
The file counts only for this group on these servers.
If one more message has become unreadable since, the command stops again and prints a new line with all of them.

## Messages on the side that a group has left

- **Each unread message goes along.**
  The side that the group has left keeps what it had for some time, and gives out none of it.

- **A message can still come to the old side for a moment after the move,** from a program that had begun to send before.
  The look after ten minutes brings it over.
  If the command was ended before that look, start the same call again.

- **Never give a group to the other side by hand.**
  `change-group` changes the record and takes no message along, so it refuses a side that is not the one in the record.

## When the records do not say who serves the group

With code 7, neither store has a record that counts, or the two hold different ones and neither shows a move.
Nobody serves the group then, and each call hears "try again".
The command prints both records.

**Write no record and start no `move` before you know which side served the group last.**
The wrong side can cost messages: the next move can delete the only copy of one that nobody has read, and old ones can come again.
A role can also get two holders.

1. Find out which side served the group last.
   The last line of the newest Job that moved it says so as `side=`, where `moving` means the side before that move.
   `envoy_role_service_group_side` shows what the records said before they differed or were lost.
   `--status` cannot say it, since it goes by the records.
   If nothing names the side, do not guess.

2. If a store itself is gone, make it again first ("The two buckets of the groups' records" in the [guide](README.md#the-two-buckets-of-the-groups-records)).

3. Write the record again, where the role service runs and with its settings:

   ```sh
   envoy-role-service change-group --group rest --side listener
   ```

   Name the side that served last, `listener` or `service`.
   The small group needs its list too, as `--roles ACME.reviewer,ACME.tester`.
   If both stores had lost the record, add `--store-lost`, so that each holder hears that it may have missed something.
   If `change-group` refuses, one of the records comes from a move.
   Then start the last `move` call again, which repairs it.

4. Look at the status, and start the move again if you still want it.

After the loss of both records a message can come a second time even with the right side: only the lost record said which old copies the listeners pass over.

While the records differed, both sides could give out a role.
If both sides name different holders under one epoch, the number of a role's claim, or one of them says that the role was released, nobody holds the role after the move.
An agent that still believes it holds the role at the listener claims it again by itself at its next heartbeat, within 90 seconds.

## When the first store of the records is lost

The store `envoy_role_groups` decides during a move.
If it is lost for good while a move is open, the command waits for it, and does not go by the other store alone.
Look at the status first: it says that a store does not exist only if the servers say so, and a store that gives no answer can come back.
Once you know that it does not come back, start the last call with `--first-store-gone`:

```yaml
          args: [move, --group=small, --to=service, --first-store-gone]
```

It ends the open move by the record in the second store, and begins none.
If the new side was open already, the move comes to its end there.
Else the group stays at its old side, and the command ends with code 4.
It needs no confirmation.

Then make the store again ("The two buckets of the groups' records" in the [guide](README.md#the-two-buckets-of-the-groups-records)), and leave `--first-store-gone` out of the next call.

If the first store answers after all, the command ends with code 4 and the move stays open: start the call without `--first-store-gone`.

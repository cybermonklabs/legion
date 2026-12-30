---
title: Revoke a session or a grant
description: End a grant from Dispatch, from your shell or from the session holding it, cancel a pending request, end a session so nothing it held still works, end a machine's login, and end your sign-in on a machine.
sidebar:
  order: 12
---

A grant ends on its own when it expires. To end access sooner, revoke the grant, or end the session
that holds it: ending a session revokes every grant it held and cancels every request it still had
pending. Ending a grant stops the session reading its values again; a command already running with
a value keeps it.

Revoking a grant in Dispatch ends it at once. A grant someone approved is asked for again from its
approver at the session's next request. When you revoke a grant your own session got without
asking, you **withhold** its secrets from that session: the session's other grants that got them
without asking end with it, and its next request for them is sent to their owner for approval (to
anyone signed in, for a shared secret) instead of being granted at once, so the session asks before
it gets them again; your other sessions still get them at once. The withhold is the session's, not
the grant's, so it holds even when the grant had already ended by the time you clicked **Revoke**
(the session revoked it itself, or it expired, after the page loaded). Only the session's own
person withholds: a person who revokes a grant they approved on someone else's session ends that
grant alone. To end every session's access to a secret,
[change its tags](#end-every-sessions-access-to-a-secret). To end every session a machine started,
and stop it starting more, [revoke its machine login](#end-a-machines-login).

## Revoke a grant in Dispatch

Dispatch's **Settings** page lists your **Live grants**.
It lists each live grant for which one of these is true:

- Its recorded approver is you: a grant you approved, or one the model judge approved in your stead, on anyone's session.
- Its recorded approver is a Google group that the broker's last read lists you in, however old that read is, whichever member approved it ([A group's secret](/legion/broker/concepts/#a-groups-secret)).
- A session that acts for you now holds it, whether it was granted automatically or approved by someone.

It lists no other grant.
A grant the judge approved in anyone's stead, for a shared secret, records the sentinel `anyone` as its approver, which names no person, so it is on your list only when a session that acts for you holds it.
A grant that a pod or a VM got without asking, under a machine login that is a service's rather than a person's, has no approver, and its session acts for no person, so it is on no person's list.
[A person's pod](/legion/broker/concepts/#a-persons-pod), one whose account the broker's `BROKER_POD_OPERATORS` maps to a person or one of a role namespace that acts for the person its owner label names, is that person's session here: its grants are listed to that person, as their own sessions' are.
Each row names its enrollment, its secrets, how it was **Granted** (**Automatically**, or **Approved by** whoever decided it: an email, or `judge:<model id>` where the model judge decided it in an approver's stead), and when it was created and expires.

Click **Revoke** to end one at once.
The session's next read of it is refused `GRANT_NOT_LIVE`.
The broker allows the revoke when you are the grant's approver or the person its session acts for, whatever project the grant touches and whether or not Dispatch answers: you are named on the grant, and a revoke only takes access away.
A grant revoked by someone it does not name is asked about first.
One of a private Dispatch project they are not on, by a secret's project tag, a project its session's credential names, or an issue key its reason names, answers `404 NOT_FOUND`, as for a grant id no grant has, and a Dispatch that does not answer gets `503 PROJECT_ACCESS_UNAVAILABLE`, revoking nothing.
Of the grants they may see, they end one whose approver is `anyone`, and one whose approver is a group the broker's last read of it lists them in, however old that read is, and the broker refuses them any other with `NOT_APPROVER`.
A revoke names the grant by its id, and your list does not limit it.
You may end a grant whose approver is `anyone` when you may see it, though your list shows that grant only when a session that acts for you holds it: end it by its id with `agent-secrets grant revoke <grant id>` ([below](#revoke-a-grant-from-your-shell)).
Such an id comes from the session that holds the grant: run `agent-secrets self --json` inside that existing session, and each `grants[].grant_id` of its answer is one of that session's live grants ([Revoke a grant from its session](#revoke-a-grant-from-its-session)).
That command reads the session's own enrollment; it signs nobody in and makes no enrollment, request or grant.
A grant that a service's pod or VM got without asking names no approver and no operator, so no person's revoke of it is allowed.
It ends when it expires or when its session ends, whichever comes first.
Its session ends when someone revokes the machine login that enrolled it ([end a machine's login](#end-a-machines-login)), which ends every session that login started, or in another way ([end a session](#end-a-session)).
Any signed-in full member may revoke a service's login, the login of a service's pod included.
The login of a person's pod is different: only the person the pod acts for may revoke it, the person `BROKER_POD_OPERATORS` now maps the pod's account to or, for a pod of a role namespace, the owner its label named when it logged in, also while the namespace's roster group does not list them.
Whoever revokes, a grant that its session's new enrollments moved to another box each time the broker read it, three times in a row, is refused `409 GRANT_MOVING` with nothing revoked.
Run the same revoke again once the session stays on one box.

```console
$ printf 'Authorization: Bearer %s' "$(cat "$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")" | curl -s -X POST -H @- -d '{"approver":"ada@example.com"}' "$AGENT_SECRETS_URL/v1/grants/<grant id>/revoke-by-approver"
{"state":"revoked"}
```

(That is the call Dispatch's server makes as its own ServiceAccount, the caller the broker lists
in `BROKER_API_ACCOUNTS`; on the [local stack](/legion/broker/guides/run-locally/) you can make it
yourself with the token in `$AGENT_SECRETS_ACCOUNT_TOKEN_FILE`; `curl -H @-` reads the header from
standard input, so the token is in no command line. The broker takes the revoking person the body
names on its caller's word, as it does for a machine login's decision: a revoke only takes power
away, so unlike approving a secret request it needs no sign-in to the broker.)

## Revoke a grant from your shell

From your own shell on a logged-in machine, `agent-secrets grant list` lists the same grants as Dispatch's **Live grants**.
`agent-secrets grant revoke` ends a grant as **Revoke** does, including withholding an automatic grant.
The helper signs these operator calls with the machine's credential, and refuses them to a process inside a registered session's process tree.
`grant revoke` takes the same route as `agent-secrets revoke` when a launcher key or the helper identifies a session, or when `OMP_SESSION_ID`, `ENVOY_SESSION_ID`, `CLAUDE_CODE_SESSION_ID` or `CODEX_THREAD_ID` is nonempty.
That route requires the grant's enrollment and, when known, its session.
The helper's operator check covers only the registered process tree.
A process that leaves the tree can pass it, and any process running as your user can stop the helper.
Through these commands such a process can list and revoke your own machine logins, never a service's machine login.
It can list your grants: every grant whose approver is you or a group the broker lists you in, on any session, a service's pod among them, the ones the model judge approved in your or the group's stead included, and every grant of a session that acts for you.
It can also revoke each grant you may revoke by its id, a grant the judge approved in anyone's stead included, which your list shows only when a session that acts for you holds it.
`agent-secrets enroll --helper` is open to any process of your user, so such a process can also
enroll a box and read your agent secrets.

```console
$ agent-secrets grant list
GRANT_ID                              SECRETS          GRANTED    APPROVER         DECIDED_BY       SESSION                                       OPERATOR         EXPIRES
f26b6b78-2819-4b1d-abbd-d6990ca1a776  DEMO_API_KEY     approval   ada@example.com  ada@example.com  session/example-host-laptop:1989345:35362384  ada@example.com  2026-10-10T15:56:07Z
cc63d479-ddae-4052-b93b-b4b5df37adf0  DEMO_READ_TOKEN  automatic  -                -                session/example-host-devbox:1989344:35362384  ada@example.com  session-end
Every row is a grant from the broker AGENT_SECRETS_URL names (AWS Secrets Manager).
$ agent-secrets grant revoke f26b6b78-2819-4b1d-abbd-d6990ca1a776
revoked f26b6b78-2819-4b1d-abbd-d6990ca1a776 at the broker AGENT_SECRETS_URL names
```

The line after the table goes to standard error, naming the broker and kind of store every row is from, so
the table stays one row per grant for a script.

`GRANTED` is `automatic` or `approval`. `APPROVER` is who may end the grant: a person, or a group
as `group:<address>`, any member of which may end it. `DECIDED_BY` is who
decided the request it rests on: that same person for a person's own approval, the member who
approved it for a group's, and
`judge:<model id>` where [the model judge](/legion/broker/concepts/#the-model-judge) approved it
in that person's stead. Both are `-` for an automatic grant, which nobody decided. `EXPIRES` is
`session-end` for a grant that lasts until its session ends, and a time for one its request gave a
`--ttl`. `--json` prints the broker's answer, the same body the **Live grants** page reads, whose
`expires_at` is null for a grant that lasts until its session ends.

## Revoke a grant from its session

A session can end any of its own grants, by the grant id `agent-secrets self` lists. A session
ending its own grant withholds nothing: its next request is decided as before.

```console
$ agent-secrets revoke b51e58bc-3b7b-4144-a2ed-5821f232d612
revoked at the broker AGENT_SECRETS_URL names
$ agent-secrets self
enrollment_id: 2b8627f4-9a2a-4c12-85bf-910144bc0b5c
kind: session
operator: ada@example.com
projects: -
lease_expires_at: 2026-10-03T03:36:40Z
source: the broker AGENT_SECRETS_URL names (AWS Secrets Manager)
```

`agent-secrets self --json` names, for each grant and pending request, the session that sent its request as `request_session_id`.
It is null when the request named no session.
Each entry's `created_at` is when the broker wrote the request.
`session_id` is the enrollment's session where the enrollment records one, as a helper's enrollment does, so it is the same for every session of that enrollment.
`request_session_id` tells one session's grants apart from another's.
`agent-secrets status <request id> --json` gives the same `request_session_id` beside the request's `created_at`.
The broker does not check that the session a request names is the caller's own.

## Find the processes that hold a grant's values

Ending a grant stops the broker from releasing its values again.
A command that `agent-secrets NAME... -- command` already ran keeps them in its environment until it exits, and so does each process it starts.
So that whoever ends a session can find and stop those processes, a use command records its release when `XDG_RUNTIME_DIR` is set:

```text
$XDG_RUNTIME_DIR/agent-secrets/releases/<pid>
```

The `releases` directory is mode 0700 and each record is mode 0600.
A record holds no secret value.
It names the process the use command became.
The processes that command starts inherit its environment, so they hold the values too, and no record names them.
While the recorded process runs, a reader finds them by the parent pid in field 4 of each `/proc/<pid>/stat`.
Stopping the recorded process does not stop them.
A descendant that outlives the recorded process is no longer its child, and nothing here finds it.

### When a record is written

With `XDG_RUNTIME_DIR` set, a reader can rely on this: every process that a use command released a value to has a record, under the same `XDG_RUNTIME_DIR`.

- The use command writes its release, with no names yet, before it asks the broker for the values.
  Just before its command takes its place, it adds the names.

- If it cannot write the record, it runs nothing and exits 1.
  The message says why, such as a directory that lets other users in, a symbolic link, or an `XDG_RUNTIME_DIR` that names no directory.
  It names the directory by `$XDG_RUNTIME_DIR` and never prints the variable's value.
  To run without a record, unset `XDG_RUNTIME_DIR`.

- If a revoke on this machine marks the release ended between those two steps, the command does not run.
  A revoke marks it twice: it writes `releases/.ended-<grant id>` without the lock, and then sets `ended_at` in each record under the lock.
  The use command checks both, asks the broker nothing after that check, and holds the lock from the check until its command takes its place.
  So a revoke either marks the release before the check, or waits for the lock until the command runs.
  Where another process holds the lock for more than 5 seconds, the revoke says on stderr that the records were not marked, and its first mark still stops every run that has not reached the check.
  So once `agent-secrets revoke` has returned, every process that holds or will hold the grant's values is in a record that names the grant.

- The use command never follows a symbolic link at `XDG_RUNTIME_DIR`, at either directory under it, at the lock or at a record's name.

- It refuses an `XDG_RUNTIME_DIR` whose path, after any link on the way, passes through a directory that another user owns or may write in, since that user could point a writer and a reader at two different directories.
  A sticky directory, such as `/tmp`, is allowed where the entry the path takes there is the user's or root's.

- It runs nothing where a release would put a value in, change or take away `XDG_RUNTIME_DIR` or a variable it reads its session from (`OMP_SESSION_ID`, `ENVOY_SESSION_ID`, `CLAUDE_CODE_SESSION_ID` and `CODEX_THREAD_ID`), whether the command line or the broker's answer names it.
  A use command that its command runs would read that value as its runtime directory or its session.

- It writes no record under a `/proc` mounted for another pid namespace than its own, since a pid there names another process.

With `XDG_RUNTIME_DIR` unset, the use command writes no record and runs as before.
A process that reads the records has the same environment, so it knows there are none.
Records are written on Linux only.

### The format

A record is one JSON object:

```json
{
  "version": 1,
  "pid": 41736,
  "pid_namespace": "pid:[4026531836]",
  "start_time": "91234567",
  "releases": [
    {
      "grant_id": "b51e58bc-3b7b-4144-a2ed-5821f232d612",
      "request_id": "715ea84a-6f5c-4230-83c9-1cf258acd88b",
      "session_id": "4f0e9b6d-58a7-4c1e-9d0b-2a6c7e5f3b18",
      "expires_at": "2026-10-03T04:36:40Z",
      "ended_at": null,
      "names": [{ "name": "GITHUB_TOKEN", "variable": "GH_TOKEN" }]
    }
  ]
}
```

- `version` is 1.
  Every version keeps `version`, `pid`, `pid_namespace` and `start_time`.

- `pid` is the process, as the file name gives it.

- `pid_namespace` is the writer's `/proc/self/ns/pid` link, which names the pid namespace `pid` belongs to.

- `start_time` is field 22 of `/proc/<pid>/stat`, the clock tick the process started at, as a decimal string.
  `exec` keeps it, so it names the command that the use command became.

- `releases` has one entry for each use command the process became.
  A use command that runs another (`agent-secrets A -- agent-secrets B -- command`) keeps A's variables, so its process can hold both releases.

- `grant_id` and `request_id` are the grant whose values the process holds and the request it rests on.

- `session_id` is the session the use command's request named, null when it named none.
  When the broker answered with a live grant that another session of the same enrollment asked for, it differs from that request's `request_session_id`.

- `expires_at` is when the grant expires.
  It is null for a grant that lasts until its session ends, and until `names` is filled in.

- `ended_at` is when a revoke on this machine succeeded at the broker, as the revoking client saw it, and null until then.
  A revoke that finds the release already ended leaves the first time.

- `names` gives each granted name with the variable it went in: `NAME` goes in `NAME`, and `NAME=VARIABLE` in `VARIABLE` alone.
  A name behind the airlock goes in each variable its kind declares, and a GitHub name's placeholder also in `CIPHER_GIT_PLACEHOLDER`, where git's credential helper reads it.
  It is empty while the use command has not yet received the values; that use command either fills it in or exits without running its command.
  When a nested use command replaces or removes a variable, the earlier release no longer names it, and an earlier release left with no variable is removed.

### Reading the records

- Only a file named by a pid in plain decimal digits, with no sign and no leading zero, is a record.
  `.lock`, `.writing`, `.ended-<grant id>` and every other name are not.

- Read a record only in the pid namespace its `pid_namespace` names.
  Writers, revokes and readers that share one `XDG_RUNTIME_DIR` must share one pid namespace; a use command refuses to write over the record of another namespace at its pid.

- A record is stale when `/proc/<pid>/stat` is missing, the state in its field 3 is `Z` or `X`, or its field 22 differs from `start_time`.
  A reader ignores a stale record.
  Writers and revokes remove a stale record of their own namespace, and leave a record whose process they cannot read.

- Skip a record of a version you do not know, except to judge it stale by its first four fields.

- To stop the processes that hold a grant's values, stop each process whose live record has a release of that grant, whether or not its `names` are filled in or its `ended_at` is set.
  A release with no names yet is a use command that may already hold the values and has not yet run its command, and its pid stays the same when it does.

- A grant has ended once `ended_at` is set or `expires_at` has passed.
  Its processes still hold its values, so a revoke leaves the record in place.

- Only a revoke made on this machine, under the same `XDG_RUNTIME_DIR`, sets `ended_at`: `agent-secrets revoke`, `agent-secrets grant revoke`, and the revoke a use command makes when the broker gives its request a lifetime other than its `--ttl`.
  It marks the grant the revoke names.
  A grant the broker ends along with it stays unmarked: an operator's revoke of a grant the session got without asking also ends the session's other grants that got those secrets without asking.
  A revoke made anywhere else, in Dispatch, by the end of the session or from another machine, leaves the file as it is.
  Ask the broker with `agent-secrets self --json` whether a grant is still live.

- Writers hold an exclusive `flock` on `releases/.lock` and put a complete file in place by renaming it, so a reader sees a whole record and needs no lock.
  A record is never longer than 1 MiB.
  A use command writes one of at most half that, which leaves a revoke room to mark every release in it ended.

## End every session's access to a secret

Retag the secret so its sessions no longer get it automatically: set its `tier` to `human`
(`agent-secrets secret retag NAME --tier human`), so every request for it needs a person's
approval, or give it another `owner`, so the sessions that had it are no longer the owner's own.
Deleting the secret (`agent-secrets secret delete NAME`), or moving it out of
`BROKER_SECRETS_PREFIX`, ends access altogether
([manage a secret](/legion/broker/guides/manage-a-secret/)). Once the broker rereads the secret, at
once after a write through `agent-secrets secret` and, after one made any other way, within about ten
minutes on AWS Secrets Manager (on Google Secret Manager usually as soon, but Google bounds its
listing's lag only at a few hours, so ask for a reread after a `gcloud` write), it refuses each read of a grant given automatically under the old tags with
`GRANT_NOT_LIVE`, and the session's next request for the secret waits for a person's approval. One
reread ends it everywhere: the broker process that answers the call tells every other process
serving the same database to reread the same name, so the retag is in force across the deployment
within seconds, except on a process whose database connection has dropped, which catches up at its
own next five-minute read of the namespace. The
change applies to every session that got the secret automatically, where revoking a grant of your
own session in Dispatch withholds it from that session alone.

## Cancel a pending request

A session that no longer needs what it asked for withdraws the request, which takes it off the
approver's list. It names the request by the request id `agent-secrets` printed when it asked
(`agent-secrets request` prints it, and so does a command whose `--wait` ran out):

```console
$ agent-secrets cancel 715ea84a-6f5c-4230-83c9-1cf258acd88b
cancelled at the broker AGENT_SECRETS_URL names
$ agent-secrets status 715ea84a-6f5c-4230-83c9-1cf258acd88b
state: cancelled
source: the broker AGENT_SECRETS_URL names (AWS Secrets Manager)
decided_by: session:2b8627f4-9a2a-4c12-85bf-910144bc0b5c
```

Cancel from the session that made the request. If neither the caller nor its enrollment names
a session, the CLI can cancel another request of the same owner. Calls without a body also keep
the owner check. The owner is the person, Legion claim or machine that made the request
([Concepts](/legion/broker/concepts/#requests-and-grants)). A mismatch is `NOT_YOURS`.
When a caller of the same owner names a different session, the `NOT_YOURS` message names the request's session if it has one.
The broker does not disclose the session ID on an owner or project-access mismatch.
A request of a private Dispatch project also requires project access when the caller uses a
different enrollment. If the caller's credential does not name the project for a person still
on its list, the broker returns `NOT_FOUND`, as it does for an unknown ID.

## End a session

Ending a session's enrollment revokes all of its grants and cancels all of its pending requests
in one step, and the approver's Inbox drops them. A session ends in one of five ways:

- **Its launcher revokes it.** A machine session ends when its process exits: the helper sees the
  registered process go and revokes its enrollment (it logs
  `session retired … why="process exited"`). `agent-secrets-helper sessions` lists the live ones.
  A box's launcher revokes it with `agent-secrets unenroll --helper --enrollment <id>`.
- **Its lease lapses.** A session that stops renewing (a pod that is gone, a box whose
  `agent-secrets renew` stopped, or a machine that went away) is refused
  `ENROLLMENT_NOT_LIVE` on its next renewal from the moment its lease lapses,
  `BROKER_LEASE_SECONDS` after its last renewal. Other session calls are refused `PROOF_INVALID`.
  The broker's sweep ends it on its next run, within `BROKER_SWEEP_SECONDS`, and logs
  `broker sweeper: ended an enrollment whose lease lapsed`. A lease that ran out while no broker
  was serving (every broker process down, or the database out of reach) is not ended: the broker
  gives the session back that time once it serves again
  ([when no broker is serving](/legion/broker/concepts/#when-no-broker-is-serving)). The
  [configuration reference](/legion/broker/reference/config/) gives both settings' defaults.
- **Its machine login is revoked.** Whoever may revoke the machine login that enrolled it — the
  person who approved a person's machine login, the person a person's pod acts for, for that pod's
  login, or anyone signed in for a service's — revokes that login, which ends every session it
  enrolled ([end a machine's login](#end-a-machines-login)).
- **Its machine login ends, for a machine's own session.** A session a machine enrolled under the
  login its Google identity token traded for renews only while that login is live, so it also ends
  when that login passes its expiry — an hour from the token it was minted from, unless the machine
  trades again — or when the machine's account is dropped from the broker's `BROKER_VM_SERVICES`.
  Its next renewal is refused `ENROLLMENT_NOT_LIVE`, the broker logs `broker: machine session
  renewal refused: its machine login has ended`, and it lapses within `BROKER_LEASE_SECONDS`.
- **Its sign-in's credential ends, for a person's sign-in session.** A session enrolled under a
  person's sign-in on a machine renews only while the launcher credential that sign-in holds there
  is live, so it also ends when that credential passes its expiry — an hour from the person's last
  traded Google identity token, unless the machine trades the person's identity again, which it
  cannot once the person's Google account is suspended or deleted — or when the machine's account
  is dropped from `BROKER_VM_SERVICES`. Its next renewal is refused `ENROLLMENT_NOT_LIVE` ("the
  sign-in that enrolled this session has ended"), the broker logs `broker: sign-in session renewal
  refused: its sign-in credential has ended`, and it lapses within `BROKER_LEASE_SECONDS`. So a
  person who leaves loses a machine's access through their sign-in within the credential's hour and
  one lease with no revoke; revoking the sign-in ends its sessions at once ([end your sign-in on a
  machine](#end-your-sign-in-on-a-machine)).

## End a machine's login

A person's machine login lapses `BROKER_LAUNCHER_CREDENTIAL_SECONDS` after its last refresh, and
its helper refreshes it at least daily, but its sessions outlive it either way: a session renews its lease
with its own key, and the broker reads no credential to renew a session a person's machine login
enrolled, so a box keeps working after the machine's credential expires, and so does a machine
session while the helper that renews it runs. (A machine's own session, enrolled under the login
its Google identity traded for, is the exception above: it renews only while that login is live.)
A login
can be ended, with every session it enrolled,
at any time: for a machine that is lost, compromised or no longer used, or a Legion daemon whose pods
must lose their secrets now. Dispatch's machine-login page (`/credentials/machine`) lists **Machine
logins**: every machine logged in as you, the login of each pod that acts for you (one whose account
the broker's `BROKER_POD_OPERATORS` maps to you, or a person's pod of a role namespace whose owner
label named you when it logged in), and every service's login, such as the Legion daemon's,
shown as `<service> on <host>` (`legion-daemon on <host>` for a daemon that sets no
`launcher_service`), each with its **Credential** id, who approved it (`No one:`
and the ServiceAccount that logged in, for a daemon's token login), when its login was issued and
when it expires. The host is the name its machine reported, so two logins can share it; the
credential id is the one every enrollment the login made names, and it tells them apart. A login
that has expired stays listed, marked `expired, sessions still running`, while a session it
enrolled still runs, so revoking every row a machine has ends every session it started, those of
its earlier logins included. Click **Revoke** on its row and confirm. The broker then, at once:

- refuses the login's credential, so it enrolls no more sessions, and ends its refresh tokens, so
  it cannot be refreshed; and
- ends every session it enrolled (machine sessions and boxes, or every worker pod of the Legion
  daemon's login) as [ending a session](#end-a-session) does: each one's grants are revoked and its
  pending requests cancelled, and its next call is refused `PROOF_INVALID`.

Only the person who approved a person's machine login may revoke it; the broker refuses anyone else
`NOT_APPROVER`.
For a person's pod login, only the person the pod acts for may revoke it: the person `BROKER_POD_OPERATORS` now maps the pod's account to, or, for a pod of a role namespace, the owner its label named when it logged in.
The broker refuses anyone else `NOT_APPROVER` too.
Any signed-in full member may revoke a service's login.
A revoked login stays revoked: the machine runs `agent-secrets machine login`
again and its person approves the new code, while the Legion daemon logs in again with its own
Kubernetes token, which no person approves, and enrolls the pods it launches from then on. A worker
pod already running when its login was revoked stays without secrets until the daemon replaces it.
A pod that acts for you logs in again with its own token, under a new credential, the next time it
enrolls, so revoking its login does not keep it out; a person's pod of a role namespace stays out
once the namespace's roster group no longer lists you. To keep a daemon from logging in again,
remove its account from the broker's `BROKER_SERVICE_LOGINS` and redeploy the broker
([Operate](/legion/broker/operate/#what-to-run)).

### A machine that logs in with its own identity

A box of a listed fleet needs no human to log in again: its helper trades the Google identity the
machine already holds, and that trade mints the login. Its credential is keyed by the machine and
the key the trade proved, and `agent-secrets-helper` keeps that key at
`~/.config/agent-secrets/identity-key.pem` so a restart moves the one credential the machine
already holds rather than leaving a second behind. The two together mean a revoke alone does not
cut such a box off: within the hour the helper trades again, the broker inserts a **new live
credential bound to that same key** — a revoked row is no longer the one a trade of that subject
moves — and anyone who copied that key file signs launcher proofs again under the new credential's
id, enrolling sessions that read what the fleet's service may read.

To cut off a machine whose key may have been copied, in this order:

1. **Remove the key.** Delete `~/.config/agent-secrets/identity-key.pem` on the machine.

2. **Restart the helper**, with `systemctl --user restart agent-secrets-helper.service` or
   `agent-secrets-helper install --restart-with-sessions`. It makes a new key, and its next trade
   holds a credential under a subject of its own, so the copied key is the old login's and
   nothing else's. A restart ends the grants of the sessions registered with it, which is why
   `install` refuses one without that flag.

3. **Revoke the old login** on the machine-login page, by the credential id the old key held —
   the row whose **Credential** id is not the one the new trade issued. That ends it and every
   session it enrolled, as above.

In the other order the revoke is undone within the hour, because step 1 has not happened yet and
the helper trades the key it still holds. None of it reaches the machine's own Google identity
token, which is what the trade proves in the first place: a box you believe is compromised comes
out of its fleet (`BROKER_VM_SERVICES`, then redeploy the broker), after which its credential
stops authenticating at its next call and no trade of it is answered
([Operate](/legion/broker/operate/#a-copied-machine-token)).

From your own shell on a logged-in machine, `agent-secrets machine list` lists your own machines'
logins and your pods' logins, row for row as the machine-login page lists them, and
`agent-secrets machine revoke` ends one, under that machine's login. A service's login is not
listed there, and `machine revoke` of one is refused `NOT_FOUND` as for an id it does not know.
Revoking the machine's own login (its id is the one `machine revoke` warns about) ends that
machine's access too: its next command is refused `LAUNCHER_INVALID` until it logs in again.

```console
$ agent-secrets machine list
CREDENTIAL_ID                         HOST                 APPROVED_BY      ISSUED                EXPIRES               STATE
d4187389-953c-4156-90c1-1dd937e9bf0b  example-host-devbox  ada@example.com  2026-10-10T14:56:01Z  2026-10-17T14:56:01Z  ok
a2df6d16-adc1-434e-b479-496defb3a5c8  example-host-laptop  ada@example.com  2026-10-10T14:55:53Z  2026-10-17T14:55:53Z  ok
Every row is a login to the broker AGENT_SECRETS_URL names.
$ agent-secrets machine revoke 8f4c8ae4-b73e-4a60-a591-725667480f1a
agent-secrets machine revoke: no such machine login (NOT_FOUND); asked the broker AGENT_SECRETS_URL names
$ agent-secrets machine revoke a2df6d16-adc1-434e-b479-496defb3a5c8
revoked a2df6d16-adc1-434e-b479-496defb3a5c8 at the broker AGENT_SECRETS_URL names
```

The machine-login page lists the services' logins, the Legion daemon's, beside them, and revokes
them. This one a person approved before services logged in with their own Kubernetes token; a
daemon's token login is listed the same way with `approved_by` empty and `subject` naming its
ServiceAccount. `person` is null on both rows. Only a person's pod login, a token login of an
account that `BROKER_POD_OPERATORS` maps to a person or of a person's pod of a role namespace, names
that person there, and only that person's list holds it:

```console
$ printf 'Authorization: Bearer %s' "$(cat "$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")" | curl -s -H @- "$AGENT_SECRETS_URL/v1/launcher-credentials?approver=ada@example.com"
{"credentials":[{"credential_id":"d4187389-953c-4156-90c1-1dd937e9bf0b","host":"example-host-devbox","service":null,"subject":null,"person":null,"approved_by":"ada@example.com","issued_at":"2026-10-10T14:56:01.121955Z","expires_at":"2026-10-17T14:56:01.122701Z","expired":false},{"credential_id":"8f4c8ae4-b73e-4a60-a591-725667480f1a","host":"example-host-cluster","service":"legion-daemon","subject":null,"person":null,"approved_by":"bob@example.com","issued_at":"2026-10-10T14:55:59.906427Z","expires_at":"2026-10-17T14:55:59.9071Z","expired":false}]}
$ printf 'Authorization: Bearer %s' "$(cat "$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")" | curl -s -X POST -H @- -d '{"approver":"ada@example.com"}' "$AGENT_SECRETS_URL/v1/launcher-credentials/8f4c8ae4-b73e-4a60-a591-725667480f1a/revoke-by-approver"
{"state":"revoked"}
```

(Those are the calls Dispatch's server makes, as above.)

`STATE` is `expired` for a login past its expiry whose sessions still run. `--json` prints the
broker's answer, the machine-login page's rows for your own machines and your pods. On the machine
whose login was revoked, every machine and grant command is refused from then on:

```console
$ agent-secrets machine list
agent-secrets machine list: the launcher credential is not valid (LAUNCHER_INVALID); this machine's launcher credential at the broker AGENT_SECRETS_URL names is expired or revoked; run: agent-secrets machine login, and have a human approve it
```

Nothing tells the machine's helper; it finds out the next time it calls the broker. A session's
renewal, within a third of `BROKER_LEASE_SECONDS`, is refused; revoking that session's enrollment is
refused too, and the helper drops the credential and logs at ERROR `the broker refused the launcher
credential (…); cleared: no session can enroll under this machine's credential; run: agent-secrets
machine login, and have a human approve it`. A helper with no session running finds out at its next
refresh, within a day, or when it restarts: the broker refuses the refresh, and the helper drops the
login, deletes its machine file and logs at ERROR `the broker refused the machine login's refresh:
it was revoked, lapsed, or its refresh token was reused; cleared: no session can enroll under this
machine's credential; run: agent-secrets machine login, and have a human approve it`. A person
signed in on the machine still enrols sessions under their own sign-in. From then
`agent-secrets machine login-status` exits 1 and prints the cause, here a refused session call:

```console
$ agent-secrets machine login-status
expired
agent-secrets machine login-status: the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch); run: agent-secrets machine login, and have a human approve it
```

The Legion daemon finds out when it next enrolls or ends a pod: the broker refuses its credential
`LAUNCHER_INVALID`, and the
daemon logs in again with its Kubernetes token, under a new credential, unless its account is no
longer in the broker's `BROKER_SERVICE_LOGINS`. The pods it had enrolled do not wait for that:
their sessions ended with the revoke, so their agents' `agent-secrets` calls are refused
`PROOF_INVALID` from then on. The daemon does not enroll a running pod again: each stays without
secrets until the daemon replaces it, and only the pods launched after its new login are enrolled.

Stopping the helper stops the machine from enrolling sessions until it starts again, but it ends
none, and the helper resumes its login when it starts. A machine session lapses within
`BROKER_LEASE_SECONDS` once the helper stops, since the helper is what renews it. A box renews
itself (`agent-secrets renew`), so it keeps working after the helper stops and after the machine's
credential expires. Revoking the
machine login ends both, and its row stays on the machine-login page while either runs, marked
`expired, sessions still running` once the login has expired. Without Dispatch, end each box with
`agent-secrets unenroll --helper --enrollment <id>`, run against a helper logged in as the box's
operator, or stop its `agent-secrets renew`, after which it lapses within `BROKER_LEASE_SECONDS`.

## End your sign-in on a machine

Signing in on a machine with `agent-secrets login` gives that machine a login of its own carrying
you, so a session it enrols reads your secrets
([Concepts](/legion/broker/concepts/#sessions-and-enrollment)). Dispatch's **Settings** page
lists those sign-ins beside your live grants, as **Sign-ins**: one row per machine you have
signed in on and not revoked, naming the machine's fleet account, the first characters of the box
key's thumbprint, which is what tells two boxes of one fleet apart, when you signed in there and
when that box last used the sign-in. Click **Revoke** on a row and confirm.

Revoking ends three things at once: the sign-in, so the box key it was made with trades no token
for you again; every access token it already minted, so the sessions running there lose Dispatch
within seconds; and the machine login that sign-in held, so every session it enrolled ends as
[ending a session](#end-a-session) does. Dispatch serves a revoked access token for up to eight
seconds: it asks the broker whether a token is live and reuses that answer for as long as the
answer's `valid_for` says, at most eight seconds, rather than asking once per request. The eight
seconds start when Dispatch sent the question, on its own clock, so an answer that took long to
arrive is kept that much less. A live socket (`/ws/live`) or a document socket
(`/ws/doc/{room}`) the token already opened is checked every second (`defaultCredentialCheck`,
`packages/envoy/internal/dispatch/api/server.go`) against the answer Dispatch reuses for requests.
When that answer runs out, the check asks the
broker again and waits at most one second more for it: if the broker says the token is no longer
live, the socket closes as revoked, and if the broker has not answered by then, the socket closes
with the code on which its client reopens it at once, and Dispatch asks the broker afresh when it
does. So the socket closes within about eight seconds of a revoke when the broker answers at once,
and at most about nine seconds after it. Your sign-ins on
other machines, and the fleet's own machine login, are untouched — the machine goes on reading what
its service owns. Nobody sees or revokes anyone else's sign-ins: Dispatch names the person from its
own session, so another person's id is an id the broker does not have.

What it ends is the box key, not your Google grant. `agent-secrets login` keeps Google's refresh
token on the machine beside that key, and anyone who can read that machine's files can copy both
and sign in again from somewhere else, as a sign-in of its own, which this revoke does not reach.
So to cut off a box you believe is compromised, revoke the grant at Google — your Google Account's
**Security → Your connections to third-party apps** page, the entry for the sign-in client your
deployment uses — which ends every copy of that refresh token at once. Revoking the sign-in here
is the right tool for a box you have simply finished with.

Signing in again with the very key that was revoked is refused: the box makes a new key, which is
a sign-in of its own. Run `agent-secrets login` on the machine to sign in again.

## End a person's sign-in to the broker

The sessions above are agents'. A person's own sign-in to the broker's approval page is separate:
it lasts a day at most, is never extended, and ends when they sign out. Nobody ends someone
else's from a page; an operator ends every browser session one login holds by running the
broker's own subcommand, `envoy-broker end-sessions <login>`, in a one-off process of the image
with the serving broker's settings
([Ending a person's sessions](/legion/broker/operate/#ending-a-persons-sessions) and
[Running a subcommand](/legion/broker/operate/#running-a-subcommand)). Revoking a
grant or a machine login does not need a broker sign-in and never ends one.

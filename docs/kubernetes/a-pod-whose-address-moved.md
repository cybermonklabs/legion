# A pod whose address moved

A role process's addresses are fixed when it is launched, and nothing changes a running process's argv or environment.
The daemon hands every role process, the daemon-launched controller's included, six from its configuration.
The worker stream listener, `tcp://<advertise_host, or bind with none set>:<worker_stream_port>`, is in every launcher container's command (item 2 of [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)), so it is fixed for the pod's life:
a launcher dials it and never redials elsewhere.
The other five reach a generation's Oh My Pi in the start command its launcher receives, never in the pod spec, so they are fixed for that generation's life:
`LEGION_DAEMON_URL` (`daemon_url`), `ENVOY_NATS_URL` (`nats_urls`), `ENVOY_URL` (`envoy_url`), `DISPATCH_URL` (`dispatch_url`) and, when the runtime enrolls pods, `AGENT_SECRETS_URL` (`runtime.kubernetes.agent_secrets.url`);
Each moves when the daemon restarts with its key changed, and with no `advertise_host` set the stream also moves when the daemon restarts on another host.
A daemon that restarts re-adopts each live claim by its recorded locator (the boot orphan sweep), and re-adoption alone would leave the role holding the old addresses:
a launcher dialling a stale stream reaches the new daemon only while something still answers at the old address, and a stale `LEGION_DAEMON_URL` fails every call the agent makes to the daemon's API (its phase completion, its record read) once nothing answers at it, while its stream still works.

So the runtime compares a role's addresses with what it hands now on every evaluation of the role (each watch event, the probe-interval sweep, each probe):

- **The stream** is read from the `roles` container's launcher command in the pod spec, and decided with the launcher's own state.
  A launcher on a moved stream reaches this daemon only while its old address still leads here (a Service that maps the old port to the new listener), so a launcher that has not reached this daemon is never read as gone for it.
  A pod that is not yet Running, or that also holds a move no turn waits for (the layout before one container, the controller's drift), is reported at once.

- **The secrets broker's enrollment**, for a role that enrolls, is read from the pod spec at the same point:
  the `agent-secrets-token` volume's projection of the broker's token (its audience, expiry and path) and the role's own key directory, which a generation of the role started now runs against.
  Like the stream, both are fixed for the pod's life, so turning `runtime.kubernetes.agent_secrets` on, or changing its `audience` or `token_expiry_seconds`, leaves every running workflow role holding a pod that lacks them.
  Where the block names an `exchange_audience`, the `agent-secrets-exchange` volume's projection of the exchange token (its audience, expiry and path) is read the same way, and a pod that lacks it, or projects another audience, has drifted as an enrollment that lacks its token has.

- **The other five** are read from a record on the issue Sandbox (`addresses.go`).
  Before it sends a generation's start command, the daemon merge-patches the role's own annotation, `legion.dev/addresses-<role>`, with the generation and, for each of the five, its variable, its name and the sha256 of its whole value.
  The patch carries the Sandbox's uid, so a Sandbox deleted and recreated meanwhile is never written, and it leaves every other role's annotation as it was.
  A later daemon reads the record from its informer cache, with no API read of its own, and compares the digests once the role's launcher reports it runs that generation.
  A role with no record, or a record of another generation, is never stale, so a generation started before records existed is not relaunched for want of one;
  a record that cannot be read is reported stale, and the relaunch writes a fresh one.
  The record holds no raw value: a URL's credentials travel only in the start command, never into a cluster object.

A role holding any other value is reported `stale_address` rather than `alive` (`ObservationKind`, `internal/runtime/runtime.go`), and the observation's detail names each address that moved, with the name it holds and the one a generation started now is handed (`--connect
tcp://192.0.2.5:13371, now tcp://192.0.2.7:13371`, `ENVOY_URL https://envoy.internal.example, now
https://ENVOY.INTERNAL.EXAMPLE`, or `agent-secrets-token audience=agent-secrets expiry=3600s
path=token, now audience=agent-secrets-next expiry=3600s path=token`).
The supervisor logs that detail, so every printed endpoint is constructed from its scheme, host and port alone, or, when userinfo is present, its scheme and `[a URL with credentials]`, since a password holding an unencoded `@` leaves its tail after the last `@`, where a host would be.
Path, query and fragment never appear, which also protects a value an earlier daemon accepted before the current endpoint grammar refused queries and fragments, and a value that yields no scheme and host is named only `xxxxx`.
`ENVOY_NATS_URL` is named entry by entry from the URLs the loader accepted, never by splitting the joined value, since raw commas are valid in userinfo.
A role this daemon started always compares equal, so only the roles a daemon under another configuration started are ever reported, from the boot that re-adopts them; nobody runs a command for it.
The operator's own variables (`runtime.kubernetes.pod.env`) are not compared: a change there reaches the pods created after it.

The supervisor relaunches a reported claim through the launch path a death uses:
a `Resume` of its recorded session, or a `Spawn` when it has not registered yet.
When it does so follows from whether a turn runs, and what the relaunch replaces follows from what moved.

A role in a turn whose every moved address is one a running turn may finish under — the stream, `LEGION_DAEMON_URL`, `ENVOY_URL`, `ENVOY_NATS_URL`, or the controller's role profile (`movesThatWaitForTheTurn`, `addresses.go`) — is reported with an after-turn hold, and its claim keeps the process through that turn (dispatch://INFRA-3570/spec#b-w-in-flight).
The hold settles in one of three ways:
the turn's end reaches this daemon over the route the process still holds, and the claim is relaunched once, after it;
the generation's exit is confirmed or reported (its container terminated, or its launcher reports the generation exited, also when that launcher lost contact after the report), and the claim is read `gone`, as any death is;
or an operator acts on the claim.
Loss of contact settles nothing, and no timer ends the hold: a launcher and a worker shim that cannot reach this daemon may still run the turn.
So with no route back to this daemon, a held claim waits in its turn until the route returns, Kubernetes reports its container terminated, or an operator acts.
While the launcher has not reached this daemon, the hold also reads the address record of the generation the claim runs: a move there no turn waits for is reported at once, as it is with the launcher connected.
A record that cannot be read, beside a move the turn waits for, waits with that move, connected or not, and is decided when the turn ends; a record that cannot be read with no known move is reported at once.
A Running pod whose status has no row for the role's container is decided by its launcher's report when that launcher does not run the recorded generation (it reports the exit, another generation, or no child), and by an exit it reported before it lost contact.
A role not in a turn is relaunched at once.

An issue pod whose launcher dials a stale stream, or which runs the layout before one container, cannot run its roles as a pod created now would, and no worker of it can be asked to push first:
such a launcher redials only the address it was started with, so it reaches this daemon only while that address leads here, and that layout's workers predate the contract that added the op (`movedInPod`, `packages/daemon/internal/runtime/sandbox/addresses.go`).
Every role of such a pod is reported from the boot that re-adopts them:
the first of them relaunched, at once or when its turn ends, replaces the pod, under the pod's launch turn, and the others, whose relaunches wait on that turn, resume into the new pod, whose launcher dials the current stream for every role.
None of them is charged, and none is found gone when the pod is replaced under it.
What an issue pod lacks that its workers can be asked about first — the broker enrollment its roles are started against now, the exchange identity, the operator mount holding a file `role_config_files` names for any of its roles, the session store it was created under, and the gh projection a pod made now would carry — is drift rather than a moved address (`driftedInPod`):
The relaunch keeps that pod.
If the session store changed, the role waits for an update round instead of starting in it, and so does a role that would hold no required credential without the exchange identity.
Such a waiting role opens the round, and the round replaces the pod after all requested roles answer, no turn runs and the latest reports name no running background work, or when it reaches its bound ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
For every other one of these the pod keeps working until it is next made.
The controller's pod holds every one of those facets as a moved address, since no round covers it (`roundCovers`):
it is replaced at its relaunch when its one launcher dials a stale stream, when it lacks the broker enrollment under `runtime.kubernetes.agent_secrets`, and when it lacks the mount of one of its own `role_config_files`.
A role whose environment alone moved, the broker's URL and the other addresses its agent is told among them, starts its next generation in the same pod, handed the current values, and the pod and its other roles are left as they are.
The stale observation is never charged, since the process did nothing wrong; a relaunch the runtime refuses is charged as any launch failure is.
A turn the stale process was in when a move no turn waits for is reported (`DISPATCH_URL`, `AGENT_SECRETS_URL`, `LEGION_SLACK_CHANNELS`, the layout, the controller's drift) used the addresses it holds and ends with the relaunch, so the turn is lost:
its task goes back to waiting and is sent again once the relaunched agent is ready, the recovery a death in a turn gets.

The record costs one API write per generation started, the annotation's patch (844 bytes in the runtime's tests, with Dispatch and the broker unset), where a start in a running issue pod made none before.

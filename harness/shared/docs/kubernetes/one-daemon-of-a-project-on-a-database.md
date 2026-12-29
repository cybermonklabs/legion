# One daemon of a project on a database

A daemon holds its project on its database while it runs, so a second live daemon of the same project on the same database waits for it and then stops.
The hold is a PostgreSQL session advisory lock: `internal/store/project_lock.go` takes, checks and releases it, and the daemon's `run` waits for it, checks it while the daemon runs and lets it go last (`internal/daemon/project_lock.go`).

**When the boot takes it.**
The boot takes the hold right after its store opens (`store.Open`), before the claims check, the migrations and the boot's `daemon_boot` row, so a refused boot has written nothing to the store.
It takes it on a connection of its own, outside the store's pool, so a daemon holds one connection more than its `pool_max_conns`.
That connection is made from the pool's parsed settings, never from the raw `postgres_dsn`, whose `pool_max_conns` the server would refuse.
The key is `hashtextextended('legion.daemon:' || <project>, 0)`, taken with the one-key `pg_try_advisory_lock(bigint)`, and every later release keeps that prefix and that seed, since a daemon refuses another release's daemon only while both take the same key.
Once the boot holds it, it logs `legion daemon took its project's hold` at info, with `project`, `host`, `pid` and `serverPid` (the hold's server session), before it migrates.

**The holder's name.**
The hold's session names its daemon in its `application_name`: `legion <project> boot <id> pid <pid> host <host>`, with the daemon's `daemon_boot` row, its process id and its host name, which in a pod is the pod's name.
It reads `boot -` until the daemon names its boot there, which the daemon does after it records the boot; a naming that fails is only logged (`legion daemon could not name its boot on its project's hold`), so a session can still read `boot -` after its daemon recorded a boot.
PostgreSQL keeps 63 bytes of the name, so the host comes last, where a long name is cut, and a cut host is a prefix of the daemon's host name.

**The wait.**
While another session holds the key, the boot tries again until at least 90 seconds have passed since its first try: it waits 1, 2 and 4 seconds between its first tries and then 5 seconds between each two, 21 tries whose waits add up to 92 seconds.
So a boot takes the hold at most 5 seconds after the daemon before it lets go.
The wait covers the 30 seconds a deleted pod is given to stop while its ReplicaSet already starts the replacement, and the 60-second idle bound below, for a holder that went silent.
Each wait logs `boot probe failed transiently; waiting to run it again` at warn, with `probe` `project lock` and the refusal below in `detail`, so each wait line names the holder.
A stop while the boot waits ends the boot as a clean stop.

**The refusal.**
When the last try is refused too, `legion start` prints the refusal after `legion start:` and exits with status 1.
The refusal is one of two texts:

- `project <PROJECT> is held by another live daemon on this database: daemon_boot row <id> (started <time>), pid <pid>, host <host>, server session <server pid> since <time>`
  names the live daemon: its `daemon_boot` row and that row's start, where the holder's session names that row, or `a holder whose session names no boot` in their place; its process id and host name, from its session's name; and its server session's pid and start, from `pg_stat_activity`.
  Where the holder's name gives a boot whose row cannot be read, the refusal names `daemon_boot row <id>` alone, with no `(started …)`.
  A part the server does not show reads `unknown`, or `an unknown time` for a time.
  It names no other `daemon_boot` row, not even one with no end that an earlier boot left.

- `the hold keys of projects <PROJECT> and <OTHER> collide on this database: …`, followed by the same holder, is the refusal where the holder's session names another project.
  The two projects' keys are then equal: each key is a 64-bit hash, so that happens only by chance.

**The check.**
While the daemon runs, it checks its hold every 10 seconds, and each check has a bound of 5 seconds: the hold's session must answer within it, and `pg_locks` must show the key granted to that session.
A session that does not answer, or no longer holds the key, is lost: the daemon logs `legion daemon lost its project's hold's session; it takes the hold again on a new one` at warn, with the reason in `loss`, closes that connection, and dials a new one to take the key again.
Right after each dial, the boot's included, and before it takes the key on the new session, the daemon reads that session's server pid and `backend_start` from `pg_stat_activity` and records the pair.
What the take on the new session finds decides the rest:

- The key is free: the daemon takes it, logs `legion daemon took its project's hold again after its session ended` at warn with the new `serverPid`, and serves on.

- A session the daemon dialled before, one whose server pid and `backend_start` it recorded, holds the key, since the server has not ended that session yet: it is the daemon's own earlier session, and the daemon logs `legion daemon's project hold is still held by its own earlier session, which the server has yet to end; the next check takes it again` at warn, and the next check tries again.
  The server ends that session at its idle bound at the latest, where it has one.
  A pid alone does not tell that session from another daemon's, since the server gives a pid again to a later session, so the daemon matches the pid and `backend_start` it recorded at the dial, even where the answer to its take was lost.

- The dial or the take fails, or the store does not answer within the bound: the daemon logs `legion daemon could not take its project's hold again; the next check tries again` at warn, and the next check tries again.

- Any other session holds the key, one with the pid of a recorded session and another `backend_start` included, so another daemon now drives the store: the daemon logs `legion daemon lost its project's hold to another daemon` at error, with the holder's `application_name` in `holder`, and its process exits with status 1 at once.
  It exits as a crash does, with no drain, no stamp on its `daemon_boot` row and no other write to the store: a drain lets the decisions that API routes asked for run on for up to 8 seconds, and they would write to a store the other daemon drives.
  Its issue pods and panes go on, and the daemon that holds the project takes them over as it takes over a crashed daemon's.

**The idle bound.**
On PostgreSQL 14 and later the take sets `idle_session_timeout` to 60 seconds on the hold's session, the time of six checks.
The server then ends a session that sends nothing for 60 seconds, whatever TCP does, so a daemon whose host was lost or whose process froze lets its project go within 60 seconds, while the checks keep a live daemon's session inside that bound.
On an older server, or one whose version the daemon cannot read, the take sets no bound and logs `store: the server sets no idle bound on the project's hold, so a silent holder keeps the hold until TCP ends its session` at warn, with the version as the server gave it in `serverVersion`.
There a silent holder keeps the hold until the server's TCP keepalive ends its session, and an operator can end it sooner by hand ([Clearing a hold a vanished daemon left](#clearing-a-hold-a-vanished-daemon-left)).

**The release.**
The daemon's stop stops the check first, before the drain and the boot's stamp, whichever way the stop begins: a signal, the API server's end or a start that failed.
So while a deleted pod drains, its replacement waits on the hold, and a proxy sidecar that ends during the pod's termination is not read as a lost hold, which would end the process with its boot unstamped.
The hold ends last, after the store's pool is closed, within 2 seconds (`lockReleaseTimeout`): the daemon runs `pg_advisory_unlock` on the hold's session, which frees the key before it answers, and then closes the session.
Every return of the daemon's run once the hold is taken lets it go before the run returns, a boot refused after the take included, so the next boot of the project takes the hold at once.
The stop's bounds are its budget, 10 seconds, then the NATS close's 2, the stamp's 10, the store close's 2 and the release's 2, so the daemon returns at most 26 seconds after its stop begins, inside the 30 seconds a pod is given between SIGTERM and SIGKILL.
A process that ends any other way, by a crash or SIGKILL, ends its session, and the server frees the key as that session ends.

**The route to the database.**
`postgres_dsn` must reach the server directly, with no pool between.
A proxy that copies each client connection's bytes to a server connection of its own, as Google's `cloud-sql-proxy` does, is a direct route.
A pool gives the server session that one client left to the next client, with its pid and `backend_start`, so the daemon could not tell its own earlier session from another daemon's.
In transaction mode (PgBouncer's `pool_mode = transaction`, or any pool that hands each transaction whichever server connection is free), a session advisory lock does not hold at all, so the hold refuses no second daemon.
The daemon does not detect a pool.

**The limits.**

- A daemon of a release before this one takes no hold, so nothing refuses this release's daemon beside it.
  Before an upgrade, stop the earlier daemon: scale its Deployment to 0 and wait for its pod to go, rather than roll one image onto the other.

- The hold acts on one database.
  Two daemons of one project whose `postgres_dsn` names two databases are not refused.

- A lost hold leaves a window.
  A check sees a loss within 15 seconds, an interval of 10 and a bound of 5, and until then the old daemon can still write while a new holder starts.
  A process frozen for more than 60 seconds loses its hold to the server and, when it wakes, can write until its next check.
  A new boot opens its store, migrates and probes before it writes a claim, and no gate on each write closes that window.

## Clearing a hold a vanished daemon left

A hold lasts as long as its server session.
A session can outlive its daemon where the server sets no idle bound (below PostgreSQL 14) and TCP has not ended it yet, and every boot of the project then waits at least 90 seconds and is refused, naming that holder.
To end such a session, run `psql` as [Reaching the daemon's database by hand](reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand) says, as the daemon's own login, which sees that session's columns in `pg_stat_activity` and may end it:

1. Read the holder, with `<PROJECT>` replaced by the project's key:

   ```sql
   select a.pid, a.application_name, a.client_addr, a.backend_start, a.state_change
   from pg_locks l
   join pg_stat_activity a on a.pid = l.pid
   where l.locktype = 'advisory' and l.granted and l.objsubid = 1
     and l.database = (select oid from pg_database where datname = current_database())
     and l.classid::bigint = (hashtextextended('legion.daemon:<PROJECT>', 0) >> 32) & 4294967295
     and l.objid::bigint = hashtextextended('legion.daemon:<PROJECT>', 0) & 4294967295;
   ```

   A one-key advisory lock shows its key in two halves, the high 32 bits in `classid` and the low 32 bits in `objid`, each as an unsigned number.
   The mask `& 4294967295` is needed: about half of all keys are negative, and the shifted high half of a negative key is negative too, so without the mask the query finds no row.
   `pid` is the holder's server session, and `application_name` names its daemon, `legion <project> boot <id> pid <pid> host <host>`.

2. Confirm that no running daemon is the holder.
   The host in the holder's name can be cut, since the server keeps 63 bytes of the name: for a project key of four letters such as `ACME`, `legion <PROJECT> boot <id> pid <pid> host ` takes about 33 of them, and a Deployment's pod is named `<deployment>-<replicaset hash>-<5 characters>`, about 35 bytes for a Deployment named `legion-acme-daemon`, so the server cuts such a host.
   Under Kubernetes, list the pods whose names start with the host, each with its `STATUS`: `kubectl -n <namespace> get pods --no-headers | grep '^<host>'`.
   `kubectl -n <namespace> get pod <host>` answers `NotFound` for a cut host, and that proves nothing; `kubectl get pods -o name` prints each name as `pod/<name>` and no status, so neither answers this step.
   A pod and its replacement share that prefix and can have the same pid, so the holder's `daemon_boot` row and its server session, the `pid` and `backend_start` that step 1 read, tell the holder apart.
   Confirm that no pod those lines list as `Running` is that daemon.
   A daemon's log names its boot in `boot` of its `legion daemon started` line, and a server session of its own in `serverPid` of each of these lines: `legion daemon took its project's hold`, `legion daemon took its project's hold again after its session ended`, and `legion daemon's project hold is still held by its own earlier session, which the server has yet to end; the next check takes it again`.
   The last one names a session of the daemon's own that the server has not ended yet: either one whose take answer the daemon never read, which no other line names, or one it took and logged as taken before, in one of the first two lines, whose session stopped answering the daemon.
   The holder is that daemon where one of these lines gives step 1's `pid`, at a time after step 1's `backend_start`.
   Under tmux, the host runs no process `<pid>`, and `legion status <PROJECT>` there prints `legion <PROJECT>: not running`.
   Where a running pod or process is that daemon, stop here: it still holds its project.

3. End the holder's session, where `<server pid>` is the `pid` that step 1 read:

   ```sql
   select pg_terminate_backend(<server pid>);
   ```

   The server frees the key as the session ends, and the next try of a waiting boot, or the next boot, takes the hold.

Ending the session of a daemon that still runs hands its project to a boot that waits for it, where one does: the running daemon's next check then finds another daemon holding the project, and its process exits with status 1 with no drain.

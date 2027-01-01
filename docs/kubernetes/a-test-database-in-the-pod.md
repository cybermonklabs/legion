# A test database in the pod

A role whose change owes a Postgres test has one in its own pod.
The image carries the PostgreSQL 18 server with `pgvector` 0.8.7 and `pg_textsearch` 1.5.1 beside the `psql` in [Worker image](worker-image.md#worker-image)
— 18 is CI's version and Cloud SQL's — and `/usr/local/bin/legion-testpg`, whose `ensure` runs `initdb` if the data directory is empty, starts the server on loopback port 5433, and creates the DSN's login role and the database the DSN names, owned by that role.

A deployment turns it on with `runtime.kubernetes.test_postgres: true`, a key of its own beside `pod` rather than inside it.
Then:

- The **roles container's launcher**, PID 1 of the one `roles` container, runs `legion-testpg
  ensure` once at container start, before any role's agent, and every 15 seconds after, so a postmaster that exits is restarted and a start that died with the server up but its role, `vector` or database unmade is finished by the next tick:
  what `ensure` tests is the DSN, not the port.
  It is not `runtime.kubernetes.setup`: that command runs inside a role's own namespaces as a process of that role's generation, so the server would die with it, and the next role would find a stale data directory and no postmaster.

- The **daemon** puts `LEGION_TEST_PG_DSN` in the start command of every role of such an issue pod, and refuses the name in `runtime.kubernetes.pod.env`, so no deployment line can point a role at another server.
  The value it sends is `postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable`, the one database every image's server serves, and the pod's launcher replaces it with the DSN that launcher serves, or takes the variable out when it serves none.
  The deployment pins the daemon and the worker image apart, so the process that serves the database is the one that names it: a role is told the database its own pod's server holds, whichever of the two builds is older.

- The **data directory** is `/var/run/legion/roles/testpg` (`LEGION_TESTPG_DIR`), on a volume the daemon mounts there and covers inside every role namespace, so no role can write or corrupt the cluster while its tests use it, and the volume dies with the pod
  — every issue starts on an empty cluster.
  The volume is a disk `emptyDir`, or, where the deployment sets `runtime.kubernetes.test_postgres_disk`, a disk of its own ("A disk of its own" below).
  The `emptyDir` carries no `sizeLimit`, as the role homes volume beside it does not:
  what bounds it is the pod's own ephemeral-storage limit, and a runaway test that fills the node's disk through it is evicted with every role of the issue.
  The WAL settings below bound the server's steady state, not a test writing rows.

- The **server's log** is `server.log` in that directory.
  The launcher names the file to the script (`LEGION_TESTPG_LOG`) and creates it before the first `ensure`, and every role reads it at `/var/run/legion/testpg.log`, the path `LEGION_TEST_PG_LOG` names:
  role-init binds that one file there read-only, over an empty root-owned file the image makes.
  It binds the file and not its directory because gVisor does not lock a read-only bind.
  Measured in an issue pod on 2026-11-17, a role's own `unshare -Urm` remounted a read-only bind read-write, which Linux refuses; the cover over the roles directory held (its unmount answered `EINVAL`).
  A role with a writable view of the directory could replace `server.log` with a link, and the next `pg_ctl start` or `ensure` would write the server's output through it, into `postgresql.auto.conf` for one.
  A role that remounts its view of the bound file read-write the same way can write the file, truncate it or `chmod` it, since the file is the launcher's and a role's agent maps to the launcher's user;
  it can neither replace the file with a link or another file nor remove it, since the file is a mount point: measured in an issue pod on 2026-11-18, after that remount a rename over it, an unlink of it and a link over it each answered `EBUSY`.
  Nothing that reads the cluster's configuration reads the log.
  A `chmod 000` would make the next start's writes to the log fail, and with them the start, so `legion-testpg` puts the log back as a regular file of its own, mode 0600, at the head of every start, and the image's build proves a restart over a `chmod 000` log.
  role-init opens the log without following a link and binds it only when it is a regular file, so nothing planted at the log's path reaches a role.
  The script and the server only ever append to the file or truncate it in place, so every role's bind keeps pointing at the file the server writes.
  The daemon's image probe (`legion probe-image --role-namespaces`) makes the same read-only bind of a file, so a runtime that refuses it fails the boot probe rather than every role's start.
  The server logs every connection with `log_connections=all`: the backend the postmaster forks for a connect writes a `connection received` line with the client's port, then the authentication, the authorization, and the setup time with the fork's share of it.
  With `log_disconnections` it logs each session's end.
  That costs about 350 bytes a connection (measured over 4,241 connections, about half of them refused at `max_connections`), for the pod's life, and the launcher's own `ensure` every 15 seconds is one more connection each time, whose five lines measured 653 bytes, about 3.7 MB a day:
  whatever bounds the data directory's volume bounds the log as well, which is on that volume.
  So a connect that failed with lines of its own failed in the server, and the log names why;
  a fork the postmaster could not make logs `could not fork new process for connection` instead, with no `connection received` line;
  and a connect with neither line never reached the postmaster.
  The listen queue Postgres asks for is twice `max_connections` (`legion-testpg`'s comment gives the number), more than the 1,024 gVisor allows (`net.core.somaxconn`), which caps it at 1,024, and gVisor's network stack drops a burst past that while the postmaster is still forking, with no line at all.
  Measured on 2026-11-17 against a server whose queue was 40, a burst of 2,500 connects ended some in EOF, which libpq reports as `server closed the connection unexpectedly`, and left the rest waiting until the client's own timeout, while the postmaster stayed up and served the next connect at once;
  under that burst a fork took 20 ms at the median and 109 ms at the 95th percentile.
  No server setting widens the queue past the runtime's 1,024, so a suite that opens more connections than that at once has to open them in smaller steps or retry them.

- The DSN's user is `legion_test`, created `LOGIN CREATEDB CREATEROLE NOSUPERUSER` after the start;
  `initdb`'s superuser is the container's own OS user (`legion`).
  A test gets `create
  database`, `drop database` and `create role` and not the cluster superuser, because a superuser can `COPY … TO PROGRAM` and so run commands as the server's process.
  `CREATEROLE` is there because a suite that makes a role and then connects as it
  — CI's Postgres lets it, since every login there is a test login — would otherwise fail in the pod alone.
  So that the role it makes can log in, `pg_hba.conf` trusts every role on loopback, and the line before that rejects the cluster's superuser over TCP:
  a test that creates a role and connects as it works in the pod as it does in CI, and no login over the DSN's port
  — the superuser's own name included — reaches the superuser, so the trust the created roles need cannot be turned into `COPY … TO PROGRAM`.
  The role is also granted `pg_signal_backend`, which `drop database … with (force)` needs to end the backends still attached to the database it drops
  — an autovacuum worker among them — and which reaches nothing else: it signals a backend and gives no read, no command and no database the role is not already in.
  A plain `drop database` makes the server end that autovacuum worker itself and needs no such right:
  the clause is there to end a connection a test left open, which is why the helpers write it.
  Without the grant `packages/daemon/internal/workflow`'s tests fail in the pod alone, at a different three each run, with `permission denied to terminate process` (SQLSTATE 42501), and pass in CI, whose login is a superuser.
  It is granted `pg_monitor` too — `pg_read_all_settings`, `pg_read_all_stats` and `pg_stat_scan_tables`.
  Every role connects as the same login, so each already sees its siblings' backends in full in `pg_stat_activity`;
  what the grant adds is the detail of backends under other roles of the cluster, the superuser's connections from `ensure`'s steps and the login roles a suite creates and connects as, of background processes such as autovacuum, and the settings only a superuser reads.
  It reads no file, since it does not hold `pg_read_server_files`, and runs no program.
  The role is granted `SET` on the parameter `session_replication_role` too (`grant set on parameter session_replication_role`), so a test that writes with triggers off (`set session_replication_role = replica`) runs in the pod as it does in CI.
  Without it the tests that write through `withTriggersOff` in `packages/envoy/internal/dispatch/embedqueue`, and the horizon test in `packages/envoy/internal/dispatch/events` whose event writer does the same, fail in the pod alone with `permission denied to set parameter "session_replication_role"` (SQLSTATE 42501).
  The grant reaches that one setting: it makes no superuser, reads no file and runs no program.
  The image build's toolchain step sets it as the DSN's login, so a script without the grant fails the build.

- The DSN's role, `legion_test`, is granted `SET` on the parameter `deadlock_timeout` (`grant set on parameter deadlock_timeout`), so a test may set how long its own transaction waits before Postgres checks it for a deadlock, for that transaction alone.
  The version-count fill's deadlock subtest in `packages/envoy/internal/dispatch/store/version_count_test.go` sets it on both transactions of its deadlock, so that Postgres ends the fill's statement whatever the timing, and the broker's `packages/envoy/internal/cipher/requests/withheld_race_test.go` sets it where its role may.
  Without it the store subtest fails in the pod alone with `permission denied to set parameter "deadlock_timeout"` (SQLSTATE 42501), and the broker's test keeps the server's `deadlock_timeout`.
  The grant reaches that one setting, and `ensure` also grants it to a server already running without it, with no restart.
  The image build's toolchain step sets it as the DSN's login, so a script without the grant fails the build.

- The DSN's role, `legion_test`, is granted `SET` on the parameters `log_statement_stats` and `log_planner_stats`, so a test may have Postgres report each statement it plans, for that test's transaction alone.
  The graph protection plan-reuse test counts those reports to check that repeated writes reuse their plans.
  The grants reach only those two settings, and `ensure` restores them on a running server without a restart.
  The image build's toolchain step sets both as the DSN's login, so a script without either grant fails the build.

- The DSN's role, `legion_test`, is granted `USAGE` on schema `pg_toast` in `template1`, which storetest's databases are made from, so that it may name a TOAST table in them.
  Dispatch's read-count tests (`explainSearchSamples` in `packages/envoy/internal/dispatch/api/tests/search/search_as_of_reads_test.go`) read each TOAST table before their counted runs, so their transaction holds a lock on each TOAST table and its index to its end.
  They lock each catalog that the login may read in the same way, and `pg_statistic` and `pg_authid` through their views.
  For a superuser's login, as in CI, neither a detoast nor a catalog read in a counted run then takes a fresh lock, which would let a reset of the backend's catalog caches land in that run.
  `legion_test` may not read `pg_statistic`'s TOAST table, so in the pod a reset can still reach a counted run.
  Without the grant those tests fail in the pod alone, with a message that names the grant, and pass in CI, whose login is a superuser.
  Reading a TOAST table still takes owning its table: the grant reads no row of another role's table, makes no superuser, reads no file and runs no program.
  The image build's toolchain step checks it in a database made from `template1`, so a script without the grant fails the build.

- The server runs with `max_prepared_transactions=10`, as CI's Postgres service does (`.github/scripts/postgres-service-settings.sh`).
  Five tests prepare transactions.
  `TestAnObservationFindsAnEventWriterThatPreparesDuringItsRead` in `packages/envoy/internal/dispatch/events` skips on a server that allows none, which is Postgres's default, and `TestAPreparedTransactionThatWritesNoEventHoldsNoHorizon` in the same package fails there.
  `TestMeaningVectorOwnerRepairPreparedTransaction` and `TestMeaningVectorRepairNamesStalledTransactions` in `packages/envoy/internal/dispatch/store` skip there, as do the two cases of `TestAKeyFillWaitsForNoTransactionOfAnotherDatabase` that prepare one.
  The setting lets all five run in the pod as they do in CI.
  Each test prepares one transaction at a time, so 10 is room enough.
  A test binary that stops between its `prepare transaction` and its cleanup (a `go test -timeout` panic, a tool timeout, the memory guard) leaves its prepared transaction in the pod's cluster for the pod's life, where CI's server ends with the job.
  That transaction holds one of the ten slots, keeps its database from being dropped (`database "…" is being used by prepared transactions`) and holds back vacuum.
  `select gid, database from pg_prepared_xacts` lists it, and `rollback prepared '<gid>'`, run as the DSN's login connected to that database, removes it.

- `ensure` is idempotent and cheap when the server is up:
  it returns after one successful connection through the DSN itself (`psql … -c "select has_parameter_privilege('deadlock_timeout', 'SET')"`, which must answer `t`, with a connect timeout, and up to three attempts when the server closes the initial connection, below), and otherwise initialises and starts under `flock -o`.
  The `-o` closes the lock's descriptor in the child, without which the server inherits it and every later `ensure` waits on a lock the server holds for the pod's life.
  That connection is a connection: a suite that has taken every slot the server allows (the script's `max_connections`) makes each tick's `ensure` fail and log, and spend a slot trying, until the suite gives them back.

- On gVisor, a process can be refused a new session or process group when its process ID matches a group in another process ID namespace.
  The steps below then start a fresh process, at most three attempts in all, and write each retry line where that step's standard error already goes.
  `ensure`'s own check that a server answers sends its standard error to `/dev/null`, so its retries write no line.
  The launcher starts a fresh reset process when the start returns `EPERM` and asked for a new process group and nothing else.
  Go reports a refused `execve` the same way; that refusal recurs on every fresh process, so the launcher stops after three attempts and returns the `EPERM`.
  The script runs `pg_ctl start` again only when it fails with the whole line `pg_ctl: could not start server due to setsid() failure: Operation not permitted`.
  It runs `pg_isready` again only when the probe exits 2 and a whole line `… [PID] FATAL:  setsid() failed: Operation not permitted` reached the server log while the probe ran; it reads at most the last 64 KiB that the log gained.
  It runs its own `psql` step again only when `psql` exits 2 and the first line of its standard error says the server closed the initial connection unexpectedly.
  It gives up on a statement that fails after connecting.
  When `mktemp` cannot make the file that holds the standard error of `psql` or `pg_ctl start`, that step runs once, with no retry.
  A role's own connections can still meet the refusal until the gVisor fix reaches Google Kubernetes Engine (GKE).

- Each `ensure` is bounded at 60 s, and a reset of a disk of its own at 5 minutes (below).
  The first `ensure` runs before the launcher serves any role, and the daemon gives a pod 120 s to boot by default, so an `ensure` that hangs costs that pod a log line and not its boot.

- A postmaster the node kills comes back within a tick, but **not with what was in it**:
  this cluster runs `fsync=off` and `synchronous_commit=off`, so a `kill -9` can lose the last commits
  — in the run that found this, a role created just before the kill was gone after recovery, and a later run of the same kill kept it.
  The DSN's own role is among what can be lost, and `start()` creates it again, so the server heals itself; a test's rows do not.
  Nothing here is a database to keep anything in.

- A kill of the whole container can leave **a cluster that never starts again**:
  the cluster also runs `full_page_writes=off`, so pages that were not on disk yet can be lost, and its crash recovery then stops at each start (`FATAL: invalid page in block …`, then `startup process failure`).
  A start that finds this in the server's own output moves the cluster to `data.broken` and starts a new empty one that serves the same DSN.
  It then says so in one line of `$LEGION_TEST_PG_LOG`, deletes `data.broken`, and writes the same line to the `roles` container's log: `legion-testpg: the crash recovery of the cluster in <data directory> failed, so a new cluster replaced it and the databases it held are lost: <the server's own FATAL line>`.
  The 60 s bound of an `ensure` does not stop that work: the start goes on without it and writes the line to `$LEGION_TEST_PG_LOG` alone.
  A kill of the container during it leaves `data.broken`, and beside it no cluster or the new one: the next start makes or starts the new cluster, writes the line, without the server's FATAL line, and deletes `data.broken`.
  A start that fails for any other reason keeps the cluster and its databases.

- The daemon's **image probe proves it under the runtime a pod runs on**:
  for a deployment that sets the key, the probe Sandbox's `legion probe-image` carries `--test-postgres <its own
  volume>`, which runs `legion-testpg check` and `ensure`, makes and drops a database through the DSN every role is told, and stops the server.
  So a gVisor the server cannot start under refuses the daemon's boot probe (`legion probe-boot`, "Probing a configuration before the daemon boots on it") rather than every pod's first Postgres test.
  The image build runs the same sequence in its own toolchain self-check, under the builder's runtime.

- `legion-testpg ensure` refuses a DSN that carries a password or names a host that is not loopback, so a wrong deployment line logs a refusal instead of starting a server.
  It does not stop a test from using such a DSN; the shared issue prompt does (`packages/daemon/internal/prompts/roles/pod.md`).
  It also serves a hostless DSN, `postgres://<user>@/<database>?host=<socket directory>`, on that cluster's own socket directory with no TCP listener.
  A hostless DSN must name `$LEGION_TESTPG_DIR/sockets` and may set only the `host` and `port` query parameters.
  The launcher's disk tests use one such cluster per rig; these are separate from the launcher's private Bazel PostgreSQL service.

- The server preloads `pg_textsearch`, and `template1` carries the `vector` and `pg_textsearch` extensions, so every database made from it has both.
  The Dispatch browser suite runs on a database a role makes for it there (`createdb`, then `DATABASE_URL`).
  The server's `postgresql.conf.sample` also preloads `pg_textsearch` for harnesses that run their own `initdb`.
  The server offers `vector` at 0.8.7 alone, as CI's Postgres does (`//bazel/postgres`'s tree), so a migration test that needs that version, such as Dispatch's vector migration tests (`packages/envoy/internal/dispatch/store/vector_update_migration_test.go`), finds it in the pod as in CI; of those, the ones that need a superuser login skip in the pod, whose login is none.
  apt.postgresql.org's trixie suite installs pgvector's newest release and drops older versions from its index, so the image installs the package file of 0.8.7 from apt-archive.postgresql.org, which keeps every version, checked against the SHA-256 the Dockerfile pins (`ARG PGVECTOR_SHA256`).

- The image's build runs `legion-testpg check`, then starts a fresh cluster as the runtime user.
  As the DSN's non-superuser, it creates a database, reads both extensions, `vector` at 0.8.7, and the preload setting, and runs `CREATE EXTENSION IF NOT EXISTS pg_textsearch`.

- **A disk of its own.**
  `runtime.kubernetes.test_postgres_disk` takes a size, a Kubernetes quantity of at least `4Gi` such as `20Gi`, and is off when absent.
  The loader refuses a value that is no positive quantity (`runtime.kubernetes.test_postgres_disk must be a positive Kubernetes quantity`), and refuses the key in a file that does not set `test_postgres: true` (`runtime.kubernetes.test_postgres_disk is the disk of the pod's own test database, so it requires runtime.kubernetes.test_postgres: true`), at `legion config check` as at boot.
  It refuses a size under `4Gi` too, naming the size it read, as in `runtime.kubernetes.test_postgres_disk is 2Gi, under the 4Gi least size: the launcher resets the test database while its disk has under 2 GiB free, so a smaller disk would be reset at every check`.
  A disk of about 2 GiB never shows 2 GiB free, since the filesystem's metadata and its root reserve are not free to the server, so the check below would reset it at every tick; the least size leaves room above that floor for a fresh cluster and its WAL.
  Where it is set, every issue pod that runs the test database keeps the cluster on a generic ephemeral volume of that size in place of the `testpg` `emptyDir`, mounted at the same path:
  a `ReadWriteOnce` claim on the class the issue's own disk is claimed on (`storage_class`, or the microVM block's in a microVM pod), made with the pod and deleted with it (`issuePod.mainVolumes`, `podkind.go`).
  A kept checkout volume outlives the pod but the test database's disk does not, so every pod still starts on an empty cluster.
  The kubelet's ephemeral-storage limit counts a pod's `emptyDir` volumes, its containers' writable layers and its logs, and not a volume a claim provides ([Local ephemeral storage](https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/#local-ephemeral-storage), [Generic ephemeral volumes](https://kubernetes.io/docs/concepts/storage/ephemeral-volumes/#generic-ephemeral-volumes)), so a test database that fills its disk can no longer get its pod evicted.
  The daemon then starts the launcher with `--test-postgres-disk` right after `--test-postgres`, which tells it that the free bytes it reads on that disk are the cluster's own, and a launcher given `--test-postgres-disk` without `--test-postgres` refuses to start.
  The controller's pod, which runs no test database, gets neither the volume nor the flag.

- **The check.**
  Unlike the `emptyDir`, that disk reports its own size, so the launcher can read the bytes free on it.
  With `--test-postgres-disk`, the launcher's first `ensure` stays a plain `ensure`, run before any role starts and bounded at 60 s, since the daemon's boot of the pod waits on it.
  Right after it, and then at each 15-second tick in place of the plain `ensure`, the launcher runs a check of the disk (`checkTestPGDisk`, `packages/daemon/internal/launcher/testpg.go`), which no role's start waits on.
  Each check first deletes `data.reset` in the cluster's directory where it finds one: the old cluster a reset moved aside and did not delete, which would otherwise hold its bytes for the pod's life.
  A reset leaves it there when it is cut after its rename, when its new cluster fails to start and when its own delete of the old cluster fails, and the reset's own lines say which.
  It deletes it without the script's lock, because only a reset makes `data.reset`, and the launcher runs its resets one at a time, from this check alone, each under a bound that kills its whole process group, so no run of the script still uses it.
  It never touches `data.init`, where every start makes a new cluster before it renames it into place (next bullet):
  the bound of an `ensure` kills the script's own process and not its `flock`, so a start may still be filling that directory under the lock, and every start deletes what a cut `initdb` left there before its own `initdb`.
  It then reads the disk with `statfs`: the bytes free to a process that is not root (`f_bavail`), as the server finds them, and the disk's size.
  Under 2 GiB free it resets the cluster, whether the server answers or not; at 2 GiB or more, and where the disk cannot be read, it runs the plain `ensure` and changes nothing else.
  The floor is far above what the server needs to keep working, and it is set there on purpose:
  a data-file write that finds no space fails its statement and the server stays up, but a WAL write that finds none makes the server panic, end every connection and start again, over and over while the disk stays full ([Disk Full Failure](https://www.postgresql.org/docs/current/diskusage.html#DISK-FULL)).

- **The reset.**
  The check runs `legion-testpg reset`, which takes the lock every start takes (`flock` on `.lock` in the cluster's directory, waiting up to 180 s), so it never runs beside a start:
  a reset that waits for the lock resets the cluster that start made, and an `ensure` that waits for a reset finds the new cluster serving.
  It runs under a bound of its own, 5 minutes (`testPGResetBound`), and not under the 60 s of an `ensure`.
  Its steps run in this order.
  It reads the 20 largest databases the cluster held, each with its owner and size, and the count and total size of any more, where the server answers, as the cluster's superuser over the socket, which a login out of connections leaves open to it.
  It counts every database but `template0` and `template1`, a database a role marked as a template among them, and gives the list 60 s: a list that takes longer, as one of thousands of databases may, fails, and the reset goes on.
  It stops the server, fast and then immediate, and only where the pid `postmaster.pid` names is a process of the script's own mount namespace in the data directory, since a stale file may name any process of the container, a role's among them.
  It waits up to 60 s until no process of the script's own mount namespace has the data directory as its working directory.
  It counts that namespace's processes alone, since every backend runs there, and a role's process in a mount namespace of its own shows the data directory's path as its working directory when it works in a directory of its own mounted over its view of that path.
  A process still there at that bound is named with the first 256 bytes of its command line, and the cluster is left where it is, so the next check under the floor tries again and a reset never moves or deletes what a process still holds.
  It then writes its line to the `roles` container's log (next bullet), so a reset whose new cluster fails to start, as its `initdb` does on a disk that went from 2 GiB free to nearly full within one check, still names what the old cluster held.
  It deletes a `data.reset` an earlier reset left and a `data.broken` an earlier start left, and moves the data directory aside to `data.reset` in one rename.
  It makes and starts a new empty cluster as a pod's first `ensure` does, with the DSN's login, `vector` in `template1` and the DSN's database.
  Like every start, it runs `initdb` in `data.init`, beside the data directory, deleting first what a cut `initdb` left there, and renames the new cluster to the data directory only once `initdb` is done.
  That rename is what makes a cluster whole or absent: `initdb` writes `PG_VERSION` early (measured on PostgreSQL 18: 145 ms into a 3.1 s run), and a data directory holding the `PG_VERSION` of a cut `initdb` is one no later start makes a cluster in again.
  It deletes `data.reset`, and where that fails the next check deletes it.
  It then appends its line to the server's log.
  Because the rename comes before any of the old cluster is deleted, and a new cluster reaches the data directory only whole, a reset cut at any later step, by its own bound, a restart of the `roles` container or a kill, in its `initdb` as anywhere else, leaves a `data.reset` that the next check deletes before it reads the free bytes, at most a part of a cluster in `data.init`, which the next start deletes before its own `initdb`, and in the data directory either no cluster, which the next check's `ensure` makes as it makes a pod's first, or the new cluster whole, whose start that `ensure` finishes.
  A reset cut before the rename leaves the old cluster whole where it was, which the next check serves, or resets again while the disk is still under the floor.

- **The reset's line.**
  A reset writes one line to the `roles` container's log, behind the launcher's own `legion-testpg: ` prefix, once it has read the databases and stopped the server and before its rename.
  Once the new cluster has started, it appends the same line to the server's log, after the new cluster's first lines, since the new cluster's `initdb` starts that log over:
  `legion-testpg: reset of the cluster in <data directory>: <free> free of <size> on its disk, under the floor of 2.0 GiB; it held <database> (owner <role>, <size>), …`, naming the 20 largest databases it held, largest first, each with its owner and size, and ending `, and <n> more, <total size>`, the count and total size of any more, where the cluster held more than 20, with the free space, the disk's size and the floor each in GiB to a tenth, or in MiB below one GiB, and each size in the list as PostgreSQL's `pg_size_pretty` writes it.
  The launcher writes a line longer than 64 KiB to the container's log as several lines, so the list is bounded to keep the reset's line one line.
  Each control character of a database's name or of its owner's is written `?`, since a role names its own databases, and a newline in a name would otherwise split the line and could forge a second `legion-testpg: reset` line.
  Where the server did not answer, the line ends `the server did not answer, so it read no databases`, and where the list failed or took longer than its 60 s, `the server answered but the list of its databases failed, so it read none`.
  `kubectl logs <pod> -c roles | grep 'legion-testpg: reset'` finds it, and a role reads it there or in `$LEGION_TEST_PG_LOG`.
  A reset ends every session on the test database and loses every database in it, as an eviction does, but it ends no role's turn: the new empty cluster serves the same DSN.
  So a harness that makes a database at each run and never drops it is reset each time it passes the floor, and no pod is evicted for it.

- **What the disk costs.**
  On the disk the test database runs about as fast as on the `emptyDir`, and each small database it copies takes about 40 ms more:
  76 ms against 35 ms at the median, so a suite that makes 200 copies runs about 8 s longer (dispatch://INFRA-1117/artifact/crash-causes-2026-11-18-md, "The test database on a persistent disk").
  Each pod that runs the test database where the key is set holds one more disk, of the key's size, for its life.
  On a GKE class of balanced persistent disks (`pd-balanced`) that disk costs $0.10 a GB-month in us-west1 ([pd-balanced prices](https://gcloud-compute.com/pd-balanced.html)), so about $2.15 a pod-month at 20 GiB.

- **Rolling the disk out and back.**
  The key lands only with a `daemonImage` and a worker image that both carry this release:
  a daemon of an earlier release refuses at boot a key it does not know (`unknown key runtime.kubernetes.test_postgres_disk`), and an older image's launcher refuses the `--test-postgres-disk` flag and has no reset.
  A change that moves either pin back below this release takes the key out first.
  This release adds daemon API contract entry `20261129180443` (`test-postgres-disk`, `packages/daemon/internal/api/contract_20261129180443_test-postgres-disk.go`; `legion version --contracts` prints its number in a build) because the launcher's command line gains `--test-postgres-disk`, so the image probe ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)) pairs a daemon of this release only with a worker image of this release: the two move together.
  A pod whose key is off gets no such flag, and runs as it did before this release.
  Setting the key opens no update round, because the shape a pod records (`legion.dev/pod-shape`) does not hold it:
  a running pod keeps its `emptyDir` until it is replaced, and the pod that replaces it gets the disk.
  Where the key lands with the image move, the move opens no update round either, because the image is drift that drains: a running pod keeps its `emptyDir` until the pod ends, and the issue's next pod gets the disk.

- **Upgrading.**
  This release refuses one operator mount the release before it took: a `runtime.kubernetes.pod.volume_mounts[].mount_path` at `/var/run/legion/testpg.log` (or `/run/legion/testpg.log`, the same path through the image's link), where role-init now binds the server's log.
  The loader refuses it in every deployment, whether or not it sets `runtime.kubernetes.test_postgres`:
  `runtime.kubernetes.pod.volume_mounts[<i>].mount_path /var/run/legion/testpg.log overlaps /var/run/legion/testpg.log, which Legion mounts in every pod: a mount may be neither at, under, nor above one of Legion's` (`CheckPod`, `packages/daemon/internal/runtime/sandbox/operatorpod.go`).
  A daemon of this release does not start on a file it refuses, so run this release's `legion config check` on the file before the rollout (`legion start --check-config` on a release from before that command), and move such a mount elsewhere.
  A pod on a worker image of an earlier release reads no log and tells no role `LEGION_TEST_PG_LOG`, whatever release the daemon runs: the launcher, role-init and the file the log is bound over all come from the image.

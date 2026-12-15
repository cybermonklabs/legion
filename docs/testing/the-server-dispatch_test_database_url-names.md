# The server `DISPATCH_TEST_DATABASE_URL` names

Envoy's Postgres-backed Go tests run against the server `DISPATCH_TEST_DATABASE_URL` names, and the secrets broker's against the one `BROKER_TEST_DATABASE_URL` names; each test makes its own databases there ([A database a Go test creates](a-database-a-go-test-creates.md#a-database-a-go-test-creates)).
CI gives both the `services:` Postgres of its jobs: the pgvector-textsearch row of `.github/ci-images.yaml`, started with the settings `.github/scripts/postgres-service-settings.sh --command` prints and a 1 GiB `/dev/shm`.

On a development box, run the tests through `packages/envoy/scripts/test-postgres.sh`:

```sh
cd packages/envoy
scripts/test-postgres.sh -- go test ./internal/dispatch/api -run '^TestName$' -count=1
```

The launcher takes the image, service environment, options and both URLs from `.github/workflows/ci.yaml`'s arm64 test leg, which runs the API's tests since #9174 made them Bazel targets, and whose service its x86-64 leg takes by that anchor; the settings from CI's list; and the `DATA_TMPFS` of the job's read-back step, which that job does not set.
It refuses unsupported service fields, options and environment names instead of silently ignoring changes.
It sets CPU and memory limits on the local server, checks the settings with CI's read-back, and passes the command's exit status through unless cleanup fails.
The CI password is a public throwaway value passed on Docker's command line, and a `POSTGRES_HOST_AUTH_METHOD: trust`, which that service does not set today, would let any client that reaches the server in without it, as a superuser: a local user through the published loopback port, or a container on the same Docker network through the server's own port 5432.
Such a client could run programs inside the container through `COPY … TO PROGRAM` and change settings after the read-back, as it can on the durable database of `packages/envoy/scripts/dev-postgres.sh`, which publishes a loopback port with a public password.
The limit is 4 CPUs, matching the test leg's runner, and 7 GiB of memory plus the size of each `--tmpfs` of the service, which must give a size above 0: the service mounts none today, so 7 GiB, and a tmpfs would add its size, since what a tmpfs holds counts against the container's memory.
`docker stats --no-stream` sampled a complete API package run at 2.76 GiB over 824 samples and a 20-minute timed-out run at 3.23 GiB over 412 samples, both with the data directory on the image's volume.
The 7 GiB part is 2.17 times the higher sampled peak; the completed run had test failures and one skip, not a passing suite.

Each run publishes a private loopback port and labels its container with `legion.test-postgres.pid=<launcher-pid>-<random>`.
That label is the ownership key: cleanup removes every container that carries it, so two runs that shared one complete label would each remove the other's container; the 128-bit random part keeps labels distinct.
An independent reaper waits for startup to finish and removes containers bearing that exact label with their anonymous volumes when the launcher exits, including on SIGKILL.
The launcher then looks the label up again and removes what is left.
Each of its Docker calls has ten seconds to answer, which stops a daemon that hangs from holding cleanup without a report.
It sends the removal again on each pass until ten seconds after its first removal answered or was cut off, so a removal that used up its ten seconds is always sent once more.
The reaper's Docker clients and the launcher's run in separate sessions, so an interrupt to the launcher's process group does not cancel a lookup or removal in flight.
A signal sent only to the launcher can wait for its foreground command to return; terminating the launcher does not terminate that command.
The reaper makes the launcher's scratch directory in the temporary directory, `$TMPDIR` or `/tmp`, once it runs in a session of its own, before it starts the container.
Before the reaper starts, the launcher refuses a temporary directory whose path has a directory in which another user may rename this user's entries: each directory of the path, taken in its canonical form, must belong to this user or to root, and must have the sticky bit if its group or others may write it.
The refusal names that directory and the rule it breaks.
Another user who may rename entries there could put another directory of the user's in place of the scratch directory before the launcher takes it, and the launcher would then write into that directory, read the container ids it removes from it, and remove it.
The default `/tmp` and a directory that only the user may write pass.
A temporary directory this check cannot read as one path also stops the run, with what it found: a name that holds a newline, which the shell's `$()` would strip so that the path checked and the path used would differ, a path that runs through a file, and a path with an entry the launcher cannot read.
Inside a user namespace, such as Bazel's linux-sandbox, an owner the namespace does not map shows as the overflow uid, 65534, and root is one of them; the check counts that uid as root there, so it cannot tell root from another unmapped owner.
A temporary directory on an NFS export with `all_squash`, whose directories belong to the anonymous uid, is refused outside a user namespace; inside one, the run stops right after the reaper makes its directory, which then is not the launcher's user's.
The directory's name ends in 64 random bits that reach the reaper in its environment, which only its owner can read, so another user cannot make the name first.
The launcher asks the reaper for its removal with a line on the reaper's input and holds that input open until it ends, and the reaper makes nothing until its first input line is the handshake, the line it gets in its environment, which the launcher sets to a random line.
An input whose first line is not that handshake, such as the `/dev/null` that a shell with no job control gives a background job, ends the run before any directory or container exists; a `python3` on `PATH` that passes its own input on, in the foreground or as a child, gives the reaper the launcher's own pipe, whose end says that the launcher has ended.
As soon as the reaper reports the directory made, the launcher opens descriptors of it and of cleanup's three files in it, and from then on reaches those files only through their descriptors, never through the name.
So a directory that goes while the run lasts takes nothing from cleanup; a wrapper that passes the handshake on and then ends the reaper's input lets the reaper's child remove it that early.
If the name then holds no directory of this user, or the files do not open in it, the run stops; if cleanup is the first to open it and finds it so, cleanup keeps no files, looks nothing up, removes nothing itself and says so, and also says whether the reaper's report ends in its removal.
Bash cannot open a descriptor close-on-exec, so the launcher closes those descriptors for each program it starts, the command among them.
Both the launcher and the reaper's child remove the name only while the name still holds the directory the reaper made, so whatever stands at the name instead stays as it is.
A report cleanup cannot write or read back is no report: cleanup drains the rest of it unread, which still waits for the reaper's end, makes its own lookup, says it kept no report rather than blaming the reaper, and exits nonzero.
It closes its three files before it removes the name, since an NFS client renames an unlinked open file to a hidden entry, which would keep the directory and leave its removal to the reaper's child.
After its report the reaper ends, unless it cannot make a child, so the launcher's error output ends with the launcher, and a child of the reaper waits for the end of that input, then removes the directory.
That child repeats the removal while an entry keeps the directory, for up to 15 seconds, longer than the 12 seconds for which one of cleanup's Docker calls can hold a file there, which NFS keeps as a hidden entry while it is open.
After a run that ends normally the child ends just after the launcher, or at most those 15 seconds later.
After a SIGKILL of the launcher, or of its process group, the reaper forks that child only once its own `docker run`, `docker ps` and `docker rm` have answered, and those calls have no time limit of their own: a daemon that answers slowly delays the removal, and one that never answers leaves the directory.
The launcher removes the directory as it ends; before the reaper has a session of its own no directory exists yet.
Killing the reaper, or its waiting child, with a signal that ends it can leave the directory, and no signal is safe: SIGINT, which Python raises as `KeyboardInterrupt`, ends the waiting child in its read, as a run with a stand-in `docker` shows, and a SIGKILL of the launcher after that leaves the directory, since nothing is left to remove it.
The directory also stays when the reaper is killed together with the launcher, as the container does (below), and when the reaper alone is killed between making the directory and reporting it.
If the reaper dies, the launcher reports failure, waits for any in-flight Docker start to finish, and removes the labelled container itself, unless it keeps no files (above): then it removes nothing and says so.
If the container is still there at the end of those ten seconds, or a lookup fails or does not answer, the launcher says which, prints the command to inspect the label, and exits nonzero.
A lookup whose output the launcher cannot read counts as failed.
Docker may still finish a removal that did not answer in time, so the report of a container still there says that an empty listing means the removal finished.
When the reaper has reported its removal, the launcher's lookup only confirms it: if that lookup fails or does not answer, as on a slow daemon, the launcher says the removal is unconfirmed and prints the inspect command, but keeps the command's exit status.
From the moment the run ends, whether the command returned, the launcher reported an error, a command it runs outside its functions failed under `set -e`, or HUP, INT or TERM ended it, those three signals are ignored until cleanup sets its own handling, so one of them in that instant cannot skip cleanup.
More of those signals that arrived together with the one that ended the run cannot cut cleanup's waits short either, also when the launcher's parent ignored or blocked one of the three, or a signal the launcher does not use, such as USR2.
The run then ends with the status of the trap Bash runs first: 130 where INT ended the command, and otherwise the lowest-numbered pending signal's, 129 for HUP with INT.
A group SIGHUP or SIGTERM that kills the command makes Bash print its own notice for it on the error output, `Hangup` or `Terminated`; a group SIGINT makes it print none.
In Bash 5.1 to 5.3, unlike 4.4 and 5.0, a signal Bash still holds as pending ends every wait at once; cleanup sends HUP, INT and TERM to itself under a trap that ignores all three once it runs: only a signal Bash could trap and receive can be pending, so one of them reaches Bash, whose pass over its pending traps then forgets every pending signal.
Cleanup ignores HUP and TERM and waits for Docker, also for a reaper whose daemon does not answer.
The first interrupt during cleanup says so; a second one stops waiting, prints `docker ps -a --filter label=<this run's label>` and exits 130, while a live reaper and the Docker calls already sent go on.
Further interrupts, however fast they come, change nothing after that second one.
Bash itself is the exception: under thousands of interrupts sent back to back, far faster than anyone presses Ctrl-C, Bash 5.2.21 crashed with a segmentation fault in 2 of 900 test floods, and the launcher ended with no report.
A live reaper still removes the container and the scratch directory then; if the reaper has died too, the container stays and nothing reports it.
Floods of HUP and TERM also make Bash print `run_pending_traps: bad value in trap_list` warnings on the error output.
Since cleanup ignores SIGTERM, a supervisor that sends only SIGTERM, as systemd, `timeout` and Kubernetes do, cannot stop a cleanup that waits for a reaper whose Docker never answers; two SIGINTs stop it, and a SIGKILL leaves the removal to the reaper, if it still runs.
To investigate leftovers, list `docker ps -a --filter label=legion.test-postgres.pid`, inspect the full label and check that its launcher PID is gone in the launcher's own PID namespace before removing the exact container with `docker rm -f -v <container-id>`.
That PID is not reliable from a different PID namespace.
Do not remove a live run or a container merely because its name matches a substring.
Do not use `pkill -f test-postgres`: it can kill both the launcher and its reaper and leave the container behind.

A server started another way is not the same test.
Two tests of `internal/dispatch/api` that pass on CI's server fail on one whose settings differ in one place each:

- `TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent` bounds the blocks each arm of a search reads at a cut.
  Its ask arm reads 3799 blocks with CI's `max_connections=1038`, and 3802, over its bound of 3800, with `max_connections=400` and nothing else changed.

- `TestASearchReadsTheSegmentAPostingBlockNearItsEndIsSpilledTo` gets HTTP 500 from a server without `pg_textsearch.compress_segments=off` (`postgres-service-settings.sh` says why).

The durable local database of `packages/envoy/scripts/dev-postgres.sh` is such a server: a fixed port, CPU and memory limits, Docker's 64 MiB `/dev/shm`, durable settings, an extra preload of `pg_stat_statements`, and other work's databases beside the test's.
A run of `test-postgres.sh` can still differ from CI in the host's CPU architecture where it is not arm64, on which CI's arm64 test legs run.

One group of `internal/dispatch/api`'s tests runs on another server in CI: the priorities read's bound tests (the `api_pg_stat_test` target of `packages/envoy/internal/dispatch/api/BUILD.bazel`) need `pg_stat_statements` preloaded, which the services' one command line does not do, so `.github/scripts/ci-leg.sh` starts a second Postgres on port 5433 for a leg that holds them, and the workflow names it in `DISPATCH_PG_STAT_DATABASE_URL`.
On the server of `test-postgres.sh`, `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan` stops, saying so; the server of `dev-postgres.sh` preloads the module.

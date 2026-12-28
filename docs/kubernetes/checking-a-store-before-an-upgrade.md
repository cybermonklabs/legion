# Checking a store before an upgrade

`legion store precheck` reads the store a project's daemon serves and says whether the migrations of its own release may run there without losing what the store records of work in flight.
It reads in one `REPEATABLE READ READ ONLY` transaction, in a session that cannot write, and it migrates nothing, takes no hold and opens no state directory, so it runs while the release before still serves.
It needs no `legion.yaml`, no operator token and no daemon.
Run the `legion` of the release you upgrade to:

```sh
legion store precheck --postgres-dsn-file <file> --project <PROJECT>
```

In a pod that reaches the database through the Cloud SQL Auth Proxy beside it, add `--through-local-proxy`:

```sh
legion store precheck --postgres-dsn-file <file> --project <PROJECT> --through-local-proxy
```

Run it while the release before still serves, and again after that daemon has stopped and before the new one starts, where you stop and start them apart: a hold or a row that the old daemon writes after the first run shows in the second.
A store that records a version this release does not embed, with a migration the conversion carries still pending and no cutover row that reads `converted` or `native`, stops a daemon of this release at its boot before any schema change, and the command answers it as the boot does: `unknown` with `schema`, or `refused` where a check refuses, with one finding of 1 row for each such version.
A daemon of this release runs the same checks at its boot, before its first pending migration, and stops there, with no schema change, when they refuse or cannot read the store.
A store this release converts, one with a migration the conversion carries still pending and no cutover row that reads `converted` or `native`, converts in one transaction that commits all of it or none of it, and the checks run again under the conversion's locks; a refusal there applies nothing, and the daemon's log line names the migration that refused (`migration`, 0 for the conversion), that the run applied none (`applied_versions` empty, `applied` and `last_applied` 0) and the versions the store records.
On any other store a check that cannot read the store because a migration still pending builds what it reads does not stop the boot there, and the guarded migrations' own transactions check instead.
Each guarded migration then checks again inside its own transaction: it runs the writer census and the suspension classes again, and `20261218200127` and `20261223231252` themselves stop on the rows the other two checks count, so a row written after the boot's check still stops the upgrade.
That refusal comes after the earlier migrations of the run were applied, and the daemon's log line names the migration that refused (`migration`), the migrations the run applied, in the order it applied them (`applied_versions`), how many (`applied`) and the last of them (`last_applied`).
Either line also lists every version the store's `schema_version` recorded when the boot refused, newest first (`recorded_versions`), and, where the store records every version of `6ca8f1c4` (the migrations of `legion-v34.1.0`), the rollback to that release: `rollback_target` is `6ca8f1c4` and `rollback` lists each recorded version `6ca8f1c4` lacks, newest first, as `{version, migration, action, reason}`.
Elsewhere `rollback_target` is `""` and `rollback` is `[]`.
A release may start on a store only where each version its `schema_version` records is one that release holds or one that stands for it: an older release does not refuse such a store, and runs its code against a schema it was not written for.
To start the older release on a store that such a refusal left partly upgraded, roll the store back first, as [The ways back a rollback runs](the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) says: with every daemon stopped, newest first, the way back of each version the store records that the release lacks and that does not stand for it.
That set comes from the store and the release, never from `applied_versions`, which a second boot leaves empty, and a store that the refusing boot did not change needs no rollback for that boot.
In `rollback`, `way_back` means the last paragraph of the migration's header is the SQL to run, `standing` that the version stays recorded and `6ca8f1c4` runs with it, and `unknown` that nothing proves `6ca8f1c4` runs with it recorded, so `6ca8f1c4` may not start while it is.
For any other release, the guide's command ("The command that prints them") prints the set for its tag.
Read `docs/rollbacks/<migration>.md` too where the repository holds one, and the guide's section "How to run them", which the line's message points to.

## The flags

- `--postgres-dsn-file` names the file that holds the DSN, and the command reads the DSN from nowhere else.
  The file holds one `postgres://` or `postgresql://` URL, or `keyword=value` pairs, that name a user, a database and at most one host, with the password inside it; surrounding blank space is ignored, and a file larger than 16 KiB is refused.
  Keep the file readable by you alone, as any file that holds a password.
  No `PG*` environment variable, service file or password file changes where or how the command connects: a DSN that names `service`, `servicefile`, `passfile` or `hostaddr` is refused, and the command reads no password file.
  Where `PGSERVICE` is set, the driver still reads the service file it selects, and the command answers `dsn_invalid` when that file or its entry cannot be read; what the entry holds changes nothing.
  The command sets its own session settings, so the file's pool keys (`pool_max_conns`) and runtime parameters (`options`, `application_name`, any other key Postgres reads as a setting) change nothing.

- `--project` is the Dispatch key of the project whose daemon serves the store.

- `--through-local-proxy` connects to `127.0.0.1:5432` without TLS, since the proxy encrypts the connection to the database, and keeps only the file's database, user, password, `require_auth` and `channel_binding`: the file's host, port and TLS settings are ignored.
  Without it the command connects to the file's host and port with the file's TLS settings (`sslmode`, `sslrootcert`, `sslcert`, `sslkey`, `sslpassword`, `sslcertmode`, `sslsni`, `sslnegotiation`), and makes one attempt: `sslmode=allow` connects without TLS, and `sslmode=prefer`, the default, with TLS, and neither tries the other way when the first fails.
  A file without `--through-local-proxy` must name its host.

The command connects within 5 seconds and ends within a minute.
Its session ends a statement after 30 seconds, a wait for a lock after 5 seconds and an idle transaction after a minute, so a migration that holds a lock ends the read rather than the command waiting on it.

## What it prints

Standard output is one JSON object and a line feed, and standard error is empty, for every run that names its flags rightly, a run that could not check included.
The command exits 0 when the status is `clean`, 2 when it is `refused` and 3 when it is `unknown`.
A malformed invocation (a word that is no flag, an unknown flag, a value that cannot be read, a project that is no Dispatch key, a missing flag) exits 1 and writes one fixed usage text on standard error, which repeats nothing given; `--help` prints the help and exits 0.

The object's keys, in this order:

- `status`: `clean`, `refused` or `unknown`.

- `checks`: the four checks, in the order they run, each `{name, status}`: `writer_census`, `legacy_agent_waits`, `obsolete_holds` and `suspension_preservation`.
  A check's status is `clean`, `refused`, `already_applied` (the store records the migration the check guards), `uninitialized` (the store lacks a table or column the check reads) or `unknown`.

- `findings`: one `{migration, condition, rows, issues}` for each class that refuses, with the migration whose statement loses it, how many of its rows belong to issues still in the workflow and which issues; a `writer_census` finding names migration 0 and lists the other `projects`.
  Where `writer_census` is `unknown`, `findings` also lists, under migration 0, what the census could not rule out, as "What to do with the answer" says.

- `error`: `null`, or why the store could not be checked: `dsn_file` (the file is missing, unreadable, empty, too large or no regular file), `dsn_invalid` (the DSN does not parse, names several hosts, lacks a user, a database or, without the proxy, a host, names a service, a password file or a host address, or `PGSERVICE` selects a service that cannot be read), `connect`, `permission`, `timeout`, `schema`, `query` or `writer_unknown`.

- `suspension_versions`: the migrations that take a claim's suspension or the mark of its stop, `20261223231252`, `20261225235258`, `20261225235259`, `20261225235300`, `20261225235301`, `20261225235303`, `20261225235304` and `20261225235305`, each with whether the store records it (`applied`) and its `history`: `not_applied`, `unavailable_history` where it was applied and nothing kept what it rewrote, or `captured` where the conversion of this release applied it and kept what it rewrote.
  The list is empty where the command could not read which migrations the store records.

- `reported`: one `{migration, condition, rows, issues, out_of_workflow}` for each class the upgrade rewrites or deletes without losing stored work, and one for the rows of a refusing class that belong to an issue the workflow has left (`triage`, `icebox`, `backlog`, `done`), which never refuse.
  Each class of a migration the store does not record is listed even at 0 rows, ordered by migration and, within a migration, in a fixed class order; a non-refusing class is listed twice, first its rows in the workflow and then its rows out of it.
  A class whose rows several migrations take is listed under each, with the rows that one takes: `release.session_snapshot` counts the sessions of an uncommitted idle release under `20261225235258`, which deletes that release and its sessions with it, and every other session under `20261225235356`, which drops the table.
  `release.queued.teardown` and `release.queued.workspace_check` are split the same way: `20261225235258` deletes the queued rows of an uncommitted idle release with no pod release, and `20261225235356` deletes the rest.
  `claim.suspended.kept_phase_task`, which refuses, is listed in `findings` and `reported` under the migration that rewrites each claim's stop: `20261225235258` for a release's stop, `20261225235259` for an operator's or the controller's, and `20261225235301` for a project release's.
  `condition` is the class's name, such as `claim.suspended.operator`, and the six classes that refuse are:

  - `claim.suspended.operator` — a claim an operator suspended, which the upgrade queues to start again with no record of who stopped it

  - `claim.suspended.controller` — the same, where the controller suspended the claim

  - `claim.suspended.kept_phase_task` — a claim suspended by an operator, the controller or a release, whose pending task delivery keeps the phase it stopped in, which the upgrade loses

  - `claim.retired.stop_marked` — a retired claim that carries the write mark of its stop, which the upgrade drops

  - `claim.retired.start_outlived` — a queued start of a claim that was retired at or after that start was written

  - `hold.person` — an issue or a plan task held with no hold reason or with `escalated`, that is, held for a person

  Every other class the upgrade touches appears under `reported` with its rows and issues, and never refuses.

The checks run in order, and the first one that refuses or that is `unknown` or `uninitialized` decides the status: `refused`, or `unknown` with that check's error.
A proven refusal outranks only a check after it that could not be read.
A check before it that could not be read, such as a writer the census cannot rule out or a legacy-wait guard it could not read, decides first, so the command prints `unknown` and exits 3: what it could not read may stop more than the refusal names, and must be resolved first.
Every check still runs whatever another answers, so the refusal's findings are printed in both orders, and both exits stop the upgrade.

The checks:

- `writer_census` refuses where another project's daemon writes this database, by its live hold or writer lock, and is `unknown` with `writer_unknown` where nothing shows whether a daemon writes it.
  It names each of three sources it finds, as one finding under migration 0 with `issues` empty: the projects the store records whose daemon holds no lock (`projects`, and `rows` their count), the sessions that hold this database's writer gate under a key no recorded project owns (`rows` their count), and the projects whose hold key a session holds that names no daemon (`projects`, and `rows` their count).
  A project the store records is one that `leader` or `daemon_boot` names.
  For the third source the census also reads the projects that `issues` and `claims` name, so a session that still holds a project's hold key is named after that project's `leader` and `daemon_boot` rows are gone.
  A project whose writer `legion store retire-writer` retired, at the epoch the store still holds for it, is no finding; a later epoch of that project makes it `unknown` again.

- `legacy_agent_waits` refuses on each running retro wait that `20261218200127_legacy_agent_waits` stops at.

- `obsolete_holds` runs `packages/daemon/internal/store/obsolete_holds_precheck.sql` and refuses on each of its rows whose `rows` is not 0; [the rollback page of that migration](../rollbacks/20261223231252_obsolete_holds.md#when-the-upgrade-stops-at-this-migration) says how to end each hold.

- `suspension_preservation` reads each class of every guarded migration the store does not record, and refuses on the six whose rows carry a stop or a hold that the upgrade would lose: `claim.suspended.operator`, `claim.suspended.controller`, `claim.suspended.kept_phase_task`, `claim.retired.stop_marked`, `claim.retired.start_outlived` and `hold.person`, counting only the rows of issues still in the workflow.
  Every other class, and the out-of-workflow rows of those six, go to `reported`.
  A class that cannot be read because no migration pending before its own could build the table or column it reads makes the check `unknown` with `schema`.
  So does `hold.person` on a store before `20261207052831`: it cannot be read until `20261207052831` and the migrations before it that build its columns run, and those migrations carry a held issue the store holds now into the rows it counts, so the daemon's boot checks it in the transaction of each guarded migration, from `20261218200127` on.
  A class whose table or column such a migration builds empty, or with a value no refusing class counts, is not read and not listed: the daemon's boot reads a refusing one again in the transaction of each guarded migration before its own, and stops at its own migration where it still cannot read it.
  None of the six refuses where this release converts the store, which keeps every such row: a store whose recorded versions this release all embeds, with a migration the conversion carries still pending, and no cutover row that reads `converted` or `native`. Their rows go to `reported` there, as every other class does.

## What to do with the answer

- Exit 0: upgrade.

- Exit 2: do not upgrade.
  End what each finding names with the release before, and run the command again.

- Exit 3: do not upgrade; the store was not checked.
  `error` says what stopped the command: fix the file or the connection for `dsn_file`, `dsn_invalid`, `connect`, `permission` and `timeout`, and run again.
  `schema` means the store lacks a table or column a check reads: check that the file names the daemon's own database.
  `writer_unknown` means the census could not rule out a writer, and its findings under migration 0 name each source; the command has no way to learn that a daemon has left for good.
  Find the sessions that hold an advisory lock on this database with

  ```sql
  select a.pid, a.usename, a.application_name, a.client_addr, l.objsubid, l.classid, (l.classid::bigint << 32) | l.objid::bigint as key
  from pg_locks l join pg_stat_activity a on a.pid = l.pid
  where l.locktype = 'advisory' and l.granted and l.database = (select oid from pg_database where datname = current_database());
  ```

  Every login reads `pid`, `usename` and `application_name` for every session.
  `client_addr` reads null for a session of another role unless your login has `pg_read_all_stats`, so name the session by the first three.
  A project's hold key is `select hashtextextended('legion.daemon:<KEY>', 0)`, held with `objsubid` 1, and the writer gate is a lock with `objsubid` 2 and `classid` 1208002.

  Where `usename` and `application_name` do not say which process holds the lock, end its session by `pid` with `select pg_terminate_backend(<pid>)`.
  That needs a superuser for a superuser's session, and otherwise a member of the session's role or of `pg_signal_backend`.
  A process that connects again and takes the lock again shows in the next answer, so run the command again after you end it.

  Take the findings in this order, and run the command again after each step:

  - For a finding of a writer gate no recorded project owns: find the session that holds the gate with the query, stop the process it belongs to (its `usename` and `application_name` say which, or end the session by `pid`), and run the command again.

  - For a finding that names the projects whose hold key a session holds that names no daemon: find the session that holds that project's hold key with the query, stop the process it belongs to (its `usename` and `application_name` say which, or end the session by `pid`), and run the command again.
    Do this before you retire that project's writer: `legion store retire-writer` takes the project's hold key without waiting, and refuses while a session holds it.

  - For a finding that names the projects the store records and no lock shows: stop that project's daemon everywhere it runs and each session the finding above names for that project, then record that it has left: "Retiring the writer of a project that has stopped" below says how, and run the command again.

  The daemon's boot refuses on the same answer, with the same findings, so the same steps let it migrate.

## Retiring the writer of a project that has stopped

Where the census answers `unknown` with `writer_unknown` because this database records another project and nothing shows whether that project's daemon still runs, retire its writer with the `legion` of the release you upgrade to:

```sh
legion store retire-writer --postgres-dsn-file <file> --project <OTHER_PROJECT>
```

Run it only after that project's daemon is stopped for good.
It writes, so the DSN must name a login that may write this database.
On a store this release has not converted yet, it first creates the `writer_retirements` table with the repair migration's own statement and nothing else of that migration, so the daemon that wrote the store keeps working.
It takes the same flags as `precheck`, `--through-local-proxy` included.

In one transaction the command takes that project's hold key and its writer gate, each without waiting:

- Either one held is the evidence that the project still serves: the command refuses, writes nothing and exits 2.
  `condition` names which of the two it found. Stop that daemon and run the command again.
- Otherwise it takes the project's next leader epoch and records the retirement at that epoch, and exits 0.
  A project with no `leader` row is retired at its first epoch.

After it commits, a pool of that project that outlived its daemon fails its next write, and the census reads that project as gone.
The upgrade's conversion and the downgrade each move that project's epoch on, and each records the retirement again at the new epoch, so the project stays gone through an upgrade, a downgrade and an upgrade again without a second `retire-writer`.
A daemon of that project started afterwards takes a newer epoch, and the census reads it as unknown again.

Standard output is one JSON object and a line feed, and standard error is empty:

- `status`: `retired`, `refused` or `unknown`.
- `project`: the project named on the command line.
- `fenced_epoch`: the epoch the retirement fences, and 0 where it retired nothing.
- `condition`: for a refusal, the evidence that the project is live; empty otherwise.
- `error`: `null`, or the same codes `precheck` prints for a store it could not read.

A malformed invocation exits 1 with one fixed usage text on standard error, as `precheck` does.

## Going back after the upgrade

`legion store downgrade` checks whether a release before this one can serve the store, and takes a store that this release converted from `6ca8f1c4` back to what `6ca8f1c4` reads.
Run the `legion` of this release, while no daemon of the project, and no daemon of another project on the same database, runs, and before the target image starts:

```sh
legion store downgrade --postgres-dsn-file <file> --project <PROJECT> --to compat
legion store downgrade --postgres-dsn-file <file> --project <PROJECT> --to 6ca8f1c4
```

It takes the same `--postgres-dsn-file`, `--project` and `--through-local-proxy` flags as `precheck`, and `--to`, which must be `compat` or `6ca8f1c4`.
It connects within 5 seconds and ends within 15 minutes.

- `--to compat` reads the store in one `REPEATABLE READ READ ONLY` transaction, in a session that cannot write, and writes nothing.
  It is `clean` when the compatibility image embeds every version the store records, a `converted` or `native` cutover row stands with the admission contract that image sets, and no fenced start of the project is queued.
  The compatibility image embeds the versions of `6ca8f1c4` and the 45 versions an upgrade from it applies, the repair migration `20261227053450` the newest of them.
  Otherwise it is `refused`, and `lacking` lists each recorded version the image does not embed.
  A fenced start is a queued supervise start whose payload holds `roundFence`; the compatibility image decodes no such member.

- `--to 6ca8f1c4` writes, so the DSN must name a login that may write this database.
  A `REPEATABLE READ READ ONLY` transaction first checks the store and writes nothing when it refuses.
  It refuses where no `converted` cutover row stands, where a lossy migration was applied with nothing captured, where the project's daemon or another project's daemon holds its key, and where the store holds what `6ca8f1c4` cannot keep:
  an open pause that holds the controller; owed work whose plugin contract is above 411, the newest `6ca8f1c4` knows; an issue in verifying over a task that is no longer its plan's sink; a carried change whose gate has not opened, with a task waiting on a need that passed; task work the task engine wrote (an import sent to Dispatch, a report, custody or a task launch); a standing claim hold that names a start it owes; a standing hold the downgrade cannot put back, a claim hold whose claim is no longer queued with the identity the hold captured or a person hold whose task a later plan version gave again; a fenced start of any project in the database, since the downgrade takes the whole database back; and an effect that may have been sent and is not reconciled.
  It is `unknown` where the store records a version this release does not embed, or one with no way back, and with `writer_unknown` where the writer census cannot tell that another project's writer is gone, with a finding that names each such project: "Retiring the writer of a project that has stopped" above says what to do; or with a finding that names a writer gate no project the store records owns, or a project whose hold key a session that names no daemon holds: stop that session before the downgrade.
  Then one transaction takes the conversion's locks, checks again, runs the way back of each version the store records beyond `6ca8f1c4`'s, newest first, puts back each held claim, held task, encoding, write mark and pause record the conversion captured and the store still owes, moves every project's leader epoch on, retires the repair and commits: all of it or none of it.
  A held claim goes back suspended by its hold's class, also where its issue left the workflow after the upgrade; a claim the daemon or its own exit suspended, which no hold stands for, goes back suspended by that source where it has not started since the upgrade.
  Where a version's way back refuses inside that transaction, its guard raising, the downgrade is `refused`, naming the version and the guard's message, and writes nothing; so does a hold the downgrade chose to put back that the restores did not put back, naming the hold's issue.
  A pending admission slot reservation, which the way back of `20261226171259` refuses, is refused in the first check, naming its issues.
  A claim a `claims stop` retired goes back retired, with its stop mark and stop time, where no start of it has run since the upgrade; a start written after the stop stays queued above that mark, so `6ca8f1c4` runs it once.
  It leaves recorded each version whose schema `6ca8f1c4` reads as it is, and keeps `upgrade_cutover`, the capture tables, `writer_retirements` and every consumed claim and person hold, with its consumption, as an archive `6ca8f1c4` does not read, so a consumption replayed after a later upgrade takes no new hold.
  A later upgrade finds the cutover row `reversed` and converts the store again.

End what a refusal names with this release still serving, or keep the store on the compatibility image: a standing claim hold ends with the authorized resume of its claim (`legion claims resume --claim <token>`, which calls `POST /legion/v1/operator/claims/{token}/resume` with the operator token, or the controller's `POST /legion/v1/agents/resume` for a controller's hold), a person hold ends when a person resumes its issue in Dispatch, a fenced start ends when it runs, and task work the engine wrote stays with this release.

Standard output is one JSON object and a line feed, and standard error is empty:

- `status`: `clean` (`--to compat`), `downgraded` (`--to 6ca8f1c4`), `refused` or `unknown`; exit 0, 0, 2 and 3.
- `project` and `target`: as the command line names them.
- `reversed`: the versions whose schema the downgrade took back, in the order it ran them, the repair migration last.
- `standing`: the versions it left recorded.
- `lacking`: for `--to compat`, the recorded versions the compatibility image does not embed.
- `findings`: a list, empty where nothing is named, with one `{migration, condition, rows, issues}` for each condition that refused or left the store unknown; a finding of a project's daemon, or of a project whose writer the census cannot read, lists the `projects`.
- `error`: `null`, or the same codes `precheck` prints for a store it could not read.

A malformed invocation, an unknown `--to` included, exits 1 with one fixed usage text on standard error, as `precheck` does.

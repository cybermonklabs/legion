# Session proxy live check

This opt-in test runs the package's real Cloud SQL connector against an explicitly named instance with managed connection pooling.
It impersonates the named service account, uses the instance's private address, and changes no instance or pooler settings.
It never reads `OMP_SESSION_SQL_DSN_FILE` or session tables: each client transaction reads only `current_user` and `pg_backend_pid()`.
Each sign-in of a round sends one `SELECT 1`, which reads no relation.
Run it only with permission to use the chosen login and to read that instance's logs.

Use a login and database whose IAM sign-ins carry no other traffic for the whole check.
Other clients' startups can refresh the poolers and hide the fault.
The two runs never overlap: they share the login's cached credential.
The connector's own probe stays on in every mode.

## What the pod needs

- Its Application Default Credentials may impersonate the account for the Admin API and `sqlservice.login` scopes.

- The same credentials read the instance (`cloudsql.instances.get`) and its project's logs (`logging.logEntries.list`).
  The test reads the instance's `settings.connectionPoolConfig.poolerCount` and stops before `Start` unless it is 4.

- The instance logs connections (`log_connections`) in UTC with a `log_line_prefix` that starts with the line's own time and the backend's PID, `%m [%p]: `, as `%m [%p]: [%l-1] db=%d,user=%u,app=%a ` does.
  The test dates each record by that time, which precedes the client's answer where Cloud Logging's entry timestamp can come after it, and refuses a line of the login that it cannot read.

The PostgreSQL user is the service account email without `.gserviceaccount.com`.
No database password or session-store URL is accepted.

## Build at a revision or release tag

From the repository root at the revision or tag under test:

```sh
: "${TMPDIR:?Set TMPDIR to scratch storage}"
RUN_DIR=$(mktemp -d "$TMPDIR/sessionproxy-live.XXXXXX")
go -C packages/daemon test -c -o "$RUN_DIR/sessionproxy.test" ./internal/sessionproxy
sha256sum "$RUN_DIR/sessionproxy.test"
```

Keep the revision and the binary's checksum with the result, and use the one binary for every run of the check.
The ordinary package tests skip the live test.
The opt-in below requires selecting exactly `^TestSessionProxyLive$`; an opted-in whole-package run exits with an error rather than removing the ordinary tests' network boundary.
Each opening, transaction, round and `login_token` line prints as it happens; the backend report comes after the end.

## Inputs

```sh
export LEGION_SESSIONPROXY_INSTANCE='<project>:<region>:<instance>'
export LEGION_SESSIONPROXY_ACCOUNT='<login>@<project>.iam.gserviceaccount.com'
export LEGION_SESSIONPROXY_DATABASE='<database>'
export LEGION_SESSIONPROXY_LIVE=1
```

`LEGION_SESSIONPROXY_MODE` is `preflight`, `control` or `rounds`.
The control and the run with rounds also take `LEGION_SESSIONPROXY_QUIET_SINCE`, an RFC 3339 time: the end of the previous run from its own `closed` line, or the recorded start of the first quiet interval when there is none.
Before `Start`, each of them refuses to run unless that time and the instance log's last `connection authorized` record of the login, on any database, are both at least 15 minutes old; it prints that record.
Record the pod, its Kubernetes service account and the instance's pooler count:

```sh
kubectl -n '<namespace>' get pod '<pod>' -o jsonpath='{.spec.serviceAccountName}'
gcloud sql instances describe '<instance>' --project='<project>' --format='value(settings.connectionPoolConfig.poolerCount)'
```

## The schedule

The run's clock starts at the proxy's `Start`, when the IAM Credentials API issues its first login token.
The `start=` line gives that moment and the token's expiry, and each later `login_token` line another token's; no line holds a token.

- From minute 12 to minute 14 the run opens 64 clients, one after another, never reopened.
  Each client runs its first transaction when it opens.
  Setup ends when the last of those transactions ends.
  An error at an opening or in a first transaction is the run's outcome.

- From minute 15, once a minute, each client runs one transaction, one client after another so no two overlap:

  ```sql
  BEGIN READ ONLY;
  SET LOCAL search_path = pg_catalog, pg_temp;
  SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table';
  SET LOCAL row_security = off;
  SELECT current_user, pg_backend_pid();
  COMMIT;
  ```

  A client whose connection closed is asked again on it each minute.

- At the start of minute 15, before that minute's transactions, the run reads the instance's log for setup and prints each setup backend's record and each setup client's error.
  Each backend the clients run on at the end of setup needs a `connection authorized` record of the login, with its PID, inside setup.
  Since the instance's clock is not the pod's, setup reaches 2 seconds before its start and after its end, and a record up to 2 seconds after a transaction that it served ended dates that transaction's backend; a backend recorded in setup so reached is not born after setup.
  Otherwise the run prints `outcome=setup-stop` with the missing PIDs and why, and exits.
  A log that the run cannot read in the first 50 seconds of minute 15 shows no record, so it stops the run the same way.
  The stop is a failed precondition and comes before any outcome, so it is taken even when a client erred at its opening or in its first transaction.

- The boundary windows are minutes 70 to 80 and 130 to 140 after `Start`.
  The control's last transaction is at minute 82 and the run with rounds' at minute 142.

At its end the run closes its clients and the proxy, prints `closed` and `run_end`, waits 2 minutes, then reads the instance's log over `Start` to the end.
It prints every `connection authorized` and `Credentials authentication failed` line of the login, the count of the second, each backend each client ran on with its birth set against setup and the windows, each client's first backend after each window, the distinct backends at the end of setup, which gate nothing, and the largest gap between a transaction's end and its backend's later record.
Then it prints, gating nothing, each round's completed and failed counts, its failures whose message began `server login has been failing` (`server_login_failing`), the SQLSTATE of its first ErrorResponse (`first_sqlstate`, `none` when it had none or that code is not five characters of 0-9 and A-Z) and its first error, which never holds a server's message.
It prints the run's last `Credentials authentication failed` record of the login, and, for the run with rounds, the first round's end set against the start of setup, with the login's `connection authorized` records inside the first round.
Those records name no pooler: a round's query runs on a server connection that the pool already holds, where it holds one.
A log that the run cannot read after its end prints `outcome=log-unreadable`: the run ended normally, its log conditions are decided from the independent read below, and its other conditions from its printed lines, each by the binary's rules.
The backend report then comes from the independent read and the printed transaction lines by the same rules.

## The procedure

Use the commands of each mode in this order, each alone:

```sh
LEGION_SESSIONPROXY_MODE=preflight \
  "$RUN_DIR/sessionproxy.test" -test.run='^TestSessionProxyLive$' -test.timeout=30m -test.v
LEGION_SESSIONPROXY_MODE=control LEGION_SESSIONPROXY_QUIET_SINCE='<time>' \
  "$RUN_DIR/sessionproxy.test" -test.run='^TestSessionProxyLive$' -test.timeout=110m -test.v
LEGION_SESSIONPROXY_MODE=rounds LEGION_SESSIONPROXY_QUIET_SINCE='<time>' \
  "$RUN_DIR/sessionproxy.test" -test.run='^TestSessionProxyLive$' -test.timeout=170m -test.v
```

1. The preflight opens 2 clients at minute 1, checks setup in minute 2 and ends at minute 3.
   It proves the harness, its log reads and its report, and is not a run of the check.
   It passes when its clients answer every transaction and open on schedule, its minute-2 check finds each setup backend's record, and each backend they ran on has its record.
   A backend left over from the login's earlier use fails it, so start it after 10 idle minutes.
   Record its `closed` line: it starts the control's quiet interval.

2. The control runs with the rounds turned off.
   It is valid when its clients open on schedule with every setup backend's record inside setup, no round runs, a client is refused with SQLSTATE 28000 from minute 70 to minute 80, and the instance's log holds a `Credentials authentication failed` for the login from minute 70 to minute 80.
   A control that refuses no client fails the check.

3. At least 15 minutes after the control's `closed` line, the run with rounds runs.
   It passes when all 64 clients open on schedule with every setup backend's record inside setup and answer every transaction as the login to minute 142; after minute 80 each client runs on a backend born after setup, and after minute 140 on one born after minute 80; the first round and at least two at later tokens run, and every round logs 32 completed sign-ins with at least 50 minutes of token life at its start and ends before the token it replaces expires; and the log holds no `Credentials authentication failed` for the login.

Each run runs once, whatever its outcome.
A setup stop may start that run again once, after another 15 quiet minutes; a second stop ends the attempt, which goes to the check's owner.

An external interruption voids a run: an operation on the instance of the kind restart, failover, maintenance, or flag or tier change that overlaps the run and that neither the runner nor an agent of the issue started (the `user` field of `gcloud sql operations list`), or the end of the pod or process by an outside cause with a record of its own, such as an eviction, the loss of the node or a kill by another actor.
Decide it from the operations list and the pod's records alone, never from a sample, a client error or a round line.
Keep its partial output and report the cause to the check's owner before another attempt.
Any other end before the run's last minute, the runner's own or the test binary's panic, exit or timeout, ends the run with its outcome so far and fails the check.

The routing of a startup to a pooler is not observable.
If routing is independent and uniform, 64 clients leave some pooler of four with no client with odds of about 4 in 100,000,000: the chance of an unsampled pooler, not of a false pass.
No log names the pooler that serves a connection.

## The independent log read

The binary's last line says only that its own checks passed.
The check also takes an independent read of the instance's log for each run's whole interval, from the `start=` line's time to a minute after the `closed` line's, at least 2 minutes after the end:

```sh
: "${LOG_PROJECT:?}" "${LOG_DATABASE_ID:?}" "${LOG_LOGIN:?}" "${RUN_START:?}" "${RUN_END:?}"
gcloud logging read \
  "resource.type=\"cloudsql_database\" AND resource.labels.database_id=\"$LOG_DATABASE_ID\" AND timestamp>=\"$RUN_START\" AND timestamp<=\"$RUN_END\" AND textPayload:\"$LOG_LOGIN\"" \
  --project="$LOG_PROJECT" --order=asc --format=json
```

Keep the query, its whole result and the count of lines that hold `Credentials authentication failed` for the login.
Where it holds a `Credentials authentication failed` line of the login that the binary's read does not, each run's log conditions are decided from it by the same rules.
An unavailable or truncated read is not a pass.

Keep every attempt's whole output, the revision, the binary's checksum, the pod and its Kubernetes service account, and `gcloud sql operations list` for each run's interval.
Durations measured in a gVisor pod are gVisor measurements.
Delete the scratch binary and run directory by their exact paths when finished.

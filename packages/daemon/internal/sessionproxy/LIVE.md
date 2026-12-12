# Session proxy held-client check

This opt-in test runs the package's real Cloud SQL connector against an explicitly named instance.
It impersonates the named service account, uses the instance's private address on port 3307, and changes no instance or pooler settings.
It never reads `OMP_SESSION_SQL_DSN_FILE` or session tables.
Run it only with permission to use the chosen login and to read that instance's authentication logs.

Use a login and database with no other IAM client traffic for the entire check.
Other clients' startups can refresh the poolers and hide the fault.
Run the control and treatment sequentially, never together: they share the login's cached credentials.
The connector's own probe remains enabled in both modes.
A successful TLS proof dial is not a completed startup and is not one of the 32 sign-ins in a round.

## Build at a revision or release tag

Check out the revision to test through the repository's normal release procedure.
From the repository root, build the test binary into scratch space:

```sh
: "${TMPDIR:?Set TMPDIR to scratch storage}"
RUN_DIR=$(mktemp -d "$TMPDIR/sessionproxy-live.XXXXXX")
go -C packages/daemon test -c -o "$RUN_DIR/sessionproxy.test" ./internal/sessionproxy
```

Keep the revision or release tag and binary checksum with the result.
The ordinary package tests skip the live test.
The explicit opt-in below requires selecting exactly `^TestSessionProxyLive$`; an opted-in whole-package run exits with an error rather than removing the ordinary tests' network boundary.
The direct binary streams every minute's answer or error and every round log immediately, without `go test` buffering them until exit.

## Required inputs

Set these for the instance and unused login authorized for the check:

```sh
export LEGION_SESSIONPROXY_INSTANCE='<project>:<region>:<instance>'
export LEGION_SESSIONPROXY_ACCOUNT='<login>@<project>.iam.gserviceaccount.com'
export LEGION_SESSIONPROXY_DATABASE='<database>'
export LEGION_SESSIONPROXY_LIVE=1
```

The PostgreSQL user is derived from the service account email by removing `.gserviceaccount.com`.
The pod's Application Default Credentials must be allowed to impersonate that account for the Admin API and `sqlservice.login` scopes.
No database password or session-store URL is accepted.
Record the pod and its Kubernetes service account separately:

```sh
kubectl -n '<namespace>' get pod '<pod>' -o jsonpath='{.spec.serviceAccountName}'
```

## Control, then treatment

The control defaults to 70 minutes:

```sh
LEGION_SESSIONPROXY_MODE=control \
  "$RUN_DIR/sessionproxy.test" -test.run='^TestSessionProxyLive$' -test.timeout=150m -test.v
```

Only after that process exits, run the treatment, which defaults to 130 minutes:

```sh
LEGION_SESSIONPROXY_MODE=rounds \
  "$RUN_DIR/sessionproxy.test" -test.run='^TestSessionProxyLive$' -test.timeout=150m -test.v
```

For a 70-minute release rehearsal, set `LEGION_SESSIONPROXY_DURATION=70m` on the treatment command.
That requires the first round and at least one later token's round; it does not replace the 130-minute, three-round check before merge.
An override must be whole minutes and at least 70 minutes.
Increase `-test.timeout` when requesting a longer duration.

Each mode opens exactly one held client, with no retry, reconnect or replacement.
From minute 0 through the requested duration inclusive, that client attempts one read-only transaction a minute:

```sql
BEGIN READ ONLY;
SET LOCAL search_path = pg_catalog, pg_temp;
SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table';
SET LOCAL row_security = off;
SELECT current_user, pg_backend_pid();
COMMIT;
```

After a failure it keeps reporting attempts on the same connection, even when that connection is closed.
It starts no extra client each minute.

The binary exits nonzero on a failed client check:

- The control must first fail near minute 60 (minutes 59–61 allow the minute boundary).
  A control that survives is a failure of this experiment, not evidence that the treatment works.

- Every treatment transaction must succeed as the expected user.
  A backend PID after minute 60 must differ from minute 0's PID.

- A 130-minute treatment must log at least three complete rounds.
  A 70-minute rehearsal must log at least two.
  Every logged round must complete 32 sign-ins with at least 50 minutes of token lifetime at its actual start and finish before the preceding token expires.

A round log reports the instance, UTC start and token expiry, remaining token life, completed and failed counts, duration, result and the first failure's safe error category.
It includes no token or server-controlled error text.
A round retries failures only within its time bound.
Client traffic is never retried.
The routing of a startup to an individual pooler is not observable here.
32 completed sign-ins are not a guarantee that every pooler was reached.

## Independent instance-log check

The final binary message says only that its client checks passed.
Acceptance also requires the instance's authentication logs for each run's exact UTC window.
Use the deployment's authorized Cloud Logging reader with required inputs, for example:

```sh
: "${LOG_PROJECT:?}" "${LOG_DATABASE_ID:?}" "${LOG_LOGIN:?}" "${RUN_START:?}" "${RUN_END:?}"
gcloud logging read \
  "resource.type=\"cloudsql_database\" AND resource.labels.database_id=\"$LOG_DATABASE_ID\" AND timestamp>=\"$RUN_START\" AND timestamp<=\"$RUN_END\" AND SEARCH(\"$LOG_LOGIN\")" \
  --project="$LOG_PROJECT" --order=asc --format=json
```

Keep the full query, its result and the count of lines containing `Credentials authentication failed` for that login.
The control needs at least one refusal and the treatment needs zero.
An unavailable or truncated log read is not a pass.
No instance-log read is performed by the test itself.

Record the revision, pod and Kubernetes service account, instance/login/database, both run windows, every minute's output, backend PID change, each round line, log queries and refusal counts.
Durations reported from a gVisor pod are gVisor measurements.
Delete the scratch binary and run directory by their exact paths when finished.

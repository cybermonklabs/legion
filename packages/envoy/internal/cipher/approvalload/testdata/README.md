# Grant-log entries the count's tests read

Each file here holds real log entries, captured and then scrubbed, so `classify_test.go` builds its
rows from the shapes the broker really writes and Cloud Logging really keeps, not from shapes a test
made up.
A row copies one of these entries and sets its own request id, enrollment, names, decider,
lifetime, scope and timestamps on the copy (`scene` in `classify_test.go`): every timestamp a row
counts by is the test's, and none is a production observation.

## `week-entries.json`

Twelve entries of the broker's grant log of 2026-11-24 to 2026-11-30 in Cloud Logging, in that
export's own envelope (`insertId`, `jsonPayload`, `timestamp`), with `raw` the broker's JSON string
as `store.LogGrantEvent` wrote it.
The export is the private artifact of INFRA-6454, read with
`d=$(mktemp -d "$TMPDIR/week.XXXXXX") && dispatch api --path /api/v1/issues/INFRA-6454/artifacts/grant-log-2026-11-24-30-json/versions/1 > "$d/week.json"`
and never printed whole or committed.
The entries are the array's elements 0, 19, 20, 70, 346, 1241, 2137, 2274, 2284, 4143, 13199 and
7499, taken in that order with `jq '[.[0], .[19], ...]' "$d/week.json"`:

- a `request.created` line the policy granted at once (`automatic`);
- a `request.created` line that waits for a person (`approval`, `pending`), and its
  `request.granted` line, decided by a person;
- a `request.cancelled` line, cancelled by the requesting session;
- a `request.created` line the policy denied when it was created (`deny`, `denied`);
- three `grant.revoked` lines: the broker's own (`broker:release-recheck`), a session's own
  (`session:` and the line's enrollment) and a launcher credential's (`launcher:`);
- a `request.created` line of two names, both `approval`, and its `request.granted` line;
- a `request.denied` line, decided by a person;
- a `broker: released a grant` line, which is no grant-log line.

The week holds no `request.expired` line, no judge's decision and no decision by `broker:policy`
or `broker:signin-off`, so it supplies none of those.

## `new-created-and-expired.json`

The two lines the branch's own broker writes for a request that expired undecided: its
`request.created` line, with `target` (`""`), `github_narrowing` (`null`) and `pending_expires_at`
in `raw`, and its `request.expired` line, each in the envelope of the week's first entry.
They were captured on 2026-12-06 from the dev broker of this branch, once the creation metadata
was in and before the count existed:

```sh
# The stack, as a named service, from the repository root:
DEV_BROKER_POSTGRES_URL="$LEGION_TEST_PG_DSN" bash packages/envoy/scripts/dev-broker.sh

# In a process of its own with the banner's exports, a pod session enrolled as the banner's
# example enrolls it, then the request, which waits for its person:
capture=$(mktemp -d "$TMPDIR/approval-fixtures.XXXXXX")
KEYS="$capture/keys" && mkdir -p "$KEYS"
dev-airlock-stands enroll-pod --url "$AGENT_SECRETS_URL" --service "$DEV_BROKER_SERVICE" \
  --token-file "$DEV_BROKER_DIR/registrar-token" --pod-token-file "$DEV_BROKER_DIR/pod-token" \
  --pod-uid "$DEV_BROKER_POD_UID" \
  --thumbprint "$(agent-secrets keygen --out "$KEYS")" | jq -r .enrollment_id >"$KEYS/enrollment"
AGENT_SECRETS_KEY_DIR=$KEYS "$DEV_BROKER_DIR/bin/agent-secrets" request DEMO_API_KEY \
  --reason 'Capture approval-count fixtures' --json >"$capture/request.json"
test "$(jq -r .state "$capture/request.json")" = pending
request_id=$(jq -er .request_id "$capture/request.json")
# The week's export, whose first entry's envelope the two lines are put in (week-entries.json):
d=$(mktemp -d "$TMPDIR/week.XXXXXX")
dispatch api --path /api/v1/issues/INFRA-6454/artifacts/grant-log-2026-11-24-30-json/versions/1 >"$d/week.json"

# Expire that request alone, in the dev broker's own database, named as dev-broker.sh names it:
source packages/envoy/scripts/lib/pg-url.sh
fixture_db="dev_broker_$(printf '%s' "${DEV_BROKER_DIR##*.}" | tr '[:upper:]' '[:lower:]')"
server_url=${LEGION_TEST_PG_DSN%%\?*}
query_suffix=${LEGION_TEST_PG_DSN#"$server_url"}
fixture_url="${server_url%/*}/$fixture_db$query_suffix"
pg_url_run "$fixture_url" psql -X -v ON_ERROR_STOP=1 -v request_id="$request_id" <<'SQL'
UPDATE requests
SET pending_expires_at = now() - interval '1 second'
WHERE id = :'request_id'::uuid AND state = 'pending'
RETURNING id;
SQL

# The broker's sweep (BROKER_SWEEP_SECONDS, 5 s by default) expired it 13 s after it was made,
# and wrote its request.expired line to broker.log. Both lines, in the week's envelope:
jq -Rnc --arg id "$request_id" --slurpfile envelope "$d/week.json" '
  [inputs | fromjson?
   | select(.message == "broker: grant log" and .request_id == $id)
   | select(.kind == "request.created" or .kind == "request.expired")
   | . as $event
   | ($envelope[0][0] | .timestamp = $event.time | .jsonPayload = $event)]
  | if (map(.jsonPayload.kind) | sort) ==
       ["request.created", "request.expired"]
    then . else error("both captured event shapes are required") end
' "$DEV_BROKER_DIR/broker.log" >"$capture/new-created-and-expired.json"
```

The service was then stopped, which dropped its database, and its work directory, the capture
directory and the week's directory were removed.
The `request.expired` line's time is before the `pending_expires_at` its `request.created` line
names, since the update above moved the row's deadline and not the line's.

## How the entries were scrubbed

The repository is public, so no entry names a person, a host or a secret of the deployment.
One mapping per file replaced, in every string value and in the text of each `raw`:

- each UUID with `00000000-0000-4000-8000-<n>`, numbered in the order the UUIDs first appear, and
  each 64-hex record id with `<n>` padded to 64 digits, so the lines of one request still join;
- each email address with `ada@example.com` (the dev broker's own `ada@example.com` kept);
- each secret name, an upper-case word with an underscore, with `EXAMPLE_KEY_<letter>` (the dev
  broker's own `DEMO_API_KEY` kept);
- `insertId` with `insert-<n>`, a session's `runtime_id` that is no UUID with
  `box-<n>.example.internal`, each signed `reason` and `call_reason` with
  `the reason the session signed` (the capture's own reason kept), and a release's `command` with
  `["example-command"]`.

Every member and every JSON type is kept, and so are the services (`legion-daemon`, `box`), the
broker's own words (`broker:release-recheck`, the details it writes), the lifetimes and the
timestamps.

## Derived lines

Some rows need lines neither capture holds. Each is a copy of a captured line with fields the
broker writes set on it, and the test says so where it builds it:

- the deadline-only expiry row places its later wait after the deadline its captured
  `request.created` shape names, with no `request.expired` line: derived timing, not an
  observation;
- the judge's lines (`request.judged`, and a `request.granted` decided by `judge:<model>`) are the
  captured `request.granted` shape with the judge's actor (`record.JudgeActor`) and verdict
  (`requests.JudgedGranted`, `requests.JudgedHandedOver`), since the judge is off in production;
- the `broker:policy` and `broker:signin-off` denials are the captured `request.denied` shape with
  that decider (`requests.PolicyDeniedActor`, `requests.SignInOffActor`);
- a target and a narrowing other than none are the captured new-format `request.created` shape
  with the values `newRequest.auditDetail` writes for a request with them.

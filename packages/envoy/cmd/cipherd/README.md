# broker

The secrets broker: it enrolls agent sessions, decides their secret requests from each secret's
owner and tier tags or by a person's approval on its own approval page, where the person signs in
to the broker, records every request and decision, and releases granted values.
The broker's documentation, generated reference included, is the "Secrets Broker" section of the
docs site, built from `docs/site/src/content/docs/broker/`.

## Build

```sh
cd packages/envoy
go build -o envoy-broker ./cmd/cipherd
```

The Envoy image (`packages/envoy/docker/Dockerfile`) ships it as `envoy-broker`.

## Run

The broker takes no flags and reads its configuration from `BROKER_*` environment variables
(`internal/cipher/config/config.go`). It needs Postgres and the agent secrets in its secret store
(`BROKER_SECRETS_STORE`, one package of `internal/cipher/secretstore` for each store: AWS Secrets
Manager, Google Cloud Secret Manager under Application Default Credentials, or the memory store
for local runs and tests): every secret under `BROKER_SECRETS_PREFIX`, carrying `owner` and `tier`
(AWS tags, Secret Manager annotations, or the memory file's tags). On AWS and Google Cloud each is
encrypted with the agent-secrets key (`BROKER_SECRETS_KMS_KEY_ARN`, or
`BROKER_SECRETS_KMS_KEY_NAME`); the memory store has no key. On Secret Manager, a deployment
that moves its secrets to another prefix sets `BROKER_SECRETS_SECOND_PREFIX` to the other prefix of
the move while it runs: a grant whose request froze a source under that prefix, with the same
secret id after it and the same type, goes on releasing, and the release reads the value from the
secret under `BROKER_SECRETS_PREFIX` alone. Nothing else of the broker reads the second prefix, and
the broker refuses it under AWS Secrets Manager and when it equals or nests with
`BROKER_SECRETS_PREFIX`. The deployment sets it before the move, swaps the two at the move, rewrites
its live grants' frozen sources once no pod of the earlier setting serves, and removes it once none
is left under the old prefix (the operate page's "Moving the store to another prefix"). The memory
store reads it too, so that a local run or a test can rehearse a move. It also needs its own OpenID
Connect client, through which a person signs in to the approval page: `BROKER_SIGNIN_ISSUER`,
`BROKER_SIGNIN_CLIENT_ID`, `BROKER_SIGNIN_CLIENT_SECRET_FILE` and `BROKER_SIGNIN_DOMAIN` are all
required, and a broker missing any of them refuses to start, naming the missing ones.
`GET /signin/status` reports what that sign-in has done, for an operator or a production check.
The one broker that starts without them is one with `BROKER_SIGNIN=off`, which signs nobody in:
it serves no approval page and denies at once every request a person would have to approve,
while everything the policy grants at once is granted as ever.
The docs site's "Operating the broker" page
(`docs/site/src/content/docs/broker/operate.md`) gives a minimal production configuration and
everything the broker depends on, and its generated configuration reference lists every variable
with its default.

`envoy-broker` with no argument serves.
It takes the subcommands below in place of serving; one of them, `envoy-broker versions`, is in
the operate page's "A migration recorded under another file".
`envoy-broker end-sessions <login>` ends every browser session that login holds on the approval
page and prints how many it ended;
it reads the same configuration, binds no listener and applies no migration.
`envoy-broker revoke-dispatch-signins` has the broker revoke every launcher credential whose
`dispatch_scopes` is not null itself, under its own actor, which ends the tokens each Dispatch
sign-in issued, and prints how many it revoked: step 3 of rolling `BROKER_DISPATCH_SIGNIN` back, in
the operate page's "What to run".
It reads no broker setting but `BROKER_DATABASE_URL`, signs in to the database as the broker does,
binds no listener and applies no migration.
`envoy-broker migrate` applies every pending database migration, in version order.
It reads only `BROKER_DATABASE_URL` and its existing database sign-in inputs, binds no listener,
and reads no serving settings.
Exit codes are 0 for success (including nothing pending), 1 for connection or migration failure,
and 2 for usage or configuration errors.
SIGINT and SIGTERM cancel the run.

`envoy-broker audit-generation rotate <fresh-uuid>` makes that UUID the active source generation
of the audit table, sealing the one active before it: the step a database move or restore runs on
its destination, once the data is in place and before any writer or exporter resumes, so the
destination's later rows belong to a generation no other history holds.
It reads only `BROKER_DATABASE_URL` and its existing database sign-in inputs, binds no listener,
applies no migration, and signs in as the migrations' login, which owns the audit table: the
SHARE ROW EXCLUSIVE lock below is one PostgreSQL grants only a login that owns the table, is a
superuser, or holds `UPDATE`, `DELETE`, `TRUNCATE` or `MAINTAIN` on it.
In one READ COMMITTED transaction with a five-second `lock_timeout`, it locks `audit` in SHARE ROW
EXCLUSIVE mode, which waits for every writer already appending, holds off every later one and
serializes two rotations, then the registry row, then the active generation and its export
progress row; it seals that generation, inserts the new one and its progress row, and updates the
registry, all in one commit.
A writer queued behind it appends into the new generation; a REPEATABLE READ or SERIALIZABLE
transaction whose snapshot is older fails with SQLSTATE 40001 rather than append into the sealed
one.
The command never chooses a UUID of its own.

| Exit | Meaning | Standard output |
| --- | --- | --- |
| 0 | The UUID is the active generation: rotated now, or by an identical earlier rotation | one JSON line `{"result":"rotated"\|"already-active","generation":…,"predecessor":…}` |
| 1 | Another failure before the commit (database unreachable, sign-in refused); nothing changed | none |
| 2 | Usage or configuration error | none |
| 3 | The five-second lock wait ran out; nothing changed; run the same UUID again with the destination stopped | none |
| 4 | The UUID is the initial generation or one a rotation sealed; nothing changed | none |
| 5 | The commit's outcome is unknown; keep the destination stopped and run the same UUID again, which answers 0 or a retry | none |

Every nonzero exit writes one line to standard error naming the reason.
Keep the destination stopped after a nonzero exit.

`envoy-broker audit-export verify --bucket <bucket> --index <batch-index-key> --row-id <audit-id>`
verifies one batch index of the audit archive by its content, the way the exporter's own
reconciliation does; `--all-rows` in place of `--row-id` verifies every record of the index.
It reads the index, then each selected row's complete bytes, inline or its manifest and every
fragment in order, and checks the index's key, metadata, digest and framing, each row's length,
SHA-256 and JSON to its end under the recorded projection version, and the row's own identity
against the index's and manifest's claims.
It reads Cloud Storage with Application Default Credentials and makes GET requests alone, and it
needs no database, migration, listener, model setting or sign-in credential.
`BROKER_AUDIT_TEST_GCS_URL` points it at a stand-in instead, and only with a development store
(`BROKER_SECRETS_STORE=memory`), as for a serving broker.
Standard output holds one JSON line for each verified row,
`{"source_generation","xact_id","audit_id","at","projection_version","bytes","sha256","form":"inline"|"fragmented"}`,
then one last line: `PASS: <n> logical rows, <m> fragmented`, `FAIL: <reason>` or
`UNKNOWN: <reason>`, the reason an object key and a fixed code.
It never prints a row's content, caller text or a credential.

| Exit | Meaning |
| --- | --- |
| 0 | Every selected row verified |
| 1 | UNKNOWN: a storage, credential or read error, or a projection version this build has no codec for, decided nothing |
| 2 | Usage error, or the stand-in under a production store; nothing was read, and standard output is empty |
| 3 | Incomplete: a missing index, fragment or manifest, or a row id the index does not hold |
| 4 | Corrupt: a digest, length, size-bound, framing or JSON failure |
| 5 | Foreign: a reconstructed identity differs from the index's or manifest's claim |

`envoy-broker audit-evidence project --archive DIR --calls FILE --classes FILE --from T --to T [--lookback D] [--padding P]`
checks the evidence of the judged grants of the window `--from` to `--to` offline, with the projector `audit.ProjectEvidence` (`internal/cipher/audit/judge_evidence_project.go`), and makes no rule of its own.
It opens no network connection and no database and reads no setting: the projector's package and its imports hold no `net/http`, `database/sql`, `github.com/jackc/pgx` or `cloud.google.com/go/storage` package.
`--from` and `--to` are RFC 3339 times, as `2026-12-07T10:00:00Z`, neither is the zero time `0001-01-01T00:00:00Z`, and `--to` is not before `--from`.
`--lookback D`, a Go duration, 24 hours unless given, is how far before `--from` the copy and the log entries reach, so that they hold the grant record of each call in the window.
The classification holds no `max_grant`, so the operator gives a `--lookback` of at least the longest `max_grant` a judge-tier scope may grant.
`--padding P`, 5 minutes unless given, bounds how far outside the window a horizon line fences a commit.
Neither is negative.

`DIR` is a local copy of the archive: each object's bytes alone in a file at its key under `DIR`, a batch index at `DIR/audit/v1/<generation>/<phase>-<xid>-<id>.ndjson` and a fragmented row's manifest and fragments under `DIR/audit/v1/rows/`, beside `DIR/listing.txt`.
Take the listing first and then the copy, so the copy holds each object the listing names, since the archive never rewrites or deletes an object:

```sh
gcloud storage ls 'gs://<bucket>/audit/v1/**' > DIR/listing.txt
gcloud storage rsync --recursive 'gs://<bucket>/audit/v1' DIR/audit/v1
```

`listing.txt` is that flat listing: one `gs://<bucket>/<key>` object URL a line, each line ended by a newline but the last, all of one bucket, with no `--recursive` header, no prefix, no blank line and no carriage return.
A line outside that form exits 3.
The command reads each batch index the listing names, with the manifest and fragments under `audit/v1/rows/` of each fragmented row in it, and opens no object the listing does not name.
A listed object the copy lacks is missing evidence; the copy may leave out the indexes before the one that holds the first cursor above the lookback's fence.
The copy holds the objects' bytes alone, so the command makes each check of the bytes that `audit-export verify` makes: each key's form, each size bound, the record framing, strict cursor order, the row count bound, inline or manifest by size, each row's length and SHA-256, the JSON grammar and identity of projection version 1, the manifest's exact bytes, and each fragment's count, size and SHA-256.
It cannot check what the bucket stores beside the bytes: the objects' metadata and content types, an index's stored digest, and the object generation; `audit-export verify` checks those in the bucket.

`--calls` is the broker's log entries as `gcloud logging read --format=json` writes them, one JSON array of entries in any order, each line the entry's `jsonPayload` and its time the entry's `timestamp`.
It reads the airlock's call and refusal lines with their `judge_evidence`, the `airlock proxy: evidence start`, `mark` and `stop` lines, the `broker: policy revision` lines and the exporter's `audit export: horizon` lines, and reads past every other entry.
The entries reach from one minute before `--from` minus `--lookback` to ten minutes after `--to`:

```sh
gcloud logging read '<the broker containers> AND timestamp>="<--from minus --lookback minus 1m>" AND timestamp<="<--to plus 10m>"' --format=json > calls.json
```

`--classes` is a classification, the form of the deployment repository's `broker/judge/route-classes.json`: a JSON object of four members, each object in it holding the members named here and no other, or the file exits 3.

- `version` is 1.

- `revisions` lists each policy revision the file classifies, once, as `envoy-broker policy-head` prints its identity: `identity_version` 1, `revision`, `snapshot_digest`, `profile_generation`, `profile_file_digest`, `configuration_digest`, `descriptor_version`, `validated_revision` and `validated_at`.
  `profile_file_digest` is the SHA-256, in hex, of the profiles file's bytes, which `sha256sum` checks against the reviewed file.

- `scopes` gives each name once: `name`; `fingerprints`, each fingerprint of the name the file classifies, as `envoy-broker profiles check FILE --secrets-json TAGS` prints it for the reviewed profiles file and the secrets' tags; `allow`, each allow row of the name (`method`, `host`, `pathPrefix`, `class`, `link`), each `method`, `host` and `pathPrefix` once, its class covering every route the row admits; `permissions` (`name`, `class`, `link`); and, for a name whose fingerprint is empty, as `DATADOG_DISPATCH_RUM_READ`, `value_versions`, each store version of its value the file classifies, whose permissions are the name's.

- `sources` gives each source once: `name` and its `reserved` operations (`method`, `host`, `path`, `kind`, `link`), which the reserved-route probe drives and the command checks for form alone.

A class is `none` or one of the reserved kinds `a` to `d`, and a kind is one of `a` to `d`.
The projector compares the file's strings with the records' and computes no digest of them; the report names the SHA-256 of the file's bytes.

Standard output holds one JSON line, the report (`audit.EvidenceReport`): `schema` `judge-evidence/1`, `exit` and `exit_rule`, which says which exit wins where several apply, the window, `lookback` and `padding`, `classification_sha256`, `identities`, each distinct policy identity the selected records carry, `grants`, `calls`, `incarnations`, `generations`, `findings` and `gaps`, and on exit 3 `refusal`.
It holds no reason text, person data, request path or query, header, body or credential.

Each call's `on_target` field reports only whether `resolved_resource` belongs to the grant's `target_resources`.
The off-target finding also checks the target kind's confined-route rule.
It accepts a confined resource route naming a granted resource, or a confined resource-free route naming no resource.
The resource-free Azure token exchange therefore has `on_target: false` without an off-target finding.

| Exit | Meaning | Standard output |
| --- | --- | --- |
| 0 | The evidence is complete and holds no finding | the report |
| 1 | A finding: a `forwarded`, `unknown` or `answered` call off its grant's target or with no allow row; a call of any outcome on a row of a class other than `none`, or on one the classification does not hold for its name, fingerprint and policy identity; a call whose name, fingerprint, target or `grant_revision` is not its grant record's; a call whose grant record the copy does not hold though it covers the lookback; a judged grant whose identity the classification does not hold or whose revision is not its `request.granted` detail's; a released name whose permissions the classification does not hold or holds of a class other than `none`; a judged name with no target kind but `AIRLOCK_JUDGE_PROBE` and `DATADOG_DISPATCH_RUM_READ`; a record whose identity differs from its revision's `broker: policy revision` line. A finding wins over missing evidence | the report |
| 2 | Missing evidence: a missing `seq`; an edge of the window that no line, start line or stop line of a process covers; an incarnation a `grant.used` event names with no line, or a `forwarded`, `unknown` or `answered` call whose incarnation no release of its grant names; a call line with no member under a grant the archive does not show as not judged; a judged grant with no `judge_evidence`; a listed object the copy lacks, cannot read, or whose bytes or identity fail a check, named with its key and kind; a break in a generation's chain of indexes; a generation with no horizon line to fence the window. A missing or unreadable `--calls` or `--classes` file or `listing.txt` is missing evidence too, named on standard error. So is a report of exit 0 whose write to standard output fails, since no complete evidence reached its reader; a report of exit 1, 2 or 3 whose write fails keeps its exit, and standard error names the failed write | the report; none for an input file |
| 3 | An input outside its form, named on standard error: an archived record or a log entry with a member the schema does not hold, a field outside its form or one the shared redactor would change, a classification with another member, or a `listing.txt` line that is no object URL | the report, with `refusal` |
| 4 | Usage error: a flag error or a missing flag, a time or a duration outside its form, a `--from` or `--to` of the zero time, `--to` before `--from`, or a negative `--lookback` or `--padding`; nothing was read | none |

A check of the production evidence reads 7 days.
When the command runs, the broker's log bucket and the archive still hold the window, the lookback and one minute before it, and ten minutes after the window.
A missing edge reads as missing evidence, exit 2, so a retention too short fails the check and never passes it.

With `BROKER_AUDIT_EXPORT_BUCKET` set, the serving broker exports every committed audit row to
that bucket once, at start and then every 60 seconds, on its work pool, and reports
`cipher_audit_export_enabled 1` and `cipher_audit_export_lag_seconds`, the age in seconds of the
oldest committed row not yet exported, on its metrics port; unset, it reports
`cipher_audit_export_enabled 0`, no lag series, and makes no storage request.

The exporter and `audit-export verify` give each Cloud Storage request its own 60-second deadline.
This includes each create, metadata GET and media download, through reading the downloaded object's body until it is closed.
An earlier caller deadline still applies.
A stalled request fails the export round so the next round can retry.
The verifier reports UNKNOWN and exits 1.

Projection v1 applies `audit.ProjectDetail`'s per-kind rules to `detail` and `facts.raw`.
It changes neither the stored row nor signed authority data.
A `grant.used` command that decodes as a list of strings keeps its first 32 arguments.
A null list item decodes as an empty string.
Each argument is clipped to 256 bytes at a UTF-8 boundary.
`Redactor.Command` redacts it, including known credential prefixes at the argument cut, and replaces NUL with U+FFFD.
The argument is then clipped again.
Other command values retain the legacy fallback: redact each string leaf without command clipping or an argument limit.
Native payload pieces and output windows are transport boundaries, not command cuts.
They never activate the suffix rule by themselves.

Ordinary rows are read in runs: one work-pool connection, one READ COMMITTED READ ONLY
transaction and one forward-only NO SCROLL cursor over the span helper
`audit_projection_spans_v1` serve up to 1,000 rows in export order, and the run ends at a row
boundary once it has read them or 2 seconds after its BEGIN.
A row whose decoded source is above 256 KiB leaves its run, and each fill of it takes a
connection, a READ ONLY transaction and a SCROLL cursor of its own.
Each of them ends before the exporter makes any storage request.
An active generation whose committed export cursor names a transaction the database has not
begun, or, past its start, no row of that generation, stops that generation's export alone:
the other generations go on, and the lag counts its backlog from the generation's start, since
no position verified before its history changed is trusted.
A sealed generation is held to neither check, since a restored history may no longer hold the row
its cursor names.

New migration files take the UTC time of their creation as a 14-digit `YYYYMMDDHHMMSS` id;
the numbered files, whose series closed at `0058_token_issuer.up.sql` (recorded once in
`migrationid`), keep their ids, names and identities.
The runner widens `broker_schema_migrations.version` to `bigint` in the short, boot-compatible
version-table transaction, without changing applied history.
Serving boot still applies transactional migrations, but stops at the first pending file marked
`-- pgmigrate:non-transactional` and leaves that file and every later pending file for `migrate`.
It logs the first pending file rather than executing later files ahead of it.
Run `migrate` before rolling out a release with such files.
The explicit command uses `pgmigrate.ExecNonTransactional` for concurrent indexes on an idle,
dedicated connection; it holds no boot key `8330001` across the build.
A failed build records no version; a retry removes its own invalid index before rebuilding it.
Explicit commands serialize before any version-table write on the canonical advisory registry's
`MigrationRunner()` session class, `hashtextextended('cipher-migration-runner:', 0)`.
Each attempt uses nonblocking `TryHold`, then waits on the runner's context-aware clock outside
PostgreSQL: a waiting command keeps no statement, transaction, snapshot or advisory waiter open.
The holder keeps the class through every concurrent build and version record, then explicitly
unlocks before resetting its dedicated connection.
An ambiguous acquisition or failed unlock discards that backend instead of returning it to the pool.
The eight deployed classes keep their exact keys and scopes in `internal/cipher/store/advisory`;
the storetest template still uses blocking `Hold` on the server's `postgres` database.

The audit expansion (`20261206180444_audit_expansion`) is transactional, so serving boot applies
it: each new audit row records its frozen facts (`facts`, the grant log's join at the moment the
row is appended; NULL on a row an older broker wrote), its transaction (`xact_id`) and its source
generation, and `at` is read only after the row's transaction holds its id.
It adds the generation registry, each generation's export progress and the append-only
`audit_facts_backfill`, and rewrites, updates and deletes no audit row.
Its three indexes, (`at`, `id`), (`source_generation`, `xact_id`, `id`) and the partial
(`source_generation`, `id`) of rows with no `xact_id`, are concurrent builds that `migrate`
applies.

Each `grant.used` row records the store version read with each value delivered to the session, as `values` entries with `name` and `value_version`, sorted by name.
The value and version come from the same store response, never an earlier listing.
An airlock release records the UUID of the broker process that made it as `incarnation`; a session's own release records no incarnation.
The release's log line keeps the same fields, and each optional field stays absent on rows that do not set it.

Serving also opens one Store-owned work pool, capped at four connections, alongside its request
pool and dedicated LISTEN connection.
Grant-log reads use only the work pool; saturation or connection failure never borrows request
capacity.
Both pools keep the configured connection hooks and the 30-second idle-in-transaction default,
which a database-URL `idle_in_transaction_session_timeout` overrides.
The existing metrics endpoint exposes `broker_db_pool_max_connections{pool="request|work"}`
from the actual pool configurations.

`envoy-broker audit-facts backfill` freezes into `audit_facts_backfill` the facts of every audit
row whose own `facts` is SQL NULL, the row an older broker wrote, in every source generation:
the rows the previous release appends after the expansion, which hold a transaction id, are
among them, and a row whose `facts` holds the empty object or anything else is not.
It takes no argument, reads only `BROKER_DATABASE_URL` and its existing database sign-in inputs,
binds no listener, applies no migration and switches to no other role.
It runs as the login the migration job supplies, whose grants decide what it may write, on the
Store's work pool.
It first refuses a database whose `broker_schema_migrations` does not record this build's
migrations, with none pending.
Each batch is one REPEATABLE READ transaction with a five-second `lock_timeout`.
It reads a page of at most 1,000 audit rows of every generation, in `id` order and then
`source_generation`, the order of the `id` index every form of the table keeps, and takes the
page's rows whose facts are missing; it stops early once their facts reach 8 MiB of JSON, the row
that reaches that bound included.
It freezes each row's facts from the grant log's join in the batch's snapshot, as the writer does
when it appends, redacted of the credentials of a known shape, with the row's own `at` and with
`frozen_at` the batch's transaction time.
These are facts read when the batch runs, not the facts the row would have held when it was
written.
It inserts them with `ON CONFLICT DO NOTHING`, so a row another pass froze first keeps its facts
and its `frozen_at`; where that pass committed after the batch's snapshot, the batch fails with
SQLSTATE 40001 instead.
A row that names an enrollment or a request with no row stops the pass, naming it.
A batch that fails before COMMIT rolls back completely.
Earlier committed batches stay, and the next pass skips their winners.
If the COMMIT reply is lost, the whole batch may have committed but is not counted.
That pass fails, and a later invocation safely observes its winners.
After its walk the pass counts, in a fresh snapshot, the rows of every generation whose facts are
still missing, and walks again until a count finds none, so a row whose transaction took a lower
id and committed behind the walk is not left out.
That completion holds for the count's snapshot: a broker that still writes no facts adds such
rows again.
It changes no audit row, signed request or record, and the export's projection v1 reads no
backfilled facts, so no archived object and no retry of one changes.
SIGINT and SIGTERM cancel the statement it runs, on the server too, and end the process.

Standard output holds one JSON line, the pass's receipt:
`{"complete":…,"inserted":…,"remaining":…,"checked_at":…,"source_generation":…,"schema_digest":…,"session_user":…,"current_user":…}`.
`inserted` counts the rows the pass's committed batches inserted, never a row another pass froze
first.
`remaining`, `checked_at` (UTC) and `source_generation` come from the final count;
`source_generation` is the generation active then, and the count covers every generation.
A pass that ends on no count leaves out `remaining` and `source_generation`, and its
`checked_at` is the time it stopped.
`schema_digest` is the digest of the migration set the pass checked, and `session_user` and
`current_user` are the login it signed in as and the role it ran as; each is left out where the
pass did not read it.

| Exit | Meaning | Standard output |
| --- | --- | --- |
| 0 | The final count found no row whose facts are missing | the receipt, `complete` true and `remaining` 0 |
| 1 | The pass failed or was cancelled, configuration or schema is unsupported, or the database refused sign-in or a required right (SQLSTATE 42501 for a denied insert) | the receipt, `complete` false |
| 2 | Invalid arguments | none |

Every nonzero exit writes one line to standard error naming the reason.
Neither the receipt nor that line holds a URL, a credential, caller text or facts.

`envoy-broker profiles check <file> [--against <old file>] [--secrets-json <file>] [--private-upstream '<host>=<url> ...' [--cluster-ranges <CIDR prefixes>]] [--config <descriptor> --against-config <old descriptor>]`
reads a profiles file with the broker's own code and exits 1, naming the kind or the profile and
the field, or the parse position, when the broker would not serve that file: its parser holds the
results profile `DISPATCH_RESULTS_TOKEN` to a name and a proxy block of kind `dpop`, and the
start's check of every `dpop` block holds each to one exact host, an allow list and the
`Authorization` header alone.
In a file that declares a kind, a `proxy` block of any kind but `dpop` is refused, naming `kinds`,
which replaced it. A file that declares no kind is read as the broker before the kinds read it,
until every deployment's file declares kinds: each block of no kind, `aws` or `azure` serves its
profile's name behind the block's hosts, headers and `allow`, under a kind of its own that no
`proxy` tag names, and a block's `judge` or `guidance` is refused, naming the source's tag that
holds it now. The results profile `DISPATCH_RESULTS_TOKEN` is outside that older reading: its
block is held to kind `dpop` in every file, since the broker mints and holds that credential and
releases it to nobody.
`--private-upstream` takes the value `BROKER_PROXY_PRIVATE_UPSTREAM` gives the broker, and holds
each destination's address to the start's rule: an address no broker takes as a destination
(loopback, link-local, a metadata server, an IPv6 form that carries an IPv4 address and the rest of
`netaddr.DestinationNever`) and `localhost` exit 2, as a value the setting does not take.
`--cluster-ranges` takes the value `BROKER_AIRLOCK_CLUSTER_RANGES` gives the broker and makes that
rule the start's whole one, so an address outside the private ranges and outside every range given
exits 2 and one inside a range given passes; without it such an address, which only a broker's
`BROKER_AIRLOCK_CLUSTER_RANGES` admit, prints one line saying it was not judged against the
cluster ranges.
On a file it would serve it prints every field of each kind and each profile the file adds and
removes against the file `--against` names, and each field one both files hold changes: a kind's
hosts, headers, variables, ways, `allow` rows, `placeholder_prefix` and `max_grant`; a profile's
source, tier, requesters and `maxGrant`, the kind its `proxy` key names as a string, its own `allow`
rows, its GitHub accounts, repositories, permissions, value and operations selector, its Google scopes, and a `dpop`
block's hosts, headers, `allow` and `kind`.
`github.operations` accepts only `webhook-deliveries`, only with `github.value: app` on a `github-app` source.
It replaces default `GET`/`HEAD` under `/app` with only the exact delivery list and bodyless redelivery pair.
The list accepts only `per_page`, `cursor` and `status` query keys.
The redelivery POST accepts only an ASCII decimal id, with no query or body.
An omitted or empty selector preserves the default scope.
The report names selector changes under `--against`, and the profile fingerprint binds approvals and grants to that selection.
It prints each namespace of the file's `namespaces` list that the file adds or removes, one line
each (`namespace "<name>": added` or `removed`), after the kinds and the profiles; and a file that
declares namespaces gets, after the line that says it is valid, one line naming them all on every
run, `profiles check: <file> declares the namespaces <a>, <b>`, whether or not they changed.
A namespace the file declares is the deployment's own, whose secrets keep any owner; every other
namespace is a person's, the local part of the owner's email.
Who decides a request is no field of the file: it is the source key's `judge` and `guidance` tags;
an old file's proxy block may still set `judge` and guidance, which `--against` reads and drops.
So a pull request changing the deployment's `profiles.json` leaves a reviewer only the question of
whether each of those is right.
It also refuses each fault for which the policy load would refuse a name behind the proxy, with
the load's own rules and in its words, one line each, `profile "<name>": <reason>: <detail>` or
`secret "<name>": <reason>: <detail>`: a `proxy` string that names another kind than its source's
`proxy` tag, a source only the proxy scopes or an `allow` behind no kind, a way or a `max-grant`
the kind does not take, a `github` or `google` block behind a kind whose ways hold no `mint`, a
`github` block on a source that serves no GitHub token, a `google` block on a source that is no
`google-service-account`, a `github` block of `value: app` behind no kind (these three need the
source's type, which `--secrets-json` gives), an `allow` whose source lacks `proxy-narrowed=true`,
a row on a host the kind does not bind, rows outside the kind's `allow`, a tag naming no kind, the
narrowed rule
(`Profiles.NarrowedFaults`) for a secret tagged `proxy-narrowed=true`, and a profile whose source
the load does not serve: refused, absent, or another profile, which is never a source. With
`--secrets-json` it holds the name, namespace and word rules of the load the same way, in its
words: a secret in another person's namespace (`namespace-owner-mismatch`), a secret of no
person's in a namespace the file does not declare (`namespace-undeclared`), a secret named as an
access word (`name-is-access-word`), a dotted secret whose first label is not the kind its `proxy`
tag names (`name-kind-mismatch`), and a profile in a namespace its source's owner does not hold.
For that profile it reports no fault of its blocks or its proxy, since the load reaches none; a
profile the narrowed rule refuses too is reported with the narrowed rule's fault first and the
namespace fault after it, where the load names the narrowed rule alone.
It reads a secret's owner from its `owner` tag, reads an owner that is neither a person, `shared`
nor a group as a service, which it cannot list, and takes no namespace rule for a secret with no
`owner` tag; so a change that removes a namespace, while a secret of a non-person owner still
stands in it, exits 1 with `--against` and names that secret. It reads the
store's tags and not its values, so a source the load refuses for its value, or one still waiting
for its value, reads as a served one. A profile's kind is its own `proxy` string, or else its
source's `proxy` tag, which is in the secret store, not the file: `--secrets-json` reads the tags
from the output of
`gcloud secrets list --filter='name~agent-secrets-' --format='json(name,annotations,expireTime)'`,
and skips a secret that output gives an `expireTime`, which is scheduled for deletion, as the
load's list does. Without `--secrets-json`,
a profile with a `proxy` string is held to all the file decides of it, and each profile with none,
in a file that declares a kind, gets an `UNKNOWN` line naming it; a run that refuses nothing then
exits 3 after the whole report, so a caller that cannot read the store can accept 3 and still fail
on 1.
With `--secrets-json`, it prints `fingerprint "<name>": "<digest>"` for each served name, in name order.
Generated dotted GitHub App access-word names are included, with the same profiles and fingerprints the live policy derives.
The digest is the same `policy.Secret.ProfileDigest` a broker serving the file and tags records, including a source's scopes and judge tags where they affect its profile.
An unfingerprinted name prints `""`; a source replaced by profiles and a `dpop` capability print no secret fingerprint.
The check reads no value, so these fingerprints assume the listed sources have values the broker can serve.
With `--against`, it lists under `widens` each row of a name's `allow` under the file that its
`allow` under the old file does not cover, for each name behind the proxy under both files (its
profile's own `allow`, else its kind's, else its proxy block's; a missing `allow` allows every
method and path), and each host the change adds to a name. A widening exits 0: the reviewer reads
it, and a gate that must see none reads the list. A name whose `allow` or hosts only the tags give
is listed as not compared. Without `--secrets-json`, a stored secret behind a kind by its own
`proxy` tag cannot be named, so each kind both files declare is compared on its own instead
(`widens kind "<kind>": <row>`, `hosts kind "<kind>": <host> added`). Each of these makes a run
without `--secrets-json` exit 3.
With `--secrets-json`, it lists each secret's `proxy` and `proxy-narrowed` tags, then each name
behind the proxy under the old file and how the file serves it, and exits 1 when a name leaves the
proxy. The old file may be in either form, kinds or the proxy blocks they replaced.
A profile whose proxy block is of kind `dpop`, a capability the broker mints and holds, is held to
the boot's rules for it: one exact host, a non-empty `allow` list none of whose entries is every path
(`""` or `/`), the `Authorization` header alone, and no kind that binds that host.
Its host must also be one private destination's, which only the broker's own
`BROKER_PROXY_PRIVATE_UPSTREAM` names: `--private-upstream '<host>=<url> ...'` checks that too, and
without the flag each such profile gets one line saying its tie to the destination was not checked.
A profiles file may write a top-level `generation`, an integer literal from 0 through
9223372036854775807 (PostgreSQL's bigint maximum), which orders the files a deployment activates;
a file that writes none is generation 0, the legacy baseline, and `null`, a negative number, a
string, a fraction, an exponent or a number past the maximum is refused naming the field, by the
reader of the file and by the reader of the `--against` file alike.
With `--against` the report writes the generation, `profiles check: generation <old> → <new>`, or
`profiles check: generation <n>, unchanged`.
A changed file needs a greater generation: at an equal generation a file whose bytes differ exits 1,
and so does a lower generation, whatever changed; restoring earlier content is a change too, at a
greater generation.
`--config` and `--against-config` compare the policy configuration as well: each names the line
`envoy-broker policy-config descriptor` prints (below), the new one computed with the image that
will deploy the file and the old one with the image that runs the file in force.
The check recomputes each digest from its `descriptor_version` and `inputs`, exits 1 for a digest
that does not match, and refuses a `descriptor_version` newer than its own, naming the image to run
it with: run it with the image whose descriptor version is the higher of the two.
The report writes the configuration's digest, unchanged or old → new, and each input that changed,
`profiles check: policy configuration: <input> <old> → <new>`; at an equal generation a changed
configuration exits 1 naming those inputs, and at a greater generation it passes.
Without the two flags it writes that the configuration was not compared, and at an equal generation
it cannot know, so it writes an `UNKNOWN` line saying so and exits 3, never 0.
One of the two flags without the other, or both without `--against`, is a usage error, exit 2.
A file checked without `--against` is validated alone, with no generation or configuration line.
`profiles check` reads no configuration, opens no database and binds nothing: its files and its
flags are all it reads.
The removed `envoy-broker airlock-check` exits 2 naming `profiles check`.
`envoy-broker approvals count --from <day> --to <day> <file>` counts the person decisions of the
UTC days `--from` to `--to` (the period `[from 00:00, the day after to 00:00)`), and the waits that
asked for them, from the broker's `broker: grant log` lines in a file: a JSON array of log entries
as `gcloud logging read --format=json` writes them, of which it reads each entry whose
`jsonPayload.message` is `broker: grant log` and no other, ordered by the entries' timestamps.
A wait is a `request.created` line that gives one of its names decision `approval`, a judge-held
request among them; a person decision is a `request.granted` or `request.denied` line whose
`decided_by` is a person's login, the email address the approval page signed them in with, and
never the judge's, the broker's own (`broker:policy`, `broker:signin-off`) or a session's.
It prints the waits and the person decisions in total, the number of waits whose
`request.created` line records no target or GitHub narrowing, the person decisions of requests
that are no wait of the period (`person decisions on no wait of the period`, which the total
counts and no class or name does), the waits and person decisions by repeat class in a fixed
order and by secret name in name order (a wait of several names under each), and each wait it
could put in no class, with the request it lacks expiry evidence for.
The package documentation of `internal/cipher/approvalload` defines the eight repeat classes and
the key a wait is classed by: its enrollment, its names, its target and its GitHub narrowing, which
every `request.created` line names (`target`, `""` for none, and `github_narrowing`, `null` for
none, with `pending_expires_at` on a pending one); a line written before them is keyed by
enrollment and names alone, and its class is labelled scope-unverified.
A day that is not a date or a `--to` before `--from` exits 2 with the usage line; a file that cannot
be read, or that is not a JSON array of log entries, exits 1 naming why.
`approvals count` reads no configuration, opens no database and binds nothing.
`envoy-broker policy-config settings` prints, one a line, every setting the broker's policy parse
reads in this build (`config.LoadPolicyInputs`, which the boot runs): the secret store, its
prefixes and key, the memory store's file (`BROKER_MEMORY_SECRETS_FILE`), the registered services,
`BROKER_SERVICE_ACCOUNT_SECRETS`, the service logins and enrollers, the project check's URL, the
sign-in, uppercase-names and GitHub-field switches and lists, and the identity providers' service
bindings (`BROKER_VM_SERVICES`).
It holds no credential and no setting whose value is one, and no sign-in client setting.
`envoy-broker policy-config descriptor --settings-json <file>` reads that file and nothing else,
never the process environment: one JSON object naming every listed setting, each a string, `""` for
a setting the deployment leaves unset.
It prints one RFC 8785 line, `descriptor_version`, `digest` (`sha256:` and the hex SHA-256 of the
canonical `{"descriptor_version", "inputs"}`), `inputs`, the policy configuration with each default
resolved, and `defaulted`, the settings given `""` that took this binary's defaults, which no digest
covers.
The inputs are the store, its prefix and second prefix, the source prefixes, the key selection, the
registered services, the service-account restrictions, whether project checks run, the uppercase
names, the service enrollers, the sign-in switch and the three GitHub-field settings; the memory
store's file path, which locates values, and which account proves a service, which is identity, are
not among them.
A key outside the list, a listed setting the file leaves out, a value that is not a string and a
file that is not one JSON object exit 2, naming the key and never its value; a value the parser
refuses, a required setting given `""` among them, exits 1 in the parser's words.
A deployment builds its settings file privately for each run, for that image's own list, and
commits it nowhere public; a new default in an image changes the digest of an unchanged settings
file, as an edited setting does, and so needs a greater profiles generation.
For the first fence rollout, when the running broker exports nothing, the old descriptor is the new
image's on the old settings file.
`policy-config` opens no database, network connection or credential and binds nothing.

Before serving, the broker commits its complete observed policy under one database head.
The head binds each profile generation to the exact profile-file and configuration digests;
a lower generation or equal-generation conflicting digest refuses startup and prints both identities.
Only a successful complete full load may activate a greater generation, including a rollback.
Three first loads whose starting head moves all refuse startup with the moved-head reason.
Each adoption writes `broker: policy revision` with one `identity` field holding the canonical
nine-member identity string; a later validation of that same revision writes no new adoption line.
`broker_policy_revision` is the exact integer revision this process adopted.
The committing transaction writes one `policy.changed` audit row per served name whose effective
owner, tier, requesters, max-grant or judge changed; the first revision writes none.
Creation, terminal policy decisions and releases record their captured revision as a decimal string;
existing request rows stay null, and successful reuse keeps the original decision revision.
The head orders observed snapshots, not provider writes, so an older store observation can commit.
A full load describes each source whose listing differs from the head before it rebuilds the set.
On Google that costs two metadata reads per differing source, in addition to the listing.
While replicas disagree, the head can alternate with each catch-up operation and each flip is audited.
Google states no maximum convergence time; the driver's six-hour `ListLag` is its chosen anchor window.

Every decision, reuse and release runs in a transaction that reads the policy head for share before
it decides or writes, compares its revision, profile generation and both digests with the set the
operation captured, and holds the lock through its writes; a grant end the policy calls for commits
under it or not at all.
The sweep's denial on a broker with `BROKER_SIGNIN=off` is such a decision too, recording its
revision on each request it denies.
A process that finds the head moved loads once and runs the operation again; one still behind, or
whose generation or configuration cannot reach the head, answers `503 POLICY_STALE` and commits
nothing.
The sweep's denial takes no load: a process behind the head, or one that cannot reach it, denies
nothing in that sweep and logs `broker sweeper: denied no pending request, since this pod is behind
the committed policy head; they are left to the pods at the head` at INFO.
Approvals and releases also refuse with `POLICY_STALE` at once, with no load, when the process
holds the head's revision and the head's shared full validation began 600 seconds ago or more;
a process behind the head takes its one catch-up load first, whose full load validates the head
anew, so its operation usually goes through.
When no full load validated the head, they take the one catch-up load and refuse only if the head
is still unvalidated or moved again after it; creation, reuse and denials keep every other check
but not that bound.
`broker_policy_age_seconds` reports that validation's age, or `NaN` when it is not this process's
revision or cannot be read.

`envoy-broker policy-head` reads that head and its revision in one read-only transaction and
prints the head's identity on one RFC 8785 line, the object a `broker: policy revision` line
holds as its `identity` field: `identity_version` 1, `revision`, `snapshot_digest`,
`profile_generation`, `profile_file_digest`, `configuration_digest`, `descriptor_version`, and
`validated_revision` and `validated_at`, the shared full-validation observation, an RFC 3339 UTC
time, both null when no observation matches the head.
`revision`, `profile_generation` and `validated_revision` are base-10 strings, so the whole bigint
range stays exact.
It reads no broker setting but `BROKER_DATABASE_URL` (`config.LoadDatabase`) and signs in to the
database as the broker does, as `revoke-dispatch-signins` does, so it needs no new grant; it binds
no listener and applies no migration.
A `BROKER_DATABASE_URL` that reader refuses exits 2 before anything connects; a database error, or
a database with no head, exits 3, saying which, and names the URL only as `redact.URL` prints it.
`envoy-broker policy-head --against <identity file>` first holds the file, before any database
read, to exactly the nine members with their types: a missing, extra or mistyped member, a bigint
that is not a base-10 string from 0 through 9223372036854775807 with no sign and no leading zero,
an `identity_version` newer than the binary's own and a file that is not JSON each exit 2 naming
the fault.
It compares the content members `snapshot_digest`, `profile_generation`, `profile_file_digest`,
`configuration_digest` and `descriptor_version`, each as its RFC 8785 value, and exits 0 when they
are equal and 1 naming each one that differs; exit 1 means only that.
`revision` and the validation pair are local to a database and to time, so it prints them beside
the result and does not compare them.
For exit 0 and exit 1 it prints one RFC 8785 line, `comparison` (`full`), `result` (`equal` or
`differs`), `differs` (the sorted names of the content members that differ, empty when equal),
`reference` (the identity file's text, byte for byte, its final newline included) and `head` (the
database's identity); exits 2 and 3 print an error and no such line.
A consumer decides by the exit status, or by `result` and `differs`, and defines no digest or
canonicalizer of its own.
Run `policy-config` and `policy-head` from the released image the broker ships, never from a build
of a branch; this repository's tests run them on fixture settings alone.

For a local stack (Postgres in Docker, or one you run named by `DEV_BROKER_POSTGRES_URL`, the
memory store over a file the script writes, and the clients), run
`packages/envoy/scripts/dev-broker.sh`.

## The model judge

The model judge runs as `cipher-judge`, a program of its own (`cmd/cipher-judge/README.md`), which the Envoy image ships beside `envoy-broker` at `/usr/local/bin/cipher-judge`.
This release is additive: until the switch to `cipher-judge serve`, the broker keeps running the same judge in its own process when its legacy settings ask for it, so it still links the judge and its model clients.
A later release removes that path and refuses the legacy model settings, once the switch is applied.

The broker runs one of two judge owners, or none, and refuses a start that names both:

- The in-process judge, on when `BROKER_JUDGE_MODEL_URL`, `BROKER_JUDGE_MODEL`, `BROKER_JUDGE_MODEL_AUDIENCE`, `BROKER_JUDGE_DISPATCH_URL` and `BROKER_JUDGE_DISPATCH_TOKEN_FILE` are all set; `BROKER_JUDGE_MODEL_PROTOCOL` (default `anthropic-messages`, else `openai-responses`, `openai-chat` or `azure-anthropic`) and `BROKER_JUDGE_MODEL_ACCOUNT` are optional.
  Some of the three model settings, all three without the Dispatch pair, or the protocol or account alone refuse the start naming what is missing.
  It is `cipher-judge`'s own core run against the request machine in this process (`wireJudge`), so its verdicts go through the same transaction as a posted verdict.
  Until the switch it asks its model only about `AIRLOCK_JUDGE_PROBE` and `DATADOG_DISPATCH_RUM_READ`, each served as itself; any other key reaches its person with no model call.
  `BROKER_JUDGE_TEST_SKIP_CHECKS` turns its checks off as a bar on the local stack alone, is refused on a production store, and turns no judge on by itself.
- `cipher-judge`, as the caller `judge`, when `BROKER_API_ACCOUNTS` names its Kubernetes ServiceAccount (`judge=system:serviceaccount:<namespace>:<account>`).

`BROKER_JUDGE_DISPATCH_URL` and `BROKER_JUDGE_DISPATCH_TOKEN_FILE` alone, both or neither, turn no judge on: the broker reads there the assignee of the issue a Legion worker pod's claim names (`internal/cipher/assignees`).

With either owner, a request each of whose keys that needs a decision is a judge key is on nobody's list for two minutes (`requests.judge_until`), while the judge decides it; with neither, every request a person decides waits for that person from the start.
The boot line `model judge` says which: `state=on` for the in-process judge, `state=remote` for `cipher-judge` (which does not say that `cipher-judge` is running), or `state=off` with the reason.
`BROKER_SIGNIN=off` refuses either owner, since no request then waits for a person.
The caller `judge` holds one power, `judgesRequests` (`internal/cipher/api/routes_table.go`), which no other caller holds, and which reaches three routes and nothing else; the caller `access-review` also reads `GET /v1/judge/scopes`, so `cipher-judge replay` needs no judge credential:

- `GET /v1/judge/held` answers the requests the judge holds now, 16 a page in record id order after `?after=`, or the one `?record=` names (`404 JUDGE_NOT_HOLDING` once it is not held): each with the facts of the judge's six checks, each key's tier, guidance, guidance digest, longest judged grant and target kind, the requester's projects, the target, and the record's scope digest and policy revision, and no secret value.
  `test_store` says whether the broker's secret store is a development store, the one store beside which `cipher-judge` honours `BROKER_JUDGE_TEST_SKIP_CHECKS`.
- `POST /v1/judge/verdicts` takes one run's verdict, and the broker stays the only writer of what it commits: a grant or a refusal commits in the decision's own transaction only at the scope digest and policy revision the judge read, and otherwise that transaction hands the request to its person with one `request.judged` row, `409 SCOPE_CHANGED`.
  A grant whose reason for a key names another Dispatch issue than the request's signed reason, or none, is handed over the same way, `409 VERDICT_ISSUE_MISMATCH`.
  The word `person`, a word outside `grant`, `deny` and `person`, and a hand-over before the model each hand the request to its person with one row, `200`; a verdict for a record the judge no longer holds writes nothing, `409 JUDGE_NOT_HOLDING`.
  The broker logs `broker judge: committed a verdict` for each verdict it commits.
- `GET /v1/judge/scopes?name=` answers one key's facts as the held answer gives them, and for a profile the stored secret it is made from, for a key of tier judge or an admitted human-tier candidate; any other name is `404 NO_JUDGE_SCOPE`.
  `cipher-judge replay` reads it for each key it replays.

Judge authority is the effective `tier: judge` and validated `max-grant` from 1s through 15m, with nonblank guidance.
A numeric `judge` tag grants no authority.
A judge profile of a human source needs its own guidance and target, and a genuine cut: its own `allow` on a `proxy-narrowed=true` source, an installation/token GitHub scope, or strictly fewer Google scopes.
An App JWT alone is no cut.
A human candidate uses the same narrowing and declares guidance and a target, but every request still goes to its owner and enters no model-held answer.
Only the scopes route and replay read its guidance.
Beside one such profile, a source whose type releases without a profile keeps its own human-tier name, proxy rules and target tag.
It inherits no candidate guidance or target from the profile.
Both `github-app` and `github-installations` keep profile-only delivery.
An uppercase App, or a dotted one that gets no access words, with scoped profiles is served only through those profiles, without a store-id policy refusal.
A `github.*` App's words stay human tier; its own-name `github-app-by-name` refusal stays in `profileRefused`, not `Set.Refused`, except for the independent second-profile source refusal.
Stored installations keep `github-installations-no-profile` when no profile names them; otherwise only their profiles are served.
No default mint scope is added; other human names never enter the model-held answer.
A judge-tier or candidate profile that takes its human source's own name is refused alone.
The source keeps its existing own-name outcome unless an independent rule refuses it.
The existing second-profile refusal counts an own-name file entry once; generated access words do not count.
The proxy-narrowed rules, administrator and federation exclusions, requester subsets and caps still apply.

Judge-tier `azure-login` sources and profiles additionally require an exchange proxy and `azure-resource-group` target kind.
After the existing grant, chain and current-policy checks, human tier retains its authorization; judge tier gets only airlock exchange authorization.
A judge decision requires a signed group.
Verified owner approval after whole-request handover keeps that exact group, or carries no target where none was named and stays under the scope's configured rules.
The caller receives placeholders alone, the airlock holds federation material, and approval and audit records keep the real decider.

Each `request.created` row records the projects the requester's credential named (`projects`) and the target's locations (`target_locations`), which a replay of the request reads.
A committed judge grant's `request.granted` detail also records typed `judge_evidence`, schema version 1.
It freezes the grant and request ids, the six content members of the policy head identity, the scope digest, the issue key read from the accepted verdict reason, the model and the prompt digest.
Each granted name records who decided it (`judge`, or `automatic` for a name the session got at once), whether delivery is `airlock` or `released`, and its served profile fingerprint.
A name with a target kind also records that target's kind and canonical `target_resources`: lower-case, sorted and unique, with one `account/repository` entry per GitHub repository.
A name with no target kind has neither target field.
The decision transaction writes this evidence through the same typed audit writer as the grant and its `request.judged` row.
Per-name person decisions and mixed person/judge grants have no producer yet.

Each bound call under a judged grant carries `judge_evidence` on its call or refusal log line.
Schema version 1 records the serving policy identity and fingerprint, the grant's decision revision and canonical `target_resources`, the resource extracted by the target rule, and the admitting allow row with the longest matching prefix.
The call's `confined_route` uses the target rule's own route spelling.
The outcome follows `Cipher-Proxy-Forwarded`: `forwarded`, `unknown`, `refused` or `failed`; the proxy's own successful Azure token exchange is `answered`.
Caller headers, query parameters and bodies supply none of these evidence fields.
The broker's airlock process writes `airlock proxy: evidence start` with sequence 0, `airlock proxy: evidence mark` every 60 seconds, and `airlock proxy: evidence stop` after a clean drain.
Each process line carries `judge_evidence` with `version`, the same `incarnation` UUID as its releases, and its last call sequence.
Judged call and refusal records share one atomic sequence across connections and goroutines.

The judge's fixed check `issue` reads those credential projects from the held answer, never from a key's `dispatch-project` tag.
After the six checks and its Dispatch reads, a run records `issue`, then `target`, then `admitted`; a failed Dispatch read is `dispatch` before `issue`.
The reason must name an issue Dispatch holds, whose status is not `done` and whose project the credential names.
Otherwise the judge posts a hand-over, with no model call and no refusal: one `request.judged` row names `issue`, with a detail starting `no-key`, `not-found`, `done` or `project`.
This includes the probe and RUM keys, and replay uses the row's frozen projects; no frozen projects means a hand-over and no decision counted.
Migration `20261207193644_request_secrets_target_locations` adds the column `request_secrets.target_locations`: the one location of a target of a kind beyond GitHub's (an Azure resource group, a Google project or a Tailscale device), which a release answers as the grant's locations and a reuse compares, null for a GitHub target, for no target and for every row written before it.
It is nullable with no default, so it rewrites no row, and the release before it, which writes none, inserts as it did.
An older broker refuses a `BROKER_API_ACCOUNTS` entry named `judge`, a caller its table does not know, so take that entry out, and give the older broker its judge settings back if it is to run a judge, before rolling the broker back past this release.

`packages/envoy/scripts/dev-airlock.sh` runs one `cipher-judge serve` beside its two brokers, which list it as the caller `judge`.

## Google groups

A secret's `owner` tag, and any entry of its `requesters` tag, may name a Google group as `group:`
and the group's lowercase email (`group:approvers@example.com`); an entry that starts `group:` and
holds no lowercase email is refused, as a malformed owner or requester is. Each member of an owner
group decides the secret's requests on the approval page, which Dispatch's Inbox lists for each
member, who may dismiss one once it expires. A member the group's last good read listed, however
old that read is, lists and revokes the grants the group approved, as the one owner of a person's
secret does. No rule stops a member approving a request their own session made, as a sole owner
may approve their own: a group owner is not a second person. An agent-tier secret a group owns
goes to a member's own sessions at once and waits for a member's approval from any other session.
A group in `requesters` admits its members' sessions. A list, revoke or dismissal that names a
group as its approver, rather than a member, is refused `400 APPROVER_IS_GROUP`.

The broker reads the members of each group a served secret names with the Directory API's
`members.list`, nested members included (`internal/cipher/groups`): a group the five-minute policy
load names that it has not read yet, at once, a group whose first read failed included, and every
group once an hour after that. At start, the pod waits up to 15 seconds for its first reads before
it serves. A reread of one secret names no group to read, so a `retag` that names a new group
admits nobody until the next five-minute load reads it. A read that fails keeps the last good
members. A group whose last good read is more than 2 hours old, or that was never read, admits
nobody: no member decides, no session gets its agent-tier secret at once, and a grant a member
approved, or an automatic grant of a member's session, releases nothing from its next release. A
grant the model judge approved for a group's secret rests on no member, so it keeps releasing, and
the judge keeps deciding new requests for that secret, while the profiles in force give the judge
that secret. A `requesters` entry naming such a group cannot say who is on the list, so a
request it decides is denied `requester-group-unread`, a live grant it decides is paused, not
revoked, and releases again once a read lists the person, and an approval of a pending request
waits rather than being recorded. A member the group's last good read listed may still revoke the
group's grants while it is stale, since a revoke only takes power away. Each read writes one log
line, `group members read`, with
`group`, `members` (how many members the broker holds for the group after the read) and `result`:
`ok` at INFO, or the cause at WARN, with Google's reason where Google gave one, and a failed call
named by its class alone. The Directory and IAM calls follow no redirect.

The broker reads the members as a reader account, which `BROKER_DIRECTORY_ACCOUNT` names: a
user-managed Google service account that holds Workspace's Groups Reader role and no other, and on
which the broker's own credential holds `roles/iam.serviceAccountTokenCreator`. The broker mints
that account's access token at IAM's `generateAccessToken` with the one scope
`admin.directory.group.member.readonly`, and sends it to the Directory API alone, which refuses
the pod's own token. Unset, the broker reads no group, each read logs
`result="no directory account"`, and every group admits nobody. The broker refuses to start on an
account that `BROKER_SERVICE_ACCOUNT_SECRETS` binds to a secret, since a grant of that secret
would release the token the group read uses. `BROKER_DIRECTORY_URL` is the Directory API's base
URL, Google's `https://admin.googleapis.com` when unset; a test names its stand-in there. It is an
https URL, or http to a loopback host for a run on one machine, since the reader account's token
goes to it.

A grant a member approved records the group as its approver and the member as the person who
decided it, and it releases only while the group admits that member. When the group does not, the
release is refused, and the broker writes one WARN line, `group approval lapsed`, with `grant`,
`record_id`, `secret`, `decider`, `group`, `reason` (`decider is not a member now`) and `at`
(`values`, `airlock` or `reuse`). Where the group is stale or was never read, that is a lapsed
grant: the session is answered `GRANT_NOT_LIVE`, and no other line is written. Where the group was
read in the last 2 hours and does not list the decider, that is a broken approval chain: the
session is answered `403 GRANT_CHAIN_INVALID`, and the line
`broker: a grant's approval chain does not verify; it releases nothing` is written beside it.

## Anthropic federation grants

An `anthropic-federation` secret gives a session an Anthropic access token for one organization,
which the broker gets by workload identity federation as a Google service account
([Anthropic's reference](https://platform.claude.com/docs/en/manage-claude/wif-reference)). Its
stored value is a JSON object: `organization_id` (a UUID), `federation_rule_id` (`fdrl_…`),
`service_account_id` (`svac_…`), `service_account`, the Google service account the broker mints
as (`<id>@<project>.iam.gserviceaccount.com`), and `workspace_id` (`wrkspc_…`), which the value
holds only where the federation rule is enabled for more than one workspace.
`BROKER_SERVICE_ACCOUNT_SECRETS` binds each such secret to one account, as it binds a
`google-service-account` secret: a secret it binds to no account, or whose `service_account` names
another one, releases nothing, and the broker logs `class=binding`. A release mints a new Google
identity token of the bound account for the audience `https://api.anthropic.com` at IAM's
`generateIdToken`, with the account's email in it, and trades it at
`POST https://api.anthropic.com/v1/oauth/token` (the jwt-bearer grant, with the value's ids, and
`workspace_id` only where the value holds one). It refuses a token that does not start
`sk-ant-oat01-`. Each release reads an identity token for its own exchange, which it sends once and
never again: the identity token may be good for one exchange only, so the next release reads a new
one and asks again. A failed mint is logged `class=refused` when Anthropic refused it (its
`401 authentication_error` when no rule admits the token), `class=stored-value` for a value the
decoder refuses, and `class=upstream` for any other failure. The federation rule's
`token_lifetime_seconds` must be 3600 or less: a grant of the secret lasts an hour at most, so the
broker refuses a token that lives longer, `class=refused`, naming that setting. The minted value
expires at the token's own end, which the airlock's proxy reads to mint again five minutes before
it, as it does for every minted value; the release's `expires_at` is the grant's end. A rule that
sets five minutes or less works, but every proxied call then mints again. The secret is human tier
alone (the broker refuses one at agent tier as `type-human-tier`), and a person approves every
release of it: the model judge decides none, whatever seconds its `judge` tag gives the judge, as
for a secret tagged `admin`. It takes a `max-grant` of an hour or less, names its owner in
`requesters` as a `google-service-account` secret does (one person, or one group, beside
registered services), may carry `admin: true`, and carries no `scopes`.

Behind the airlock, such a secret is served by the `anthropic` kind: its `proxy` tag names the
kind, which binds `api.anthropic.com`, the header `Authorization`, the way `mint`, a `max_grant`
of `1h` and an `allow` of `GET`, `POST` and `DELETE` under `/v1/organizations/`, so its token
reaches Anthropic's Admin API alone and never the token exchange or the Messages API on the same
host. The kind also declares the variable `ANTHROPIC_ADMIN_TOKEN`: each release names it for the
secret, and `agent-secrets` puts the placeholder in `ANTHROPIC_ADMIN_TOKEN` and in the variable
named as the secret. A secret narrowed further
carries `proxy-narrowed=true` and one profile with an `allow` of its own inside the kind's. The
local stack mints at stand-ins:
`BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL` names the origin of the `generateIdToken` it reads the
identity token at, and `BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL` the token exchange; a production
start (one whose `BROKER_SECRETS_STORE` is no development store) refuses either, naming it, as it
refuses every `BROKER_AIRLOCK_TEST_*` setting.

## Test

```sh
cd packages/envoy
go test ./internal/cipher/... ./cmd/cipherd/...
```

Postgres-backed tests skip unless `BROKER_TEST_DATABASE_URL` is set;
`packages/envoy/scripts/dev-postgres.sh` starts a local Postgres for them. `FuzzAirlock` skips
unless `AIRLOCK_MODEL` names a built Lean model (`internal/cipher/proxyrules/airlock_fuzz_test.go`).
The broker's docs (`docs/site/src/content/docs/broker/`: `concepts.md`, `operate.md` and
`guides/`) say how its packages, policy, enrollment and CLI work; `cmd/cipher-refgen` writes their
reference pages from the code's doc comments at the docs build, not in `go test`.

`TestTheBinaryBoundsScalarValidity` extends the real token-revocation fixture with scalar validity:
long-lived session, machine and personless tokens, a stored expiry and a not-held deadline that
bound the duration, explicit zero validity, held people, a passed deadline, and the unchanged
inactive and unavailable answers.
`TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer` runs a verifier built from an actual
published release against this tree's compiled broker.
It skips unless `BROKER_TEST_RELEASED_CLIENT` names the directory that
`packages/envoy/scripts/build-released-scalar-client.sh` wrote.
`TestThePreviousScalarProducerResponse` captures that release's broker's actual answers for the
strict-reader rollout check and also needs the script's `--with-broker` output.
`packages/envoy/scripts/README.md` gives the build, the narrow test commands, the captures and the
negative control of each check.
Run compilation and compiled-process checks on CI or a build Job, not in a shared issue pod.
These tests prove the broker's answer and the released readers' compatibility.
They prove no reader's admission or cache bound: each reader that enforces `valid_for` holds its own
tests.

Cipher's proxy signs each bound host's leaf with a pod's own intermediate; "The proxy's chain" in
`concepts.md` says which names its constraints bind, and in which clients.
A copied intermediate key can sign, for up to 7 days, a certificate with no DNS alternative name that curl, Python and Node accept for a name outside the allowed ones when its common name is one label, such as `localhost`, or a wildcard over two or more labels, such as `*.evil.example` for `a.evil.example`. They refuse a plain name, such as `evil.example`, and a wildcard over one label, such as `*.example`, so for them the key reaches names of one label, and names of three or more labels through a wildcard, but no name of two labels. Bun accepts any name through the common name when the certificate also has a URI, email or registered-ID alternative name. git on GnuTLS rejects every form. Only the 7-day life limits this.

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

With `BROKER_AUDIT_EXPORT_BUCKET` set, the serving broker exports every committed audit row to
that bucket once, at start and then every 60 seconds, on its work pool, and reports
`cipher_audit_export_enabled 1` and `cipher_audit_export_lag_seconds`, the age in seconds of the
oldest committed row not yet exported, on its metrics port; unset, it reports
`cipher_audit_export_enabled 0`, no lag series, and makes no storage request.
With the bucket set it also counts, in `cipher_audit_export_source_overruns_total`, each source
transaction of the exporter, a per-row fill, a run or a discovery, that ran past 10 seconds from
its BEGIN to the end of its COMMIT or ROLLBACK, and logs each at WARN as
`audit export source transaction overran` with its kind, generation, audit ids and duration.
A fill's line also gives the header's `spans` and decoded `source_bytes` counted so far, with
`source_bytes_complete=false`; it never claims a complete per-transaction byte count.
A row completed after such fills logs `audit projection row completed after overruns` with its
overrun count, longest transaction and exact decoded source bytes where its fills counted every
span row, with `source_bytes_complete=true`.
The count includes 88 bytes plus payload bytes for each original source span, before redaction,
counted once across lookahead, rewind and later fills.
Neither line holds row content.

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

The internal `store.ReadPublicEvents` source reads a bounded time-ordered range or one unfinished event through a single SCROLL portal.
It resolves frozen facts in that selection and reuses `audit.NewPublicEvent` for projection and reconstruction.
`Window` and `Rewind` work only within the callback.
Callers stage output until the read returns successfully, after native cleanup.
`audit.EncodePublicCursor` and `DecodePublicCursor` bind exact request times, event identities, the public recipe, and structural/output coordinates in a private binary record.
`store.ReadPublicCursor` and `PublicEvent.Resume` reconstruct those coordinates from the event's beginning through the same portal.
`Checkpoint` reads the source to confirm that the event is unfinished.
The cursor contains no parser state and proves no prior delivery.
Archive projection v1 still reads inline facts only.
This source API adds no HTTP paging mode.

New migration files take the UTC time of their creation as a 14-digit `YYYYMMDDHHMMSS` id;
the numbered files, whose series closed at `0063_oauth_refresh_tokens_redeemable.up.sql` (recorded once in
`migrationid`), keep their ids, names and identities.
The runner widens `broker_schema_migrations.version` to `bigint` in the short, boot-compatible
version-table transaction, without changing applied history.
Serving boot applies transactional migrations and builds the closed numbered set's concurrent
indexes, `0061` and `0062`, under `MixedMigration()` below.
It stops at the first pending timestamped file marked `-- pgmigrate:non-transactional` and leaves
that file and every later pending file for `migrate`.
It logs the first pending file rather than executing later files ahead of it.
Run `migrate` before rolling out a release with timestamped concurrent files.
That step also builds `0061` and `0062` when the database does not already record them; a fresh
serving boot builds those two itself before continuing to later transactional files.
Both runners use `pgmigrate.ExecNonTransactional` for concurrent indexes on an idle,
dedicated connection; neither holds boot key `8330001` across a build.
A failed build records no version; a retry removes its own invalid index before rebuilding it.
Explicit commands serialize before any version-table write on the canonical advisory registry's
`MigrationRunner()` session class, `hashtextextended('cipher-migration-runner:', 0)`.
Each attempt uses nonblocking `TryHold`, then waits on the runner's context-aware clock outside
PostgreSQL: a waiting command keeps no statement, transaction, snapshot or advisory waiter open.
The holder keeps that class through every concurrent build and version record.
For each pending closed numbered concurrent file, it acquires `MixedMigration()` second, the
deployed session-bigint class `mixed-migration`, key `8330002`, by the same idle `TryHold` polling.
It keeps that key through the file's check, build and version record, then acknowledges its unlock
before unrelated work.
Serving boot takes only `MixedMigration()`, only while a closed numbered file is pending, and
rechecks the recorded state under that key before building.
Each runner explicitly unlocks before resetting its dedicated connection.
An ambiguous acquisition or failed unlock discards that backend instead of returning it to the pool.
The ten deployed classes keep their exact keys and scopes in `internal/cipher/store/advisory`;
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

`20261209133738_btree_gist` is transactional: it creates the trusted extension `btree_gist` where it is missing, as the login that applies it, which needs CREATE on the database and no superuser.
It creates nothing else and grants nothing; its objects go to the migration's current schema, and an installation found in another schema must be on the serving `search_path`.
The marked `20261209133739_audit_legacy_id_gist` then builds one GiST index on audit, (`at`, `id`, `(id >> 32)`, `(id & 4294967295::bigint)`), with the same concurrent runner, so `migrate` applies it.
The legacy grant-log page (`GET /v1/grant-log`, `store.ReadGrantLog`) keeps its numeric `after` and `next_after`, its id order, its limit, its empty-page cursor and its short-page end.
Its materialized page subquery applies both period bounds and `id > after`, orders by `(id >> 32) <-> (after >> 32)` and then `(id & 4294967295) <-> 0`, and takes the limit before it joins backfilled facts, and the page's rows are answered in id order.
btree_gist computes a GiST distance in float8, so the plain `id <-> after` ties some ids above 2^53, and a page could end on the larger and skip the smaller; each 32-bit half's distance is exact.
The page's `<->` is the extension's operator, so this release reads the grant log only of a database that holds `btree_gist`.

`store.AppendAudit(ctx, tx, positions, events...)` is the one audit writer and uses only the caller's transaction.
A nil `positions` keeps the non-capturing path: no `RETURNING` and no discarded position decoding.
A nonnil output receives the actual `(at, id)` returned by that INSERT, sorted by insertion id to associate each position with its input event.
A captured position alone does not prove that the transaction committed.

The private request machine commits a decided `request.refused` or `grant.release_refused` row with the SQL changes that decision requires.
These include broker-moved pending-request cancellations for `REQUEST_PENDING`, and the credential-values path's grant endings.
A definite refusal append or COMMIT failure rolls back that joint state.
Replay/JTI writes, retained Dispatch person/hold/project answers and already committed obsolete-candidate endings remain independent.
Successful-reuse cleanup and the shared direct-airlock grant endings retain their separate audited transactions.
The shared `requests.Machine.endGrant` updates the grant and appends its actual release-recheck `grant.revoked` row.
Credential values supplies its already locked deciding transaction; independent airlock and reuse callers supply their wrapper's separate transaction.
Ending lines are written only after known durability.

A lost refusal COMMIT reply remains `store.ErrAuditOutcomeUnknown`.
The store makes one request-pool reconciliation read under the original caller context, using only the INSERT's captured `(at, id)` position or paired batch and checking the refusal kind and answer identifier there.
It reads each position as an ordered selection on `audit_at_id` bounded above and below by that same `(at, id)`, so the read stays on that btree while the temporary `audit_legacy_id_gist` also indexes `(at, id)`, and reads no later row.
Only a visible matching row confirms durability; absence, cancellation or a failed read proves no rollback.
The operation is never replayed, and later confirmation does not replace the original unknown outcome.
These private APIs do not enable canonical refusal HTTP bodies, status codes or 503 integration.
The public handlers currently map both private audit-error outcomes to HTTP 500 `INTERNAL`.

Serving also opens one Store-owned work pool, capped at four connections, alongside its request
pool and dedicated LISTEN connection.
Grant-log reads use only the work pool; saturation or connection failure never borrows request
capacity.
Both pools keep the configured connection hooks and the 30-second idle-in-transaction default,
which a database-URL `idle_in_transaction_session_timeout` overrides.
The existing metrics endpoint exposes `broker_db_pool_max_connections{pool="request|work"}`
from the actual pool configurations.

The store also provides disposable period marks in `audit_marks`, separate from audit rows and frozen facts.
`WriteAuditMark` first reads the database clock in a completed statement.
It then starts a fresh READ COMMITTED transaction and elects it through the canonical `AuditMark()` lock.
It locks the active generation through `audit_source_generation()` and stores its own allocated transaction id with the earlier time.
`AuditPeriodClosed` uses one short work-pool statement.
An active-generation mark must be later than the period end, with a transaction id no greater than the snapshot's `xmin`.
`PruneAuditMarks` removes marks older than 24 hours across generations.
It keeps the newest time, including ties, and changes no audit row or frozen fact.
All three operations use the Store-owned work pool and never borrow request capacity.
Every serving process runs the mark tick, `store.AuditMarker`, which `main` starts beside the serving clock on the serving context.
It writes a mark and then prunes at once and every 10 seconds of the broker's time unit, so `BROKER_TEST_SECOND` scales it as it scales the sweeper, whether or not the export bucket is set and whether or not anything reads the grant log.
Each tick is bounded by half its interval, so a tick held on a lock or a dead connection gives back its election and its connection before the next tick is due.
A step that fails is tried again at the next tick and never sooner: its first failure is one WARN line and its next success one INFO line.
The tick runs through the drain, while the pod still answers pages, and stops when serving ends, before the store closes; it adds no setting.
`GET /v1/grant-log` answers a period only once `AuditPeriodClosed` proves it closed, that is once every transaction that could still write a row of the period has ended, and refuses any other `400 PERIOD_NOT_CLOSED`.
The page reads that closure in a statement of its own once it holds its page-build place and before its read, so the page bound covers every work connection a page takes, the closure read's included, and pages beyond the bound leave the audit exporter's connections alone.
While every transaction takes at most 10 seconds, a period closes within about 30 seconds of its end.
The tick, the prune and the closure read need SELECT, INSERT and DELETE on `audit_marks`; a serving role receives them only from the canonical rights policy, and no migration of this release grants them.
A broker whose login neither owns the table nor holds those rights logs the first failure of each step at WARN, once, with no repeat until that step succeeds again, and answers every grant-log page `500 INTERNAL`.

Each process carries the verified caller account beside its configured policy entry.
Its grant-log page bucket is keyed by that account's provider kind and address, not the shared policy name: five pages a second, burst twenty, one take per page or event-part page.
Only configured accounts get buckets; the route does not yet consult this bucket while its canonical refusal is unavailable.
The existing address bucket and page-build bound keep their refusals.
`GET /v1/grant-log` counts each answer when the handler writes its status, with no database call, and writes an INFO JSON `broker: grant-log minute` record (`format=grant-log-minute/v1`) after every UTC minute and once after a clean API drain; a `HEAD` of the route, which the GET pattern also serves, counts nothing.
These records alone go to standard output through the broker's CloudHandler and placeholder mask; other broker logs remain on standard error.
Each record carries a fresh process `incarnation`, the host name as `pod` (`os.Hostname`, the pod name in Kubernetes), UTC `started_at` and `minute`, the build release as `commit`, a gapless `sequence` from 1, `clean_stop`, `accounts` and running `total_answers`.
`accounts` is a JSON array with one object for each configured verified account keyed in that minute, sorted by `kind` and then `account`, so equal counts write the same bytes; a minute that keyed none writes `[]`.
Each object holds `kind`, `account`, `pages`, `refused_429`, `other`, `pages_total`, `refused_429_total` and `other_total`; an unverified or unconfigured answer adds only to `total_answers`.
No token, policy alias, source address, requested period, query or caller text is retained in the counter or its records.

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

`envoy-broker profiles check <file> [--against <old file>] [--secrets-json <file>] [--private-upstream '<host>=<url> ...' [--cluster-ranges <CIDR prefixes>]]`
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
`profiles check` reads no configuration, opens no database and binds nothing.
The removed `envoy-broker airlock-check` exits 2 naming `profiles check`.

For a local stack (Postgres in Docker, or one you run named by `DEV_BROKER_POSTGRES_URL`, the
memory store over a file the script writes, and the clients), run
`packages/envoy/scripts/dev-broker.sh`.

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

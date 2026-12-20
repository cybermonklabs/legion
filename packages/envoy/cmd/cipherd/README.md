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
The NATS auth service also admits a standalone webhook receiver through
`BROKER_NATS_SERVICES=intake-receiver/-/*=<service account>`.
This kind takes no machine ID, requires the all-projects scope `*`, and receives exactly `natsgrant.IntakeReceiver()`.
Its replies use `_INBOX_envoy._intake_receiver`, outside other serving grants' inbox families.
The receiver's own settings and credential choices are in `packages/envoy/cmd/intake-receiver/README.md`.

`envoy-broker` with no argument serves.
Serving, `versions` and `end-sessions` require `BROKER_DATABASE_SERVING_ROLE=cipher_serving`.
This declaration selects no database role and grants no privilege; the database checks enforce the serving rights.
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
`envoy-broker migrate` applies every pending database migration, in version order, and fills
the identity of each version row that records no name.
It reads only `BROKER_DATABASE_URL` and its existing database sign-in inputs, binds no listener,
and reads no serving settings.
Exit codes are 0 for success (including nothing pending), 1 for connection or migration failure,
and 2 for usage or configuration errors.
SIGINT and SIGTERM cancel the run.

### Database authority

`BROKER_DATABASE_URL` selects the authenticated LOGIN, not the object owner.
Deployment prepares two fixed NOLOGIN roles: `cipher_migrate` owns Cipher objects, while `cipher_serving` holds only the inventory's data rights.
An administrator retains database and schema ownership and prepares their ACL boundary.
The migration LOGIN can SET ROLE to `cipher_migrate` without inheriting it.
It also needs the inventory's `database.migration` rights directly: PostgreSQL checks CONNECT as the LOGIN before applying a startup role.
This login binding grants no additional database right beyond the canonical policy.

`migrate` first opens a LOGIN-only read-only preflight, ignoring incoming URL or `PGOPTIONS` role selectors.
It checks both fixed roles' attributes and memberships, permitted SET ROLE, every existing application object's owner (including migration history), and the administrator-prepared schema/database ACLs.
An empty prepared application schema is valid.
Missing prerequisites fail with `cipher migration bootstrap required:` and the role, right or qualified object, before DDL, grants, defaults or version writes.
The command does not create roles, transfer ownership or repair the prepared boundary.

After preflight, `store.OpenPreparedMigrations` opens dedicated execution connections with `cipher_migrate` selected at connection startup.
That fixed selector overrides conflicting incoming role options for migration only.
It survives runner pinning, session resets, lock-watch redials and version recording.
These execution connections never supply serving requests, LISTEN or background work.
The existing password/passfile and per-connection RDS token hooks remain in use.

Serving opens its data Store, checks authority, then reads and judges the recorded migration subset before opening its work pool, any listener or performing any serving write.
`end-sessions` and `revoke-dispatch-signins` run that same authority check immediately after opening their data Store and before writes.
The check uses both `session_user` and `current_user`, SET/INHERIT paths, usable inherited or transitive ADMIN recovery, and the implicit database-owner role.
It refuses reachable administrator attributes, migration/provider/builtin bypass roles, ownership, schema/database CREATE or recoverable grant options, and delegated `session_replication_role` bypass.
Inert no-option memberships and authentication-only `rds_iam` membership are not authority by themselves.
An unbound Cipher schema, PostgreSQL older than 16 or a failed inspection refuses the command.
When migration history is absent, the authority check binds only the current `public` or `broker_test` schema and still inspects every unsafe authority before the missing-migration gate refuses serving.
A present wrong-kind history object, an unsupported schema or a catalog error never takes that fallback.

`versions` keeps its existing read-only transaction and incoming `PGOPTIONS`; it neither selects the migration role nor runs the serving authority check.
`policy-head` reads the committed policy head in its own read-only transaction and, like `versions`, runs no serving authority check.
`profiles check`, `database-rights`, `approvals count` and `policy-config` open no database.
The staged prepare-to-activate order, including the no-DDL compatible release and the candidate migration before the coordinated image/LOGIN switch, is in `docs/site/src/content/docs/broker/operate.md`, "Database authority and rollout".


### Offline database-rights inventory

`envoy-broker database-rights` writes canonical `cipher-database-rights/1` JSON to stdout.
It reads only embedded policy and migration files: no broker configuration, URL, credentials, database connection or network.
It accepts no arguments; success exits 0, an output failure exits 1, and misuse exits 2.

```sh
env -i PATH="$PATH" ./envoy-broker database-rights > "$TMPDIR/cipher-rights.json"
sha256sum "$TMPDIR/cipher-rights.json"
```

The document has lexicographically ordered JSON keys, deterministic object/privilege arrays and exactly one final newline.
`migration_set_digest` is `store.MigrationsDigest`: SHA-256 over each embedded migration's path, NUL, decimal byte length, NUL and contents, in path order.
The output hash and the exact source commit belong in the preparation reader's source record, not a second grant registry.

`objects` names every current application root by identity, kind, owner and exact rights.
`transient_objects` names old numbered roots with explicit creation and removal versions.
The safety census evaluates the recorded-version set, not its maximum.
Indexes, TOAST and automatic row/array types require catalog-verified parent dependencies.
The collector also returns operators, operator classes/families, collations, conversions, text-search objects, statistics and casts.
Every actual application object must match the current candidate's policy.
Missing future roots are allowed before pending creations, but the terminal check requires the complete expected set.

`partitioned_audit` declares the other complete application form: the same audit rights on a range-partitioned parent and every real partition.
The census follows `pg_inherits`, not partition names, including history, months, the default and later-created partitions.
The parent and partitions remain `cipher_migrate`-owned, with only audit's existing serving and compatibility `SELECT`/`INSERT` rights and no PUBLIC or column grants.
Every relation must carry the exact enabled statement and row refusal triggers.
The complete form also requires exactly the four declared conversion/maintenance helpers: `partition_audit_by_month(date)`, `create_audit_month_partition(date)`, `copy_audit_privileges(regclass,regclass)` and `protect_audit_relation(regclass)`.
Their definitions are pinned, they are SECURITY INVOKER and migration-owned, and serving, compatibility and PUBLIC receive no EXECUTE.
A partial conversion, helper-only mixture, detached or unrelated partition, wrong owner, widened ACL or missing, disabled or changed refusal trigger fails the prepared opening and locked census.

`internal/cipher/store/testdata/audit_partition_by_month.sql` remains a future-conversion test fixture, not a production migration.
Runtime fixtures apply it through the prepared migration LOGIN selecting `cipher_migrate`; writers and readers retain restricted serving connections.
Separate converter tests deliberately plant foreign ownership or PUBLIC grants to prove exact copying.
Those noncanonical converter catalogs are not valid prepared broker databases.
Scoped historical grant snapshots require partition helpers only when their scope includes audit and the complete partitioned form is actually present.

`named_exclusions` lists exact trusted `btree_gist` identities.
Each requires its actual extension dependency, a trusted installed version and safe ownership.
Unknown extension members still fail.
Scoped historical grants preserve excluded objects' raw ACLs, including extension type USAGE.
They never grant serving a Cipher type right.

`database`, `schema`, `roles`, `defaults` and helper contracts state the other boundaries.
The only permitted SECURITY DEFINER routine is the exact generation helper.
The projection helper is STABLE and SECURITY INVOKER over its arguments.
The canonical schema is `public`, with only the validated `broker_test` fixture binding.
An administrator keeps schema/database ownership and removes PUBLIC rights.
Migration receives schema USAGE/CREATE and database CONNECT/CREATE, never the CREATEDB role attribute.
Serving receives schema USAGE and database CONNECT only.
Future table, sequence, type and function defaults grant nothing to serving or PUBLIC.
The creating transaction supplies each object's exact grants before it commits.

The sole grant source is `internal/cipher/store/roles_policy.json`.
The Go renderer, Python emitter, shared catalog SQL and preparation fixture consume it.
Generate a snapshot with `python3 packages/envoy/internal/cipher/store/roles_generate.py --write-migration --migration-name <UTC>_<slug>.up.sql`.
Use `--objects <comma-separated-roots>` for scoped grants and `--append-scoped` for a creating transaction.
The emitter preserves a published file's identity through explicit `replaces` declarations.
Recorded replacements are accepted, never replayed.
A new forward-repair migration supplies missing grants for an already-recorded old body.
The migration-set digest is absent from SQL to avoid a self-reference.

`compatible_images` records released deployed/rollback images and source commits.
Its empty list and unresolved compatibility status are not released-image proof.
The development-only preparation fixture is documented in `packages/envoy/scripts/README.md`.

`envoy-broker audit-generation rotate <fresh-uuid>` makes that UUID the active source generation
of the audit table, sealing the one active before it.
A database move or restore runs it on the destination after copying data and before writers or exporters resume.
It reads only database configuration, applies no migration and uses the migration LOGIN.
In one READ COMMITTED transaction with a five-second lock timeout, it locks `audit` in SHARE ROW EXCLUSIVE mode.
It then locks the registry, generation and export progress, and commits the rotation atomically.
A READ COMMITTED writer queued behind it sees the new generation.
An older REPEATABLE READ or SERIALIZABLE snapshot fails with SQLSTATE 40001 instead of appending into the sealed generation.
The command never chooses a UUID.

| Exit | Meaning |
| --- | --- |
| 0 | The UUID is active, from this rotation or an identical earlier rotation. Prints a JSON receipt with result, generation and predecessor. |
| 1 | A pre-commit database or authentication failure changed nothing. |
| 2 | Usage or configuration error. |
| 3 | The lock timeout changed nothing. Keep the destination stopped and retry the same UUID. |
| 4 | The UUID identifies the initial or a sealed generation. Nothing changed. |
| 5 | The commit outcome is unknown. Keep the destination stopped and retry the same UUID. |

Every nonzero exit writes its reason to standard error.
Keep the destination stopped after a nonzero exit.

`envoy-broker audit-export verify --bucket <bucket> --index <batch-index-key> --row-id <audit-id>`
verifies one archived record.
Use `--all-rows` instead of `--row-id` to verify every record in the batch index.
It checks index and record identity, metadata, framing, sizes, SHA-256 and complete JSON under the recorded projection version.
For fragmented rows it reads the manifest and every fragment in order.
It uses Cloud Storage Application Default Credentials and GET requests only.
It opens no database or listener.
`BROKER_AUDIT_TEST_GCS_URL` selects a stand-in only with a development store.
Output contains one metadata-only JSON receipt per verified row, then `PASS`, `FAIL` or `UNKNOWN` with a count or fixed reason.
It never prints row content, caller text or a credential.

| Exit | Meaning |
| --- | --- |
| 0 | Every selected row verified. |
| 1 | A storage, credential, read or unsupported-codec failure leaves the result UNKNOWN. |
| 2 | Usage error or a stand-in under a production store. Nothing was read. |
| 3 | A required index, fragment, manifest or row id is missing. |
| 4 | Content, digest, length, framing or JSON is corrupt. |
| 5 | A reconstructed identity differs from its index or manifest. |

With `BROKER_AUDIT_EXPORT_BUCKET` set, serving exports committed audit rows at startup and every 60 seconds.
It uses the work pool and reports export-enabled and lag metrics.
Without the setting it reports disabled, emits no lag series and makes no storage request.
Ordinary runs use one READ COMMITTED READ ONLY transaction and a NO SCROLL span cursor for up to 1,000 rows.
They end at a row boundary after 2 seconds.
A decoded row above 256 KiB uses separate READ ONLY transactions and SCROLL cursors for bounded fills.
Every fill ends before a storage request.
An invalid active-generation cursor stops only that generation and retains its full lag.
A sealed generation can drain after restoration even when its old cursor row is absent.

### Migration execution

New migration files take the UTC time of their creation as a 14-digit `YYYYMMDDHHMMSS` id;
the numbered files, whose series closed at `0066_pod_session_verified_account.up.sql` (recorded once in
`migrationid`), keep their ids, names and identities.
The runner widens `broker_schema_migrations.version` to `bigint` in the short, boot-compatible
version-table transaction, without changing applied history.
Serving runs no migration and no DDL, and takes no migration lock.
Before it binds any listener, it reads every embedded migration's recorded state in one
read-only transaction that it rolls back (`Store.CheckVersions`), and judges it
(`store.CheckServingVersions`).
It refuses to start, exiting 1 before it listens, while an embedded migration is missing, naming
the first missing id in migration order, an interior hole included, or while a recorded identity
or applied text is incompatible with this build's file.
So an empty database is refused, never initialized.
It accepts versions that no embedded file has and rows that record no name, and writes neither:
the next `migrate` fills those names.
`envoy-broker migrate` applies every pending migration, transactional and non-transactional, so
run it before rolling out a release that brings migrations.
The explicit command uses `pgmigrate.ExecNonTransactional` for concurrent indexes on an idle,
dedicated connection; across the build it does not hold the migration key `8330001`, which a
serving boot of an earlier release takes.
It builds the closed numbered set's concurrent files, `0061` and `0062`, under `MixedMigration()`,
the key an earlier release's serving boot builds them under, and takes that key only around those
two files.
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
An earlier release's serving boot takes only `MixedMigration()`, only while a closed numbered
file is pending, and rechecks the recorded state under that key before building; this release's
serving boot runs no migration.
Each runner explicitly unlocks before resetting its dedicated connection.
An ambiguous acquisition or failed unlock discards that backend instead of returning it to the pool.
The ten deployed classes keep their exact keys and scopes in `internal/cipher/store/advisory`;
the storetest template still uses blocking `Hold` on the server's `postgres` database.

`envoy-broker migrate` applies the audit expansion (`20261206180444_audit_expansion`) in one
transaction: each new audit row records its frozen facts (`facts`, the grant log's join at the moment the
row is appended; NULL on a row an older broker wrote), its transaction (`xact_id`) and its source
generation, and `at` is read only after the row's transaction holds its id.
It adds the generation registry, each generation's export progress and the append-only
`audit_facts_backfill`, and rewrites, updates and deletes no audit row.
Its three indexes, (`at`, `id`), (`source_generation`, `xact_id`, `id`) and the partial
(`source_generation`, `id`) of rows with no `xact_id`, are concurrent builds that `migrate`
applies.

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
binds no listener and applies no migration.
It validates the prepared migration LOGIN, selects `cipher_migrate` on its dedicated execution
connections, and runs on that Store's work pool.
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
The report writes the configuration's digest, unchanged or old → new, then
`profiles check: policy configuration: descriptor_version <old> → <new>` where the version changed,
and each input that changed, `profiles check: policy configuration: <input> <old> → <new>`, an input
that one version does not hold as `absent` (version 1 holds no `azure_login_secret`); at an equal
generation a changed configuration exits 1 naming those changes, and at a greater generation it
passes.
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
prefixes and key (the 1Password vault, `BROKER_ONEPASSWORD_VAULT`, among them), the memory store's
file (`BROKER_MEMORY_SECRETS_FILE`), the registered services, `BROKER_SERVICE_ACCOUNT_SECRETS`, the
service logins and enrollers, `BROKER_AZURE_LOGIN_SECRET`, the project check's URL, the sign-in,
uppercase-names and GitHub-field switches and lists, and the identity providers' service bindings
(`BROKER_VM_SERVICES`).
It holds no credential and no setting whose value is one, and no sign-in client setting; a store's
open settings, the 1Password token file and daily request count, are read at boot after the parse
(`secretstore.Backend.ParseOpen`) and are not among them.
`envoy-broker policy-config descriptor --settings-json <file>` reads that file and nothing else,
never the process environment: one JSON object naming every listed setting, each a string, `""` for
a setting the deployment leaves unset.
It prints one RFC 8785 line, `descriptor_version`, `digest` (`sha256:` and the hex SHA-256 of the
canonical `{"descriptor_version", "inputs"}`), `inputs`, the policy configuration with each default
resolved, and `defaulted`, the settings given `""` that took this binary's defaults, which no digest
covers.
The inputs are the store, its prefix and second prefix, the source prefixes, the key selection (a
key's name or ARN, or the 1Password vault's id), the registered services, the service-account
restrictions, the azure-login secret, whether project checks run, the uppercase names, the service
enrollers, the sign-in switch and the three GitHub-field settings; the memory store's file path,
which locates values, which account proves a service, which is identity, and the issuer an
azure-login token is checked against (`BROKER_AZURE_ISSUER`), which is proof, are not among them.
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
anew where the store did not hold its List, so its operation usually goes through.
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

The broker reads the members of each group a served secret names, and of each roster group
`BROKER_PERSON_ROSTER_GROUPS` names (the operate page's "What to run"), with the Directory API's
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
`result="no directory account"`, and every group admits nobody; the broker refuses to start on
`BROKER_PERSON_ROSTER_GROUPS` without it. The broker refuses to start on an account that
`BROKER_SERVICE_ACCOUNT_SECRETS` binds to a secret, since a grant of that secret would release the
token the group read uses. `BROKER_DIRECTORY_URL` is the Directory API's base URL, Google's
`https://admin.googleapis.com` when unset; a test names its stand-in there. It is an https URL, or
http to a loopback host for a run on one machine, since the reader account's token goes to it.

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

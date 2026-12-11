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
It takes six subcommands in place of serving; one of them, `envoy-broker versions`, is in the
operate page's "A migration recorded under another file".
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
`profiles check` and `database-rights` open no database.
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

`objects` names every application root by `identity`, `name`, `kind` and function argument types.
It records `owner`, `public`, `serving`, `compatibility`, `migration` and the production SQL source requiring the grant.
Migration `OWNER` denotes ownership's implicit authority, not a serving grant.
`dependent_objects` describes catalog/dependency rules for indexes, TOAST and automatic row/array types.
Unknown application objects, including an unmatched view, partition, materialized view, procedure, aggregate or standalone type, fail the catalog comparison.
`catalog_classes` also covers operators, operator classes/families, collations, conversions, text-search configurations/dictionaries, extended statistics and casts through `pg_depend`.
No such additional application object exists in this policy, so each unmatched object fails before grants.
`named_exclusions` is empty on this schema: an extension member is not ignored merely because it belongs to an extension.
Any later named exclusion must match both its qualified identity and its actual `pg_depend` extension dependency.

`database`, `schema`, `roles`, `defaults`, `parameter_acl_rules` and `security_definer_allowlist` state the remaining authority boundaries.
The canonical source schema is `public`; internal tests permit only its one binding to `broker_test`.
There is no CLI schema-substitution flag.
Administrator bootstrap retains database/schema ownership, removes PUBLIC rights, grants migration schema USAGE/CREATE and serving USAGE, and maps logins to the two fixed NOLOGIN roles.
The rights migration verifies that boundary; it never takes ownership of `public`.
Future table, sequence, type and function defaults grant nothing to serving or PUBLIC.
PUBLIC's function EXECUTE and type USAGE defaults are revoked globally as well as per schema.
Each future creating migration must grant its exact new-object rights explicitly.

The sole grant source is `internal/cipher/store/roles_policy.json`.
`roles.go` publishes it and `roles_migration.sql` renders its SQL.
Generate the new timestamp migration with `python3 packages/envoy/internal/cipher/store/roles_generate.py --write-migration` from the repository root.
The generated SQL deliberately contains no migration-set digest, avoiding a self-reference.
Once shipped, leave that migration unchanged; a later policy change requires a new timestamp migration and cumulative catalog proof.

`compatible_images` records released deployed/rollback images as `purpose`, immutable `image_digest` and `source_commit`.
It is currently empty, and `compatibility_status` explicitly identifies the unresolved released no-boot-DDL prerequisite.
Current-source grant equality is not released-image compatibility evidence.
Preparation and activation still require the exact compatible release and its real operation proof.
The development-only fixture reader is documented in `packages/envoy/scripts/README.md`.

### Migration execution

New migration files take the UTC time of their creation as a 14-digit `YYYYMMDDHHMMSS` id;
the numbered files, whose series closed at `0058_token_issuer.up.sql` (recorded once in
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

Serving also opens one Store-owned work pool, capped at four connections, alongside its request
pool and dedicated LISTEN connection.
Grant-log reads use only the work pool; saturation or connection failure never borrows request
capacity.
Both pools keep the configured connection hooks and the 30-second idle-in-transaction default,
which a database-URL `idle_in_transaction_session_timeout` overrides.
The existing metrics endpoint exposes `broker_db_pool_max_connections{pool="request|work"}`
from the actual pool configurations.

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

Cipher's proxy signs each bound host's leaf with a pod's own intermediate; "The proxy's chain" in
`concepts.md` says which names its constraints bind, and in which clients.
A copied intermediate key can sign, for up to 7 days, a certificate with no DNS alternative name that curl, Python and Node accept for a name outside the allowed ones when its common name is one label, such as `localhost`, or a wildcard over two or more labels, such as `*.evil.example` for `a.evil.example`. They refuse a plain name, such as `evil.example`, and a wildcard over one label, such as `*.example`, so for them the key reaches names of one label, and names of three or more labels through a wildcard, but no name of two labels. Bun accepts any name through the common name when the certificate also has a URI, email or registered-ID alternative name. git on GnuTLS rejects every form. Only the 7-day life limits this.

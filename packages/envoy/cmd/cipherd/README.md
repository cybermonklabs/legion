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
the frozen sources of its live and pending whole-record (`legacy`) requests once no pod of the
earlier setting serves, and removes it once no live grant and no pending request of either kind is
left under the old prefix: a request the model judge decides key by key (`per-key`) holds its
sources in its signed record, which no rewrite moves, so the second prefix stays until each such
grant has ended and each such pending request is decided or has expired (the operate page's
"Moving the store to another prefix"). The memory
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

**Durable model decisions**

The judge selects keys by `tier=judge`, a nonblank `guidance` tag and an explicit
effective `max-grant` of at most 15 minutes. Numeric `judge` tags select nothing.
Each key gets one model call, with only its own guidance, inside a 20-second
call bound and the runner's 35-second budget. A durable claim precedes the call;
restart and an uncertain write never authorize another call.

Each completed answer is saved independently. Only an `ordinary` grant or deny
can decide a key. `seed-approval` and `root-pr-approval` go to a person, regardless
of guidance or verdict. A failed required read or a model failure produces no
verdict. After the calls settle, only unresolved keys are handed over; the
deadline sweep uses the same guarded transition at the original hold's expiry.
A final parent decision rejects later results, evidence writes and handovers.

The shown per-key scope and the policy revision at commit are separate facts.
Every decision compares the shown digest under the committed policy-head fence;
an unchanged digest can commit at a newer revision after one catch-up load.
The accepted lifetime does not follow later defaults. A paid answer whose
authority transaction rolls back can be saved as evidence only, with no grant
or invented successful fence. Model evidence remains unchanged when a person
later decides that key. Final assembly rechecks every prior actor, frozen
profile/source, reach, target, lifetime bound and automatic companion.

An issue's recorded spec approval is evidence under the key's guidance, not
permission by itself. The judge reads its approved immutable artifact version,
even when a newer draft exists, and rejects a mismatched version response.

`envoy-broker` with no argument serves.
It takes seven subcommands in place of serving; one of them, `envoy-broker versions`, is in the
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
`proxy` tag names. A block's `judge` is refused, naming the `tier=judge`, `max-grant` and
`guidance` tags to set on the source instead, and a block's `guidance` is refused, naming the
source's `guidance` tag. The results profile `DISPATCH_RESULTS_TOKEN` is outside that older
reading: its block is held to kind `dpop` in every file, since the broker mints and holds that
credential and releases it to nobody.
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
Who decides a request follows its effective tier, max-grant and guidance. A proxy
block's removed `judge` member is not an alternative selector.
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
It holds each listed secret to the load's tag rules too, at every tier and in the load's words
(`secret "<name>": <reason>`): its `tier` tag (`tier-tag-malformed`, and
`service-owner-human-tier` for a service's secret above agent tier), its `max-grant`,
`default-grant` and type tags, its `requesters`, `admin` and `scopes` tags as written, and every
rule `policy.TagRules` holds them to, such as `admin-requesters`, `admin-tier`,
`max-grant-required`, `judge-max-grant-required` and `guidance-required`; each profile made from a
secret it refuses is refused `profile-source-missing`, naming the source's reason. So a store that
holds one secret the load refuses for a tag makes every run with `--secrets-json` exit 1, whatever
the file changes, until that secret is retagged or deleted. It knows no registered service and no
account binding, so it holds a `requesters` list to its shape alone and applies no bound account's
rule, and it holds a secret with no `tier` tag, which the load refuses, to no rule of `TagRules`.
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
A per-key request's person decisions are its `request.key-decided` lines whose actor is a
person's (`human:<login>`), one for each key that person approved or denied; its own
`request.granted` and `request.denied` lines (approver `broker:per-key`) count none, so its
aggregate's grant (`broker:aggregate`) is no second decision and a person's denial counts once.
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
owner, tier, requesters, max-grant or guidance changed; the first revision writes none.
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
goes to it. `BROKER_DIRECTORY_TEST_CLOCK_OFFSET_FILE` is a development-only file holding a Go
duration added to the group reader's clock so local checks exercise stale membership freshness
without moving grant or hold clocks; the broker refuses it when `KUBERNETES_SERVICE_HOST` is set
or on any non-development secret store.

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
alone (the broker refuses other tiers as `type-human-tier`), and a person approves every
release of it: the model judge decides none, as for a secret tagged `admin`.
It takes a `max-grant` of an hour or less, names its owner in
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

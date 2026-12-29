# broker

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

The `broker-wake/-/*=<account>` kind admits a broker account to publish only `notifications.envoy.brokerwake.*` and receive acknowledgements under `_INBOX_envoy._broker_wake`.
It takes no machine ID and only the scope `*`, and multiple broker accounts can each have an entry.
Without an entry, the auth service admits no broker wake user.
At either account-layout step, the user sits alone in store-less `BROKER_WAKE`, importing only its wake lane from `JETSTREAM`.
Deploy a broker that knows this kind before adding the entry, since an older broker refuses it.

With `BROKER_NATS_URLS` set, the auth service also requires `BROKER_NATS_LEGION_PROJECTS` and
`BROKER_NATS_LISTENER_MACHINE_IDS`, each a nonempty list.
Project keys are separated by spaces or commas.
Machine ids use that form for service ids, or `json=` followed by a JSON string array such as
`json=["example-machine", "example host"]` for static ids with interior spaces.
Only the `json=` prefix selects JSON; a value beginning with `[` alone keeps the space/comma form.
Malformed selected JSON is refused without printing its value.
The first list includes each `proof-frontier` entry's projects; the second includes every listener,
webhook-listener, dispatch and edge-listener entry's machine id in `BROKER_NATS_SERVICES`.
Two machine ids that spell one durable, or an id that spells `listener-ci-repairs`, are refused.
The auth service refuses a missing, empty, malformed or inconsistent list before it serves.
With the auth service off, it reads neither list.
The existing partial-configuration refusals still apply: seed files set without hub URLs do not leave the service off.
Its `NATS auth service` start record names both lists as `legion_projects` and `listener_machine_ids`.
Render both variables before deploying a release that requires them; an older release ignores them.

**Introspection and strict readers**

Deploy a broker that writes `valid_for` before deploying strict Dispatch and listener readers.

`envoy-broker` with no argument serves.
<<<<<<< HEAD
It takes eleven subcommands in place of serving; one of them, `envoy-broker versions`, is in the
operate page's "A migration recorded under another file", and `envoy-broker policy-addresses` and
`envoy-broker policy-activation` are with the policy head below.
`envoy-broker end-sessions <login>` ends every browser session that login holds on the approval
page and prints how many it ended;
it reads the same configuration, binds no listener and applies no migration.
`envoy-broker revoke-dispatch-signins` has the broker revoke every launcher credential whose
`dispatch_scopes` is not null itself, under its own actor, which ends the tokens each Dispatch
sign-in issued, and prints how many it revoked: step 3 of rolling `BROKER_DISPATCH_SIGNIN` back, in
the operate page's "What to run".
It reads no broker setting but `BROKER_DATABASE_URL`, signs in to the database as the broker does,
binds no listener and applies no migration.
`envoy-broker issuer-keys add`, `envoy-broker issuer-keys activate <id>` and
`envoy-broker issuer-keys list` stage, activate and list the keys that sign and verify the
broker's opaque tokens and codes, in the operate page's "Rotating the token-signing key": add
stages a random 32-byte key that can be activated 2 minutes later, activate makes it the signer
behind the generation fence and keeps the replaced key verifying until no credential it signed
can be presented any more, a rotated refresh token until its grace ends, with no lifetime cap,
and list prints each key's id, state and times, never its bytes.
Activate only once every serving broker runs a build that reads the ring, and roll back only to
such a build. Like `revoke-dispatch-signins`, it reads no broker setting but
`BROKER_DATABASE_URL`, binds no listener and applies no migration, and any other form exits 2
with its usage line.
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
rows, its GitHub accounts, repositories, permissions and value, its Google scopes, and a `dpop`
block's hosts, headers, `allow` and `kind`.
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
`--secrets-json` it holds the owner, name, namespace and word rules of the load the same way, in
its words: a secret with no `owner` tag (`owner-tag-missing`), a secret in another person's
namespace (`namespace-owner-mismatch`), a secret of no person's in a namespace the file does not
declare (`namespace-undeclared`), a secret named as an
access word (`name-is-access-word`), a dotted secret whose first label is not the kind its `proxy`
tag names (`name-kind-mismatch`), and a profile in a namespace its source's owner does not hold.
For that profile it reports no fault of its blocks or its proxy, since the load reaches none; a
profile the narrowed rule refuses too is reported with the narrowed rule's fault first and the
namespace fault after it, where the load names the narrowed rule alone.
It reads a secret's owner from its `owner` tag through the load's own reader, and reads an owner
that is neither a person, `shared` nor a group as a service, which it cannot list; so a change that
removes a namespace, while a secret of a non-person owner still stands in it, exits 1 with
`--against` and names that secret. It reads the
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
A profile generation above the head's, a rollback included, activates only in one explicit
transaction, which a serving process runs for the activation request the deployment mounts
(`BROKER_POLICY_ACTIVATION_FILE`); no start, refresh or reread raises the generation, and only a
database that holds no head takes its first generation from a start's complete full load.
Three first loads whose starting head moves all refuse startup with the moved-head reason.
The request names the candidate by its generation, profile-file digest and configuration digest,
every address that must hold it, and the apply that asked.
The activation commits only when the request names exactly the addresses the database records, every
process registered at them holds that very candidate, a draining one included, one of them at each
address serves, all of them hold one snapshot of it, and the candidate's full validation began under
600 seconds ago; otherwise it commits nothing, and the active generation does not move.
It commits nothing either while two processes at one address were started with different access
settings: those that say which account, service or workflow may do what, who is in a group, who
decides for a person, whose tokens the broker takes and what it may reach for a caller, and that
neither digest covers.
`BROKER_SERVICES`, `BROKER_POD_REGISTRARS`, `BROKER_API_ACCOUNTS`, `BROKER_SESSION_HANDOVERS`,
`BROKER_SESSION_ACCOUNT_PAIRS` and `BROKER_SIGNIN_DOMAIN` are among them (`accessSettings` in
`internal/cipher/config` is the list, and a test there holds every other setting to a reason).
Each process records one digest of them, and a process keeps what it was started with until it exits,
so an entry that a roll takes away is gone at an address only once every process of the roll before
has stopped.
The receipt keeps the digest of each process it counted.
A process that starts after the commit, and whose deployment still gives it that policy as its
candidate, must match the digest of its address there, or its start fails: it is of an earlier roll,
and no activation compares it any more.
A process given the policy as its own is not compared, so a deployment changes these settings freely
from the apply that follows the activation.
Two addresses are not compared, since two deployments of one policy can give different accounts
access: a roll that takes an entry away must reach each deployment that has it.
The database refuses a head of a higher generation that no receipt names, so a process of an earlier
release that starts at one fails its start and raises nothing.
It writes its receipt in the same transaction, and the same request again answers that receipt and
commits nothing more.
`policy_addresses` records each address a process has served the database at: the scheme and host
of its `BROKER_PUBLIC_URL`, lowercased, the scheme's own port left out, and nothing else.
An address stays until `envoy-broker policy-addresses --retire <address>` takes it off; a process
that stops takes no address off.
Each process records its row in `policy_replicas` (its pod, its address, and the generation,
profile-file digest, configuration digest and snapshot digest of the policy it serves and of the
candidate it holds) as the last step before it serves, once everything of its start that can fail
has succeeded: its listeners bound, the NATS auth service's keys read and its connection opened, its
proxy holding an intermediate.
The NATS auth service subscribes only after that, so the hub asks no process that may still be refused.
It beats the row every five seconds, and the row is live for fifteen seconds after its last beat.
A beat writes no row that is gone: it proves then that the row is, and the process registers again
with every check of a start before it takes another request, a proxied call or an answer to the hub
included.
It exits where it is refused, or where the database gives no answer within five seconds.
A beat that fails otherwise says nothing of the row and changes nothing.
A row that is not live refuses an activation, since its age does not prove that its process cannot
still answer, and neither age nor an operator takes it off.
It leaves in two ways only: its process stops cleanly, or the process is proved to have exited.
A clean stop takes the row off once every handler of the process has returned; a process that stops
while one still runs leaves its row and says so at ERROR.
The proof of exit is a file lock: with `BROKER_PROCESS_LOCK_DIR` set, a process locks a file of its
own there before it records its row, and holds the lock until the kernel ends it.
The next process of the same pod, which a restarted container is, takes off each silent row of its
pod whose lock it finds free, and leaves one whose lock is held, missing or replaced.
The directory must be writable, last as long as the pod and be seen by no other pod or container, as
an `emptyDir` mounted in the broker's container alone is; nothing else may write or delete there, and
a broker that cannot use it does not start.
Three rows cannot be proved, and each blocks every later activation: that of a process that ran
without the setting, that of a pod that was lost or killed as a whole, since no process of it comes
back, and that of a process whose file was deleted.
Migration 0073 does not run while a recorded process is silent, since an older release's process
holds no lock: the start that runs it fails and names the process, and the running release goes on
unchanged.
A process serves the active generation and holds the candidate beside it: a second complete policy,
under the greater generation's profiles file and configuration, that it publishes nowhere and
decides nothing by.
Where the candidate reads the same secret store as the policy served, it is prepared from what that
policy has listed, as the process starts and again at each later validation of the head, and lists
nothing.
A candidate of another store lists that store at the start, and again only while an activation
request waits for it or another process holds another listing of it.
A preparation that fails leaves the candidate the process holds and the policy it serves as they are.
A candidate that cannot be read or loaded does not stop a process whose active generation is the
head's: it serves, offers no candidate, and an activation waits for it.
When the head moves to the candidate, each process switches to it with no restart and no refusal,
and logs
`broker: this process now serves the profile generation it had prepared`.
Where the head is already a later revision of that generation, it takes the sources that changed from
the head's own record, and asks the secret store for them only where that record does not give the
head's digest, so it switches while the store is down.
So a rollout stages no process and makes none answer `503 POLICY_STALE`: a process that does not
hold the candidate keeps the activation from committing, and every process goes on deciding under
the head.
A process that cannot hold the committed head all the same, as when the load that would take it
there fails, answers each decision `503 POLICY_STALE`, which clients retry, or `500 INTERNAL` on a
route that does not declare that code, or `503 temporarily_unavailable` on an OAuth route.
Its `GET /healthz` answers `503 POLICY_STALE` too once a beat reads, at its own address, a process
of that head marked `serving`: one whose API has answered its own `GET /healthz` 200, and that has
not begun to drain; readiness then hands its address's traffic to the processes that can serve.
A Deployment rolled alone, with the other holding no candidate, activates nothing until the other
holds it too.
This holds once every serving process runs a release that records its row: a process of an earlier
release records no address, so no activation counts it; roll such a release with the profiles file
and the configuration unchanged before a change that takes a greater generation.
`envoy-broker policy-addresses` prints each recorded address, `live=<n>` beside it, and an indented
line for each process there: a live one with the policy it serves (`generation`, `profile_file`,
`configuration`, `snapshot`, `serving`), and one that has stopped beating as `silent since <time>`,
which an activation waits for until it is resolved.
With `--json` it prints one RFC 8785 line in place of those: `identity_version` 1, `read_at` and
`addresses`, each address's `serves` and `processes`, every process registered there, live or not.
A process names `process`, `pod` (its pod's name, which its log lines carry as
`resource.labels.pod_name`), `serves`, the policy it serves (`active_generation`,
`active_profile_file_digest`, `active_configuration_digest`, `active_snapshot_digest`), the
candidate it holds (`prepared_generation`, `prepared_profile_file_digest`,
`prepared_configuration_digest`, `prepared_snapshot_digest`, `prepared_at`), `serving`, `draining`,
`registered_at`, `seen_at` and `live`.
The document also holds `ended`, every process whose row has left the table (`process`, `serves`,
`pod`, `registered_at`, `ended_at` and `proved`, whether the process's clean stop or its free lock proved
that it answers nothing any more), and `covered`, the time from `from` to `to`, on the database's clock,
in which `ended` misses none.
`from` is empty where the triggers that write that record are off, or on a standby.
A proved end leaves the list after 48 hours, which moves `from` up; one that is not proved stays.
Both generations are base-10 strings and each time is an RFC 3339 UTC time; the `prepared_` digests
and `prepared_at` are `""` for a process that holds no candidate.
With `--prepared-for <request file>`, the activation request the apply renders, it also answers
whether every address the request names is prepared: a last line `request <id> prepared=<bool>`, or
the members `request_id`, `prepared` and `waiting` of the `--json` line, `waiting` saying of each
process and address that is not ready why it is not.
It exits 0 when every address is prepared, and 1, saying the same on stderr, when one is not or
when the database records other addresses than the request names.
With `--served <request file>` it answers in the same form, `served` in place of `prepared`, whether
every registered process, a draining and a silent one included, serves the generation and both
digests the request names, and each address it names has a process: 0 when all do, 1 when one does not
yet.
An inventory that holds nothing never exits 0: with no address recorded, or no process at any
recorded address, it says on stderr that the answer is UNKNOWN and which read found nothing, the
addresses or the processes at them, and exits 3.
The request file is held to exactly its members before any database read: a file that is not one
JSON object, a missing, extra or mistyped member, another `request_version`, a `generation` that is
not a base-10 string above zero, and `addresses` that is empty, holds an empty address or names one
twice each exit 2 naming the member.
With `--retire <address>` it takes that address off and exits 0; it exits 1 when the database holds
no such address, or when any process is registered at it, a silent one included. No flag takes a
process off.
It reads no broker setting but `BROKER_DATABASE_URL`, binds nothing and migrates nothing; a usage
error or a `BROKER_DATABASE_URL` it refuses exits 2 and a database error 3.
`envoy-broker policy-activation --request <request id>`, or `--request-file <request file>` for the
id that file holds, prints the receipt the activation of that request left, on one RFC 8785 line:
`identity_version` 1, `request_id`, `generation`, `profile_file_digest`, `configuration_digest`,
`snapshot_digest`, `revision`, `committed_at`, `apply` (`repository`, `commit`, `workflow_run`,
`attempt`), `addresses`, and `processes`, the `process`, `pod`, `serves` and `snapshot_digest` of
each process the activation counted; `generation` and `revision` are base-10 strings.
It exits 0 with the receipt, 1 when no activation of that request has committed, 2 on a usage error
or a request file it refuses, and 3 on a database error; it reads the one setting `policy-addresses`
reads, binds nothing and migrates nothing.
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
A process that finds the head moved runs the operation again: with no load where the operation is
neither an approval nor a release and the process already serves the head's revision, and otherwise
after it loads once; one still behind after that load, or whose generation or configuration cannot
reach the head, commits nothing and answers `503 POLICY_STALE`, or `500 INTERNAL` where its route does
not declare that code, as a revoke, a dismissal and a cancel do not.
The sweep's denial takes no load: a process behind the head, or one that cannot reach it, denies
nothing in that sweep and logs `broker sweeper: denied no pending request, since this pod is behind
the committed policy head; they are left to the pods at the head` at INFO.
An operation that an activation overtakes on a process that holds the new policy ready is not
refused for it: it starts again under that policy, with one load of its own there.
Approvals and releases also refuse with `POLICY_STALE` at once, with no load, when the process
holds the head's revision and the head's shared full validation began 600 seconds ago or more;
a process behind the head takes its one catch-up load first, whose full load validates the head
anew where the store did not hold its List, so its operation usually goes through.
A process that has switched since that validation began takes the load in place of the refusal: an
activation carries the time its candidate was loaded, which can be close to the bound, and each
switch to one two minutes old or older starts a full load at once.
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
||||||| 619237499c7
It takes nine subcommands in place of serving; one of them, `envoy-broker versions`, is in the
operate page's "A migration recorded under another file", and `envoy-broker policy-addresses` is
with the policy head below.
`envoy-broker end-sessions <login>` ends every browser session that login holds on the approval
page and prints how many it ended;
it reads the same configuration, binds no listener and applies no migration.
`envoy-broker revoke-dispatch-signins` has the broker revoke every launcher credential whose
`dispatch_scopes` is not null itself, under its own actor, which ends the tokens each Dispatch
sign-in issued, and prints how many it revoked: step 3 of rolling `BROKER_DISPATCH_SIGNIN` back, in
the operate page's "What to run".
It reads no broker setting but `BROKER_DATABASE_URL`, signs in to the database as the broker does,
binds no listener and applies no migration.
`envoy-broker issuer-keys add`, `envoy-broker issuer-keys activate <id>` and
`envoy-broker issuer-keys list` stage, activate and list the keys that sign and verify the
broker's opaque tokens and codes, in the operate page's "Rotating the token-signing key": add
stages a random 32-byte key that can be activated 2 minutes later, activate makes it the signer
behind the generation fence and keeps the replaced key verifying until no credential it signed
can be presented any more, a rotated refresh token until its grace ends, with no lifetime cap,
and list prints each key's id, state and times, never its bytes.
Activate only once every serving broker runs a build that reads the ring, and roll back only to
such a build. Like `revoke-dispatch-signins`, it reads no broker setting but
`BROKER_DATABASE_URL`, binds no listener and applies no migration, and any other form exits 2
with its usage line.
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
rows, its GitHub accounts, repositories, permissions and value, its Google scopes, and a `dpop`
block's hosts, headers, `allow` and `kind`.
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
`--secrets-json` it holds the owner, name, namespace and word rules of the load the same way, in
its words: a secret with no `owner` tag (`owner-tag-missing`), a secret in another person's
namespace (`namespace-owner-mismatch`), a secret of no person's in a namespace the file does not
declare (`namespace-undeclared`), a secret named as an
access word (`name-is-access-word`), a dotted secret whose first label is not the kind its `proxy`
tag names (`name-kind-mismatch`), and a profile in a namespace its source's owner does not hold.
For that profile it reports no fault of its blocks or its proxy, since the load reaches none; a
profile the narrowed rule refuses too is reported with the narrowed rule's fault first and the
namespace fault after it, where the load names the narrowed rule alone.
It reads a secret's owner from its `owner` tag through the load's own reader, and reads an owner
that is neither a person, `shared` nor a group as a service, which it cannot list; so a change that
removes a namespace, while a secret of a non-person owner still stands in it, exits 1 with
`--against` and names that secret. It reads the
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
A greater generation activates only once every address the database records has a process ready
to serve the very snapshot that activates it.
`policy_addresses` records each address a process has served the database at: the scheme and host
of its `BROKER_PUBLIC_URL`, lowercased, the scheme's own port left out, and nothing else.
An address stays until `envoy-broker policy-addresses --retire <address>` takes it off; a process
that stops, or whose row ages out, takes no address off.
Each process records its row in `policy_replicas` (its address, generation, profile-file digest,
configuration digest and the snapshot digest of the load it holds or serves) as the last step
before it serves, once everything of its start that can fail has succeeded: its listeners bound,
the NATS auth service started, its proxy holding an intermediate.
It beats the row every five seconds; the row is live for fifteen seconds after its last beat, and a
process that stops deletes it.
A commit of a greater generation waits while a recorded address has no live row of the candidate's
generation, both digests and snapshot.
A process whose first load would commit such a generation is staged instead: it keeps that load,
its values and groups read, as its prepared candidate, publishes nothing of it (its catch-up after
the LISTEN prepares it again), records its row, and logs `broker: waiting to activate this
process's profile generation until every serving address has a process of it` with `generation`,
`snapshot`, `addresses` and, for each address, the identities of its live processes (`running`),
again whenever those change.
It serves nobody and answers no health check on its API port; its metrics port answers, so its
liveness and startup probes pass.
It asks again every five seconds.
Once no address waits, one staged process commits its prepared snapshot and every other adopts
it, each publishing the load it holds with no read of the secret store, and serves.
The exception: when a serving process of the new generation commits another revision (a reread,
or its five-minute reload) before a staged process has adopted, that process holds a snapshot that
is no longer the head and reloads from the secret store before it serves, as any serving process
does when a peer moves the head; its address's old processes answer the retried `POLICY_STALE`
until that reload succeeds.
A staged process prepares a new candidate when its own is two minutes old (it offers and commits
none older; a commit still waiting for the head's lock at that age is rolled back), when its own is
no full load (the store answered from its last result), when the addresses offer different
snapshots of one generation (the store moved between their loads; at most once a beat, until they
meet), and when the head moves at the old generation.
The two minutes are each process's own bound on what it offers and commits: the commit's gate
checks that a peer's row is live and offers the snapshot, not how old the peer's load is, so a
counted offer is bounded by the peer's own deadline and the moment its withdrawal takes.
The head a commit validates carries the committer's own observation time.
Before it loads, it withdraws its offer under the head's lock, so no commit counts a snapshot it is
replacing, and it adopts the head with no load where that snapshot has already won; while a load
fails its offer stays withdrawn.
A withdrawal that fails leaves the offer and the candidate as they are: the process adopts the
head where its snapshot won, and tries the withdrawal again after five seconds.
Its first signal ends the wait, and it exits having served nobody, its row deleted.
Until then the old processes go on deciding under the head they reach.
Once the head moves, an old process answers each decision `503 POLICY_STALE`, which clients retry.
Its `GET /healthz` answers `503 POLICY_STALE` too once a beat reads, at its own address, a process
of the new head marked `serving`: one whose API has answered its own `GET /healthz` 200, and that
has not begun to drain.
Readiness then moves its address's traffic to that process; a database row does not say when
Kubernetes has added the new pod's endpoint, but the old pod leaves only after its own readiness
probe has failed, which takes longer than the new pod's first probe.
A Deployment rolled alone, with the other still at the lower generation, completes only once the
other rolls too.
This holds once every serving process runs a release that records its row: a process of an earlier
release records no address, so roll such a release with the profiles file and the configuration
unchanged before a change that takes a greater generation.
`envoy-broker policy-addresses` prints each recorded address, `live=<n>` beside it, and an indented
line for each of its live processes (`generation`, `profile_file`, `configuration`, `snapshot`,
`serving`).
With `--retire <address>` it takes that address and its rows off and exits 0; it exits 1 when the
database holds no such address, or when the address has a live process, unless `--force` is also
given, since that process records the address again at its next beat.
It reads `BROKER_DATABASE_URL` alone, binds nothing and migrates nothing; a usage error exits 2
and a database error 3.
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
A process that finds the head moved runs the operation again: with no load where the operation is
neither an approval nor a release and the process already serves the head's revision, and otherwise
after it loads once; one still behind after that load, or whose generation or configuration cannot
reach the head, answers `503 POLICY_STALE` and commits nothing.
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
=======
>>>>>>> 250b3174873c9b209b12a606125837a291f785f7

For a local stack (Postgres in Docker, or one you run named by `DEV_BROKER_POSTGRES_URL`, the
memory store over a file the script writes, and the clients), run
`packages/envoy/scripts/dev-broker.sh`.

## Test

```sh
cd packages/envoy
go test -tags testhooks ./internal/cipher/... ./cmd/cipherd/...
```

Postgres-backed tests use `BROKER_TEST_DATABASE_URL`.
They skip outside CI and fail in GitHub Actions when it is unset.
`packages/envoy/scripts/dev-postgres.sh` starts a local Postgres for them.
`FuzzAirlock` and `TestModelAgreesOnHostShapes` fail unless `AIRLOCK_MODEL` names a built Lean model
(`internal/cipher/proxyrules/airlock_fuzz_test.go`).

`TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer` runs a verifier built from an actual
published release against this tree's compiled broker.
It skips unless `BROKER_TEST_RELEASED_CLIENT` names the directory that
`packages/envoy/scripts/build-released-scalar-client.sh` wrote.
`TestThePreviousScalarProducerResponse` captures that release's broker's actual answers for the
strict-reader rollout check and also needs the script's `--with-broker` output.
Run compilation and compiled-process checks on CI or a build Job, not in a shared issue pod.

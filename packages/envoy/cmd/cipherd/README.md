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

The NATS auth service supports the hub intake login through `BROKER_NATS_SERVICES=intake-receiver/-/*=<service account>`.
This kind takes no machine ID, requires the all-projects scope `*`, and receives exactly `natsgrant.IntakeReceiver()`.
Its replies use `_INBOX_envoy._intake_receiver`, outside other serving grants' inbox families.

The `broker-wake/-/*=<account>` kind admits a broker account to publish only `notifications.envoy.brokerwake.*` and receive acknowledgements under `_INBOX_envoy._broker_wake`.
It takes no machine ID and only the scope `*`, and multiple broker accounts can each have an entry.
Without an entry, the auth service admits no broker wake user.
At either account-layout step, the user sits alone in store-less `BROKER_WAKE`, importing only its wake lane from `JETSTREAM`.
Deploy a broker that knows this kind before adding the entry, since an older broker refuses it.

The `session-watch/-/*=<account>` kind admits theorem-session's watch with exactly `natsgrant.SessionWatch()`.
The grant is: create and read one named durable, `theorem-session-watch-wake`, that filters `notifications.legion.wake`,
plus a lookup of the private-projects list (STREAM.INFO and STREAM.MSG.GET on KV_envoy_private_projects), and nothing else.
The lookup is there because a session whose token lists a private project is not suspended until the watch can read that project's private wakes.
It receives answers and deliveries under `_INBOX_envoy._session_watch`, which it sets as its connection's inbox prefix.
It takes no machine ID and only the scope `*`, and its account must be a Kubernetes ServiceAccount.
A deployment lists one entry: two readers of the one durable would each take a share of the wakes.
The durable is a protected consumer, so no other grant that the auth service issues,
and no static user a hub builds from `natsgrant`, can take it over.

The watch reads the private projects bucket with two raw requests, and makes no consumer of it:

1. `$JS.API.STREAM.INFO.KV_envoy_private_projects` with `{"subjects_filter":"$KV.envoy_private_projects.>"}` lists the keys that the stream holds, page by page with `offset`.
2. `$JS.API.STREAM.MSG.GET.KV_envoy_private_projects` with `{"last_by_subj":"$KV.envoy_private_projects.<key>"}` reads one key's last record from the stream's leader.
   A record whose `KV-Operation` header is `DEL` or `PURGE` is a key that is gone.
   An answer with error code 10037 (no message found) or 10051 (the store failed) for a key that request 1 listed does not say that the key is gone: a leader that cannot read the block that holds the record answers so too.
   After such an answer, list that key again with request 1.
   The key is gone only if the stream no longer lists it.
   If the stream still lists it, or a request fails, the list is unknown.
   `bus.KeyValue.GetListedFromLeader` (`internal/bus/kv_listed_read.go`) reads a key by this rule, and `TestAListedKeyTheLeaderCannotReadIsNoDeletedKey` shows a leader that lists a key and cannot read it.

The bucket holds one key for each private project, and the key `synced`.
The list is complete only while the key `synced` holds a time in RFC 3339 form with nanoseconds, in UTC, as Dispatch writes it (`time.RFC3339Nano`). Where `synced` is missing or holds anything else, the list is unknown, and the watch fails closed: it suspends no session whose token lists a project.
`bus.PrivateProjectsMarkerCounts` (`internal/bus/private_projects_writer.go`) is the code that enforces this rule: the listener and the role service count the marker only through it, and Dispatch's writer writes the marker again where it does not count.
nats.go's key-value `Get`, `Keys`, `ListKeys` and `Watch` send a direct get or create a consumer, so they fail under this grant.

The watch goes live in this order.
It needs no account-layout step: where the hub has accounts, the watch stands in `CLIENTS` by itself, and on a hub with no step it stands in the account that `BROKER_NATS_ACCOUNT` names.

1. Deploy an auth service that knows this kind on every deployment that answers the hub's sign-ins, since an older one refuses the entry.
   legion-envoy 89.0.0 knows the kind but refuses the watch on a hub with no account-layout step, so such a hub needs a later release.
2. Protect the durable.
   Every login that an auth service of legion-envoy 89.0.0 or later signs carries the denies that protect the durable, whatever the hub's login level.
   On a hub that is to run at the session watch's level, raise the hub's login level to it (`infra/docs/nats-hub.md`, "To raise the level").
   The denies need no entry, so with the level raised first no listener can take the durable from the watch's first day.
   On every other hub, the denies protect the durable on these terms:
   - every auth service that answers the hub is legion-envoy 89.0.0 or later;
   - none of them goes back to an older release while the watch runs;
   - a client that signed in before every auth service had such a release keeps its old rights until it signs in again.
3. Check once whether ENVOY_NOTIFICATIONS holds a consumer named `theorem-session-watch-wake`.
   If it holds one that the watch did not make, such as one that another client made before every auth service that answers the hub had legion-envoy 89.0.0 or later, delete it as below.
4. Add the `session-watch` entry.
5. Start the watch.

The way back is the other order.
The durable loses its protection only where an auth service without the kind, a release before legion-envoy 89.0.0, answers the hub.
So stop the watch and remove the `session-watch` entry before you take an auth service back to such a release, which also refuses the whole of `BROKER_NATS_SERVICES` and does not start,
and before you lower the hub's login level below the session watch's level, which lets such an auth service sign in to the hub (`infra/docs/nats-hub.md`, "To lower the level").

No grant that the auth service issues can delete the durable, the held operator's included,
and nats-server keeps some of its settings, such as its start and its storage, after the first create.
To replace a durable that was created wrong, stop the watch,
delete the durable as a hand-written `permissions` user of the hub whose allow holds `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.theorem-session-watch-wake`
(a hand-written user gets no protected deny), and start the watch, which creates it again.

The `backup/-/*=<account>` kind admits the job that copies the stores with exactly `natsgrant.Backup()`.
Of each store that the job copies, the grant reads the stream's info, its list of consumers and each stored message by its number, and nothing else.
Of the role service's stores the job copies `envoy_role_succession` and the four streams of role mail.
`envoy_role_leases` and `envoy_role_outcomes` come back empty after a loss, because a lease from a copy could name a holder that no longer is one.
It makes no consumer, and none of its calls writes, changes or deletes anything.
NATS does not check the reply address of a request, so on today's servers, which have no accounts, the job could still aim an answer at a subject of a store, or at the live subject of a session.
On the servers of the native layout each of its logins sits in the reader's account beside the stores, `READER_<account>`, and no answer leaves that account for a store or a session.
Whoever runs as its account can read every stored message of those stores, those of private projects among them.
It receives answers under `_INBOX_envoy._backup`, which it sets as its connection's inbox prefix.
It takes no machine ID and only the scope `*`, and its account must be a Kubernetes ServiceAccount.
On today's servers the job signs in as `service`, and on servers with `accountLayout: native` as `backup-<account word>`, once for each account with stores.
Start the first job on such servers only after each of them has restarted with the accounts file of a release that has this kind: on a server with an older file its reads of stored messages get no answer.
At the layout step `first-hold` it reaches each of these stores that the layout declares.
At `containment` it reaches neither `envoy_fanout` nor `envoy_session_records`; of `ENVOY_MAILBOXES` it reads the messages but neither the info nor the list of consumers, and of `envoy_transfers` it does not get that list.
Of the role service's five stores it reads only the info there.

An older broker refuses the whole of `BROKER_NATS_SERVICES` for this entry and does not start.
So every auth service runs a release that knows the kind first, then the entry is added, and then the job starts.
The way back is the other order: stop the job, remove the entry, and only then take an auth service back to an older release.

The `dispatch-listener/<machine id>/*=<account>` kind admits the listener beside Dispatch with the rights that this listener uses (`natsgrant.DispatchListener`), and `dispatch/<machine id>/*` admits Dispatch itself.
Both name one machine ID, Dispatch's.
An older broker refuses this entry too: `packages/envoy/infra/docs/gcp-dispatch-inputs.md`, "NATS workload identity", gives the order of the change.

The `session-move/-/*=<account>` kind admits the tool that moves a session from one message path to the other, which may also call `/v1/nats/sessions`.
It takes no machine ID and only the scope `*`, and its grant (`natsgrant.SessionMove`) writes the records of moves, reads what a move is decided on and asks the read service to end the list of a session, with replies under `_INBOX_envoy._session_move`.
What runs under this account can write the record of any session, end the list of any session and read every message of the notification stream, so let only an administrator start it, and run nothing else under it.
The auth service sees only the account, so the deployment keeps that rule.
A broker that gives the kind no rights admits no login of the tool, and one that does not know it refuses to start, so deploy this release before adding the entry.

The `role-move/-/*=<account>` kind admits the tool that moves a role group between the listener and the role service.
It takes no machine ID and only the scope `*`, and the tool signs in twice with the token of its one account.
As the user `role-move` it reads and writes what a move carries: the groups' records, who holds a role on either side, role mail, and the kept role messages of the notification stream with the marks of their lanes (`natsgrant.RoleMove`).
It also reads the known sessions, the sessions' readers with their records, and the list of private projects.
Into the record of a send it writes the end of a role's mail that no server can read any more.
It makes no consumer, and of the store that says who took over from whom it gets the state alone, since the secret of the wakes lies there.
As the user `role-move-census` it lists the hub's connections from the system account, those of every account (`natsgrant.RoleMoveCensus`).
Servers with the tag `envoy-layout-native` admit `role-move`, into the account `ROLE_MOVE` of its own, and refuse `role-move-census`, since no listener connects there.
What runs under this account can name any session as the holder of any role and read every message of the notification stream, so let only an administrator start it, and run nothing else under it.
The role service's own account could hold this entry too, and its pods could then sign in as the tool, so give the tool an account of its own.
A hub with an account layout step takes its changed file by a restart of its servers, one after the other, and not by a reload; a hub without a step needs no change.
Until a hub has that file, each call of the tool that the login `role-storage` does not make too is answered at once with "no responders".
A broker that does not know the kind refuses to start, so deploy this release to the hubs and to the auth service, in either order, before adding the entry.

With `BROKER_NATS_URLS` set, the auth service also requires `BROKER_NATS_LEGION_PROJECTS` and
`BROKER_NATS_LISTENER_MACHINE_IDS`, each a nonempty list.
Project keys are separated by spaces or commas.
Machine ids use that form for service ids, or `json=` followed by a JSON string array such as
`json=["example-machine", "example host"]` for static ids with interior spaces.
Only the `json=` prefix selects JSON; a value beginning with `[` alone keeps the space/comma form.
Malformed selected JSON is refused without printing its value.
The first list includes each `proof-frontier` entry's projects; the second includes every listener,
webhook-listener, dispatch, dispatch-listener and edge-listener entry's machine id in `BROKER_NATS_SERVICES`.
Two machine ids that spell one durable, or an id that spells `listener-ci-repairs`, are refused.
The auth service refuses a missing, empty, malformed or inconsistent list before it serves.
With the auth service off, it reads neither list.
A `wake-advisories` entry also requires `BROKER_NATS_WAKE_READERS`, the wake readers its grant enrolls,
parted by spaces: each a wake reader of a project of `BROKER_NATS_LEGION_PROJECTS` or the session
watch's `theorem-session-watch-wake`, none listed twice (`config.ParseNATSWakeReaders`).
The existing partial-configuration refusals still apply: seed files set without hub URLs do not leave the service off.
Its `NATS auth service` start record names both lists as `legion_projects` and `listener_machine_ids`.
Render both variables before deploying a release that requires them; an older release ignores them.

With `BROKER_NATIVE_NATS_URLS` set beside `BROKER_NATS_URLS`, the same process also answers a second set of hub servers, those with `accountLayout: native`.
It has a connection and a login level of its own for them, and the series of these servers carry the label `hub="native"`.
`BROKER_NATIVE_NATS_SERVER_NAMES` names each of those servers, as `BROKER_NATS_SERVER_NAMES` names today's.
With these names the broker cuts the connections of an ended right on both sets, and the end counts as done once every server of both has answered.
Without them it asks today's servers alone, and each end stays open until no login from before it can be left.
Nothing of the second set holds up the start, `GET /healthz` or a rollout.
Those servers let in sessions on the mail path `native` alone. `BROKER_NATS_PATHS_LET_IN` says which paths today's servers let in: `legacy,native`, the default, or `legacy`.
`packages/envoy/infra/docs/nats-hub.md`, "Two sets of servers", gives the order of a rollout and the way back.

**Introspection and strict readers**

Deploy a broker that writes `valid_for` before deploying strict Dispatch and listener readers.

`envoy-broker` with no argument serves.

For a local stack (Postgres in Docker, or one you run named by `DEV_BROKER_POSTGRES_URL`, the
memory store over a file the script writes, and the clients), run
`packages/envoy/scripts/dev-broker.sh`.

## Test

```sh
cd packages/envoy
go test $(scripts/nats-server-stamp.sh) -tags testhooks ./internal/cipher/... ./cmd/cipherd/...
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

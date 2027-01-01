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

The `dispatch-listener/<machine id>/*=<account>` kind admits the listener beside Dispatch with the rights that this listener uses (`natsgrant.DispatchListener`), and `dispatch/<machine id>/*` admits Dispatch itself.
Both name one machine ID, Dispatch's.
An older broker refuses this entry too: `packages/envoy/infra/docs/gcp-dispatch-inputs.md`, "NATS workload identity", gives the order of the change.

The `session-move/-/*=<account>` kind admits the tool that moves a session from one message path to the other, which may also call `/v1/nats/sessions`.
It takes no machine ID and only the scope `*`, and its grant (`natsgrant.SessionMove`) writes the records of moves and reads what a move is decided on, with replies under `_INBOX_envoy._session_move`.
What runs under this account can write the record of any session and read every message of the notification stream, so let only an administrator start it, and run nothing else under it.
The auth service sees only the account, so the deployment keeps that rule.
A broker that gives the kind no rights admits no login of the tool, and one that does not know it refuses to start, so deploy this release before adding the entry.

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
The existing partial-configuration refusals still apply: seed files set without hub URLs do not leave the service off.
Its `NATS auth service` start record names both lists as `legion_projects` and `listener_machine_ids`.
Render both variables before deploying a release that requires them; an older release ignores them.

With `BROKER_NATIVE_NATS_URLS` set beside `BROKER_NATS_URLS`, the same process also answers a second set of hub servers, those with `accountLayout: native`.
It has a connection, a login level and a writer hold (`BROKER_NATIVE_NATS_HOLD_READ`) of its own for them, and the series of these servers carry the label `hub="native"`.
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

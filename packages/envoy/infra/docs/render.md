# `envoy-infra render`

[Envoy infrastructure](../README.md)

`envoy-infra render` prints what the AWS components register, for a program that needs it outside
Pulumi, such as a check that runs a real NATS server on the start script or one that tests the
filters' patterns against log lines. Each subcommand builds its output with the function the
component builds it with, and a flag sets the component's input its `--help` names. A value the
component refuses is refused, naming the flag, as `refused: --<flag>: <reason>` with exit 2; a usage
error prints the usage and exits 2. A rendering stdout refuses, as a full disk does, is reported as
`<command>: could not print the rendering: <reason>` with exit 1. It reads only its flags and the
file `--authorization-file` names, and calls no API.

An nkey seed of any type is never echoed. A flag value that holds one (`bus.HoldsSeed`: whole or
inside it, in either case, split over `.`, `-`, `_` or whitespace, percent-encoded or not) is
refused before anything reads it, naming the flags and never the value (`refused: --<flag>: an nkey
seed, which is never an argument`). So is a seed anywhere in the `--authorization-file`, naming
its field (`users[0].name`, `users[0].publish.allow[0]`), or the object whose key holds it. A flag
the command does not take, and a value a numeric or boolean flag cannot parse, are reported
without quoting what was given, as `envoy-infra seed` reports them.

### nats-start-script

```text
envoy-infra render nats-start-script --authorization-file <json> [--config-header <line>]... [--server-arg <arg>]... --config-path <path>
```

Prints the script `aws:NatsService`'s `nats` container runs under `/bin/sh -c`, exactly as the
component registers it, with no newline after it. The file holds the component's `authorization`
input as JSON, keyed as the schema spells it (`users`, each with `name`, `nkey`, `publish` and
`subscribe` with `allow` and `deny`, `hasSeed` and `clickHouse`; `noAuthUser`), and `core.Authorization`'s
`callout` (with `issuer`, `xkey` and `serviceUser`) and `privateProjects` (see
[NATS authorization](nats-authorization.md)); a key it does not have, a key in another letter case,
or anything after the one JSON value, is refused. Give `--config-header` once per line, none for
the component's `configHeader: []`, and `--server-arg` once per argument, in order. For a file with
one user:

```json
{"users": [{"name": "example-listener", "nkey": "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", "publish": {"allow": [">"]}, "subscribe": {"allow": [">"]}, "hasSeed": true}]}
```

```text
$ envoy-infra render nats-start-script --authorization-file authorization.json --config-header 'Rendered by envoy-infra.' --server-arg --jetstream --server-arg --store_dir --server-arg /data --config-path /tmp/nats-server.conf
set -eu; printf '%s' '# Rendered by envoy-infra.
authorization {
  users: [
    # example-listener
    {"nkey": "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", "permissions": {"publish": {"allow": [">"]}, "subscribe": {"allow": [">"]}}}
  ]
}
# one server holds the only copy of each store: a write is on disk before the server acknowledges it
jetstream {
  sync_interval: always
  max_file_store: 2199023255552
}
' > /tmp/nats-server.conf; exec nats-server --config /tmp/nats-server.conf --jetstream --store_dir /data
```

The configuration it writes sets JetStream's `sync_interval` to `always`: the component runs one server, which holds the only copy of each store, so a write it acknowledged must be on its disk and survive a power loss.
It also sets the file store limit, `core.HubFileStoreLimit` (2 TiB), which nats-server takes as given, above the reservation of every store the topology declares, so that no store is refused for the limit nats-server would otherwise derive from the free disk; the disk must still hold what the stores write.

### nats-config

```text
envoy-infra render nats-config --authorization-file <json> [--config-header <line>]...
```

Prints the configuration that `nats-start-script` writes, from the same file and header lines, byte for byte, with no script around it.
The one-machine setup's hub runs `nats-server --config` on it.

### webhook-listener-env

```text
envoy-infra render webhook-listener-env --machine-id <id> --nats-url <url>... [--webhook <name>]... [--reviewer-app-id <id>] [--verdict-app-id <id>] [--mention-trigger <t>] --listen-host <h> --nats-replicas <n> [--sender-messages-per-minute <n>] [--sender-message-burst <n>] [--nats-audience <aud>]
```

Prints `aws:WebhookListener`'s container environment, one `KEY=value` line per variable in the
container's order. The secrets ECS injects are not printed. It refuses what the component refuses of
these inputs, and a value holding a line break, which no line could carry:

```text
$ envoy-infra render webhook-listener-env --machine-id example-fargate --nats-url nats://example-bus.example-namespace.internal.example:4222 --webhook github --webhook slack --reviewer-app-id 1234567 --mention-trigger @legion --listen-host 0.0.0.0 --nats-replicas 1
PORT=9020
ENVOY_LISTEN_HOST=0.0.0.0
ENVOY_MACHINE_ID=example-fargate
NATS_URLS=nats://example-bus.example-namespace.internal.example:4222
ENVOY_ALLOW_REMOTE_NATS=1
ENVOY_NATS_REPLICAS=1
ENVOY_WEBHOOKS=github,slack
ENVOY_GITHUB_MENTION_TRIGGER=@legion
ENVOY_REVIEWER_APP_ID=1234567
```

With no `--webhook`, it prints no `ENVOY_WEBHOOKS` line and no GitHub lines, as the component writes
none for `webhooks: []`, and refuses `--reviewer-app-id` and `--mention-trigger`.

Without `--reviewer-app-id`, it prints
`refused: --reviewer-app-id: reviewerAppId is required with webhook "github"` and exits 2.

`--verdict-app-id` sets `verdictAppId` and prints `ENVOY_VERDICT_APP_ID` after the other GitHub
lines; left out, it prints none.

`--sender-messages-per-minute` and `--sender-message-burst` set `senderMessagesPerMinute` and
`senderMessageBurst`. Each prints its variable, `ENVOY_SENDER_MESSAGES_PER_MINUTE` or
`ENVOY_SENDER_MESSAGE_BURST`, only when the flag is given, before `ENVOY_NATS_REPLICAS`, as the
component writes it. Without either flag the output is the one above. A value the component
refuses is refused naming its flag, so `--sender-message-burst 8` with no
`--sender-messages-per-minute` prints
`refused: --sender-message-burst: senderMessageBurst is given without senderMessagesPerMinute, and the listener refuses a burst with no rate when it boots`
and exits 2.

`--nats-audience` sets `natsAudience` and prints `NATS_SERVICE_TOKEN_FILE=/run/envoy-nats-token/token` after `ENVOY_NATS_REPLICAS`, as the component writes it.
An audience that is empty or holds a space or a control character is refused, naming the flag.

### metric-filters

```text
envoy-infra render metric-filters --component nats-service|webhook-listener|dispatch --metric-namespace <ns> --logical-name-prefix <p> [--broker] [--nats-token] --json
```

Prints a component's log metric filters as a JSON array, in the order the component registers
them, each with its `logicalName`, `pattern`, `metricName` and `metricNamespace`.
`--logical-name-prefix` is what their logical names start with: an `aws:NatsService`'s
`metricFilterLogicalNamePrefix`, or the name of an `aws:WebhookListener` or `aws:Dispatch`.
For `dispatch`, pass `--broker` if the component's `broker` input is set; this includes its
broker-caller token-written filter. Pass `--nats-token` for a `webhook-listener` or a `dispatch`
whose `natsAudience` is set; this adds its token writer's filter,
`<prefix>-nats-token-written-filter`, last. `--json` is required. The first filter for a listener named
`example-listener`:

```json
{
  "logicalName": "example-listener-publish-failure-filter",
  "pattern": "{ $.level = \"ERROR\" && $.msg = \"listener exception publish failed\" }",
  "metricName": "PublishFailures",
  "metricNamespace": "example/EnvoyListener"
}
```

### dispatch-containers, secrets-broker-containers, role-service-provision-containers, role-service-containers

```text
envoy-infra render dispatch-containers --name <n> --image <ref> --public-url <url> --nats-url <url> --envoy-url <url> --files-bucket <b> --region <r> --log-group <g> --credentials-secret-arn <arn> --signing-key-secret-arn <arn> --agent-token-secret-arn <arn> --envoy-api-token-secret-arn <arn> [--nats-audience <aud>] [--event-store-url <url> --event-store-schema-user <user> --event-store-schema-password-secret-arn <arn> [--event-store-read-user <user> --event-store-read-password-secret-arn <arn>]] [flags]
envoy-infra render secrets-broker-containers --name <n> --image <ref> --public-url <url> --secrets-prefix <p> --kms-key-arn <arn> --database-url <url> --region <r> --log-group <g> [--nats-url <url>... --nats-seed-secret-arn <arn> --nats-issuer-seed-secret-arn <arn> --nats-xkey-seed-secret-arn <arn> --sts-issuer <url> --nats-audience <aud> [--nats-service <kind>/<machine id or ->=<role ARN>]...] [flags]
envoy-infra render role-service-provision-containers --image <ref> --nats-url <url>... --nats-audience <aud> --authority-address <address> --buckets-seed-secret-arn <arn> --hub-auth-config <actual final config text> --region <r> --log-group <g>
envoy-infra render role-service-containers --image <ref> --nats-url <url>... --nats-audience <aud> --authority-address <address> --region <r> --log-group <g> [--project-access-mode public|named-only] [flags]
```

Each prints the `containerDefinitions` JSON of one task, exactly as its component registers it, then a newline: `aws:Dispatch`'s service task, `aws:SecretsBroker`'s service task, or `aws:RoleService`'s provisioning or runtime task.
A flag sets the component input its `--help` names; the values the component takes from its own resources, such as the secrets it makes, its log group and the region, are flags too, and ECS secrets are printed as the ARNs given.
A flag group the component takes whole, such as `dispatch-containers`' sign-in, GitHub App, event store, broker and tailnet flags, or `secrets-broker-containers`' NATS flags, is a usage error when given in part.

With `--nats-audience`, `dispatch-containers` prints Dispatch's container with `NATS_SERVICE_TOKEN_FILE=/run/envoy-nats-token/token`, the `nats-token` volume mounted read-only and a start that waits for the writer, and the `nats-token-writer` container that runs `/usr/local/bin/envoy-identity sts --audience <aud> --token-file /run/envoy-nats-token/token` ([The token writer](aws-roles.md#the-token-writer)).

`dispatch-containers` also takes `--oidc-issuer`, `--oidc-audience`, repeatable `--oidc-sts-issuer` and repeatable `--project-visibility-reader`.
These configure service-token verification, independently of browser sign-in.
A reader entry is `<subject>=<issuer alias>`, or `<role ARN>=<issuer alias>` when that alias is explicitly configured as STS.
Nonempty visibility readers require the audience `envoy-dispatch`; they grant only the restricted public-visibility GET, not membership or privacy-acknowledgement access.

`dispatch-containers`' `--event-store-read-user` and `--event-store-read-password-secret-arn` set `eventStore.readUser` and `eventStore.readPasswordSecretArn`.
Give both or neither, and only with `--event-store-url`, `--event-store-schema-user` and `--event-store-schema-password-secret-arn`; an incomplete pair or a pair without the event store is a usage error.
The read user is `DISPATCH_CLICKHOUSE_READ_USER` in the environment; the read password ARN is `DISPATCH_CLICKHOUSE_READ_PASSWORD` in ECS `secrets` as `valueFrom`, never in the environment.
Without the read pair, the event store still supplies the schema login, but no read login.

`secrets-broker-containers` with the NATS flags prints the auth service's `BROKER_NATS_*`, `BROKER_AWS_STS_ISSUER` and `BROKER_NATS_SERVICES` settings.
It refuses services sharing a task role except the role service's `role-service-rpc` and `role-service-storage` pair, whose separate CONNECT users retain separate grants.
`role-service-provision-containers` prints the provisioning job, which runs the steps in [The provisioning job and the role service](aws-roles.md#the-provisioning-job-and-the-role-service) against `--authority-address`, with the buckets user's seed from `--buckets-seed-secret-arn` as its one secret, `PROVISION_BUCKETS_NKEY_SEED`, and its writer, which is not essential.
It writes `--hub-auth-config` to a private task-local file and supplies the common topology command's `aws`/`own-release` source inputs.
The configuration must be the same final render that the hub actually runs; the component supplies its `authConfig` output.

`role-service-containers` defaults to public-project authority.
Supply `--project-access-url https://<Dispatch host>`, `--project-access-audience envoy-dispatch` and exactly one network form.
The HTTPS front-door form uses `--project-access-security-group-id`.
The tailnet form uses all of `--project-access-tailnet-image`, `--project-access-tailnet-client-secret-arn`, `--project-access-tailnet-hostname` and one or more `--project-access-tailnet-tag` flags.
Public mode renders separate essential NATS and Dispatch token writers, separate volumes, read-only runtime token mounts and both writer-health dependencies.
The public role-service environment contains `ENVOY_ROLE_PROJECT_ACCESS_URL` and `ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE`, and omits `ENVOY_ROLE_PROJECT_ACCESS_MODE`.
Only the tailnet form adds its client-only SOCKS transport; it publishes no application port.
`--project-access-mode named-only` explicitly renders `ENVOY_ROLE_PROJECT_ACCESS_MODE=named-only` in the role-service container, omits all Dispatch authority resources and rejects supplied authority flags.
It emits none of `ENVOY_ROLE_PROJECT_ACCESS_URL`, `ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE`, `ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL` or `ENVOY_ROLE_PROJECT_ACCESS_SOCKET`.
The runtime retains its independent NATS writer, uses `--authority-address` with its own database user and adds no unlisted-public reach.
The role service refuses to start with neither explicit named-only nor the URL and token-file pair, or with both selections.
It creates no authority tables or hub stores and enables no first-use lease moves.

A program can run what these print under Docker: give each writer `AWS_ENDPOINT_URL_STS` naming a fake issuer that answers `GetWebIdentityToken`, credentials for it, and `AWS_REGION`, and give each container the secrets as plain variables.

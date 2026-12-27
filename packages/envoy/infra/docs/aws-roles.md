# The auth callout and the role service on AWS

[Envoy infrastructure](../README.md) · [AWS NATS service and webhook listener](aws-nats-and-webhooks.md) · [aws:SecretsBroker](aws-secrets-broker.md) · [aws:Dispatch](aws-dispatch.md) · [`envoy-infra render`](render.md)

On AWS each Envoy service connects to the hub through the auth service's NATS callout, with an identity token that its own task role gets from STS.
No service connects with a static user's seed; the provisioning job alone connects as the hub's static buckets user.
This page says what the account needs and how the roles, the hub, the auth service, the provisioning job and the role service fit together.

A program sets them up in this order:

1. Turn on the account's outbound identity federation, once.

2. Make a task role for the listener, one for Dispatch and one for the role service, and a seed for the hub's buckets user in Secrets Manager ([NATS seeds](nats-seeds.md)).

3. `aws:NatsService` with the auth service's `callout`, the buckets user's public key in `bucketsNkey`, and the default `natsImage`.

4. `aws:SecretsBroker` with the NATS inputs, naming each service's role in `natsServices`.

5. `aws:RoleService`, with its `taskRoleArn`, the hub's `serviceArn` and `efsId`, the auth service's `serviceName` and `natsServiceNames`, and the buckets user's seed secret.

6. `aws:WebhookListener` and `aws:Dispatch`, each with its `taskRoleArn`, `natsAudience` and `natsProvisioned`, and the listener with the auth service's `natsServiceNames`.

### The account's outbound identity federation

The writers call STS `GetWebIdentityToken`, which an account serves only once its outbound identity federation is on: run `aws iam enable-outbound-web-identity-federation` once in the account.
Until then each call fails with `OutboundWebIdentityFederationDisabled` (HTTP 403): the writer logs the refusal and writes no token, so the service beside it does not start.
The account's tokens name one issuer in their `iss` claim, a URL of the form `https://<id>.tokens.sts.global.api.aws`.
Give it to `aws:SecretsBroker` as `stsIssuer`; the auth service reads that issuer's keys and takes tokens from it alone.

### The token writer

Each service's task runs a container named `nats-token-writer` beside the service: the Envoy image's `/usr/local/bin/envoy-identity sts`.
It asks STS, as the task role, for one RS256 token for `natsAudience` that lives 3600 seconds, and writes it by rename to `/run/envoy-nats-token/token`, mode 0644, on the task's `nats-token` volume.
It writes a new token each time a sixth of the last token's life has passed, every 10 minutes for an hour's token, so a token is renewed 50 minutes before it expires.
A failed call or write is tried again 30 seconds later and leaves the old token in place.
Where STS answers `SessionDurationEscalation`, the writer asks again for the seconds the task role's session has left.

STS serves `GetWebIdentityToken` at its regional endpoints only; the global endpoint does not serve it.
The writer calls the endpoint of `AWS_REGION`, which each component sets to the task's region, and refuses to start with no region or with `aws-global`.
`AWS_ENDPOINT_URL_STS` replaces the endpoint, so a test can run the writer against a fake issuer in place of STS.

The service's container mounts the volume read-only, finds the file in `NATS_SERVICE_TOKEN_FILE`, and starts only once the writer is healthy, which it is once the file holds a token.
The writer runs as root (user `0`), since the task's volume belongs to root.
It is essential, so ECS replaces the whole task when it stops.
Each write logs `envoy-identity sts: token written`.
For the listener and Dispatch, `<N>-nats-token-written-filter` counts that line into `NatsTokenWritten`, and `<N>-nats-token-stale` pages when two 15-minute periods count none.

### One principal for each service

The listener, Dispatch and the role service each run as a task role of their own.
Make the three roles in your program first, then pass each ARN to its component's `taskRoleArn` and to `aws:SecretsBroker`'s `natsServices`.
`aws:SecretsBroker` refuses two entries that name one role.
Each ARN is `arn:aws:iam::<account>:role/<path/name>`, with letters, digits and `+ . @ _ -` alone in its path and name.
Each role trusts `ecs-tasks.amazonaws.com` on the condition `aws:SourceAccount` is your account; a task role that `aws:WebhookListener` or `aws:Dispatch` makes for itself with `natsAudience` set gets that trust.

Each component attaches the writer's grant to its task role: `sts:GetWebIdentityToken` for `natsAudience` alone (`ForAllValues:StringEquals` on `sts:IdentityTokenAudience`, with `Null` false), RS256, and at most 3600 seconds.
Every service asks for the one audience the auth service verifies: the audience names the auth service, and the task role named in the token names the service.

A principal is a whole task, not a container: ECS gives the task role to every container in a task.
In `aws:Dispatch`'s task the `broker-caller` and `tailscale-sidecar` containers can ask STS for Dispatch's token too, so keep in a task only the containers you trust as that service.

### The hub

`aws:NatsService`'s `authorization` names the auth service in its `callout` ([NATS authorization](nats-authorization.md)): `issuer`, the account public key whose seed `natsIssuerSeedSecretArn` holds; `xkey`, the curve public key whose seed `natsXkeySeedSecretArn` holds; and `serviceUser`, the user whose seed `natsSeedSecretArn` holds.
It refuses `noAuthUser` beside the callout, since a client presenting no credential would become that user without the auth service seeing it.
`aws:WebhookListener` refuses `seedSecretArn` beside `natsAudience`, so the listener has no static user either.

The hub's one static client user is `buckets`, which `bucketsNkey` adds with exactly the rights `envoy-infra buckets create` needs (`buckets.Grant()`: JetStream's account info and the notification stream's info, the info, create and restore requests of each bucket's stream, and replies on `_INBOX_envoy_buckets`).
It stands beside the callout, which does not judge it, since `auth_users` lists every keyed user.
`bucketsNkey` is refused without `authorization`, and when it is not a user public key; a user of `authorization.users` named `buckets` is refused as a repeated name.
A hub with `privateProjects` refuses the buckets user, as it refuses every static client user.

Behind a callout, the hub's configuration sets JetStream's `sync_interval` to `always` ([`nats-start-script`](render.md#nats-start-script)).
`aws:NatsService` keeps JetStream's store on EFS, which stores a write durably at each sync, so a write the server acknowledged survives a lost task, and each write waits for its sync.
`natsImage` defaults to `mirror.gcr.io/library/nats:2.15.4-alpine@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523`, the nats-server that each release is tested against; the one-machine setup pins the same digest.

### The auth service

`aws:SecretsBroker` runs the NATS auth service when it is given `natsUrls`, `natsSeedSecretArn`, `natsIssuerSeedSecretArn`, `natsXkeySeedSecretArn`, `stsIssuer` and `natsAudience`, all six or none.
`natsServices` lists the services it admits, each `{kind, machineId, roleArn}`: `listener`, `webhook-listener` and `dispatch` with the machine id each serves, and `role-service` with none.
A listener whose `webhooks` are `["github", "slack"]` signs in as `webhook-listener`, and one whose `webhooks` are `[]` as `listener`: the grant of a `listener` denies GitHub's and CI's lanes, so the hub would refuse each webhook's message.
The component's output `natsServiceNames` lists each entry as `<kind>/<machineId>`, and two components take it as their input of that name.
`aws:WebhookListener` requires it beside `natsAudience`: a preview fails, naming `natsServiceNames`, when the list has no entry of the listener's machine id with the kind that its `webhooks` take.
`aws:RoleService` reads from it the machine id that Dispatch sends role messages as.
Its container gets `BROKER_NATS_URLS`, `BROKER_NATS_SEED_FILE`, `BROKER_NATS_ISSUER_SEED_FILE`, `BROKER_NATS_XKEY_SEED_FILE` (its start writes each seed ECS injects to that file, which only its user reads), `BROKER_AWS_STS_ISSUER`, `BROKER_NATS_AWS_AUDIENCE` and `BROKER_NATS_SERVICES`.
Give `aws:SecretsBroker` a `peers` entry for the hub's group on port 4222, and `aws:NatsService` the broker's task group as a client.

### The provisioning job

`aws:RoleService` runs the provisioning job as a run-once task, `<N>-provision`, which makes the buckets that the hub's clients open and do not make:

```text
envoy-infra buckets create --nats <natsUrls> --replicas 1 --bucket envoy_interests --bucket envoy_roles --bucket envoy_sessions --bucket envoy_known_sessions --bucket envoy_ci_state --bucket envoy_private_projects
```

It connects as the hub's buckets user, with the seed that ECS injects from `bucketsSeedSecretArn` as `NATS_NKEY_SEED`.
Only the task's execution role reads that secret (`<N>-provision-execution-buckets-seed-read`), and the task has no task role.
A bucket that is there with its own configuration is left as it is, so the job over a provisioned hub changes nothing and exits 0.
The listener makes the notification stream itself, at its start.

The job starts once the hub and the auth service are steady, since `hubServiceArn` and `brokerServiceName` resolve only then.
With `bucketsNkey`, `aws:NatsService` waits for its steady state unless `waitForSteadyState` is `false`; leave it on, or the job can run before the hub serves.
The job runs again when its task definition or `hubFileSystemId` changes, so a release that adds a bucket makes it, and so does a new file system.
Pass `natsProvisioned` to `aws:WebhookListener`'s and `aws:Dispatch`'s `natsProvisioned`, so that each starts after the job.

### The role service

`aws:RoleService` runs one task of `/usr/local/bin/envoy-role-service` as the ECS service `<N>-service`, beside its own token writer.
A session asks it over NATS to send a message to a role; it checks that the caller is who the subject says, hands the send to a listener, and answers what the listener answered ([Role service](../../cmd/role-service/README.md)).
It keeps nothing, so a lost task loses no message: a send that gets no answer is sent again under the same id.
It needs the hub, the auth service and a listener, and no database, bucket or stream.

Dispatch sends to the roles of every project, so the component sets one row of `ENVOY_ROLE_TRUSTED_SCOPES` for each `dispatch` entry of `natsServiceNames`: the entry's machine id, with the scope `all`.
A session's own token states its projects, and needs no row.

The container serves `/healthz`, `/readyz` and `/metrics` on port 9040, and its health check reads `/readyz`, which answers 200 while the service is connected and takes sends.
So a deployment keeps the old task until the new one serves, `pulumi up` fails where the auth service refuses the new one, and ECS replaces a task that stays disconnected.

| Input | Default | What it is |
| --- | --- | --- |
| `image` | required | The Envoy image, by digest: the tasks run its `envoy-role-service`, `envoy-identity` and `envoy-infra`. |
| `natsUrls`, `natsAudience` | required | The hub, and the audience the role service's writer asks STS for. |
| `natsServiceNames` | required | `aws:SecretsBroker`'s `natsServiceNames`. |
| `taskRoleArn` | required | The role service's task role, which `natsServices` names as `role-service`. |
| `hubServiceArn`, `hubFileSystemId` | required | `aws:NatsService`'s `serviceArn` and `efsId`. |
| `brokerServiceName` | required | `aws:SecretsBroker`'s `serviceName`. |
| `bucketsSeedSecretArn` | required | The secret holding the seed of the hub's buckets user, whose public key `aws:NatsService`'s `bucketsNkey` names. |
| `clusterArn`, `subnetIds`, `securityGroupId` | required | Where both tasks run. The group must reach the hub on 4222 (make it a `clients` entry of `aws:NatsService`) and STS on 443. |
| `region` | the provider's | The tasks' region. |
| `permissionsBoundaryArn`, `iamPath`, `namePrefix`, `baseTags`, `logRetentionDays` | none, `/`, none, `{}`, `30` | As for `aws:NatsService`; the component makes the two tasks' execution roles alone. |

Its outputs are `serviceArn`, `taskDefinitionArn` and `logGroupName` for the role service, `provisionTaskDefinitionArn` and `provisionLogGroupName` for the job, and `natsProvisioned`, which resolves once the job has succeeded.
It refuses, naming the input, a missing required input, an image not by digest, and an audience that is empty or holds a space or a control character.

### Moving a hub of static users behind the callout

`aws:NatsService` keeps the hub's file system through a changed `authorization`, so the messages that wait on the hub wait through the move.

1. In one update, add the `callout`, the auth service's user and `bucketsNkey` to the hub, the NATS inputs to `aws:SecretsBroker`, `aws:RoleService`, `natsAudience`, `taskRoleArn` and `natsProvisioned` to the listener and Dispatch, and `natsServiceNames` to the listener, and take `seedSecretArn` from the listener.
   The components start in that order.
   Keep the static users in `authorization.users`: the callout does not judge a keyed user, so a listener that still holds its seed stays connected until its new task runs.
   `noAuthUser` goes in this update, so a client with no credential is refused until its new task connects with a token.

2. In a later update, remove the static users, once the hub's `/connz?auth=true` shows no connection of theirs.

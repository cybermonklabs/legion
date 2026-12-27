# The auth callout and the role service on AWS

[Envoy infrastructure](../README.md) · [AWS NATS service and webhook listener](aws-nats-and-webhooks.md) · [aws:SecretsBroker](aws-secrets-broker.md) · [aws:Dispatch](aws-dispatch.md) · [`envoy-infra render`](render.md)

On AWS each Envoy service connects to the hub through the auth service's NATS callout, with an identity token that its own task role gets from STS.
No service connects with a static user's seed; the provisioning job's bucket step alone connects as the hub's static buckets user.
This page says what the account needs, how the roles, the hub, the auth service, the provisioning job and the role service fit together, and what to run after a restore.
`aws:RoleService` runs both the shared provisioning job and the production role service task.

A program sets them up in this order:

1. Turn on the account's outbound identity federation, once.
2. Make a task role for the listener, one for Dispatch, one for the provisioning job and one for the role service, and a seed for the hub's buckets user in Secrets Manager ([NATS seeds](nats-seeds.md)).
3. `aws:NatsService` with the auth service's `callout`, the buckets user's public key in `bucketsNkey`, and the default `natsImage`.
4. `aws:SecretsBroker` with the NATS inputs, naming each service's role in `natsServices` (including `role-service-rpc` and `role-service-storage` for the role service's task role).
5. `aws:RoleService`, with its `taskRoleArn` and `provisionTaskRoleArn`, the authority's outputs and the `releaseImage` and `serviceRevision` of `aws:SecretsBroker`, the hub's `efsId`, `serviceRevision` and `authConfig`, the buckets user's seed secret, and Dispatch's address ([Public projects](#public-projects)).
6. `aws:WebhookListener` and `aws:Dispatch`, each with its `taskRoleArn`, `natsAudience` and `natsProvisioned`; Dispatch also takes the account's STS issuer and the role service's role.

### The account's outbound identity federation

The writers call STS `GetWebIdentityToken`, which an account serves only once its outbound identity federation is on: run `aws iam enable-outbound-web-identity-federation` once in the account.
Until then each call fails with `OutboundWebIdentityFederationDisabled` (HTTP 403): the writer logs the refusal, writes no token, and the service's `<N>-nats-token-stale` alarm pages.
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
A service's writer is essential, so ECS replaces the whole task when it stops; the provisioning job's writer is not, so that task ends when the job does.
Each write logs `envoy-identity sts: token written`.
`<N>-nats-token-written-filter` counts that line into `NatsTokenWritten`, and `<N>-nats-token-stale` pages when two 15-minute periods count none.

### One principal for each service

The listener, Dispatch, the provisioning job and the role service each run as a task role of their own.
Make the four roles in your program first, then pass each ARN to its component (`taskRoleArn`, plus `provisionTaskRoleArn` for `aws:RoleService`) and to `aws:SecretsBroker`'s `natsServices`.
`aws:SecretsBroker` refuses two entries that name one role, except for the exact `role-service-rpc` and `role-service-storage` pair, whose two NATS connections authenticate under separate CONNECT users (`role-rpc` and `role-storage`) with disjoint grants.
Each ARN is `arn:aws:iam::<account>:role/<path/name>`, with letters, digits and `+ . @ _ -` alone in its path and name.
Each role trusts `ecs-tasks.amazonaws.com` on the condition `aws:SourceAccount` is your account; a task role that `aws:WebhookListener` or `aws:Dispatch` makes for itself with `natsAudience` set gets that trust.

Each component attaches the writer's grant to its task role: `sts:GetWebIdentityToken` for `natsAudience` alone (`ForAllValues:StringEquals` on `sts:IdentityTokenAudience`, with `Null` false), RS256, and at most 3600 seconds.
Every service asks for the one audience the auth service verifies: the audience names the auth service, and the task role named in the token names the service.
`aws:RoleService` grants `provisionTaskRoleArn` `rds-db:connect` as `role_generation_provision` alone, and grants `taskRoleArn` `rds-db:connect` as `role_generation_service` alone.

A principal is a whole task, not a container: ECS gives the task role to every container in a task.
In `aws:Dispatch`'s task the `broker-caller` and `tailscale-sidecar` containers can ask STS for Dispatch's token too, so keep in a task only the containers you trust as that service.

### The hub

`aws:NatsService`'s `authorization` names the auth service in its `callout` ([NATS authorization](nats-authorization.md)): `issuer`, the account public key whose seed `natsIssuerSeedSecretArn` holds; `xkey`, the curve public key whose seed `natsXkeySeedSecretArn` holds; and `serviceUser`, the user whose seed `natsSeedSecretArn` holds.
It refuses `noAuthUser` beside the callout, since a client presenting no credential would become that user without the auth service seeing it.
`aws:WebhookListener` refuses `seedSecretArn` beside `natsAudience`, so the listener has no static user either.

The hub's one static client user is `buckets`, which `bucketsNkey` adds with exactly the rights `envoy-infra buckets create` needs (`buckets.Grant()`: JetStream's account info and the notification stream's info, the info, create and restore requests of each copied bucket's stream, and replies on `_INBOX_envoy_buckets`).
It stands beside the callout, which does not judge it, since `auth_users` lists every keyed user.
The topology service's grant through the callout makes no bucket.
`bucketsNkey` is refused without `authorization`, and when it is not a user public key; a user of `authorization.users` named `buckets` is refused as a repeated name.
A hub with `privateProjects` refuses the buckets user, as it refuses every static client user.

The hub's configuration sets JetStream's `sync_interval` to `always` ([`nats-start-script`](render.md#nats-start-script)).
`aws:NatsService` keeps JetStream's store on EFS, which stores a write durably at each sync, so a write the server acknowledged survives a lost task, and each write waits for its sync.

`natsImage` defaults to `mirror.gcr.io/library/nats:2.15.4-alpine@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523`, the nats-server that each release's role service is tested against; the one-machine setup pins the same digest.
Another `natsImage` makes the role service refuse the hub.

### The auth service

`aws:SecretsBroker` runs the NATS auth service when it is given `natsUrls`, `natsSeedSecretArn`, `natsIssuerSeedSecretArn`, `natsXkeySeedSecretArn`, `stsIssuer` and `natsAudience`, all six or none.
`natsServices` lists the services it admits, each `{kind, machineId, roleArn}`: `listener` and `dispatch` with the machine id each serves, and `topology`, `role-service-rpc` and `role-service-storage` with no machine id.
Its container gets `BROKER_NATS_URLS`, `BROKER_NATS_SEED_FILE`, `BROKER_NATS_ISSUER_SEED_FILE`, `BROKER_NATS_XKEY_SEED_FILE` (its start writes each seed ECS injects to that file, which only its user reads), `BROKER_AWS_STS_ISSUER`, `BROKER_NATS_AWS_AUDIENCE` and `BROKER_NATS_SERVICES`.
Give `aws:SecretsBroker` a `peers` entry for the hub's group on port 4222, and `aws:NatsService` the broker's task group as a client.

### The generation authority

With the NATS inputs, `aws:SecretsBroker` also makes the generation authority's database on its own Aurora cluster.
Its run-once task `<N>-authority-bootstrap` signs in as the cluster's master and makes the database `role_generation` where it is missing, owned by the IAM database user `role_generation_provision`.
It takes `CONNECT` and `TEMPORARY` on that database from `PUBLIC`, grants `CONNECT` to `role_generation_writer` alone, and makes the IAM database user `role_generation_service`, which holds `role_generation_writer` and nothing more.
It runs again when its SQL, its task definition or the cluster's endpoint changes.
The provisioning job makes the authority's tables as `role_generation_provision` ([The stores](roles-generation.md#the-stores)).
The component's outputs `authorityEndpoint`, `authorityResourceId` and `authoritySecurityGroupId` name the cluster's endpoint, its resource id and its store's security group, each empty without the NATS inputs.

### The provisioning job and the role service

`envoy-infra:aws:RoleService` runs two separate Fargate tasks with separate execution roles, task roles and token writer volumes:

- `<N>-provision`, a run-once task running as `provisionTaskRoleArn`, with `PROVISION_BUCKETS_NKEY_SEED` read only by `<N>-provision-execution-role`.

- `<N>-service`, a Fargate service running `/usr/local/bin/envoy-role-service` as `taskRoleArn` beside its essential `nats-token-writer`, exposing internal health and readiness on port 9040 (`/healthz` and `/readyz`) with `ENVOY_ROLE_GENERATION_OBJECT` naming `role_generation_service` and `ENVOY_ROLE_FIRST_USE_MOVES=false`.

The runtime service starts only after `<N>-provision` succeeds and the port 5432 peer rules to `authoritySecurityGroupId` are in place.
`natsProvisioned` resolves from `<N>-provision` alone, so `aws:WebhookListener` and `aws:Dispatch` wait on provisioning without creating a dependency cycle with `<N>-service`.
`envoy-infra render role-service-containers` prints the exact `containerDefinitions` JSON that `aws:RoleService` registers for `<N>-task`.

The job starts after the auth service and the hub are steady: `brokerServiceRevision` and `hubServiceRevision` resolve only then, and a changed revision runs the job again.
`aws:NatsService` waits for its steady state unless `waitForSteadyState` is `false`, and then its `serviceRevision` is empty, which `aws:RoleService` refuses.
The job and the auth service run one release: a `brokerReleaseImage` other than `image` is refused before the job runs, since the auth service must already deny the subject families that this release's stores capture.
Pass the components' outputs, not literals: a literal revision proves no steady service.

The job runs under `/bin/sh -ec`:

```text
seed=$PROVISION_BUCKETS_NKEY_SEED; unset PROVISION_BUCKETS_NKEY_SEED
NATS_NKEY_SEED="$seed" envoy-infra buckets create --nats <natsUrls> --replicas 1 --bucket envoy_interests --bucket envoy_roles --bucket envoy_sessions --bucket envoy_known_sessions --bucket envoy_ci_state
unset seed
envoy-infra topology apply --servers <natsUrls> --token-file /run/envoy-nats-token/token
envoy-infra roles generation advance --object '<address>' --recovery-id bootstrap --create-at 1
```

The bucket step connects as the buckets user, with the seed in its own environment alone: no token file is named there, and no later step holds the seed.
`topology apply` connects through the callout as the `topology` service with the writer's token, and makes each declared store with one copy, since it reads from the hub that a server in no cluster holds one.
`<address>` is `postgres://role_generation_provision@<authorityEndpoint>:5432/role_generation?sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem`, signed in with an RDS IAM token.
The job writes `hubAuthConfig` to a file of its own, and `topology apply` reads from it the static users that the running hub admits (`ENVOY_TOPOLOGY_SETUP=aws`, `ENVOY_TOPOLOGY_DENIED_FAMILIES=own-release`, `ENVOY_TOPOLOGY_AUTH_CONF_FILE`).
Before a new protected capture is created or added to an existing store, `topology apply` waits for connections admitted under older auth-service rules to end.
AWS supplies no historical no-old-broker exemption, including for a first installation or an empty filesystem.
The job's waiter permits 40 minutes, and its Pulumi step ends at 40 minutes.
Over a provisioned store each step changes nothing and exits 0.
The task runs again when its task definition, `hubFileSystemId`, `authorityEndpoint` or either service's revision changes, so a release that declares a new store makes it.

| Input | Default | What it is |
| --- | --- | --- |
| `image` | required | The Envoy image, by digest: the tasks run its `envoy-infra`, `envoy-role-service` and `envoy-identity`. |
| `natsUrls`, `natsAudience` | required | The hub, and the audience the writer asks STS for. |
| `taskRoleArn` | required | The runtime role service's task role, distinct from `provisionTaskRoleArn`, which `natsServices` names for both `role-service-rpc` and `role-service-storage`. |
| `provisionTaskRoleArn` | required | The provisioning job's task role, which `natsServices` names as `topology`. |
| `authorityEndpoint`, `authorityResourceId`, `authoritySecurityGroupId` | required | `aws:SecretsBroker`'s outputs of the same names. |
| `hubFileSystemId` | required | `aws:NatsService`'s `efsId`: a new store runs the job again. |
| `bucketsSeedSecretArn` | required | The secret holding the seed of the hub's buckets user, whose public key `aws:NatsService`'s `bucketsNkey` names. |
| `brokerReleaseImage`, `brokerServiceRevision` | required | `aws:SecretsBroker`'s `releaseImage` and `serviceRevision`. |
| `hubServiceRevision`, `hubAuthConfig` | required | `aws:NatsService`'s `serviceRevision` and `authConfig`. |
| `projectAccessMode`, `projectAccessUrl`, `projectAccessAudience`, `projectAccessSecurityGroupId`, `projectAccessTailnet` | `public` | How the role service asks Dispatch whether a project is public ([Public projects](#public-projects)). |
| `cpu`, `memory` | by form | The role service task's size: `256` and `512` for `named-only`, `512` and `1024` for public over HTTPS, `1024` and `2048` for public over a tailnet. No measurement backs these defaults. |
| `clusterArn`, `subnetIds`, `securityGroupId` | required | Where the task runs. The group must reach the hub on 4222 (make it a `clients` entry of `aws:NatsService`) and STS on 443. |
| `region` | the provider's | The task's region. |
| `permissionsBoundaryArn`, `iamPath`, `namePrefix`, `baseTags`, `logRetentionDays` | none, `/`, none, `{}`, `30` | As for `aws:NatsService`; the component makes only the two tasks' execution roles (`<N>-provision-execution-role` and `<N>-execution-role`). |

The component opens port 5432 from `securityGroupId` to `authoritySecurityGroupId` (`<N>-provision-authority-ingress-task` and `<N>-provision-task-egress-authority`) before the job runs.
Its outputs are `provisionTaskDefinitionArn`, `provisionLogGroupName`, `natsProvisioned` (which resolves once `<N>-provision` has succeeded), `taskDefinitionArn`, `serviceArn` and `logGroupName`.
Pass `natsProvisioned` to `aws:WebhookListener`'s and `aws:Dispatch`'s `natsProvisioned`, so that each service starts after the provisioning job.
It refuses, naming the input, a missing required input, an image not by digest, and an audience that is empty or holds a space or a control character.

### Public projects

A session whose scope names its projects needs no Dispatch.
A session of public scope reaches a project only after Dispatch answers that the project is public, so the role service asks Dispatch, with a token of its own, at each such read and send.

`projectAccessMode` is `public` unless you set `named-only`; an empty or unknown value is refused.
In `public` mode give:

- `projectAccessUrl`: Dispatch's HTTPS origin, on port 443.

- `projectAccessAudience`: `envoy-dispatch`, and never the value of `natsAudience`.

- One network form.
  `projectAccessSecurityGroupId` names the group of Dispatch's load balancer, and the component opens port 443 from the role service's group to it.
  `projectAccessTailnet` runs a Tailscale client beside the role service instead, with its own OAuth client secret, tags and hostname; your tailnet policy must let those tags reach Dispatch on port 443.

The task then runs a second essential token writer, `dispatch-token-writer`, on a volume of its own, and its role may ask STS for the audience `envoy-dispatch` alone beside `natsAudience`.
The role service's container receives `ENVOY_ROLE_PROJECT_ACCESS_URL` and `ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE`, without `ENVOY_ROLE_PROJECT_ACCESS_MODE`.
The tailnet form also supplies `ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL`; neither public form supplies `ENVOY_ROLE_PROJECT_ACCESS_SOCKET`.

In `named-only` mode the component makes none of these, refuses each `projectAccess…` input, and a public session's send to a project it does not name is answered `unavailable`.
The role service's container explicitly receives `ENVOY_ROLE_PROJECT_ACCESS_MODE=named-only`, and no `ENVOY_ROLE_PROJECT_ACCESS_URL`, `ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE`, `ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL` or `ENVOY_ROLE_PROJECT_ACCESS_SOCKET`.
Missing authority settings alone never select named-only at runtime: the role service refuses to start with neither the explicit mode nor the URL and token-file pair, or with both selections.

Dispatch must take that token and let that role ask:

- `oidcIssuer`: `aws=<the account's STS issuer>`.

- `oidcAudience`: `envoy-dispatch`.
  Dispatch verifies one service audience, so an installation whose service clients use another cannot turn this on without moving them.

- `oidcStsIssuers`: `aws`, which makes Dispatch read the role from the token's `principal_id`.

- `projectVisibilityReaders`: `<the role service's role ARN>=aws`.

That list opens `GET /api/v2/projects/{key}/public-visibility` and no other route, and the answer is the same for a project that is private and for one that does not exist.

### Restores

Neither setup restores `envoy_role_leases` alone.
It comes back only with the whole NATS store (`aws:NatsService`'s file system), and neither setup writes the closing key.
Where only `envoy_role_leases` is lost, recreate it empty rather than restoring that bucket by itself.
An ordinary start where `envoy_role_leases` still holds its `stamp` needs no such order.

Before any step that restores, removes or recreates `envoy_role_leases` (an empty recreation included):

1. Stop `aws:WebhookListener`, every other program that runs the old path, and `aws:RoleService`'s service (`<N>-service`) persistently so ECS, Docker or a host restart does not start them again: update their ECS services to `--desired-count 0` and wait for zero running tasks (`aws ecs wait services-stable`).
   Do not run `pulumi up` on `aws:WebhookListener` or `aws:RoleService` until step 4: their ECS services pin `desiredCount: 1` without `ignoreChanges`, so a deploy would start them again.
2. Restore the whole NATS store (`aws:NatsService`'s EFS file system) or the authority's Aurora cluster and raise the holder generation with `roles generation advance` (below), or — when only `envoy_role_leases` is lost — run the `<N>-provision` task once to recreate `envoy_role_leases` empty through `topology apply`.
3. Scale `aws:RoleService`'s service (`<N>-service`) back to `1` and wait until it is steady and answering ready (`/readyz` 200), so its fresh start finds `stamp` missing and recovers rather than answering from a stale process.
4. Only then scale `aws:WebhookListener` (and any other old-path listener) back to its normal desired count; starting a listener earlier lets the old path write a claim of generation 0 into the new bucket, whose effects destinations refuse.

After any restore of the authority's database (an Aurora snapshot or point-in-time restore of `aws:SecretsBroker`'s cluster) or of the NATS store (`aws:NatsService`'s file system), raise the holder generation before the role service serves again, as on one machine.
Run `envoy-infra roles generation advance` with a recovery id of its own for that restore, in a run of the provisioning task:

```sh
aws ecs run-task --cluster <clusterArn> --launch-type FARGATE \
  --task-definition <provisionTaskDefinitionArn> \
  --network-configuration 'awsvpcConfiguration={subnets=[<subnet>],securityGroups=[<securityGroupId>],assignPublicIp=DISABLED}' \
  --overrides '{"containerOverrides":[{"name":"provision","command":["envoy-infra roles generation advance --object '"'"'<address>'"'"' --recovery-id restore-<date>"]}]}'
```

The run prints the generation the authority then holds; a run again with the same recovery id changes nothing.

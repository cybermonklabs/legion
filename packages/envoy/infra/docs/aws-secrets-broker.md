# aws:SecretsBroker

[Envoy infrastructure](../README.md) · [AWS deployment defaults](aws-nats-and-webhooks.md#safe-defaults)

`envoy-infra:aws:SecretsBroker` runs the secrets broker (`envoy-broker`, `packages/envoy/cmd/cipherd`)
on ECS Fargate: one task behind its own internal load balancer or on a tailnet, its own Aurora
PostgreSQL Serverless v2 store that only the broker's task reaches, the customer-managed key every
agent secret is encrypted under, a second key and a bucket for the nightly dump, the one-shot
bootstrap that makes the store's two login roles (signing in by IAM token alone), and alarms on its
refusals, its 5xx answers, its targets, the store's capacity, a missing dump and, on a tailnet, a
service with no task. Named `<N>`, each child is `<N>-<part>`; physical names are
`<namePrefix><N>[-<part>]`. It needs an `aws` and a `command` provider. Given only `image` and
`tailnet` it makes its own VPC, ECS cluster, store, keys, roles and alarm topic (encrypted under a
key of its own), with sign-in off and no Kubernetes callers.

The default bootstrap gives the dump's login, `agent_secrets_backup`, `SELECT` on what the broker
keeps in `public` of `agent_secrets`, now and through default privileges later, and takes
`pg_read_all_data` away from it: that role reads every database on the server, and the login's
`rds-db:connect` names the server and the user rather than a database, so on a server that also
holds another application's database (`existingDatabase`) the dump's login would read that one
too. The nightly dump is of the whole database, so a table in a schema other than `public` of
`agent_secrets`, which the broker never makes, stops it with `permission denied for schema`: keep
such a table out of the broker's database, or give `bootstrapSql` that grants it. It also takes
`CONNECT` and `TEMPORARY` on `agent_secrets` from `PUBLIC`, so that no login of another database
on the server, the generation authority's among them, connects to the broker's.

### The bootstrap and the master's login

The bootstrap puts the broker's and the dump's logins in `rds_iam`, and on PostgreSQL 16 and later
the master that created them stays a member of each with `ADMIN OPTION` alone, which it cannot
revoke. The bootstrap refuses to commit when the master could act as a member of `rds_iam`, but it
allows that `ADMIN OPTION` membership, as AWS's own setup of an IAM database user does. Once, after
the first bootstrap of a store, confirm that the master keeps its password login: replace the
bootstrap's run-once Command (`pulumi up --replace` on `<N>-db-bootstrap`), which signs in as the
master with the password in its secret, and read that it succeeds. A refusal of that sign-in means
RDS sends the master's login to IAM authentication because of those memberships, which no test of
this package can show.

### Inputs

| Input | Default | What it is |
| --- | --- | --- |
| `image` | required | The broker image, by digest. |
| `certificateArn` + `hostname` [+ `rulePriority`] | one way in required | A certificate for `hostname`; the component makes an internal load balancer admitting 443 from `vpcCidr` (the VPC's when unset), an HTTPS listener answering 404 to any other host, and a host-header rule of `rulePriority` (1). `accessLogs`, `albSecurityGroupDescription` and `privateDns` (a Cloud Map service named the hostname's first label, aliasing the load balancer) belong to this way in. |
| `tailnet` | one way in required | `{image, clientSecretArn, tags, hostname, dnsName}`: a Tailscale sidecar serves the broker at `dnsName`. Its node joins once and keeps its state on `<N>-tsnet-efs`, an encrypted file system with a mount target in each subnet. The service runs one task at a time (100/0). The sidecar can use either the component's own network or a named network. |
| `namePrefix`, `iamPath`, `baseTags`, `adopt` | `""`, `/<N>/`, `{}`, `false` | As `aws:Dispatch`. |
| `secretsPrefix` | `<namePrefix><N>/` | The Secrets Manager name prefix of the agent secrets the broker serves (`BROKER_SECRETS_PREFIX`). |
| `environment` | `<namePrefix><N>` | Named in the key's description; the backup metric's `Environment` dimension. |
| `metricNamespace`, `backupMetricNamespace` | `SecretsBroker/<N>`, `SecretsBroker/<N>-backup` | Where the refusal and dump-size metrics go. |
| `deletionProtection`, `disposable` | `true`, `false` | Protection of the store, both keys and their aliases, the alarm topic's key, and the backup bucket (`<namePrefix><N>-pg-backups`, with `-<account id>-<region>` when `namePrefix` is unset); `disposable` skips the store's final snapshot, lets a destroy empty the bucket, and gives the agent secrets' key and the alarm topic's key a 7-day window instead of keeping them on removal. |
| `permissionsBoundaryArn`, `scheduleRoleBoundary`, `retainRolesOnDelete` | none, `true`, `false` | The boundary of every role but the schedule's, which takes a boundary the component makes; `retainRolesOnDelete` keeps the broker's roles on removal, so nobody re-creates one under its name and is trusted as the broker. |
| `administrators` | the identity applying the stack | `aws:PrincipalArn` patterns holding `kms:*` on the agent secrets, backup and, when made, alarm-topic keys, and the only ones who may change the backup bucket and master secret. |
| `metadataReaders`, `kmsMetadataReadsSid` | none, `MetadataReads` | Patterns that may describe the keys it makes and nothing else, and that statement's id. |
| `keyUserRoleArns`, `keyUserAccessTag` | none, `AgentSecretsAccess = manage` | Roles outside the component that, while their session carries the tag, may create and update agent secrets under the key through Secrets Manager. |
| `secretPolicies` | none | Resource policies you keep on secrets you pass by ARN; the broker's task definition waits for them. |
| `vpcId` + `subnetIds`, `peers` | own VPC; none | Give both network inputs or neither. `peers` and `existingDatabase` need a named network. See [subnet list inputs](aws-nats-and-webhooks.md#inputs-that-take-an-output). |
| `clusterArn`, `alarmTopicArn` | own cluster; own topic | |
| `existingDatabase` | own Aurora | `{endpoint, masterSecretArn, masterUsername, securityGroupId, clusterResourceId}`: a server holding the `agent_secrets` database; the bootstrap runs in it. Unset, the component makes `<N>-aurora` (Postgres 17, 0.5 to `databaseMaxCapacity` (2) ACUs, storage encrypted under the agent secrets' key, IAM sign-in, RDS-managed master secret under that key, 7-day backups, final snapshot, deletion-protected). |
| `databaseStorageAwsManagedKey` | `false` | Keep the store's storage under the AWS-managed `aws/rds` key instead: the path for adopting a store already encrypted under it, since a change of a cluster's key replaces it. |
| `bootstrapSql` | the component's | The whole SQL the bootstrap runs as the master, one transaction; its SHA-256 is a trigger, so a change reruns it. |
| `taskSecurityGroupDescription`, `databaseSecurityGroupDescription`, `backupScheduleBoundaryDescription` | the component's words | The descriptions of the task's and the store's security groups and of the backup schedule's boundary policy; a change replaces each. |
| `apiAccounts`, `services`, `serviceLogins`, `eksOidcIssuerUrl`, `podTokenAudience` | none, `agent-secrets` | `BROKER_API_ACCOUNTS` (caller → subject), `BROKER_SERVICES` (service → subject), `BROKER_SERVICE_LOGINS` (subject → service), and the issuer of their tokens. |
| `machineLoginUrl` | none | `BROKER_MACHINE_LOGIN_URL`. |
| `signInClientId`, `signInClientSecretArn`, `signInDomain`, `signInIssuer` | sign-in off; Google | The OAuth client people approve requests through, all three or none. |
| `natsUrls`, `natsSeedSecretArn`, `natsIssuerSeedSecretArn`, `natsXkeySeedSecretArn`, `stsIssuer`, `natsAudience` | none: no NATS auth service | All six or none. The NATS auth service: the hub, the secrets holding the seeds of its user, its account (the callout's `issuer`) and its curve key (the callout's `xkey`), the issuer of the account's outbound identity federation (`BROKER_AWS_STS_ISSUER`), and the audience each service's STS token carries (`BROKER_NATS_AWS_AUDIENCE`). The start writes each seed ECS injects to a file only the broker's user reads. They also make the generation authority's database; see [The auth callout and the role service on AWS](aws-roles.md). |
| `natsServices` | none | `{kind, machineId, roleArn}`: each AWS service the auth service admits, as `BROKER_NATS_SERVICES`. `listener` and `dispatch` name the machine id each serves; `topology`, the provisioning job, names none. |
| `backupSchedule` | `cron(30 0 * * ? *)` | |
| `databaseClientImage` | `postgres:17.11-alpine` by the digest the dump runs | The PostgreSQL client the bootstrap runs. A tag is taken too; `postgres:17.11-alpine` keeps the image earlier versions ran. See [Safe defaults](aws-nats-and-webhooks.md#safe-defaults). |
| `alarmTopicEncryption` | `key` | Without `alarmTopicArn`: `key` encrypts the topic under `<N>-alarms-key`, which `administrators` administer, protected under `deletionProtection` and kept on removal unless `disposable`; `none` keeps it unencrypted. Refused beside `alarmTopicArn`. See [Safe defaults](aws-nats-and-webhooks.md#safe-defaults). |
| `runningTaskAlarm` | `true` | On a tailnet, `<N>-no-running-task` pages after three whole one-minute periods lack a task's CPU sample; a three- to four-minute outage can pass unpaged. `false` keeps the earlier alarms. See [Safe defaults](aws-nats-and-webhooks.md#safe-defaults). |

### Outputs

`brokerUrl`, `secretsPrefix`, `kmsKeyArn` (encrypt a secret the broker serves under it),
`executionRoleArn`, `taskRoleArn`, `logGroupName`, `serviceName`, `clusterArn`, and, behind the load
balancer, `albArn`, `albListenerArn`, `targetGroupArn`, `listenerRuleArn`, `certificateArn` and,
with `privateDns`, `cloudmapServiceArn` (each empty otherwise). With the NATS inputs,
`authorityEndpoint`, `authorityResourceId` and `authoritySecurityGroupId` name the generation
authority's cluster endpoint, its resource id and its store's security group, for `aws:RoleService`
(each empty otherwise).
`releaseImage` and `serviceRevision` resolve from the actual steady broker service and its task definition.
Pass them to `aws:RoleService` as `brokerReleaseImage` and `brokerServiceRevision`, so provisioning waits for that service and refuses another release image.

### Role names

Each role is `<namePrefix><N>-<role>` under `iamPath` (the Aurora monitoring role under `/`), and
every policy the component writes names them by these names before they exist; a resource policy of
yours does the same and checks it against `executionRoleArn` or `taskRoleArn`: `broker-task`,
`broker-exec`, `db-bootstrap-exec`, `backup-exec`, `backup-task`, `backup-schedule`,
`aurora-monitoring`.

### What it refuses

Before it registers anything, each naming its input: `certificateArn` and `tailnet` together, or
neither; an `existingDatabase` field left out, or `existingDatabase` beside
`databaseStorageAwsManagedKey`; `certificateArn` without a `hostname`, or a load balancer input on a tailnet;
an empty subnet list or a whole subnet list not known in preview; `existingDatabase` or `peers` without `vpcId` and `subnetIds`, since each
names a group in your VPC; a peer key as `aws:Dispatch` refuses one (not lowercase letters, digits
and hyphens, or repeated, `database` or `https`), or a peer with no group or port; an `image`
not by digest; `vpcId` or `subnetIds` alone; `existingDatabase` beside `databaseMaxCapacity`, or a
master user that is not a PostgreSQL role; the sign-in trio incomplete; `apiAccounts`, `services`,
`serviceLogins` or `podTokenAudience` without `eksOidcIssuerUrl`, or an entry that is not a
ServiceAccount subject and a lowercase name; a `bootstrapSql` that is not one `BEGIN;`…`COMMIT;`
transaction; `keyUserAccessTag` without `keyUserRoleArns`; `databaseSecurityGroupDescription`
beside `existingDatabase`, `backupScheduleBoundaryDescription` with `scheduleRoleBoundary: false`,
and `kmsMetadataReadsSid` without `metadataReaders`, each of which describes a piece the component
would not make; a name too long for a target group, a load balancer or a role, or, with no
`namePrefix`, for the dump bucket once its `-<account id>-<region>` suffix is added (24 characters
fit); an `alarmTopicEncryption` other than `key` or `none`, or one beside `alarmTopicArn`; a NATS
input without the other five, or `natsServices` without them; a `stsIssuer` that is not an https URL
with no user, query or fragment; a `natsAudience` that is empty or holds a space or a control
character; a `natsServices` entry of a kind other than `listener`, `dispatch` or `topology`, a
machine id where the kind takes none or a missing one where it takes one, or no `roleArn`; and
every input the other AWS components refuse for roles, tags and seeds. Once the roles' ARNs
resolve, the broker's task definition fails on a `roleArn` that is not
`arn:aws:iam::<account>:role/<path/name>`, or on a role another entry names.

### Moving an existing deployment onto it

With `adopt: true` each child takes over the root-level resource of its own name and type. Name the
component as your program named its resources' stem (`agent-secrets`) and set every input to what
the stack holds today, those spelled in your own words included: `bootstrapSql`,
`kmsMetadataReadsSid` and the four descriptions (`albSecurityGroupDescription`,
`taskSecurityGroupDescription`, `databaseSecurityGroupDescription`,
`backupScheduleBoundaryDescription`), each of which replaces its resource when it changes; a store
already under the `aws/rds` key sets `databaseStorageAwsManagedKey`. Keep in your
program what is tied to your accounts: the certificate and its validation, which you pass in
`certificateArn`; the policy that lets your people manage agent secrets, whose roles you pass in
`keyUserRoleArns`; and the resource policies on secrets you hold, built from the role names above.
Use the [Pulumi preview](pulumi-adoption.md) to check the move on the live stack before applying it.

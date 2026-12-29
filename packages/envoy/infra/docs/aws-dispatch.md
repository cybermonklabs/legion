# aws:Dispatch

[Envoy infrastructure](../README.md) · [AWS deployment defaults](aws-nats-and-webhooks.md#safe-defaults)

`envoy-infra:aws:Dispatch` runs native Dispatch on ECS Fargate: the server, its PostgreSQL
database, four buckets (uploaded files, retained web assets, restore dumps, nightly backups), the
nightly backup with its schedule and absence alarm, the operator-run restore and files backfill,
and alarms on its log lines, its targets and, on a tailnet, a service with no task. It needs an
`aws`, a `command` and a `random` provider in its `providers` option.

Unlike the Envoy components, it runs commands on the machine that runs Pulumi: the asset copy, the
database bootstrap and the first backup each start an ECS task and wait for it, the start command
sets the service's desired count to 1 when it is 0, at each new task definition, and
`<N>-roll-on-new-login` starts a new deployment. Each is a `command:local:Command` that runs
`/bin/bash -c` there with the AWS CLI v2 (`aws ecs run-task`, `ecs wait`, `ecs describe-tasks`,
`ecs list-tasks`, `ecs describe-services`, `ecs update-service`).
The CLI takes its credentials from that machine's environment, not from the `aws` provider, and the
region from the component, so that environment must reach the same account as the provider, with
those actions and `iam:PassRole` on the tasks' roles. A provider that assumes a role into another
account, or a machine with no AWS CLI, fails the first apply at `<N>-asset-copy-first-run` or
`<N>-database-bootstrap`.

Given only `image`, `natsUrl`, `envoyUrl`, `envoyApiTokenSecretArn` and `tailnet`, it makes what it
runs on: a VPC with private subnets and a NAT gateway (as the Envoy components do), whose task
group may reach any address, an ECS cluster,
an Aurora PostgreSQL 17 Serverless v2 database `<prefix><N>-db` (storage encrypted, private subnets
only, an RDS-managed master secret, 7 days of backups, a final snapshot on delete), its IAM roles,
an agent token and a cookie signing key in secrets of its own, and an SNS alarm topic encrypted
under a key of its own. The bootstrap task then makes Dispatch's database and login inside the
server, whichever server it is, and the read role `dispatch_reader`, whose columns Dispatch's
migrations grant: Dispatch's login is `NOCREATEROLE`, so its migration
`20261224052013_dispatch_reader_columns` cannot make the role. The bootstrap runs again only when an
apply changes its task definition, and `image` is a separate input, so apply the component version
that makes the role before moving `image` to a Dispatch release that holds that migration; a
Dispatch that boots first fails each boot with `permission denied to create role`, which its log
explains. S3 bucket names are unique across the whole partition, so with no
`namePrefix` each bucket's name ends in `-<account id>-<region>`
(`dispatch-files-000000000000-us-west-2`); with a `namePrefix` the names are exactly
`<namePrefix><N>-<part>`.

The bootstrap signs in as the master and sends the login's password in its `CREATE ROLE` and
`ALTER ROLE`, so it never connects in plain text, which psql's own default, `sslmode=prefer`, falls
back to. `psql` reads that password from the task's environment, so its arguments do not hold it.
On an RDS instance's or cluster's endpoint (`<name>.<id>.<region>.rds.amazonaws.com`) it
verifies the server against the RDS roots of the endpoint's own region, which the component writes
into the task (`sslmode=verify-full`). On an RDS Proxy's endpoint (`<name>.proxy-<id>.…`), whose
certificate comes from AWS Certificate Manager rather than the RDS CA, on an Aurora global
database's writer endpoint (`<name>.global-<id>.global.…`), which names no region, and on any other
server, for which the component holds no CA, it requires an encrypted connection (`sslmode=require`).
The service and the files backfill read `DATABASE_URL` and use the RDS bundle in the Envoy
image. The restore and backup dump use PostgreSQL images; their scripts install the endpoint
region's roots before connecting. They read the secret's `database_url_without_password` and get its
`password` as `PGPASSWORD`, so no client's arguments hold the password. `databaseTls: "require"`
keeps their connections encrypted without certificate verification.
An outside reader of `database_url` from `databaseCredentialsSecretArn` must put the RDS bundle at
`/etc/ssl/rds/global-bundle.pem` when the URL uses `verify-full`.

On the tailnet, the sidecar keeps its node's state on an EFS file system of its own and joins once
as a node that outlives its task, and the service runs one task at a time (maximum 100%, minimum
healthy 0%), so a deploy never starts a second node that would take a suffixed name and leave
`tailnet.dnsName` serving nothing. Dispatch is down for the length of a task replacement.
The file system has a mount target in each subnet, on the component's own network or on the one `vpcId` and `subnetIds` name.
See the [shared network example](aws-nats-and-webhooks.md#the-defaults).

Dispatch connects to `natsUrl` with no NATS credential. With `ownReplyInbox`, the task gets the
component's name, `<N>`, as `ENVOY_MACHINE_ID`, the machine id Dispatch runs as. An image that reads
the variable then takes the replies to its outbox's sends under an inbox of its own,
`_INBOX_envoy.dispatch.<N>.outbox` (`<inbox>` below). Before you turn the input on, let the NATS
server grant Dispatch's connection that inbox, in the one entry below. Without the grant, the server
refuses the subscription, no new Dispatch task behind a load balancer becomes healthy, and a new
process sends nothing. Without the variable, such an image starts, takes those replies under `_INBOX.`, and
sends one publish at a time, with no fast batch, and `/healthz` reports `outbox_one_at_a_time` true.

Behind a load balancer, one step comes before a rollback of the image, on a stream that allows fast batches
(`allow_batched`): set `DISPATCH_OUTBOX_LANE_WINDOW=1` on the running service, and wait until no task
with another value is left: `/healthz` then reports `outbox_one_at_a_time` true on each. Dispatch then sends one publish at a time while the two builds take turns
at the outbox.

With `ownReplyInbox`, the component refuses, naming
`name`, every name Dispatch refuses as its machine id at startup (`natsgrant.DispatchMachineID`):
one that holds a wildcard (`*`, `>`), a space, a percent sign, a double quote, a character that does
not print, such as a control character or U+200B, or a byte that is not UTF-8, and one whose durable
name, `listener-<N>`, is over NATS's 255-byte limit. In `<inbox>`, `<N>` is spelled as the listener spells a machine id in its NATS names (each `.`, `/` or `\` written
as `%` and two hex digits). A NATS server that grants Dispatch's connection by hand, such as an
`aws:NatsService` `authorization` whose `noAuthUser` Dispatch becomes, must let it subscribe
`_INBOX_envoy.dispatch.<N>.>` (`natsgrant.ReplyRoot + ".dispatch." + <N> + ".>"`, the row of
Dispatch's own grant) as that one `.>` entry. While `ENVOY_MACHINE_ID` is unset, the inbox is one
under `_INBOX.`, so the grant must hold `_INBOX.>` as one entry instead. Under `noAuthUser`, every client connecting without
a credential shares Dispatch's grant, its inbox included. Dispatch confirms its inbox with a subscription to
all of it, `<inbox>.>`, and under a grant that refuses that subscription from the start, Dispatch's
`/healthz` and `/readyz` answer `503` naming the refusal (`outbox_inbox_refused`, `outbox_inbox`)
and Dispatch sends no event. A grant withdrawn from a Dispatch it has confirmed stops its events and
leaves both at `200`: Dispatch then writes one line at `ERROR`, `dispatch outbox: the server refused
the outbox's inbox`. A grant split into
`<inbox>.*` and `<inbox>.*.>` admits every reply the outbox takes, but nats-server 2.15.4, the
hub's version, refuses `<inbox>.>` under it: it checks a subscription against the allow list as
a filter, and neither entry covers all of `<inbox>.>`. nats-server 2.10 reads the subscription's
`>` as a literal token, which `<inbox>.*` covers, so the same grant passes there. On 2.15.4 that
refusal names a grant of the wrong shape, not a missing row: write the one `.>` entry.
The grant's `subscribe.deny` must hold no entry that overlaps `<inbox>.>`: nats-server 2.15.4
refuses a subscription for a deny only where the deny covers all of it, so a deny of part of the
inbox lets `<inbox>.>` through, and Dispatch serves while that deny can still refuse a reply
subscription or drop the stream's answers to its sends.

Behind a `listener`, the target group checks `/healthz`, and the service keeps ECS's rolling
defaults (a maximum of 200% and a minimum of 100% healthy), so the earlier task serves until a new
one passes the check, and while NATS is up a release whose grant lacks that inbox never replaces
it. A task started while NATS is down has sent no subscription and passes the check, so during an
outage the deploy order is the only guard.
ECS replaces a task that fails the check once the service's 120-second grace period has passed, so
such a release keeps failing; the apply fails when its 15-minute wait for a steady service ends,
and `<N>-unhealthy-targets` pages.
The container's own health check, on which ECS also replaces a task, reads `/livez`, which answers
while the process listens, so a refused inbox, the database and NATS never fail it, and a NATS that
is down or unreachable fails neither check.
On a tailnet there is no target group, and the service stops the earlier task before it starts
the new one, so no check can hold a release back: the NATS server must grant Dispatch's inbox
before a release of Dispatch that takes it rolls out, or the new task serves with an outbox that
sends nothing until the grant does.

### Inputs

| Input | Default | What it is |
| --- | --- | --- |
| `image` | required | Dispatch's image, by digest (`<repo>@sha256:<64 hex>`) |
| `natsUrl`, `envoyUrl`, `envoyApiTokenSecretArn` | required | the Envoy Dispatch talks to |
| `ownReplyInbox` | `false` | gives Dispatch its machine id, `<N>`, so that it takes its outbox's replies under a prefix of its own; the NATS server must grant that prefix first (above) |
| `webDist` | the image's default | the web app folder served (`DISPATCH_WEB_DIST`) and copied to the assets bucket |
| `namePrefix` | `""` | prefix of every physical name: `<namePrefix><N>-<part>` |
| `secretNamePrefix` | `<namePrefix><N>/` | prefix of the secrets the component makes |
| `iamPath` | `/<N>/` | the path of every role and of the schedule boundary |
| `baseTags` | `{}` | tags on every child; the component adds `service` |
| `backupLogicalNamePrefix` | `<N>-backup` | logical name prefix of the backup bucket, its key and alias |
| `backupBucketName` | `<namePrefix><N>-pg-backups`, with `-<account id>-<region>` when `namePrefix` is unset | the backup bucket; its key's alias is `alias/<this>` |
| `metricNamespace`, `backupMetricNamespace` | `Dispatch/<N>`, `Dispatch/<N>-backup` | CloudWatch namespaces |
| `environment` | `<namePrefix><N>` | the backup metric's `Environment` dimension |
| `deletionProtection` | `true` | protects the database credentials, the files and backup buckets, the backup key and alias, the alarm topic's key, and the database and master-secret key it makes |
| `disposable` | `false` | zero secret recovery windows, buckets a destroy empties, no final snapshot |
| `permissionsBoundaryArn` | none | the boundary of every role but the backup schedule's |
| `scheduleRoleBoundary` | `true` | the backup schedule role takes a boundary the component makes, allowing only RunTask of the backup task and PassRole of its two roles; `false`: `permissionsBoundaryArn` |
| `secretDeployers`, `secretAdministrators` | none | `aws:PrincipalArn` patterns; with either set, each secret the component holds carries a resource policy naming only its readers and these. These principals administer the master key when the component makes one, the master-secret policy, and the alarm-topic key when made. Deployers must match the principal running `pulumi up` and `pulumi refresh`; administrators without deployers are refused. If neither is set, the applying identity alone administers those keys and the master-secret policy; see [Safe defaults](aws-nats-and-webhooks.md#safe-defaults) before applying from more than one identity. |
| `secretPolicies` | none | the resource policies you keep on secrets you pass by ARN; every task that reads them starts after them |
| `vpcId` + `subnetIds` | the component's own network | where every task runs; both or neither. `listener`, `existingDatabaseServer` and `peers` need a named network. `tailnet` takes either network. See [subnet list inputs](aws-nats-and-webhooks.md#inputs-that-take-an-output). |
| `peers` | none | `{key, securityGroupId, port, ingressLogicalName?}`: a group Dispatch's task reaches; makes `<N>-<key>-ingress-task` (or `ingressLogicalName`) on the peer and `<N>-task-egress-<key>` on Dispatch's group (none on 443, which the task's HTTPS egress allows) |
| `clusterArn` | `<N>-cluster` | the ECS cluster |
| `ecsExec` | `false` | Enable ECS Exec and its task-role channel policy. |
| `existingDatabaseServer` | the component's Aurora | `{endpoint, masterSecretArn, masterUsername, securityGroupId, connectRoles?}`; the master secret's whole value is the password. The server must run PostgreSQL 17 ([The PostgreSQL version](#the-postgresql-version)). |
| `databaseName`, `databaseUser` | `dispatch` | Dispatch's database and login inside the server |
| `databaseMinCapacity`, `databaseMaxCapacity` | `0.5`, `4` | the Aurora cluster's ACUs |
| `databaseTls` | `verify` | Verify RDS instance and cluster endpoints; `require` keeps encrypted, unverified connections. Other hosts use `require`. |
| `databaseMasterSecretProtection` | `key-and-policy` | For a made database: create a key and restrict the managed secret to the bootstrap execution role. `policy` keeps the existing key and adds the policy; `none` makes neither. Refused with `existingDatabaseServer`. See [Safe defaults](aws-nats-and-webhooks.md#safe-defaults). |
| `databaseClientImage` | `postgres:17.12-alpine` by the digest the dump runs | The PostgreSQL client the bootstrap and restore run. It must be Alpine-based because the restore runs `apk add aws-cli`. A tag is taken too. The official `postgres` image below 17 is refused, since its `pg_restore` cannot read the dumps that the backup writes. See [Safe defaults](aws-nats-and-webhooks.md#safe-defaults). |
| `listener` | one of the two | `{listenerArn, loadBalancerArnSuffix, loadBalancerDnsName, loadBalancerSecurityGroupId, rulePriority, hostname}`: an internal load balancer listener Dispatch answers on |
| `tailnet` | one of the two | `{image, clientSecretArn, tags, hostname, dnsName}`: a Tailscale sidecar serving HTTPS at `dnsName`. Its Serve proxy is the one `gcp:Dispatch`'s front door runs, so upstream's `image` has the same fault: an answer to a client that sends no `Accept-Encoding` carries the gzip representation's `ETag` on the identity bytes ([The front door](gcp-dispatch-operations.md#the-front-door)). |
| `privateDns` | none | `{namespaceId, serviceLogicalName?}`: registers the listener's hostname in your Cloud Map namespace |
| `agentTokenSecretArn`, `signingKeySecretArn` | random values in secrets it makes | secrets you hold |
| `githubAppPemSecretArn` + `githubAppClientId` | the GitHub App off | both or neither |
| `signIn` | none | `{userPoolId, identityProviderName, issuer, group, clientName?, managedLoginBranding?}`: people's sign-in through a Cognito app client the component makes; without it Dispatch signs nobody in |
| `signInClientSecretArn` | a secret holding the client's secret | with `signIn` only |
| `broker` | none | `{url, namespace, serviceAccount, audience, eksClusterName, eksClusterEndpoint, eksClusterCaData}`: adds the broker-caller container and its staleness alarm |
| `eventStore` | none: Dispatch runs without the event store | `{url, schemaUser, schemaPasswordSecretArn}`, required, and the optional pair `{readUser, readPasswordSecretArn}`: the event store Dispatch applies the event schema to and reads its views from, from `envoy-infra:aws:EventStore`'s `httpUrl`, `schemaUser`, `schemaPasswordSecretArn`, `dispatchReaderUser` and `dispatchReaderPasswordSecretArn` ([The event store](#the-event-store)) |
| `alarmTopicArn` | `<N>-alarms` | the topic every alarm pages and clears on |
| `alarmTopicEncryption` | `key` | without `alarmTopicArn`: `key` encrypts the topic under `<N>-alarms-key`, administered by `secretAdministrators` and `secretDeployers` (the applying identity when neither is set), protected under `deletionProtection` and kept on removal unless `disposable`; `none` keeps it unencrypted. Refused beside `alarmTopicArn`. See [Safe defaults](aws-nats-and-webhooks.md#safe-defaults). |
| `runningTaskAlarm` | `true` | On a tailnet with `startService`, `<N>-no-running-task` pages after three whole one-minute periods lack a task's CPU sample; a three- to four-minute outage can pass unpaged. `false` keeps the earlier alarms. See [Safe defaults](aws-nats-and-webhooks.md#safe-defaults). |
| `backupSchedule` | `cron(0 0 * * ? *)` | the nightly dump's schedule |
| `backupScheduleBoundaryDescription` | a Legion sentence | the backup schedule boundary policy's description; IAM replaces the policy when it changes |
| `taskSecurityGroupDescription` | `The Fargate tasks of Dispatch <namePrefix><N>` | the task security group's description; EC2 replaces the group when it changes |
| `startService` | `true` | `false` holds back what runs or watches Dispatch's own task (below) |
| `adopt` | `false` | as for the Envoy components |

### Holding the service back

ECS resolves every secret a task reads when the task starts, so a deployment whose secrets the
operator has not seeded yet cannot start Dispatch. With `startService: false` the component
registers everything else, the sign-in client and every secret container included, so the
operator can seed them; and holds back the task definition and the service, the start command, the
target group and listener rule, the alarms on Dispatch's logs and targets, and the nightly backup
with its schedule, first run and alarm. The next apply with `startService: true` registers them.
While they are held back, `serviceName` and the backup's three outputs are empty strings. It is
for a first apply: on a running deployment it deletes the service, the backup schedule and the
service's and the backup's log groups with their logs, as the preview shows. To stop a running
Dispatch, scale its service to zero; the next apply that changes its task definition, as a new
`image` does, starts it again.

### The event store

With `eventStore`, Dispatch's container gets `DISPATCH_CLICKHOUSE_URL` (`url`) and
`DISPATCH_CLICKHOUSE_SCHEMA_USER` (`schemaUser`), and ECS injects
`DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD` from `schemaPasswordSecretArn`, which the execution role
reads. Dispatch applies the event schema in the background once its own migrations have run, and
tries again every 5 minutes until the store answers, so it starts and serves whether the store
does or not. The read login is an optional pair: with `readUser` and `readPasswordSecretArn`, the
container also gets `DISPATCH_CLICKHOUSE_READ_USER`, ECS injects
`DISPATCH_CLICKHOUSE_READ_PASSWORD` from the secret, which the execution role also reads, and
Dispatch reads the store's views as that user for the Legion board. Without the pair, as with the
three-field `eventStore` of envoy-infra v17.3.0, or without `eventStore`, the board says
`telemetry not configured` where its numbers would be. It
reaches the store's port 8123 through a `peers` entry naming the store's group (the store's
`securityGroupId` output, port 8123), so the store needs Dispatch on a named network. Once they
resolve, a `url` that Dispatch's start refuses (not `http` or `https` with a host, or holding a
user name, a password, a query or a fragment) is refused, and so is a `schemaUser` or a given
`readUser` that is blank or holds whitespace or a control character, which no login of the store
holds: Dispatch refuses a blank schema user, and with a blank read user it would read nothing.

### Outputs

`url`, `image`, `serviceName`, `clusterArn`, `vpcId`,
`subnetIds`, `taskSecurityGroupId`, `region`, `executionRoleArn`, `databaseName`,
`databaseCredentialsSecretArn`, `alarmTopicArn`, `filesBucket`, `backfillTaskDefinitionArn`,
`backfillLogGroupName`, `backfillContainerName`, `restoreBucket`, `restoreTaskDefinitionArn`,
`restoreLogGroupName`, `restoreContainerName`, `backupBucket`, `backupTaskDefinitionArn`,
`backupLogGroupName`, `backupAlarmName`.

### Role names

Each role is `<namePrefix><N>-<role>` under `iamPath`, and these names are a contract: a resource
policy of yours that names one builds its ARN as `arn:aws:iam::<account>:role<iamPath><namePrefix><N>-<role>`
before the component exists, passes the policy in `secretPolicies`, and checks it against the
`executionRoleArn` output. The roles: `execution-role`, `task-role`, `bootstrap-execution-role`,
`backup-execution-role`, `backup-task-role`, `backup-schedule-role`, `restore-execution-role`,
`restore-task-role`, `backfill-files-execution-role`, `backfill-files-task-role`,
`asset-copy-execution-role`, `asset-copy-task-role`.

### What it refuses

Before it registers anything, each naming its input: `listener` and `tailnet` together, or neither;
`existingDatabaseServer` beside `databaseMinCapacity`, `databaseMaxCapacity` or
`databaseMasterSecretProtection`; a `databaseTls` other than `verify` or `require`, or a
`databaseMasterSecretProtection` other than `key-and-policy`, `policy` or `none`; a
`databaseClientImage` that names the official `postgres` image below 17; an `image` not by
digest; a missing `natsUrl`, `envoyUrl` or `envoyApiTokenSecretArn`; `vpcId` or `subnetIds` alone;
an empty `subnetIds` list; a whole subnet list not known in preview; `listener`, `existingDatabaseServer`
or `peers` without the named network; `githubAppPemSecretArn` or `githubAppClientId` alone, or a client id of neither GitHub
shape; `privateDns` without `listener`; `signInClientSecretArn` without `signIn`; an empty
`signIn.group`; a `broker.url` not on https; a peer key that is not lowercase letters, digits and
hyphens starting with a letter or digit, or that is repeated, `database` or `https` (the task's own
HTTPS egress is `<N>-task-egress-https`), or a peer with no group or port; a database name,
user or master user that is not a PostgreSQL identifier; a `databaseUser` that is the server's
master login (`masterUsername`, or `dispatch_admin` on the database the component makes), whose
password the bootstrap would replace; `secretAdministrators` without `secretDeployers`; an
`alarmTopicEncryption` other than `key` or `none`, or one beside `alarmTopicArn`; a capacity range
Aurora does not take; a name too long for a target group or a role, or, with no `namePrefix`, a
bucket name too long for 63 characters once its `-<account id>-<region>` suffix is added; and every
input the Envoy components refuse for roles and tags, and any value holding an nkey seed; an
`eventStore` missing any of its three required fields; and one half of its read login without the
other, such as `eventStore.readPasswordSecretArn is required with eventStore.readUser`.

### The login

`databaseUser` is fixed once the database exists, since the database and every object in it belong
to it: the bootstrap refuses a server whose Dispatch database another role owns, before it makes any
role. A new password, which comes with a new version of
`<N>-database-credentials`, reaches the login and the tasks: the version is a trigger of
`<N>-database-bootstrap`, which sets the password, and `<N>-roll-on-new-login` then starts a new
deployment of the service, whose tasks read the secret as they start. That Command does nothing when
it is first made, so a new or adopted deployment starts no extra rollout.

The credentials' new version is written before the bootstrap runs, so after a refused change of
`databaseUser` the secret names a login that does not exist. The tasks that run keep working, but
the next task that starts (the nightly backup, a replacement, a restore) cannot sign in: set
`databaseUser` back and apply again at once.

### The PostgreSQL version

Dispatch needs PostgreSQL 17 or later.
The component makes an Aurora PostgreSQL 17.12 cluster, and it upgrades the cluster that an earlier release of the component made.
Each change that an update makes to the cluster takes effect at once, not in the next maintenance window.

The first update with this release upgrades an older cluster in place:

1. AWS takes a snapshot of the cluster, and then upgrades the cluster and its writer.
   Dispatch is down while AWS does this.

2. `<N>-database-bootstrap` runs on the upgraded server.
   It updates the extension `vector` where the server offers another version.
   It also analyzes each table of Dispatch's database that has no planner statistics, because the upgrade keeps none.

3. The service, the backup and the restore change to their new tasks.

Before that update:

- Plan a time when Dispatch can be down.

- Take this release of the component before the first Dispatch `image` that needs PostgreSQL 17, or in the same update.

- If `existingDatabaseServer` names a server, upgrade that server to PostgreSQL 17 yourself.
  The component does not upgrade it, and the bootstrap stops the update on an older server.
  A later major version does not work either, because the backup runs `pg_dump` 17, which refuses a newer server.

- If `databaseClientImage` names the official `postgres` image below 17, name a later one or remove the input.
  The preview refuses the older image.
  It does not check an image of another repository, which must hold PostgreSQL 17 or later too.

- Remove each of these from the cluster, because AWS does not upgrade a cluster that has one:

  - A parameter group that a person attached to the cluster or to its writer.
    Attach the default group of the cluster's present version again.
    If the database holds `pg_textsearch`, first follow the [drop-before-unload sequence](#loading-pg_textsearch) below.

  - A prepared transaction.
    `SELECT * FROM pg_prepared_xacts` lists them.
    Commit it or roll it back.

  - A logical replication slot.
    `SELECT * FROM pg_replication_slots` lists them.
    When nothing reads the slot, drop it with `pg_drop_replication_slot`.

You cannot reverse the upgrade in place.
The way back is the snapshot, which AWS lists with the manual snapshots under a name that starts with `preupgrade`.
A restore of that snapshot makes a new cluster, which holds nothing that Dispatch wrote after the snapshot.

If the upgrade fails, AWS returns the cluster to its earlier version, and Pulumi can still report that the cluster was updated.
`<N>-database-bootstrap` then stops the update and prints the command that reads its log, which says `Dispatch needs PostgreSQL 17 or later`.
The service, the backup and the restore keep the tasks that they have.
AWS writes the reason to the log files of the writer whose names start with `pg_upgrade`.
Remove the cause, run `pulumi refresh`, and apply again.
See AWS's guide to a [major version upgrade](https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/USER_UpgradeDBInstance.PostgreSQL.MajorVersion.html) for its other conditions.

The update waits up to 30 minutes for `<N>-database-bootstrap`.
On a large database the task can take longer, and the update then stops with `Max attempts exceeded` while the task still runs.
No data is lost, and the service, the backup and the restore keep the tasks that they have.
Until an apply succeeds, each nightly backup fails, because the old task's `pg_dump` 16 refuses a PostgreSQL 17 server.
Wait until `aws ecs list-tasks --cluster <cluster> --family <namePrefix><N>-bootstrap` lists no task, then apply again.
The bootstrap then analyzes only the tables that still have no statistics, and the update continues.

If the server refuses the update of `vector`, for example because another role owns the extension, the bootstrap writes the server's error to the log group `/ecs/<namePrefix><N>-bootstrap` and the update continues.
Dispatch then runs on the `vector` that is there.
The database must hold version 0.7.0 or later, and the pgvector installed on the server must be 0.8.0 or later.

### Loading `pg_textsearch`

Keyword search ranks with BM25 where the database holds the extension `pg_textsearch`, and with PostgreSQL's built-in text search where it does not, or is still moving to BM25.
Dispatch starts and searches without it.
AWS offers `pg_textsearch` for no Aurora release, so the component's cluster runs without it.
If AWS offers it later, load it by hand:

1. Make a cluster parameter group of the family `aurora-postgresql17`.
   In `shared_preload_libraries`, keep the libraries that the parameter names and add `pg_textsearch`.
   If the extension's version is below 1.6.0, also set `pg_textsearch.compress_segments` to `off`.

2. Attach the group to the cluster, and restart the writer.
   The component sets no parameter group, so its later updates leave yours attached.

3. Apply the next Dispatch `image`.
   A new `image` runs the bootstrap again, and the bootstrap creates the extension before the service starts that image.
   To move to BM25 sooner, run `CREATE EXTENSION pg_textsearch WITH SCHEMA public` as the master login in Dispatch's database once the writer has restarted, then restart Dispatch.
   A restart of Dispatch before that statement only logs it, and Dispatch ranks with the built-in search until the restart after it.

If the server refuses to create the extension, the bootstrap writes the server's error to `/ecs/<namePrefix><N>-bootstrap` and the update continues without it.
Before a later major upgrade, stop all Dispatch processes.
While the server still loads the library, run `DROP EXTENSION pg_textsearch CASCADE` in Dispatch's database.
Only then attach the default parameter group and perform the required restart and upgrade.
After the upgrade, repeat the loading procedure above with the new PostgreSQL family's parameter group to return to BM25, including `pg_textsearch.compress_segments=off` below version 1.6.0 and creation of the extension.

### Backup and restore

A backup made with Dispatch's backup command restores with Dispatch's restore command.
The restore removes everything that Dispatch's login owns in the target database first, so a backup must hold all it needs.

### Moving an existing deployment onto it

With `adopt: true` each child takes over the root-level resource of its own name and type. Name the
component as your program named its resources' stem (`dispatch`), set `backupLogicalNamePrefix` to
the backup bucket's existing stem, and set every input to what the stack holds today: its network,
cluster, load balancer listener, database server, the secrets it holds outside Pulumi by ARN, each
role's boundary and path, the alarm topic and the metric namespaces. Build the resource policies
you keep on those secrets first, from the role ARNs above, and pass them in `secretPolicies`.

The move replaces `<N>-bootstrap-task` and `<N>-database-bootstrap`. The task refuses a changed
`databaseUser`, names the `psql` variables of `connectRoles` by index, and verifies RDS endpoints
against their region's roots. The Command takes the credentials' version as a trigger. Its
replacement reruns the bootstrap; the statements can run again without changing the database.
The move also creates `<N>-roll-on-new-login`, which exists only in Pulumi state until a later
version of `<N>-database-credentials`. [Check the preview](pulumi-adoption.md) on the live stack before applying.

The component runs no pre-deploy census. If the stack still declares one, the preview for the move
shows the removal of `<N>-census`, `<N>-census-task` and `<N>-census-log-group`, including the logs.
To keep those logs, set `retainOnDelete` on the existing log group and apply once before the move.
The move then removes the log group from Pulumi state and keeps it in CloudWatch. Drop any stack
output that exported the census report.

A stack that an earlier release of this component made with `startService` true, whatever its
program sets or exports, loses the same three children at its first apply of this release, the log
group with its logs. To keep those logs, change the program before the upgrade, while it still pins
that earlier release: give the component a resource transform, in its `transforms` option or
registered with `register_resource_transform`
([Providers and transformations](aws-nats-and-webhooks.md#providers-and-transformations)), that matches the child whose name
is `<N>-census-log-group` and whose type is `aws:cloudwatch/logGroup:LogGroup`, sets
`retainOnDelete` on that child alone and leaves every other resource as it is, and apply once. Then
move the program to this release: its apply takes the log group out of the stack's state and leaves
it, with its logs, in CloudWatch. Do not set `retainOnDelete` on the component itself: a component
passes it to every child, so the census task, the census Command and each child that this upgrade
or a later change deletes or replaces would stay in AWS. In Python, for a component named
`dispatch`:

```python
def retain_census_logs(args: pulumi.ResourceTransformArgs):
    if args.type_ == "aws:cloudwatch/logGroup:LogGroup" and args.name == "dispatch-census-log-group":
        return pulumi.ResourceTransformResult(
            props=args.props,
            opts=pulumi.ResourceOptions.merge(args.opts, pulumi.ResourceOptions(retain_on_delete=True)),
        )
    return None
```

and add `transforms=[retain_census_logs]` to the component's `pulumi.ResourceOptions`, beside its
`providers`.

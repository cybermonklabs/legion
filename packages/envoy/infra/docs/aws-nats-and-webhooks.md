# AWS NATS service and webhook listener

[Envoy infrastructure](../README.md) · [Install the corrected AWS provider](install.md#the-aws-provider-for-awsnatsservice)

`aws:NatsService` and `aws:WebhookListener` run Envoy on ECS Fargate. Each makes what it runs on
unless you name an existing piece: given only the inputs nothing safe can stand in for (the images
by digest, the tailnet credentials, the listener's machine id, NATS URLs and webhooks), a component
makes its own network, security group, ECS cluster, IAM roles and private DNS namespace, and the
listener its API token and alarm topic. Name a piece, and the component uses yours and makes none.
A program usually runs both, the listener connecting to the NATS service's `internalUrl` and taking
the NATS service's network from its outputs, as the [Python example](#python-example) does.

What each component does with an input you leave out:

| Input, both components unless noted | When unset |
| --- | --- |
| `vpcId` + `subnetIds` | The component makes `<N>-vpc`: one VPC (`10.0.0.0/16`), two private subnets (`/19`) and two public subnets (`/20`) in the first two Availability Zones its `aws` provider lists as available (opt-in status `opt-in-not-required`, so never a Local or Wavelength Zone, which takes no Fargate task or EFS mount target), an internet gateway and one NAT gateway; its task runs in the private subnets with no public address, and its service waits for the NAT gateway and both route tables with their associations, so the first tasks can pull their images and have their secrets injected. `aws:NatsService` takes both or neither. `aws:WebhookListener` takes `subnetIds` alone too, and then reads the VPC of the first subnet through its provider ([Reads through your provider](#reads-through-your-provider)); `vpcId` without `subnetIds` is refused. |
| `securityGroupId` | `<N>-sg` in the task's VPC, with egress to any IPv4 address for image pulls, logs and the tailnet. A named group needs named subnets; configure its egress and caller ingress yourself. The ingress source inputs are refused with it. |
| `clusterArn` | `<N>-cluster`, an ECS cluster. |
| `executionRoleArn`, `taskRoleArn` | `<N>-execution-role`, with AWS's `AmazonECSTaskExecutionRolePolicy` and read of the injected secrets; `<N>-task-role`, with the service's permissions. With `ecsExec`, the made task role also opens ECS Exec channels. `permissionsBoundaryArn`, `iamPath` (`/` unset) and `namePrefix` apply to every role the component makes, and are refused when it makes none. The listener's `executionRoleName` comes with `executionRoleArn` and names the role the read policies attach to; with neither, they attach to the role the component makes. |
| `clients`, `ingressCidrBlocks`, `ingressFromVpcCidr` | No additional clients. A made group admits its service port from named `{key, securityGroupId}` clients and CIDR blocks; the VPC CIDR is admitted automatically in a made network or when `ingressFromVpcCidr` is true. A made group in a given network needs at least one source. |
| `ecsExec` | `false`; `true` turns on ECS Exec and grants its channel actions to a task role the component makes. A named task role needs those permissions separately. |
| `cloudMapNamespaceId`, `cloudMapNamespaceName` | `<N>-namespace`, the private DNS namespace `<N>.internal` in the task's VPC. Both or neither. |
| `cloudMapServiceName`, `cloudMapServiceLogicalName`, `family`, `logGroupName`, `metricFilterLogicalNamePrefix` (NATS) | `<N>`, `<N>-cloudmap`, `<N>`, `/ecs/<N>` and `<N>`. |
| `cpu`, `memory` | NATS `512` and `1024`, the listener `256` and `512`. |
| `platformVersion` | NATS `LATEST`. The listener's service sets none unless given, which Fargate runs as `LATEST`. |
| `logRetentionDays` | `30`. |
| `baseTags` | `{}`: each tagged child carries `service` alone. |
| `metricNamespace` | `Envoy/<N>`. |
| `region` | The region of the `aws` provider you pass, read through it. |
| `serverArgs` (NATS) | `["--jetstream", "--store_dir", "/data", "--port", "4222", "--http_port", "8222"]`: JetStream on the store the component mounts at `/data`, and the ports the task maps. |
| `listenHost`, `natsReplicas` (listener) | `0.0.0.0`, so the target group and in-VPC callers reach the listener, and `1`, the one server `aws:NatsService` runs. |
| `alarmTopicArn` (listener) | `<N>-alarms`, an SNS topic with no subscription, encrypted under `<N>-alarms-key` (see [Safe defaults](#safe-defaults)): subscribe to it (the `alarmTopicArn` output's topic) to receive the alarms. |
| `apiTokenSecretArn` + `apiTokenSecretVersionId` (listener) | `<N>-api-token`: a 64-character random token (letters and digits, `<N>-api-token-value`) in a secret the component makes, its version `<N>-api-token-version`; the `apiTokenSecretArn` output names it. Both or neither. |
| `targetGroupArn` (listener) | Required while `webhooks` lists one: a webhook needs your public way in. With `webhooks: []` the service registers in no load balancer. A target group takes tasks only in its own VPC, so `targetGroupArn` needs your `subnetIds` in that VPC. |
| `natsServiceArn` (listener) | The listener's service is ordered after nothing. |

### Safe defaults

Dispatch verifies certificates on RDS instance and cluster endpoints, protects the managed master
secret, and disables ECS Exec. The Envoy services disable ECS Exec and restrict ingress on a named
network. A component that makes its alarm topic encrypts it under a key it makes. Dispatch and the
secrets broker run their database clients by digest and, on a tailnet, alarm when their service
runs no task. To retain the previous settings, set `databaseTls: "require"`,
`databaseMasterSecretProtection: "none"` on a database Dispatch makes, and `ecsExec: true` on each
service; `alarmTopicEncryption: "none"` on each component that makes its alarm topic;
`databaseClientImage: "postgres:17.12-alpine"` on Dispatch and `"postgres:17.11-alpine"` on the
broker; and `runningTaskAlarm: false` on Dispatch and the broker. For a made task group in a named
network, set `ingressFromVpcCidr: true` to retain the VPC CIDR rule. Do not pass
`databaseMasterSecretProtection` with `existingDatabaseServer`, `alarmTopicEncryption` with
`alarmTopicArn`, or the listener's `administrators` with `alarmTopicArn` or
`alarmTopicEncryption: "none"`.

Choose the master-secret protection mode before the first apply of this version. AWS does not permit
changing the key of an existing RDS-managed master secret in place. For a cluster whose managed
secret already exists, set `databaseMasterSecretProtection: "policy"` before applying to keep its
key and add the resource policy. With `deletionProtection` on, switching away from `key-and-policy`
would remove the protected key and decrypt policy, so preview refuses it. The key is retained on
removal unless `disposable` is true.

With `databaseMasterSecretProtection` at `key-and-policy` or `policy` and neither
`secretAdministrators` nor `secretDeployers` set, the identity that applies becomes the only
administrator of the master key, when the component makes one, and the master secret's policy. A
stack applied or refreshed from more than one identity, such as a person's SSO role and CI, must set
`secretDeployers`, or `secretAdministrators` with `secretDeployers`, before the first apply under
this default. Otherwise AWS refuses a later apply by another identity, and only the first identity
can repair the policies.
With either input set, each secret the component holds also carries a resource policy naming only
its readers and these principals.

If a cluster already managed its secret before this version and a default-mode apply created the
protected key, first inspect the cluster's managed secret and confirm it still uses its existing
AWS-managed key. Then find `<N>-database-master-key` and `<N>-bootstrap-master-key-decrypt` with
`pulumi stack --show-urns` and run `pulumi state unprotect <URN>` for each. Switch to `"policy"`
and apply. Once the secret is confirmed not to use the retained component key, delete that key by
hand. Do not delete a key while the secret still uses it. This recovery leaves the master password
unchanged.

On any stack with `deletionProtection: false`, switching away from `key-and-policy` removes the
bootstrap's decrypt grant while the secret stays under its original key, so the bootstrap fails
when it reads the secret. If `disposable` is false the key is retained; otherwise its deletion can
be scheduled. To recover or use a new key, turn password management off with a new
`MasterUserPassword`, then turn it on with the new key. This deletes the old managed secret and
changes the password and its readers; the component does not perform it. Review the AWS
[ModifyDBCluster documentation](https://docs.aws.amazon.com/AmazonRDS/latest/APIReference/API_ModifyDBCluster.html)
before changing a running database.

ECS Exec session logging requires task-role log permissions and the `script` and `cat` commands in
the container; the NATS image may not contain them, and the component does not configure session
logging. ECS Exec is a setting of the service and reaches only tasks started after it changes, so
with Exec off each service's main container carries the Docker label `envoy-infra.ecs-exec=off`:
a change of `ecsExec` changes the task definition, and ECS rolls the tasks once, each new task
starting under the new setting. A later update that leaves the task definition alone starts no
deployment. Every stack with Exec off rolls once at its first apply of this version, which adds
the label, as does every later change of `ecsExec`. NATS, and Dispatch on a tailnet, stop the old
task before starting the new one, so each such roll is a short outage for them.

Dispatch's database bootstrap and restore run `postgres:17.12-alpine`, and the broker's bootstrap
`postgres:17.11-alpine`, by the digest each component's nightly dump already runs. ECS resolves a
tag to a digest only for a service, so a task run once by a tag runs whatever the tag names when it
starts. `databaseClientImage` takes another image for the bootstrap and the restore, a tag
included; the dumps keep their digests. For Dispatch the image must be Alpine-based: the restore
runs `apk add aws-cli`, and its installed package is not pinned by the image digest. Dispatch also
refuses the official `postgres` image below 17, whose `pg_restore` cannot read the dumps that its
backup writes ([The PostgreSQL version](aws-dispatch.md#the-postgresql-version)). At the first
apply of this version each bootstrap runs once more, and the restore's task definition takes a new
revision; no service restarts.

A component that makes its alarm topic (`aws:WebhookListener`, `aws:Dispatch` and
`aws:SecretsBroker` without `alarmTopicArn`) encrypts it under `<N>-alarms-key`, a key it makes, at
$1 a month plus up to $2 a month as rotations accrue. CloudWatch cannot publish to a topic under the
AWS-managed `alias/aws/sns` key, so the key's policy lets `cloudwatch.amazonaws.com` generate data
keys and decrypt for alarms of the same account (`aws:SourceAccount`, and `aws:SourceArn`
`arn:aws:cloudwatch:<region>:<account>:alarm:*`), and denies every other request that carries a
principal ARN, but the administrators' and CloudWatch's own (`aws:PrincipalServiceName`), every
use and change of the key: only an administrator can publish to the topic by hand, as a test
`aws sns publish` does. Only CloudWatch alarms can publish to it otherwise: another AWS service you
wired to the made topic, such as an EventBridge rule, loses delivery once the topic is encrypted,
so for such a topic name your own with `alarmTopicArn` or set `alarmTopicEncryption: "none"`. The
broker's `metadataReaders` read the key's metadata as they read its other keys'. The administrators
are Dispatch's `secretAdministrators` with its `secretDeployers`, or the listener's or broker's
`administrators`; unset, the applying identity.
For a stack applied or refreshed by more than one identity, name each one before the first apply;
otherwise only the first identity can repair the key policy. Dispatch and the broker protect the
key under `deletionProtection` and keep it on removal unless `disposable`. The listener always
protects and retains it. Switching to `alarmTopicEncryption: "none"` or an `alarmTopicArn` removes
the key, so preview refuses the change while the key is protected. First unprotect it with
`pulumi state unprotect`; the retained key must be scheduled for deletion by an administrator.
An existing topic is updated in place and keeps its subscriptions.

On a tailnet, Dispatch (with `startService`) and the broker register `<N>-no-running-task`. It
evaluates `FILL(m1, 0)` over the service's one-minute `AWS/ECS` `CPUUtilization` sample count:
missing minutes are zeros, and three consecutive values below one trigger the alarm. Missing
expression data also counts as breaching. It pages and clears on the alarm topic. In the sandbox,
two stops paged about six minutes after the last task stopped. A shorter outage paged after the task
had resumed and cleared a minute later, so a page can describe an outage that has already ended.
On a fresh stack, or on an apply turning Dispatch's `startService` from false to true, the alarm
can page on missing samples from before the service started, then clear once its metrics arrive.
Waiting for the service to reach steady state before creating the alarm did not prevent that page
in the sandbox. The metric is free and the alarm costs $0.10 a month.

A planned stop of Dispatch, such as a restore, can also page. Before the stop, either disable the
alarm's actions or set `runningTaskAlarm: false` and apply. An apply sets the alarm's actions back
on (the component leaves `actionsEnabled` at the provider's default), so for a stop that spans an
apply use `runningTaskAlarm: false` instead, then turn it back on as the rest of this paragraph
says. After the service resumes, wait about seven minutes before turning the alarm back on or
re-enabling its actions, because the alarm judges each minute about three minutes after it ends. If
the alarm still exists, wait until it reads OK before re-enabling its actions; if it was removed,
turn it back on after the wait and confirm it is OK.
Behind a load balancer `no-healthy-targets` watches the task instead; NATS makes no alarm topic
and has no such alarm.

For a listener on the NATS service's network, give `clients` the groups of the listener's callers,
including the load balancer's group when it has one, or name their CIDRs in `ingressCidrBlocks`.
To admit the listener to NATS without a dependency cycle, either name the listener's CIDR in
NATS's `ingressCidrBlocks`, or create the listener's security group separately and pass its ID as
the listener's `securityGroupId` and as a NATS `clients` entry. A group you name must allow egress
to any IPv4 address for image pulls, logs and the tailnet, and admit the listener's port 9020 from
its callers. A named NATS group likewise needs that egress and must admit its port 4222 from its
callers. Configure those rules yourself: `clients`, `ingressCidrBlocks` and `ingressFromVpcCidr`
are refused beside `securityGroupId`.

Dispatch can reach NATS through a Dispatch `peers` entry naming NATS's group, which adds ingress
from Dispatch's task group, or through a CIDR in NATS's `ingressCidrBlocks`. Do not also name the
same Dispatch group in NATS's `clients` when `peers` adds that rule: AWS refuses duplicate rules.
The component refuses duplicate literal client groups and the made VPC's CIDR when supplied twice;
AWS refuses duplicate sources that resolve only during an apply.

In a given network, moving from `ingressFromVpcCidr: true` to an `ingressCidrBlocks` entry equal
to the VPC CIDR fails in one apply: Pulumi creates the new rule before it deletes the old one, and
AWS refuses the new rule as a duplicate. Apply twice instead. First set `ingressFromVpcCidr: false`
and list the VPC CIDR's two halves in `ingressCidrBlocks` (for `10.0.0.0/16`, `10.0.0.0/17` and
`10.0.128.0/17`). Then replace the halves with the VPC CIDR. No new rule repeats a rule still in
place, so the port stays open to the whole VPC throughout. Keeping `ingressFromVpcCidr: true`
makes the same rule and needs no move.

Still required, since nothing safe exists: `natsImage`, `tailscaleImage` and the listener's `image`
(pin each by digest: the components take a tag too, and a tag can move), the tailnet credentials
and name (`tailnetClientSecretArn`, `tailnetTags`, `tailnetHostname`), the listener's `machineId`,
`natsUrls` and `webhooks`, which says what the listener serves rather than what it runs on (`[]`
for none), and each listed webhook's inputs.

Each component also outputs what it runs on, named or made: `vpcId`, `subnetIds`,
`securityGroupId`, `clusterArn`, `cloudMapNamespaceId`, `cloudMapNamespaceName`,
`executionRoleArn` and `taskRoleArn`, and the listener `apiTokenSecretArn` and `alarmTopicArn`. A
second component takes the first one's network, cluster and namespace from them, and a consumer
subscribes to the alarm topic the listener made, which carries no subscription of its own, through
`alarmTopicArn`.

### What `aws:NatsService` deploys

A NATS service named `<N>` registers these resources, each a child of the component. The first
rows are registered only when the input they stand in for is unset:

| Resource | Type | What it is |
| --- | --- | --- |
| `<N>-vpc`, `<N>-private-<i>`, `<N>-public-<i>`, `<N>-igw`, `<N>-nat-eip`, `<N>-nat`, `<N>-public-routes`, `<N>-private-routes`, `<N>-public-<i>-routes`, `<N>-private-<i>-routes` | `aws:ec2/*` | The network, without `vpcId` and `subnetIds`: the VPC, its subnets `<i>` 0 and 1, the internet gateway, the NAT gateway and its address, and the two route tables with each subnet's association. |
| `<N>-sg`, `<N>-sg-ingress-4222`, `<N>-sg-ingress-client-<key>`, `<N>-sg-ingress-cidr-<block>`, `<N>-sg-egress` | `aws:ec2/securityGroup:SecurityGroup`, `aws:ec2/securityGroupRule:SecurityGroupRule` | The task's group, without `securityGroupId`, and its VPC, client, CIDR and egress rules. |
| `<N>-cluster` | `aws:ecs/cluster:Cluster` | Without `clusterArn`. |
| `<N>-namespace` | `aws:servicediscovery/privateDnsNamespace:PrivateDnsNamespace` | `<N>.internal`, without the namespace inputs. |
| `<N>-execution-role`, `<N>-execution-role-policy-0`, `<N>-execution-tailnet-oauth-read` | `aws:iam/role:Role`, `aws:iam/rolePolicyAttachment:RolePolicyAttachment`, `aws:iam/rolePolicy:RolePolicy` | Without `executionRoleArn`: the role, `AmazonECSTaskExecutionRolePolicy`, and `secretsmanager:GetSecretValue` on `tailnetClientSecretArn`, the one secret the task injects. |
| `<N>-task-role`, `<N>-task-efs-write`, `<N>-task-ecs-exec` | `aws:iam/role:Role`, `aws:iam/rolePolicy:RolePolicy` | Without `taskRoleArn`: the role and `elasticfilesystem:ClientMount`, `ClientWrite` and `ClientRootAccess` on the service's two file systems. With `ecsExec`, the role also gets the four `ssmmessages` channel actions. The task role's EFS grant takes effect only on a mount that uses IAM authorization, which these volumes turn off, so EFS judges each mount as an anonymous client against the file system policy alone. The component makes no file system policy, and EFS's default policy gives an anonymous client full access, so what reaches the file systems is the NFS rules and the access points. A policy you add must still allow an anonymous client `ClientMount` and `ClientWrite` on both file systems, and `ClientRootAccess` on the tailnet-state one, whose access point runs as uid 0; a policy that requires IAM refuses the task's mounts. |
| `<N>-efs` | `aws:efs/fileSystem:FileSystem` | JetStream's store: encrypted, `generalPurpose`, `elastic` throughput. |
| `<N>-efs-sg` | `aws:ec2/securityGroup:SecurityGroup` | Its mount targets' group, in `vpcId`. |
| `<N>-efs-ingress`, `<N>-nfs-egress` | `aws:ec2/securityGroupRule:SecurityGroupRule` | NFS (TCP 2049) from `securityGroupId` into that group, and out of `securityGroupId` to it. |
| `<N>-efs-mt-<i>` | `aws:efs/mountTarget:MountTarget` | One in each subnet of `subnetIds`, `<i>` its index there. |
| `<N>-efs-ap` | `aws:efs/accessPoint:AccessPoint` | `/nats-data`, owned by uid and gid 1000 (the `nats` image's user), mode 755. |
| `<N>-log-group` | `aws:cloudwatch/logGroup:LogGroup` | `logGroupName`, kept `logRetentionDays` days. |
| `<N>-tsnet-efs`, `-tsnet-efs-sg`, `-tsnet-efs-ingress`, `-tsnet-nfs-egress`, `-tsnet-efs-mt-<i>`, `-tsnet-efs-ap` | as above | The sidecar's tailnet state, so its node keeps its identity across tasks: the same shape, with the access point at `/tsnet-state`, owned by root, mode 700. |
| `<N>-task` | `aws:ecs/taskDefinition:TaskDefinition` | `family`, `cpu` and `memory` on Fargate (`awsvpc`), with the two containers below and both file systems mounted through their access points with transit encryption, created after the policies of each role the component makes. |
| `cloudMapServiceLogicalName` | `aws:servicediscovery/service:Service` | `cloudMapServiceName` in the namespace: an `A` record, TTL 10 s, `MULTIVALUE`. |
| `<N>-service` | `aws:ecs/service:Service` | One task on Fargate `platformVersion`, in `subnetIds` with `securityGroupId` and no public address, registered in Cloud Map, with ECS Exec controlled by `ecsExec`, created after every mount target and the NFS rules of both file systems, after the rules of the task's group when the component made it, and, on a network the component made, after the NAT gateway and both route tables with their associations. It deploys at 0% minimum and 100% maximum, so the old task stops before the new one starts: two tasks would share the JetStream store and the tailnet node. |
| `<prefix>-route-disconnect-filter`, `-slow-consumer-filter`, `-jetstream-error-filter`, `-auth-error-filter` | `aws:cloudwatch/logMetricFilter:LogMetricFilter` | `<prefix>` is `metricFilterLogicalNamePrefix`; see below. |

Each tagged child carries `baseTags` and a `service` tag: `<N>` on the JetStream file system and
its access point, the log group, the task definition, the Cloud Map service, the ECS service and
each piece the component makes in place of an input (the network, the task's group, the cluster,
the namespace and the roles);
`<N>-efs` on the JetStream group; `<N>-tsnet`, `<N>-tsnet-efs` and `<N>-tsnet-ap` on the
tailnet-state file system, group and access point. The rules, mount targets and filters carry none.

The task runs two containers, both logging to the log group through `awslogs` in `region`:

- `nats`, `natsImage`: clients on 4222, cluster routes on 6222 and monitoring on 8222, JetStream's
  store at `/data`, and a health check fetching `http://localhost:8222/healthz`, or
  `http://127.0.0.1:8222/healthz` beside `privateProjects`, where monitoring listens on loopback alone. Without
  `authorization` the image's entrypoint runs `nats-server` with `serverArgs`. With it, `/bin/sh -c`
  runs a start script that writes the rendered configuration, public keys only
  ([NATS authorization](nats-authorization.md)), to `configPath` and execs
  `nats-server --config <configPath>` with `serverArgs`.
  [`envoy-infra render nats-start-script`](render.md#nats-start-script) prints that script.
- `tailscale-sidecar`, `tailscaleImage`: serves the NATS client port on the tailnet as
  `tailnetHostname`, advertising `tailnetTags`, with its state at `/var/lib/tailscale`. Its auth key
  is the OAuth client secret at `tailnetClientSecretArn`, which ECS injects, with
  `?ephemeral=<tailnetEphemeral>&preauthorized=true` appended.

The filters count nats-server's own log lines into metrics in `metricNamespace`, 1 for each
matching line and 0 for a period whose lines all miss:

| Filter | Pattern | Metric |
| --- | --- | --- |
| `route-disconnect` | `"Router connection closed"` | `RouteDisconnections` |
| `slow-consumer` | `"Slow Consumer Detected"` | `SlowConsumers` |
| `jetstream-error` | `?"JetStream out of" ?"JetStream failed to store" ?"JetStream being DISABLED" ?"NO quorum, stalled"` | `JetStreamErrors` |
| `auth-error` | `?"authentication error" ?"Subscription Violation" ?"Publish Violation"` | `AuthErrors` |

Its outputs are `serviceArn` (the ECS service's ARN), `serviceName`, `efsId` (JetStream's file
system), `logGroupName`, `taskDefinitionArn`, `metricNamespace`, `internalUrl`,
`nats://<cloudMapServiceName>.<cloudMapNamespaceName>:4222`, and what it runs on: `vpcId`,
`subnetIds`, `securityGroupId`, `clusterArn`, `cloudMapNamespaceId`, `cloudMapNamespaceName`,
`executionRoleArn` and `taskRoleArn`.

### `aws:NatsService`'s inputs

| Input | Default | What it is |
| --- | --- | --- |
| `authorization` | unset | The server's nkey authorization, an [`aws:Authorization`](nats-authorization.md): `users`, `noAuthUser`, the auth service's `callout`, a `nats:AuthCallout` (`issuer`, `xkey`, `serviceUser`, each required), and `privateProjects`, refused without `callout`, beside `noAuthUser`, beside any user but `callout.serviceUser`, and when `callout.serviceUser` is granted more than the auth service's grant. With `privateProjects` the start script binds nats-server's monitoring to `127.0.0.1`, whatever port `serverArgs` open it on: the port answers `/connz`, `/subsz` and `/jsz` with no authentication, naming every client's subjects, connections and consumers, and the task's port mapping and the consumer's security group would otherwise let a peer in the VPC read them. Beside `privateProjects` the container's health check reads `127.0.0.1:8222` (`core.PrivateMonitorHost`), since busybox `wget` on the image takes `::1` for `localhost` whenever the task's loopback has IPv6, and nothing listens there; without it the check reads `localhost:8222`. Unset, NATS runs with no authorization block. |
| `configHeader` | with `authorization` | The rendered configuration's header lines, each written as a `# ` comment; `[]` for none. Required with `authorization` and refused without it, since only its start script writes a configuration. |
| `serverArgs` | JetStream on `/data`, ports 4222 and 8222 | `nats-server`'s arguments: JetStream, its store directory, the ports. With `authorization` they follow `--config <configPath>`. |
| `configPath` | with `authorization` | Where the start script writes the configuration in the container. Required with `authorization` and refused without it. |
| `bucketsNkey` | unset | The public key of the hub's static `buckets` user, which the rendered configuration adds to `authorization.users` with exactly `buckets.Grant()`, the rights `envoy-infra buckets create` needs; beside a `callout` the auth service does not judge it. Refused without `authorization` and when it is not a user public key ([The hub](aws-roles.md#the-hub)). |
| `natsImage` | `mirror.gcr.io/library/nats:2.15.4-alpine@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523` | The `nats` container's image: by default the nats-server each release is tested against, the one the one-machine setup pins. |
| `tailscaleImage` | required | The sidecar's image. |
| `tailnetHostname` | required | The sidecar's node name, `TS_HOSTNAME`. |
| `tailnetTags` | required | The tags the node advertises, joined with `,` into `--advertise-tags`: at least one, since an auth key made from an OAuth client must advertise one. |
| `tailnetClientSecretArn` | required | The secret holding the tailnet OAuth client secret. |
| `tailnetEphemeral` | `false` | Whether the node's auth key is ephemeral. |
| `region` | the provider's | The containers' `awslogs-region`. |
| `vpcId`, `subnetIds` | the component's network | The VPC the file systems' groups are in, and the task's subnets, both or neither. Each file system has a mount target in each subnet, named by its index. |
| `securityGroupId` | `<N>-sg` | The NATS task's group. Needs `subnetIds`. |
| `clients`, `ingressCidrBlocks`, `ingressFromVpcCidr` | none, none, `false` | Sources admitted to a made task group. Each client has a distinct lowercase `key` and a `securityGroupId`; each CIDR is a distinct IPv4 network block in canonical form, such as `192.0.2.0/24`. A made network always admits its VPC CIDR. |
| `ecsExec` | `false` | Turn on ECS Exec and its made task role's channel policy. |
| `clusterArn` | `<N>-cluster` | The ECS cluster. |
| `executionRoleArn`, `taskRoleArn` | `<N>-execution-role`, `<N>-task-role` | The task's two roles, each named or made on its own. |
| `permissionsBoundaryArn`, `iamPath`, `namePrefix` | none, `/`, none | What each role the component makes takes: a permissions boundary, an IAM path (starting and ending with `/`), and a prefix of its name (at most 38 characters; unset, Pulumi names the role from its logical name). Refused while both roles are named. |
| `cloudMapNamespaceId`, `cloudMapNamespaceName` | `<N>.internal` | The DNS namespace the service registers in, both or neither. A private namespace answers only in its own VPC, so one you name needs your `vpcId` and `subnetIds` too: on a network the component makes, `internalUrl` does not resolve. A public namespace answers anywhere. |
| `cloudMapServiceName` | `<N>` | The service's name in it. Unset, it is the component's name, which a DNS label holds to 63 characters, so a longer component name is refused; one you give may be dotted, up to 127 characters with each label at most 63, as Cloud Map takes it, and the component does not check its length or its labels. |
| `cloudMapServiceLogicalName` | `<N>-cloudmap` | The Cloud Map service's logical name. |
| `family`, `cpu`, `memory`, `platformVersion` | `<N>`, `512`, `1024`, `LATEST` | The task definition's family and size, and the service's Fargate platform version. |
| `logGroupName`, `logRetentionDays` | `/ecs/<N>`, `30` | The log group. |
| `baseTags` | `{}` | Tags on every tagged child, beside `service`, which the component sets. |
| `metricNamespace` | `Envoy/<N>` | The namespace of the filters' metrics. |
| `metricFilterLogicalNamePrefix` | `<N>` | What the filters' logical names start with. |
| `waitForSteadyState` | `true` with `bucketsNkey`, else unset | The ECS service's `waitForSteadyState`: whether an update waits until ECS reports the service steady. `aws:RoleService`'s provisioning job runs against the hub once this component's `serviceArn` resolves, so leave it on beside that component. |
| `adopt` | `false` | See [Moving an existing deployment onto them](#moving-an-existing-deployment-onto-them). |

### What `aws:WebhookListener` deploys

A listener named `<N>` registers these resources, each a child of the component. The first rows
are registered only when the input they stand in for is unset:

| Resource | Type | What it is |
| --- | --- | --- |
| `<N>-vpc` and the rest of the network | `aws:ec2/*` | Without `subnetIds`, as for `aws:NatsService`. |
| `<N>-sg`, `<N>-sg-ingress-9020`, `<N>-sg-ingress-client-<key>`, `<N>-sg-ingress-cidr-<block>`, `<N>-sg-egress` | `aws:ec2/securityGroup:SecurityGroup`, `aws:ec2/securityGroupRule:SecurityGroupRule` | The task's group, without `securityGroupId`, and its VPC, client, CIDR and egress rules. |
| `<N>-cluster` | `aws:ecs/cluster:Cluster` | Without `clusterArn`. |
| `<N>-namespace` | `aws:servicediscovery/privateDnsNamespace:PrivateDnsNamespace` | `<N>.internal`, without the namespace inputs. |
| `<N>-api-token-value`, `<N>-api-token`, `<N>-api-token-version` | `random:index/randomPassword:RandomPassword`, `aws:secretsmanager/secret:Secret`, `aws:secretsmanager/secretVersion:SecretVersion` | Without the token's inputs: the token, a secret in Pulumi state, and the secret holding it. |
| `<N>-execution-role`, `<N>-execution-role-policy-0` | `aws:iam/role:Role`, `aws:iam/rolePolicyAttachment:RolePolicyAttachment` | Without `executionRoleArn`: the role and `AmazonECSTaskExecutionRolePolicy`. |
| `<N>-execution-github-webhook-read`, `<N>-execution-slack-signing-read` | `aws:iam/rolePolicy:RolePolicy` | On the role the component makes: `secretsmanager:GetSecretValue` on each listed webhook's secret. A role you name must already read them. |
| `<N>-task-role`, `<N>-task-ecs-exec` | `aws:iam/role:Role`, `aws:iam/rolePolicy:RolePolicy` | Without `taskRoleArn`: the role, with ECS Exec's channel permissions only when `ecsExec` is true. With `natsAudience` the role trusts the tasks of your account alone (`aws:SourceAccount`). |
| `<N>-task-sts-identity-token` | `aws:iam/rolePolicy:RolePolicy` | With `natsAudience`, on the task role, yours or the one the component makes: `sts:GetWebIdentityToken` for `natsAudience` alone, RS256, at most 3600 seconds. |
| `<N>-alarms` | `aws:sns/topic:Topic` | Without `alarmTopicArn`: the topic the alarms page and clear on, with no subscription, encrypted under `<N>-alarms-key` unless `alarmTopicEncryption` is `none`. |
| `<N>-alarms-key` | `aws:kms/key:Key` | Without `alarmTopicArn` and with `alarmTopicEncryption` `key` (the default): the topic's key, rotated yearly, protected and retained, administered by `administrators` or the applying identity when unset; see [Safe defaults](#safe-defaults). |
| `<N>-log-group` | `aws:cloudwatch/logGroup:LogGroup` | `logGroupName`, kept `logRetentionDays` days. |
| `cloudMapServiceLogicalName` | `aws:servicediscovery/service:Service` | `cloudMapServiceName` in the namespace: an `A` record, TTL 10 s, `MULTIVALUE`. |
| `<N>-execution-api-token-read` | `aws:iam/rolePolicy:RolePolicy` | On the execution role (`executionRoleName`, or the role the component makes): `secretsmanager:GetSecretValue` on the API token's secret. |
| `<N>-execution-nats-nkey-seed-read` | `aws:iam/rolePolicy:RolePolicy` | The same on `seedSecretArn`, only when it is given. |
| `<N>-task` | `aws:ecs/taskDefinition:TaskDefinition` | `family`, `cpu` and `memory` on Fargate (`awsvpc`), with the one container below, created after every policy of its roles and after the token's version. |
| `<N>-service` | `aws:ecs/service:Service` | One task in the subnets with the task's group and no public address, registered in Cloud Map, with ECS Exec controlled by `ecsExec`, created after `natsServiceArn`'s resource when it is given and, on a network the component made, after the NAT gateway and both route tables with their associations. With `targetGroupArn` its port 9020 is in that target group and ECS ignores load-balancer health for 120 s while a task starts; without it the service is in no load balancer. It deploys at 100% minimum and 200% maximum, so a healthy target stays in the target group; the circuit breaker rolls back a replacement that keeps failing to start, the service waits for steady state, and create and update time out after 15 minutes. `platformVersion` is set only when given. |
| `<N>-<filter>` | `aws:cloudwatch/logMetricFilter:LogMetricFilter` | Eight, on the log group; `envoy-infra render metric-filters` prints them. |
| `<N>-<alarm>` | `aws:cloudwatch/metricAlarm:MetricAlarm` | Six, below. |
| `<N>-nats-token-written-filter`, `<N>-nats-token-stale` | `aws:cloudwatch/logMetricFilter:LogMetricFilter`, `aws:cloudwatch/metricAlarm:MetricAlarm` | With `natsAudience`: the writer's `envoy-identity sts: token written` lines counted into `NatsTokenWritten`, and an alarm when two 15-minute periods count none. |

The log group, the Cloud Map service, the task definition, the service, the alarms and each piece
the component makes in place of an input carry `baseTags` and `service: <N>`; the policies, the
policy attachments, the rules, the route table associations, the token and its version, and the
filters carry none.

The container, `envoy-listener`, runs `/usr/local/bin/envoy-listener` from `image` on port 9020.
With `natsAudience` the task also runs `nats-token-writer`, which keeps the listener's STS identity
token in `/run/envoy-nats-token/token` on the task's `nats-token` volume, and the listener starts
once the writer has a token ([The token writer](aws-roles.md#the-token-writer)).
Its health check fetches `/healthz` on the task's own address, the one the target group probes. Its
environment, in this order:

| Variable | Value |
| --- | --- |
| `PORT` | `9020` |
| `ENVOY_LISTEN_HOST` | `listenHost` |
| `ENVOY_MACHINE_ID` | `machineId` |
| `NATS_URLS` | `natsUrls`, joined with commas |
| `ENVOY_ALLOW_REMOTE_NATS` | `1` when any URL names a host other than `localhost` or a loopback address |
| `ENVOY_SENDER_MESSAGES_PER_MINUTE` | `senderMessagesPerMinute`, when set |
| `ENVOY_SENDER_MESSAGE_BURST` | `senderMessageBurst`, when set |
| `ENVOY_NATS_REPLICAS` | `natsReplicas` |
| `NATS_SERVICE_TOKEN_FILE` | `/run/envoy-nats-token/token`, with `natsAudience` |
| `ENVOY_WEBHOOKS` | `webhooks`, joined with commas, when it lists one |
| `ENVOY_GITHUB_MENTION_TRIGGER`, `ENVOY_REVIEWER_APP_ID` | `mentionTrigger`, `reviewerAppId`, with `github` |
| `ENVOY_VERDICT_APP_ID` | `verdictAppId`, with `github`, only when given |

ECS injects its secrets from their ARNs: `ENVOY_GITHUB_WEBHOOK_SECRET` with `github`,
`ENVOY_SLACK_SIGNING_SECRET` with `slack`, `ENVOY_API_TOKEN`, and `NATS_NKEY_SEED` with
`seedSecretArn`.

Each alarm pages the alarm topic (`alarmTopicArn`, or `<N>-alarms`) on one matching line in five minutes (`Sum` over 300 s at least 1,
missing data not breaching) and sends the OK transition there too, so the channel sees the signal
stop: `<N>-publish-failure` (a JetStream publish that did not complete), `<N>-webhook-refused` (a
delivery NATS can never take, answered 422; also a held CI refusal, a run or suite that names no
pull request refused by a record of its commit that it would take past its bound, logged and
counted the same way, though the refusal alone does not fail the delivery),
`<N>-reconnect-hooks-stalled` (a KV watch rebuild that
has not succeeded for a minute after a NATS reconnect, so the listener's caches serve what they
last held and `/healthz` answers 200 `degraded`; or, in the fixed consumer naming mode, a read of
the cutover marker that keeps failing after the rebuild, which `/healthz` names as the `cutover
marker read` with its bucket and key), `<N>-stream-subject-dropped` (a start that
dropped another deployment's overlapping stream subject), `<N>-durable-refused` (a start that
refused its durable consumer, or whose NATS grant refused the durable's read, create or update),
`<N>-subscribe-exhausted` (a start that gave up binding its durable subscription),
`<N>-interest-row-held` (a rebuild of a session consumer's filter that found the session's
interest row missing while the session is not gone, so the consumer keeps the filter it had and
skips no followed-topic message; the hold ends within two heartbeats, or when the session is
gone), `<N>-handover-pending` (a role handover that copies nothing because the replaced
session has no known-session record while its subject holds unread messages, or its mail check
times out or returns `bus.ErrUnreadableSubject` while the parent context remains active:
messages wait until the handover record ends after the stream's retention or the replaced
session registers again as the successor's principal, and the successor was told once) and
`<N>-bucket-missing` (a missing required copied bucket is logged every 30 seconds, so the alarm
holds until the operator creates it with [`envoy-infra buckets create`](buckets.md)).
For `envoy_known_sessions`, a WARN is logged once per start:
`listener KV bucket is missing; the listener serves without it ...` if it is lost while the
listener runs, or `the known-session bucket is not open ...` with `bucket is missing` in `error`
if it is missing at startup.
That WARN raises the alarm for one five-minute period; it clears even while the bucket stays missing.
`<N>-interest-row-held` stays raised while the listener holds any session: it logs the line at the
held rebuild and again each minute for each session it still holds. A re-check each minute drops a
session once the buckets' leaders show its row stored or the session gone, and a relay restart of
the session drops it once the interest bucket's leader shows its row stored. Read the session's
registration errors and the interest bucket's health.
Holds across many sessions at once mean `envoy_interests` lost rows (a restore, an expiry,
damage). During a rolling release a listener of the earlier build still deletes a session's row at
a deregistration (an unsubscribe of every topic, or `DELETE /v1/interests/<session_id>`), so a
session such a listener deregistered holds its rebuilds on a listener of this build until its next
registration writes the row, or, for a session that stopped with no clean stop, until it is gone.
`<N>-handover-pending` stays raised while the handover waits: each five-minute handover pass that
finds the mail waiting logs the line again, naming `role`, `previous_session_id`, `session_id`,
`record_ends_at`, when the handover record ends, and `mail_check`, `found mail`.
A pass whose mail check times out or returns `bus.ErrUnreadableSubject` while the parent context remains active logs the line too, with `mail_check` `did not finish`, since mail may wait.
Each five-minute pass repeats the line on either check failure while its parent remains active, whether or not the subject holds mail; other immediate read errors return without that alert.
Find why `envoy_known_sessions` lost the replaced session's record, and write no known-session record by hand: nothing verifies that a written copy is the session's last registration.
`<N>-publish-failure` and `<N>-webhook-refused` count a GitHub delivery's
first failure or refusal in each listener task: a later one of the same delivery, such as each of
the redeliveries Dispatch's sweep asks for over 72 hours, is logged
`redelivery <delivery>: <action> refused` (or `failed`), which no filter counts, so one delivery
pages once per task, and again after a restart. A held CI refusal alone does not fail its
delivery, so the refusal is counted once. A later failure of the same delivery, such as a failed
envelope publish, still answers it 503 and Dispatch asks for it again; the refusal it meets then
is logged with the `redelivery` prefix and not counted. A later delivery that the same record
refuses is a new delivery, counted again. Each description names `logGroupName` as the log
to read, and assumes the wiring of the deployment the alarms were written for: that GitHub
deliveries come from Dispatch's GitHub App (`legion-envoy`), whose redelivery sweep retries them,
and that Slack retries an event three times.
A listener fed otherwise pages the same way, with descriptions that overstate what is retried.
CloudWatch takes an alarm description of at most 1,024 characters, so the component refuses a
`logGroupName` over 100 characters, a length every description fits with
(`reconnect-hooks-stalled`'s, the longest, leaves room for a few more), and one that would still
make any of these descriptions longer, naming the alarm, before it registers anything.

Its outputs are `serviceArn`, `serviceName`, `logGroupName`, `taskDefinitionArn`, `internalUrl`,
`http://<cloudMapServiceName>.<cloudMapNamespaceName>:9020`, what it runs on (`vpcId`, `subnetIds`,
`securityGroupId`, `clusterArn`, `cloudMapNamespaceId`, `cloudMapNamespaceName`,
`executionRoleArn`, `taskRoleArn`), `apiTokenSecretArn`, the token's secret, yours or the one
it made, and `alarmTopicArn`, the topic its alarms page, yours or the one it made.

### `aws:WebhookListener`'s inputs

| Input | Default | What it is |
| --- | --- | --- |
| `machineId` | required | `ENVOY_MACHINE_ID`, the listener's name. It names the durable consumer `listener-<machineId>` and queue group `envoy-listener-<machineId>`; an interior ordinary space becomes a hyphen in both names, and a `.`, `*`, `>`, `/` or `\` becomes `%` and two hex digits. |
| `natsUrls` | required | The NATS servers. May come from another resource as an output of the whole list, such as `nats.internal_url.apply(lambda url: [url])`. |
| `image` | required | The listener image, such as `ghcr.io/cybermonklabs/legion/envoy@sha256:<digest>`. |
| `region` | the provider's | The container's `awslogs-region`. |
| `apiTokenSecretArn` | `<N>-api-token` | The secret holding the listener's API token. Both token inputs or neither. |
| `apiTokenSecretVersionId` | with `apiTokenSecretArn` | The token's secret version. The component only orders the task definition after it, so pass your `SecretVersion`'s `versionId` output: a literal orders nothing. |
| `seedSecretArn` | unset | The secret holding the seed of the NATS user the listener connects as. Unset, it connects with none. Refused beside `natsAudience`. |
| `natsAudience` | unset | The audience the listener's STS token carries, the NATS auth service's `natsAudience`: the listener connects through the auth service as its task role, with the token file its writer keeps. Name a `taskRoleArn` made first, so the auth service's `natsServices` can name it. |
| `natsServiceNames` | with `natsAudience` | `aws:SecretsBroker`'s `natsServiceNames` output, the services its auth service admits. Required with `natsAudience` and refused without it. It must hold `webhook-listener/<machineId>` for a listener that takes GitHub's webhooks, and `listener/<machineId>` for one with no webhook; a preview fails otherwise ([The auth service](aws-roles.md#the-auth-service)). |
| `natsProvisioned` | unset | `aws:RoleService`'s `natsProvisioned` output: the service starts after the provisioning job. |
| `webhooks` | required | The webhooks the listener serves: `["github", "slack"]`, or `[]` for none. With `[]` the container carries no webhook's setting or secret, and the listener mounts no webhook route. This version takes no other list. |
| `githubWebhookSecretArn`, `reviewerAppId`, `mentionTrigger` | with `github` | Required while `webhooks` lists `github`, refused while it does not. `reviewerAppId` stays required beside `verdictAppId`: an earlier listener requires `ENVOY_REVIEWER_APP_ID` whatever `ENVOY_VERDICT_APP_ID` holds, so a rollback to one needs it. |
| `verdictAppId` | optional, with `github` | The verdict App: the listener records a `tester` or `architect` check run only from it and no `legion-verdict` run from any App, and leaves its own check suites out of the CI record. Not given, the listener reads `reviewerAppId`'s `ENVOY_REVIEWER_APP_ID` in its place. Written only when given; refused blank, refused when it is not a GitHub App id (a whole number above 0 with no leading zero), and refused while `webhooks` does not list `github`. Give Dispatch the listener's verdict App id, this input or `reviewerAppId` where this is not given (`envoy-infra:gcp:Dispatch`'s `verdictAppId`, or `DISPATCH_VERDICT_APP_ID`), so Dispatch's CI reconcile pass accepts the same App's `tester` and `architect` check runs as the listener. |
| `slackSigningSecretArn` | with `slack` | Required while `webhooks` lists `slack`, refused while it does not. |
| `clusterArn` | `<N>-cluster` | The ECS cluster. |
| `executionRoleArn`, `executionRoleName` | `<N>-execution-role` | The execution role's ARN and name, which the read policies attach to: both or neither. |
| `taskRoleArn` | `<N>-task-role` | The task role. |
| `permissionsBoundaryArn`, `iamPath`, `namePrefix` | none, `/`, none | As for `aws:NatsService`. |
| `subnetIds` | the component's network | The task's subnets. Given without `vpcId`, the VPC is the first subnet's, read through your provider. |
| `vpcId` | the first subnet's | The VPC the component makes its group and namespace in; only with `subnetIds`. |
| `securityGroupId` | `<N>-sg` | The listener task's group. Needs `subnetIds`. |
| `clients`, `ingressCidrBlocks`, `ingressFromVpcCidr` | none, none, `false` | Sources admitted to a made task group, as for `aws:NatsService`. Include the load balancer's group if it reaches the listener. |
| `ecsExec` | `false` | Turn on ECS Exec and its made task role's channel policy. |
| `targetGroupArn` | none | Your load balancer's target group: required while `webhooks` lists one, optional with `[]`. Needs `subnetIds` in the target group's VPC. |
| `cloudMapNamespaceId`, `cloudMapNamespaceName`, `cloudMapServiceName`, `cloudMapServiceLogicalName` | as for `aws:NatsService` | As for `aws:NatsService`, except that a private namespace you name needs your `subnetIds` alone: the listener reads their VPC when `vpcId` is unset. |
| `family`, `cpu`, `memory` | `<N>`, `256`, `512` | The task definition's family and size. |
| `platformVersion` | unset | The service's Fargate platform version, set only when given. |
| `logGroupName`, `logRetentionDays` | `/ecs/<N>`, `30` | The log group, which the filters read and the alarms' descriptions name. `logGroupName`, given or `/ecs/<N>`, is at most 100 characters, since each alarm's description names it and CloudWatch takes at most 1,024 characters for one; the component refuses a longer one. |
| `listenHost` | `0.0.0.0` | `ENVOY_LISTEN_HOST`. The listener binds `127.0.0.1` when it is blank, where the target group cannot reach it, so a blank one is refused. |
| `natsReplicas` | `1` | `ENVOY_NATS_REPLICAS`, from 1 to 5: the deployment's replica count. The listener creates the `ENVOY_NOTIFICATIONS` stream and each bucket it opens that it keeps no copy of with this many copies. `envoy-infra buckets create` makes the copied buckets, with this many copies when the variable is set for it or `--replicas` says so. The listener raises the stream and every bucket it opens to this count when it finds fewer copies, at start and every 30 seconds after. Every Envoy program of the deployment carries the same value. More than 1 needs a clustered NATS; `aws:NatsService` runs one server. |
| `senderMessagesPerMinute` | unset | `ENVOY_SENDER_MESSAGES_PER_MINUTE`, from 1 to 60000: how many messages one agent session may send through the listener in a minute. Unset, there is no limit. See [The listener's sender limit](listener-tuning.md). |
| `senderMessageBurst` | unset | `ENVOY_SENDER_MESSAGE_BURST`, at least 1 and only with `senderMessagesPerMinute`: how many of those messages one session may send at once. Unset, it equals the rate. |
| `alarmTopicArn` | `<N>-alarms` | The SNS topic the alarms page and clear on. |
| `alarmTopicEncryption` | `key` | Without `alarmTopicArn`: `key` encrypts the topic under `<N>-alarms-key`; `none` keeps it unencrypted. Refused beside `alarmTopicArn`. See [Safe defaults](#safe-defaults). |
| `administrators` | the identity applying the stack | `aws:PrincipalArn` patterns of the administrators of keys the listener makes. Each entry must start with `arn:`. Name every identity that applies or refreshes the stack before the first apply. Refused with `alarmTopicArn` or `alarmTopicEncryption: "none"`, which make no key. |
| `baseTags`, `metricNamespace` | `{}`, `Envoy/<N>` | As for `aws:NatsService`. |
| `natsServiceArn` | unset | The NATS service's ARN. The component only orders its ECS service after it, so the listener rolls out after NATS, which by then holds the key the listener presents: pass the `NatsService`'s `serviceArn` output, not a literal. Unset, nothing orders the two. |
| `adopt` | `false` | See [Moving an existing deployment onto them](#moving-an-existing-deployment-onto-them). |

### What the AWS components refuse

Each component refuses these before it registers anything, with an error naming the component and
the input:

- Either, first: a name, or any plain string input, that holds an nkey seed of any type and in any
  spelling (`bus.HoldsSeed`), named by its path (`authorization.users[1].name`, `tailnetTags[1]`,
  `baseTags[env]`, or `a key of baseTags`) and never quoted, as `<path> holds an nkey seed (not
  echoed)`. Every one of them reaches a refusal, a registered name, tag or alias, a resource's
  inputs or the container definitions. An authorization's `nkey` is such an input too, and core
  also refuses any nkey that is not a user public key without quoting it.
- Either, with a named network and no named task group: none of `clients`, `ingressCidrBlocks`
  or `ingressFromVpcCidr` given.
- Either, with a named `securityGroupId`: any of `clients`, `ingressCidrBlocks` or
  `ingressFromVpcCidr`, since the operator configures the named group.
- `aws:NatsService`: a `configHeader` or `configPath` missing while `authorization` is given (an
  empty `configPath` counts as missing) or given while it is not, each checked before the
  authorization; then, as `StartScript` checks them (see
  [NATS authorization](nats-authorization.md)), an `authorization` it refuses, a `serverArgs` entry
  that sets nats-server's `-c`, `-config`, `-user`, `-pass`, `-auth`, `-cluster`,
  `-cluster_listen` or `-routes`, and a `configHeader` line holding a line break; a `noAuthUser`
  beside `callout`, since a client presenting no credential would become that user without the
  auth service seeing it; a `vpcId` or
  `securityGroupId` without `subnetIds`, and `subnetIds` without `vpcId`; one namespace input
  without the other; an empty `tailnetTags`; then the role settings below; a `baseTags` holding
  `service`.
- `aws:WebhookListener`: a `logGroupName` over 100 characters, which each alarm's description
  names; a `webhooks` not given at all (give `[]` for a listener with no webhook);
  a webhook's input missing while `webhooks` lists it (a blank `reviewerAppId` or `mentionTrigger`
  counts as missing) or given while it does not, each input checked before the list; then a
  `webhooks` other than `[]` or exactly `["github", "slack"]`, then a `senderMessagesPerMinute`
  outside 1 to 60000, a `senderMessageBurst` below 1 or one without `senderMessagesPerMinute`; an
  empty `machineId`, one with leading or trailing whitespace, or one holding `%`, a control
  character, or whitespace other than an interior ordinary space, or one whose durable
  `listener-<machineId>` is over 255 bytes, each escape counted as three; a `listenHost` holding
  a control character; a `listenHost` of whitespace alone; a `natsReplicas` below 1 or above 5; a
  `webhooks` that lists one without `targetGroupArn`; a `vpcId` without `subnetIds`, and a
  `securityGroupId` or `targetGroupArn` without `subnetIds`; one of the token's two inputs, of `executionRoleArn` and
  `executionRoleName`, or of the namespace's two without the other; an `alarmTopicEncryption`
  other than `key` or `none`, or one beside `alarmTopicArn`; `administrators` beside
  `alarmTopicArn` or `alarmTopicEncryption: "none"`, or an entry not starting with `arn:`; a
  `natsAudience` that is empty or holds a space or a control character, or one beside
  `seedSecretArn`, since the listener connects with one credential; `natsAudience` without
  `natsServiceNames`, or the reverse, and a `natsServiceNames` in which the listener's machine id
  has not the kind that its `webhooks` take; then the role settings below; a `baseTags` holding `service`.
- Either, of the role settings: `permissionsBoundaryArn`, `iamPath` or `namePrefix` given while both
  roles are named, so no role would take it; an `iamPath` that does not start and end with `/` or
  is over 512 characters; a `namePrefix` over 38 characters or holding a character a role name does
  not take; and, without a `namePrefix`, a component name too long for the roles the component
  makes, since Pulumi names each of those from the logical name and 8 more characters and a role
  name takes 64: 41 characters with an execution role, 46 with the task role alone.
- Either, of the Cloud Map names it derives from the component's name: a component name over the 63
  characters a DNS label takes, when `cloudMapServiceName` is unset (the service's name) or no
  namespace is named (the first label of `<N>.internal`). `namePrefix` shortens neither.
- `aws:WebhookListener`, of the log group it derives from the component's name: a component name
  over 95 characters while `logGroupName` is unset, since `/ecs/<N>` would exceed the 100-character
  bound.
- Either, without an `aws` provider, and the listener, without a `random` provider while it makes
  its API token (see [Providers and transformations](#providers-and-transformations)).

`natsUrls` may come from another resource, so the listener checks it when the container's
definitions are computed, at preview unless it is not known until the update: it refuses an empty
list, and a URL that is blank, holds a comma or holds a control character. An optional secret ARN
that is given but resolves to no value is refused the same way. Every input that takes an output,
the secret ARNs included, is refused once it resolves to a value holding a seed, naming its path,
so no child is registered with it.

### Inputs that take an output

The inputs a program takes from its other resources are Pulumi inputs: the IDs, ARNs and names of
your resources, `permissionsBoundaryArn`, the optional secret ARNs, `natsUrls`, each element of
`subnetIds`, and each `clients` entry's `securityGroupId`. Every other
input takes a value the program knows when it runs, and the plugin refuses another resource's
output there, naming the input, before the component registers anything. The schema marks those
inputs `plain`, but only partly: pulumi-go-provider's inference marks a list's or a map's elements
and not the list or map, and nothing in an object type. So a generated SDK takes an output for
`authorization`, `configHeader`, `serverArgs`, `tailnetTags`, `webhooks` and `baseTags`, and the
plugin refuses it:

```text
envoy-infra:aws:NatsService resource 'example-nats' has a problem: failed to copy inputs for example-nats (envoy-infra:aws:NatsService): copying input "configHeader": expected destination type to implement pulumi.Input or pulumi.Output, got []string
```

Pass `subnetIds` as one entry per subnet. Each entry may be an ID or an output.
The NATS service and webhook listener require that form.
Dispatch and SecretsBroker also accept one output containing the whole list if the list is known in preview, as with an existing stack reference.
Each entry retains the list's dependencies and secrecy. An empty list or a whole list unknown in preview is refused.
Each `clients` entry has a plain `key` and a `securityGroupId` that may be an output.

### Secrets

The components take each secret you hold as the ARN of a Secrets Manager secret you declare: the
NATS user's seed, the webhook secrets and the tailnet OAuth client, and the listener's API token
when you give it. No such value passes through their inputs: ECS injects each into its container
from the ARN. The one value a component makes is the listener's API token, when you give none: a
random token in Pulumi state, as a secret, and in the secret `<N>-api-token`, whose ARN the
`apiTokenSecretArn` output names, so a client of the listener reads it from there.

An execution role the component makes reads exactly the secrets its task injects: its policy names
each ARN you give, as given. So give each secret's full ARN, with the six characters Secrets Manager
adds after its name (`…:secret:example/envoy/tailnet-oauth-AbCdEf`). A partial ARN matches no secret,
and the task does not start. An execution role you name gets the listener's policies on the token
and, with `seedSecretArn`, the seed; it must already be able to read the others: the tailnet OAuth
client and the GitHub and Slack secrets.

An execution role a component makes is allowed `secretsmanager:GetSecretValue` on each secret you
pass by ARN, and no KMS action. That is enough for a secret under the AWS-managed
`aws/secretsmanager` key, which is Secrets Manager's default. A secret under a customer-managed key
also needs `kms:Decrypt` on that key, and nothing in a component's inputs grants it: ECS then cannot
inject the secret and the task does not start. Give it in the key's policy, which alone suffices for
a role of the same account: a statement that allows `kms:Decrypt` to the execution role, with
`kms:ViaService` `secretsmanager.<region>.amazonaws.com`. Name the role by its ARN, which
`aws:Dispatch` and `aws:SecretsBroker` give it from `namePrefix` and the component's name, or by
`aws:PrincipalArn` matching the name prefix the role is made with, since `aws:NatsService` and
`aws:WebhookListener` add a random suffix to it; or, for those two, name an `executionRoleArn` that
can decrypt. The same holds for an `existingDatabase`'s or `existingDatabaseServer`'s master secret.
With `permissionsBoundaryArn` set, the boundary must allow `kms:Decrypt` too, since a boundary limits
what a key policy grants the role. A secret in another account needs the secret's resource policy
to grant the role as well, and the key's account must grant it the key: a grant on the key works
for the role a component makes, whose ARN is the `executionRoleArn` output; an identity policy on
the key needs a role you name (`aws:NatsService`, `aws:WebhookListener`) or a policy of your own on
the role the component makes (`aws:Dispatch`, `aws:SecretsBroker`, whose execution roles have fixed
names).

For the Aurora master key `aws:Dispatch` makes, a boundary must also allow the bootstrap execution
role's `kms:Decrypt` on that key.

### Names

The components hold no deployment's names. Each child's logical name comes from the component's
name, the Cloud Map services' from `cloudMapServiceLogicalName` and the NATS filters' from
`metricFilterLogicalNamePrefix`; physical names, tags, metric namespaces and the configuration's
header lines are inputs, each derived from the component's name when it is unset. What Envoy fixes stays fixed in the component: the ports, the containers'
names, commands and health checks, the volumes and mount paths, the sidecar's script, the filters'
patterns and the alarms' shape and text.

The AWS provider normalises the order and whitespace of a task definition's
`containerDefinitions`, but compares each string in them byte for byte. The components write the
container definitions as Python's `json.dumps` writes them, and the start script, the sidecar's
script and the health checks exactly as the deployment they were written for writes them, so that
deployment's task definitions preview as `same` once it moves onto them.

### Providers and transformations

Each component creates its resources with the `aws` provider you pass it in its `providers`
option, at the version and with the configuration you give it, and never falls back to a default
provider of the plugin's own SDK version. A listener that makes its API token also needs a `random`
provider there, for the token's `RandomPassword`. Without the provider it needs, a component fails
before it registers anything:

```text
envoy-infra:aws:NatsService needs a "aws" provider in its providers option
```

For `aws:NatsService`, select the [corrected AWS provider](../README.md#the-consumer-contract) on that registration with its version and `pluginDownloadURL`.
The component neither replaces the consumer's provider nor selects a binary for it.

A component's children are registered by the plugin, not by your program. `protect` on the
component reaches each of them, since a child inherits it, and so does a resource transform:
`transforms` in the component's options, or one your program registers with
`register_resource_transform` in Python (`ctx.RegisterResourceTransform` in Go). A stack
transformation registered with the legacy API (`transformations`, `register_stack_transformation`)
runs only on your program's own resources, so write an option meant for a child, such as
`retainOnDelete` before a hand-over, with `transforms` or `register_resource_transform`, or on the
component. A role's permissions boundary and path need no transform: `permissionsBoundaryArn` and
`iamPath` set them on every role the component makes.

#### Reads through your provider

A component reads through the `aws` provider you pass, at every preview and update, only what an
unset input needs: the provider's region (`aws:index/getRegion`, no AWS call) without `region`;
the Availability Zones (`ec2:DescribeAvailabilityZones`) when it makes its network; a named VPC's
CIDR (`ec2:DescribeVpcs`) when it makes a security group in it; for the listener given
`subnetIds` without `vpcId`, the first subnet's VPC (`ec2:DescribeSubnets`), which its `vpcId`
output needs, so that listener reads it on every preview; for the listener making an encrypted
alarm topic, the applying identity and account (`sts:GetCallerIdentity`): its key's policy always
uses the account, and uses the identity when `administrators` is unset; and, for `aws:EventStore`,
its named subnet's Availability Zone (`ec2:DescribeSubnets`) without `availabilityZone`, which its
data volume is made in, and, without `amiId`, its instance type's architectures
(`ec2:DescribeInstanceTypes`) and the latest Amazon Linux 2023 AMI of that architecture
(`ssm:GetParameter` of AWS's public parameter
`/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-<arm64 or x86_64>`), so a store
given its network, zone, AMI and region reads nothing. A read-only preview role must be allowed
these calls. A subnet that another resource's output gives, unknown at a preview, leaves the VPC
unknown rather than failing.

### Moving an existing deployment onto them

With `adopt: true`, each child gets an alias to the root-level resource of its own name and type,
with no parent, so Pulumi moves that resource's state onto the child instead of deleting one and
creating the other. The move changes nothing in AWS only when:

- each child's logical name is the existing resource's: the component's name, and
  `cloudMapServiceLogicalName` and `metricFilterLogicalNamePrefix`, reproduce the existing names;
- `subnetIds` lists the subnets in their existing order, since subnet `<i>`'s mount targets are
  `<N>-efs-mt-<i>` and `<N>-tsnet-efs-mt-<i>`;
- every piece the deployment runs on is named: an input left out makes a new piece (a network, a
  group, a cluster, a role, a namespace, a token or a topic), which the preview shows as a create;
- every input reproduces the existing resources, the container definitions byte for byte;
- the `aws` provider you pass is configured exactly as the one that manages them now. Moving a
  resource from the default provider to an explicit one is decided by the explicit provider's diff
  of its configuration, so give it every setting the default provider has, its region included.
  The preview then also creates that provider, which exists only in Pulumi state.

[Check the move with a Pulumi preview](pulumi-adoption.md).

### Moving back

The move is one-way. After an update with `adopt: true`, the stack's state holds only the
children, so a program that drops the component and declares the old root-level resources again
plans to create each of them and delete each child, both EFS file systems included. To move back,
either:

- give each root-level resource an alias to its child: the same name and type, with the component
  as its parent (in Python, `pulumi.Alias(parent="<the component's URN>")`); or
- move the children's state out and back with `pulumi state move`: to a scratch stack, where each
  becomes a root-level resource, then back to the stack. Moving them within one stack
  (`--source` and `--dest` the same) removes them from its state.

Prove either with a preview, as for the move onto the components. Until you no longer need a way
back, set `protect` on the component: each child inherits it, so Pulumi refuses to delete one.
Before the move back, unprotect the component alone (`pulumi state unprotect <its URN>`), so the
update can delete it from state.

### Python example

Two programs: one that names nothing it need not, and one that names every piece. The `example-*`
values and the `*.internal.example` hosts stand for your own.

#### The defaults

The NATS service makes the shared network, cluster and private namespace.
The listener takes them from the NATS service's outputs.
Dispatch and SecretsBroker use the same network and serve on the tailnet.
Dispatch reaches the NATS and listener ports through its `peers` rules.

```python
import pulumi
import pulumi_aws as aws
import pulumi_command as command
import pulumi_random as random
import sjawhar_envoy_infra as envoy_infra

region = pulumi.Config("aws").require("region")

aws_provider = aws.Provider(
    "envoy-aws",
    region=region,
    opts=pulumi.ResourceOptions(
        version="<aws version>",
        plugin_download_url="https://github.com/cybermonklabs/legion/releases/download/envoy-infra-aws-v${VERSION}",
    ),
)
random_provider = random.Provider("envoy-random")
command_provider = command.Provider("envoy-command")
components = pulumi.ResourceOptions(providers=[aws_provider, command_provider, random_provider])
tailnet_oauth = f"arn:aws:secretsmanager:{region}:000000000000:secret:example/envoy/tailnet-oauth-AbCdEf"

nats = envoy_infra.aws.NatsService(
    "example-nats",
    nats_image="example.registry/nats@sha256:<digest>",
    tailscale_image="example.registry/tailscale@sha256:<digest>",
    tailnet_hostname="example-bus",
    tailnet_tags=["tag:example-bus"],
    tailnet_client_secret_arn=tailnet_oauth,
    opts=components,
)

listener = envoy_infra.aws.WebhookListener(
    "example-listener",
    machine_id="example-fargate",
    nats_urls=nats.internal_url.apply(lambda url: [url]),
    image="example.registry/envoy@sha256:<digest>",
    webhooks=[],
    vpc_id=nats.vpc_id,
    subnet_ids=[nats.subnet_ids[0], nats.subnet_ids[1]],
    # This keeps today's rule, which admits the listener's port from the whole VPC. To admit only
    # named callers, give clients or ingress_cidr_blocks instead; see "Safe defaults" above. A
    # stack built from the earlier example keeps this line, not an ingress_cidr_blocks entry equal
    # to the VPC CIDR: AWS refuses that new rule as a duplicate of the rule it replaces.
    ingress_from_vpc_cidr=True,
    cluster_arn=nats.cluster_arn,
    cloud_map_namespace_id=nats.cloud_map_namespace_id,
    cloud_map_namespace_name=nats.cloud_map_namespace_name,
    nats_service_arn=nats.service_arn,
    opts=components,
)

subnet_ids = [nats.subnet_ids[0], nats.subnet_ids[1]]

dispatch = envoy_infra.aws.Dispatch(
    "example-dispatch",
    image="example.registry/envoy@sha256:<digest>",
    nats_url=nats.internal_url,
    envoy_url=listener.internal_url,
    envoy_api_token_secret_arn=listener.api_token_secret_arn,
    tailnet=envoy_infra.aws.DispatchTailnetArgs(
        image="example.registry/tailscale@sha256:<digest>",
        client_secret_arn=tailnet_oauth,
        tags=["tag:example-dispatch"],
        hostname="example-dispatch",
        dns_name="example-dispatch.example-tailnet.ts.net",
    ),
    vpc_id=nats.vpc_id,
    subnet_ids=subnet_ids,
    peers=[
        envoy_infra.aws.DispatchPeerArgs(key="nats", security_group_id=nats.security_group_id, port=4222),
        envoy_infra.aws.DispatchPeerArgs(key="envoy-listener", security_group_id=listener.security_group_id, port=9020),
    ],
    opts=components,
)

broker = envoy_infra.aws.SecretsBroker(
    "example-secrets",
    image="example.registry/envoy@sha256:<digest>",
    tailnet=envoy_infra.aws.SecretsBrokerTailnetArgs(
        image="example.registry/tailscale@sha256:<digest>",
        client_secret_arn=tailnet_oauth,
        tags=["tag:example-secrets"],
        hostname="example-secrets",
        dns_name="example-secrets.example-tailnet.ts.net",
    ),
    vpc_id=nats.vpc_id,
    subnet_ids=subnet_ids,
    opts=components,
)

pulumi.export("natsUrl", nats.internal_url)
pulumi.export("listenerUrl", listener.internal_url)
pulumi.export("apiTokenSecretArn", listener.api_token_secret_arn)
pulumi.export("dispatchUrl", dispatch.url)
pulumi.export("brokerUrl", broker.broker_url)
```

The program names the NATS service's two private subnets one by one.
The NATS and listener URLs are private to that network.
The Dispatch and broker URLs are on the tailnet.

#### Every piece named

A program running both components on its own network, cluster, roles and namespace, with its own
API token; each string standing for one of your network's, cluster's, roles' or load balancer's
resources would be that resource's output:

```python
import pulumi
import pulumi_aws as aws
import sjawhar_envoy_infra as envoy_infra

config = pulumi.Config()
region = pulumi.Config("aws").require("region")

aws_provider = aws.Provider(
    "envoy-aws",
    region=region,
    opts=pulumi.ResourceOptions(
        version="<aws version>",
        plugin_download_url="https://github.com/cybermonklabs/legion/releases/download/envoy-infra-aws-v${VERSION}",
    ),
)
components = pulumi.ResourceOptions(providers=[aws_provider])

arn = f"arn:aws:secretsmanager:{region}:000000000000:secret:example/envoy/"
cluster_arn = f"arn:aws:ecs:{region}:000000000000:cluster/example-cluster"
execution_role_arn = "arn:aws:iam::000000000000:role/example-execution"
task_role_arn = "arn:aws:iam::000000000000:role/example-task"
subnet_ids = ["subnet-0example0000000a", "subnet-0example0000000b"]
base_tags = {"project": "example-project", "env": "example-env"}

api_token = aws.secretsmanager.Secret("example-api-token", name="example/envoy/api-token")
api_token_version = aws.secretsmanager.SecretVersion(
    "example-api-token-version",
    secret_id=api_token.id,
    secret_string=config.require_secret("apiToken"),
)

nats = envoy_infra.aws.NatsService(
    "example-nats",
    authorization=envoy_infra.aws.AuthorizationArgs(
        users=[
            envoy_infra.aws.UserArgs(
                name="example-listener",
                nkey="UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO",
                publish=envoy_infra.nats.RulesArgs(allow=[">"]),
                subscribe=envoy_infra.nats.RulesArgs(allow=[">"]),
                has_seed=True,
            ),
        ],
    ),
    config_header=["Rendered by envoy-infra.", "Public keys only."],
    server_args=["--jetstream", "--store_dir", "/data", "--port", "4222", "--http_port", "8222"],
    config_path="/tmp/nats-server.conf",
    nats_image="example.registry/nats:<tag>",
    tailscale_image="example.registry/tailscale:<tag>",
    tailnet_hostname="example-bus",
    tailnet_tags=["tag:example-bus"],
    tailnet_client_secret_arn=arn + "tailnet-oauth",
    region=region,
    vpc_id="example-vpc",
    subnet_ids=subnet_ids,
    security_group_id="example-nats-sg",
    cluster_arn=cluster_arn,
    execution_role_arn=execution_role_arn,
    task_role_arn=task_role_arn,
    cloud_map_namespace_id="example-namespace-id",
    cloud_map_namespace_name="example-namespace.internal.example",
    cloud_map_service_name="example-bus",
    cloud_map_service_logical_name="example-nats-cloudmap",
    family="example-nats",
    log_group_name="/ecs/example-nats",
    log_retention_days=30,
    cpu="256",
    memory="1024",
    platform_version="LATEST",
    base_tags=base_tags,
    metric_namespace="example/NATS",
    metric_filter_logical_name_prefix="example-nats",
    opts=components,
)

listener = envoy_infra.aws.WebhookListener(
    "example-listener",
    machine_id="example-fargate",
    nats_urls=nats.internal_url.apply(lambda url: [url]),
    image="example.registry/envoy@sha256:<digest>",
    region=region,
    api_token_secret_arn=api_token.arn,
    api_token_secret_version_id=api_token_version.version_id,
    seed_secret_arn=arn + "nats-nkey-seed-example-listener",
    webhooks=["github", "slack"],
    github_webhook_secret_arn=arn + "github-webhook",
    slack_signing_secret_arn=arn + "slack-signing",
    reviewer_app_id="1234567",
    mention_trigger="@legion",
    cluster_arn=cluster_arn,
    execution_role_arn=execution_role_arn,
    execution_role_name="example-execution",
    task_role_arn=task_role_arn,
    subnet_ids=subnet_ids,
    security_group_id="example-listener-sg",
    target_group_arn=f"arn:aws:elasticloadbalancing:{region}:000000000000:targetgroup/example-hooks/0123456789abcdef",
    cloud_map_namespace_id="example-namespace-id",
    cloud_map_namespace_name="example-namespace.internal.example",
    cloud_map_service_name="example-hooks",
    cloud_map_service_logical_name="example-listener-cloudmap",
    family="example-listener",
    log_group_name="/ecs/example-listener",
    log_retention_days=30,
    cpu="256",
    memory="512",
    listen_host="0.0.0.0",
    nats_replicas=1,
    alarm_topic_arn=f"arn:aws:sns:{region}:000000000000:example-alarms",
    base_tags=base_tags,
    metric_namespace="example/EnvoyListener",
    nats_service_arn=nats.service_arn,
    opts=components,
)

pulumi.export("natsUrl", nats.internal_url)
pulumi.export("listenerUrl", listener.internal_url)
```

With `aws:region` and the secret `apiToken` set, `pulumi preview` plans `+ 47 to create`: the stack,
the explicit provider, the token's secret and version, the two components and their 22 and 19
children. Its outputs are `natsUrl: "nats://example-bus.example-namespace.internal.example:4222"`
and `listenerUrl: "http://example-hooks.example-namespace.internal.example:9020"`.

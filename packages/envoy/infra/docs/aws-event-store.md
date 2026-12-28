# aws:EventStore

[Envoy infrastructure](../README.md)

`envoy-infra:aws:EventStore` runs Legion's event store on AWS: ClickHouse and its bus reader on
one EC2 instance, with ClickHouse's data on a gp3 EBS volume that outlives the instance. It runs
the files `gcp:EventStore` runs, which the cloud-neutral `eventstore` package renders: ClickHouse
Keeper inside the server, the `events` database with the Replicated engine, access entities in
replicated storage, and the four logins, so the store meets "What a deployment must provide" in
`packages/envoy/internal/dispatch/telemetry/REFERENCE.md`. The bus reader is Redpanda Connect on
Legion's own configuration (`eventstorewire.ReaderNkeyConfig`), signing in to NATS with an nkey seed.
It needs an `aws` and a `random` provider in its `providers` option.

An instance and a volume, rather than a Fargate task: ClickHouse keeps its parts on a block
device, and Fargate's only storage that outlives a task is EFS, which ClickHouse does not support
for its data.

### What it deploys

A store named `<N>` registers, each a child of the component:

| Resource | Type | What it is |
| --- | --- | --- |
| `<N>-vpc` and the rest of the network | `aws:ec2/*` | Without `vpcId` and `subnetId`, as for `aws:NatsService`; the instance runs in private subnet 0. |
| `<N>-sg`, `<N>-sg-ingress-<port>-client-<key>`, `<N>-sg-ingress-<port>-cidr-<block>`, `<N>-sg-egress` | `aws:ec2/securityGroup:SecurityGroup`, `aws:ec2/securityGroupRule:SecurityGroupRule` | The instance's group: ClickHouse's HTTP port 8123 and native port 9000 from each of `clients` and `ingressCidrBlocks`, and nothing else, not even the VPC; egress to any IPv4 address, for the image pulls, the secrets, the logs and NATS. |
| `<N>-nats-ingress` | `aws:ec2/securityGroupRule:SecurityGroupRule` | With `natsSecurityGroupId`: NATS's client port 4222 on that group, from the store's. |
| `<N>-eni` | `aws:ec2/networkInterface:NetworkInterface` | The instance's network interface, in its subnet with its group. It outlives the instance, so its address, and `httpUrl`, stay the same when the instance is replaced. |
| `<N>-data` | `aws:ebs/volume:Volume` | ClickHouse's data: gp3, encrypted, `diskSizeGb`, in the subnet's Availability Zone. Protected, and kept in AWS when the component no longer declares it (`retainOnDelete`). |
| `<N>-<login>-password-value`, `<N>-<login>-password`, `<N>-<login>-password-version` | `random:index/randomPassword:RandomPassword`, `aws:secretsmanager/secret:Secret`, `aws:secretsmanager/secretVersion:SecretVersion` | For each of the logins `schema` (`legion_schema`), `connect` (`legion_connect`, the reader's), `read` (`legion_read`) and `dispatch` (`legion_dispatch`): a password of 32 letters and digits, and the secret holding it. |
| `<N>-log-group` | `aws:cloudwatch/logGroup:LogGroup` | `logGroupName`, kept `logRetentionDays` days: each container's log, in a stream of the container's name. |
| `<N>-instance-role`, `<N>-instance-secrets-read`, `<N>-instance-logs-write`, `<N>-instance-role-policy-0`, `<N>-instance-profile` | `aws:iam/*` | The role the instance runs as: `secretsmanager:GetSecretValue` on `natsSeedSecretArn` and on the `connect` password's secret alone, `logs:CreateLogStream` and `logs:PutLogEvents` on the log group alone, AWS's `AmazonSSMManagedInstanceCore` only with `ssmSessions`, and its instance profile. |
| `<N>-instance` | `aws:ec2/instance:Instance` | `instanceType` on `amiId`, with the interface as its primary one, IMDSv2 alone at one hop, EC2's automatic recovery, an encrypted 20 GiB gp3 root volume, and the user data below. A changed user data replaces it (`userDataReplaceOnChange`), the old instance first. |
| `<N>-data-attachment` | `aws:ec2/volumeAttachment:VolumeAttachment` | The data volume on the instance as `/dev/sdf`. A detach stops the instance first, so ClickHouse shuts down and the filesystem unmounts. |

Each tagged child carries `baseTags` and `service: <N>`; the instance's volumes carry them too.

### The instance

The user data is a cloud-config, gzipped into `userDataBase64`, since the cloud-config alone is
larger than the 16 KiB EC2 takes (`TestEventStoreUserDataMatchesItsGolden` holds it whole;
`aws ec2 describe-instance-attribute --attribute userData` and `base64 -d | gunzip` read it back).
It writes the server's `config.d/legion.xml` and `users.d/users.xml`, the access-sync script, the
reader's configuration and its environment but its ClickHouse password, two scripts and four
systemd units under `/etc/event-store` and `/etc/systemd/system`, then installs Docker, enables
the units and starts them. The users file holds each password's SHA-256 alone, so the user data,
which anyone who may describe the instance reads, holds no password, and is not marked a secret:
a preview shows whether it changes. The units start again at each boot:

- `event-store-data.service` waits up to 10 minutes for the data volume, which Pulumi attaches once
  the instance runs, and mounts it at `/var/lib/event-store`. It formats the volume only when
  `blkid` finds no filesystem on it and the whole volume reads as zeros, as `gcp:NatsHub` formats
  its data disk: the first boot of a new 100 GiB volume reads it for about 14 minutes at gp3's
  baseline throughput before ClickHouse starts. A volume it cannot prove empty or mount cleanly is
  left unformatted and unmounted, and its journal names the reason; the unit tries again 30
  seconds later.
- `clickhouse.service` runs `image` with its data on the volume, publishing 8123 and 9000 on the
  instance's address, refusing to start while the volume is not mounted. Its `{replica}` macro is
  the component's name, which the next instance keeps with the volume.
- `event-store-access-sync.service` runs the access-sync script in the network namespace of the
  server's container, which each start of `clickhouse.service` restarts it in: it makes the
  database `events` before Dispatch's first migration, and reloads the users file once that
  migration has made the roles.
- `event-store-reader.service` runs `readerImage` once the server has started. Before each start it
  reads, as the instance's role, the reader's NATS seed from `natsSeedSecretArn` into a file only the
  reader's user reads, and `legion_connect`'s password into an env file only root reads, both on the
  instance's tmpfs. It reaches ClickHouse by its container's name on the instance's Docker bridge.

Both containers are on that bridge, a hop from the instance metadata service, which answers at one
hop alone, so no container takes the instance's credentials. The instance runs Amazon Linux 2023
on a Nitro type, whose EBS volumes appear as NVMe devices named by the volume's id. A given
`amiId` must be an Amazon Linux 2023 AMI too, since the user data installs Docker with `dnf`.
Without `amiId` the component reads the latest one at each preview and ignores it once the instance
exists, so a new release replaces no instance; set `amiId` to move to a new one.

### Reaching the store

Dispatch applies the event schema over the HTTP port from `aws:Dispatch`'s `eventStore`
(`httpUrl`, `schemaUser`, `schemaPasswordSecretArn`), and, with its optional pair `readUser` and
`readPasswordSecretArn` (`dispatchReaderUser`, `dispatchReaderPasswordSecretArn`), reads the store's
views for the Legion board; a Dispatch without the pair says
`telemetry not configured` where the store's numbers would be. It reaches the port through a
Dispatch `peers` entry naming the store's group (`securityGroupId`, port 8123), which adds the
store's ingress rule and Dispatch's egress rule: Dispatch's task group on a named network has no other
egress to the store. That needs Dispatch on the store's network, which a Dispatch on `tailnet` is
not: it makes its own VPC. `clients` and `ingressCidrBlocks` are for other callers, whose own
groups let them out to ports 8123 and 9000; naming Dispatch's group there too is refused by AWS as
a duplicate of the peer's rule.

The reader reaches NATS at `natsUrls`, as the hub's `clickHouse` user, whose grant reads
ClickHouse's two durables alone ([NATS authorization](nats-authorization.md)): make its seed with
[`envoy-infra seed generate --store aws-secrets-manager`](nats-seeds.md#making-a-seed), give its public
key to the NATS service as a user with `clickHouse: true`, and give the secret's full ARN as
`natsSeedSecretArn`. A NATS service in the same network made by `aws:NatsService` admits its VPC;
in a named network, give `natsSecurityGroupId`, rather than naming the store in the NATS service's
`clients`, which would wait for the store as the store waits for the NATS service's URL. The
reader retries until both durables exist: the listener makes `clickhouse-notifications` at its
start, and `envoy-infra topology apply` makes `clickhouse-ci`.

`legion_read` and `legion_dispatch` are the readers' logins; the component makes no way in for
them but `clients` and `ingressCidrBlocks`.

### Inputs

| Input | Default | What it is |
| --- | --- | --- |
| `image` | required | The ClickHouse server's image, by digest: `clickhouse/clickhouse-server@sha256:<digest>` of the release Legion's store tests run. The instance pulls it with no registry login, so it must be public. |
| `readerImage` | required | Redpanda Connect's image, by digest: `redpandadata/connect@sha256:<digest>`. Public, as `image`. |
| `natsUrls` | required | The NATS servers the reader reads, as for `aws:WebhookListener`. |
| `natsSeedSecretArn` | required | The full ARN of the Secrets Manager secret whose whole value is the seed of the hub's `clickHouse` user. |
| `natsSecurityGroupId` | none | The NATS service's group: the component admits its instance there on 4222. Needs `vpcId` and `subnetId`. |
| `vpcId`, `subnetId` | the component's network | The instance's VPC and subnet, both or neither. |
| `availabilityZone` | the subnet's, read | The subnet's Availability Zone, which the data volume is made in; only with `subnetId`. Given, the component reads no subnet. |
| `clients`, `ingressCidrBlocks` | none | `{key, securityGroupId}` groups and IPv4 CIDR blocks admitted on 8123 and 9000, as for `aws:NatsService`. Unset, the group admits nothing. |
| `instanceType` | `m7g.large` | A Nitro type with at least 8 GiB of memory. |
| `amiId` | the latest Amazon Linux 2023 | An Amazon Linux 2023 AMI of the type's architecture. It may come from another resource of the program, such as a copy of the AMI encrypted under a key of yours; one that resolves to no AMI id is refused then. |
| `diskSizeGb` | `100` | The data volume's size, 10 to 16384 GiB. A larger size resizes the volume in place and replaces the instance, whose boot grows the filesystem to it; it never shrinks. |
| `ssmSessions` | `false` | Attach `AmazonSSMManagedInstanceCore`, so an operator opens a shell on the instance with Session Manager. |
| `permissionsBoundaryArn`, `iamPath`, `namePrefix` | none, `/`, none | What the instance's role takes, as for `aws:NatsService`. |
| `region` | the provider's | The containers' `awslogs-region`, and the region the instance reads the reader's secrets in. |
| `logGroupName`, `logRetentionDays` | `/ec2/<N>`, `30` | The log group. |
| `baseTags` | `{}` | Tags on every tagged child, beside `service`. |

### Outputs

`httpUrl` (`http://<address>:8123`), `nativeAddress` (`<address>:9000`), `schemaUser`,
`schemaPassword` (a secret), `schemaPasswordSecretArn`, `readerUser`, `readerPassword`,
`readerPasswordSecretArn`, `dispatchReaderUser`, `dispatchReaderPassword`,
`dispatchReaderPasswordSecretArn`, and what it runs on: `instanceId`, `volumeId`, `securityGroupId`,
`vpcId`, `subnetId`, `logGroupName` and `roleArn`.

### What it refuses

Before it registers anything, each naming its input: an `image` or `readerImage` not by digest; a
missing `natsUrls` or `natsSeedSecretArn`; `vpcId` or `subnetId` alone; `natsSecurityGroupId` or
`availabilityZone` without them; a `clients` key that is not a distinct lowercase key, a client with no group, a
repeated literal group, and an `ingressCidrBlocks` entry that is not a distinct IPv4 network
address; a literal `amiId` that is not an AMI id; a `diskSizeGb` outside 10 to 16384; the role
settings and tags the Envoy components refuse, and a component name too long for the role; and any
value holding an nkey seed. `natsUrls`, and an `amiId` from another resource, are checked once they
resolve, as the listener checks `natsUrls`.

### Replacing the instance, and removing the store

A change of the user data (an image, a URL, a login's password, the data volume's size, the
component's files) replaces the instance: Pulumi stops it, detaches the volume, terminates it, then
makes the new one, which attaches the same volume and interface. The store is down for those
minutes, and every read of it fails until the new instance serves; Dispatch tries its schema again
every 5 minutes, and the reader's durables keep what it has not read. The user data is the
cloud-config's gzipped bytes, which a release of envoy-infra built with a newer Go can change with
no change of the cloud-config: `TestEventStoreUserDataMatchesItsGolden` pins them, so such a release
says so in its changelog, and its first apply replaces the instance.

The reader configuration is one of those embedded files.
Changing its filters replaces the instance even when the ClickHouse image and stored data are unchanged.
Rolling back to different embedded configuration replaces the instance again; it does not roll back the retained volume.

The data volume is protected, so a destroy, or an update that would delete it, stops at it. To
remove a store, run `pulumi state unprotect` on `<N>-data`'s URN; the destroy then leaves the
volume in AWS (`retainOnDelete`), to delete by hand once its data is no longer needed.

### Python example

A NATS service on its own network, the store beside it, and Dispatch on that network behind your
load balancer; the `example-*` values and `*.internal.example` hosts stand for your own:

```python
import pulumi
import pulumi_aws as aws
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

# The reader's seed, made with envoy-infra seed generate --store aws-secrets-manager, which printed
# its public key.
reader_seed = aws.secretsmanager.Secret("event-store-nats-seed", name="example/envoy/nats-nkey-seed-event-store",
    opts=pulumi.ResourceOptions(provider=aws_provider))

nats = envoy_infra.aws.NatsService(
    "example-nats",
    authorization=envoy_infra.aws.AuthorizationArgs(users=[
        envoy_infra.aws.UserArgs(name="example-event-store", nkey="U<the public key generate printed>", click_house=True, has_seed=True),
        # ... the deployment's other users
    ]),
    config_header=["Rendered by envoy-infra."],
    config_path="/tmp/nats-server.conf",
    nats_image="example.registry/nats@sha256:<digest>",
    tailscale_image="example.registry/tailscale@sha256:<digest>",
    tailnet_hostname="example-bus",
    tailnet_tags=["tag:example-bus"],
    tailnet_client_secret_arn=f"arn:aws:secretsmanager:{region}:000000000000:secret:example/envoy/tailnet-oauth-AbCdEf",
    opts=pulumi.ResourceOptions(providers=[aws_provider]),
)

store = envoy_infra.aws.EventStore(
    "example-store",
    image="clickhouse/clickhouse-server@sha256:<digest>",
    reader_image="redpandadata/connect@sha256:<digest>",
    nats_urls=nats.internal_url.apply(lambda url: [url]),
    nats_seed_secret_arn=reader_seed.arn,
    vpc_id=nats.vpc_id,
    subnet_id=nats.subnet_ids[0],
    opts=pulumi.ResourceOptions(providers=[aws_provider, random_provider]),
)

# envoy_infra.aws.Dispatch("example-dispatch", ..., vpc_id=nats.vpc_id,
#     subnet_ids=[nats.subnet_ids[0], nats.subnet_ids[1]], listener=...,
#     peers=[envoy_infra.aws.DispatchPeerArgs(key="event-store", security_group_id=store.security_group_id, port=8123)],
#     event_store=envoy_infra.aws.DispatchEventStoreArgs(url=store.http_url, schema_user=store.schema_user,
#         schema_password_secret_arn=store.schema_password_secret_arn, read_user=store.dispatch_reader_user,
#         read_password_secret_arn=store.dispatch_reader_password_secret_arn))

pulumi.export("eventStoreUrl", store.http_url)
```

The store needs no rule on the NATS service: the network the NATS service makes admits its own VPC
on 4222.

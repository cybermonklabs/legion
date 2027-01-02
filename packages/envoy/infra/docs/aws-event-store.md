# Event store on AWS

`aws:EventStore` runs ClickHouse and a Redpanda Connect bus reader on Amazon EC2.
Set `image` and `readerImage` to image digests for the instance architecture.
Give the reader `natsUrls`, `natsAudience`, `instanceRoleArn` and `envoyImage`, as [The reader's NATS sign-in](#the-readers-nats-sign-in) says.
The hub and listener create the `clickhouse-notifications` and `clickhouse-ci` JetStream durables that the reader binds.
Dispatch applies the `events` schema using `httpUrl`, `schemaUser` and `schemaPasswordSecretArn`.

Provide `vpcId`, `subnetId`, and `natsSecurityGroupId` to admit a store to a hub in a deployment-managed VPC.
Use `clients` or `ingressCidrBlocks` to admit ClickHouse clients to TCP ports 8123 and 9000.
The reader connects to the primary on port 9000 through Docker's host gateway and sends the ClickHouse password from a file fetched by the EC2 host.
Redpanda Connect answers `/ping` on the host's loopback port 4195.
Every host uses AWS Systems Manager (SSM) State Manager to apply its own versioned command document after its data volume is attached.
The instance role can register with SSM, receive Run Command messages on `ssmmessages` control channels, and read its own component document.
Setting `ssmSessions: true` also grants the agent the data channels it needs for interactive Session Manager sessions.
The operator still needs separate IAM permissions to start a session or send a command.
The component's instance roles grant no Parameter Store reads.

Allow outbound HTTPS to the regional `ssm` and `ssmmessages` endpoints.
Private subnets can use NAT or Systems Manager interface endpoints with private DNS.
The hosts also need access to their image registries, system package repositories, Secrets Manager, CloudWatch Logs and Amazon S3. [Systems Manager endpoints](https://docs.aws.amazon.com/systems-manager/latest/userguide/setup-create-vpc.html)

The default Amazon Linux 2023 (AL2023) AMI ships the agent and the component's launch configuration enables it.
A custom `amiId` needs a compatible Linux host with systemd, Docker and the mount tools, or `dnf` to install packages.
Provide the AWS CLI and SSM Agent 3.3.40.0 or later configured to start automatically and use `ssmmessages`. [Systems Manager message APIs](https://docs.aws.amazon.com/systems-manager/latest/userguide/systems-manager-setting-up-messageAPIs.html)
On an existing custom AMI, use the host's administrative access to verify and, if needed, install and start the agent before upgrading.
An AL2023 host uses these checks. [SSM Agent installation and service names](https://docs.aws.amazon.com/systems-manager/latest/userguide/ami-preinstalled-agent.html)

```sh
sudo systemctl is-enabled amazon-ssm-agent.service
sudo systemctl is-active amazon-ssm-agent.service
```

Once the instance profile grants SSM access, check registration from the operator's shell.
The command returns `Online` for the EC2 instance ID.
If the old release lacks that grant and you want to check registration before switching component versions, apply `ssmSessions: true` with the old release first.

```sh
aws ssm describe-instance-information --filters "Key=InstanceIds,Values=$instance" \
  --query 'InstanceInformationList[0].PingStatus' --output text
```

## The reader's NATS sign-in

The reader signs in to NATS through the auth service's callout as the user `clickhouse`, with an AWS role token for `natsAudience`.
The component reads no NATS seed, and it refuses `natsSeedSecretArn`.
Make `instanceRoleArn` before the component, as you make a listener's `taskRoleArn`: an IAM role that `ec2.amazonaws.com` can assume, with a path such as `/envoy/`.
With a copy, `replicaCount: 2`, also make `replicaInstanceRoleArn`, a second role of the same form: the primary's role writes the backups, and the copy's role only reads them.
While the copy runs, the backup bucket's policy denies that role every write, delete, replication and restore in the bucket, also one that a policy of the role's own would allow.
Both must be roles of the account that the stack deploys to, and they must have different names: IAM names a role by its account and its name, whatever its path or letter case.
Give each ARN as IAM gives it, path and letter case included.
The component reads each role with `iam:GetRole`, so the deployer needs that permission, and it refuses an ARN of another account or partition, or one that differs from the role of that name in the stack's account, before it makes a profile or a grant: an instance profile and an inline policy take a role by its name alone.
The component attaches its own inline policies to each role: `sts:GetWebIdentityToken` for `natsAudience`, the read of the reader's ClickHouse password, and the writes to its log group.
It also makes each host's instance profile.
`iamPath` and `permissionsBoundaryArn` apply to the roles that the component still makes, such as the keepers' and the seed role, and not to the roles you give.

List each role in the broker's `BROKER_NATS_SERVICES` as `clickhouse/-/*=<role ARN>`, one entry for the primary and one for the copy.
Roll out those entries before the first apply that uses the roles, because each host signs in to NATS before the apply changes it (below).
Set the broker's `BROKER_NATS_AWS_AUDIENCE` to `natsAudience`, and its `BROKER_AWS_OIDC_ISSUER` as for a listener with `natsAudience`.
The broker needs a release with the `clickhouse` service kind. An older one takes the password of the user `clickhouse` for a NATS user JWT and refuses the token.
Run `aws iam enable-outbound-web-identity-federation` once in the AWS account that owns the roles.

Set `envoyImage` to a digest-pinned Envoy image that includes `envoy-infra`.
On each host, `event-store-nats-token.service` runs `envoy-infra aws-role-token` from that image on the host network, writes the token to `/run/event-store/nats-token/token` and renews it before it ends.
Before each start, the reader's unit waits up to 240 seconds for a current token, then writes it as the NATS password to `/run/event-store/reader-nats.env`, which only root can read.
The NATS user `clickhouse` is in `/etc/event-store/reader.env`.
When the token file changes, `event-store-reader-token.path` restarts the reader with the new token.
`event-store-reader-token.timer` checks again each minute, in case the path unit misses a change.
`event-store-nats-token-monitor.service` reports the metric `RoleTokenFresh` in the namespace `Envoy/<name>` each minute, with the dimension `Environment` set to the host's name: `<name>` for the primary and `<name>-replica` for the copy.
The alarm `<name>-nats-token-stale`, and `<name>-replica-nats-token-stale` for a copy, fires after three minutes in which its host lacks a current token or its monitor does not report, and notifies `alarmTopicArn` when you set it.

### The sign-in check before an apply

Each apply that changes a host's configuration stops and restarts its reader, so it first runs the host's new `/etc/event-store/nats-sign-in`, before it stops anything.
The script runs `envoy-infra aws-role-token --sign-in` from `envoyImage` on the host network.
It checks that the host's AWS credentials are a session of the host's role, asks STS for a token for `natsAudience`, and signs in to NATS with the token as `clickhouse`.
It tries 40 times, 15 seconds apart.
If NATS does not admit the token, the apply fails: it stops nothing and changes no file, and the running reader keeps its connection.
So an apply that changes a host waits for NATS to admit the host's role token, also when it changes only ClickHouse.
The check proves the role, the broker entry, the audience and the servers. It does not prove the reader's own path to NATS: the check runs on the host network, because the instance answers metadata requests with a hop limit of 1 and so gives no role credentials to a container on a bridge network, while the reader runs on the `event-store` bridge network.
Docker masquerades that network's traffic behind the host's address, so it leaves through the same interface and security group as the check's.
A host firewall of your own that treats forwarded traffic apart from the host's own is not covered; the reader's log then shows the failed connect.
The Systems Manager output names the cause, such as credentials of another role, a missing `clickhouse/-/*=<role ARN>` entry, a broker without the `clickhouse` kind, or another audience.
Run `sudo /etc/event-store/nats-sign-in` on a host to repeat the check.

Once the check passes and the apply has stopped the units, it deletes `/run/event-store/nats-token/token`.
The reader then starts with a token that the token service mints after the check, and not with one that it minted before the apply for an earlier role or audience.

A new role takes a new instance profile.
EC2 then replaces the instance's profile association in place, so the host gets the new role's credentials without a wait for the next credential rotation, and the update deletes the old profile at its end.
[Credentials for the wrong role](https://docs.aws.amazon.com/IAM/latest/UserGuide/troubleshoot_iam-ec2.html#troubleshoot_iam-ec2_wrongrole)

### Upgrade from the seed sign-in

Make `instanceRoleArn`, and `replicaInstanceRoleArn` for a copy, roll out the broker entries and audience above, and enable outbound web identity federation.
Then unset `natsSeedSecretArn`, set `natsAudience`, `instanceRoleArn` and `envoyImage`, and apply.
Pulumi moves each host to its new role first, and then the host's apply signs in as the reader before it replaces the seed reader.
If that check fails, the seed reader keeps its NATS connection, but it cannot start again: its start reads the seed, and the new role cannot read it.
A reboot or a crash of that reader then stops the reads until an apply passes the check.
So roll out the broker entries before this apply, and if the check fails, fix the cause and apply again at once.
If the apply fails after the check, for example because ClickHouse does not become ready, it restores the earlier files, and the earlier reader cannot start again for the same reason.
The apply then names the units that did not start again and leaves no transaction behind, so the next apply is not refused.
Fix the cause and apply again; the seed sign-in is not a rollback target.
After the reader reads on, delete the seed secret that `natsSeedSecretArn` named.

## Data volumes on a new install

Pulumi prepares an empty ext4 filesystem in an Elastic Block Store snapshot encrypted with the region's default EBS key.
One Lambda function allocates the snapshot and a second uploads and reads back the filesystem using permissions for that exact snapshot ID.
New ClickHouse and Keeper data volumes use the snapshot after verification.
Existing data volumes keep their snapshot inputs and their data.

If preparation fails, use the snapshot ID in the Lambda invocation error to check its state and the regional encryption key before retrying the apply.
If the upload may have submitted completion, wait for AWS to report `completed` before retrying.
A retry of the upload verifies the completed snapshot before returning its ID.

If AWS confirms the seed was canceled or reached `error`, use `pulumi stack --show-urns` to find `<name>-seed-role`, `<name>-data-seed-start`, and `<name>-data-seed` if the upload invocation was recorded.
Run `pulumi preview --diff --save-plan seed-recovery.plan` with a `--replace <URN>` for each of those registered resources.
The replacement role's physical ID gives the allocator a new snapshot description, even if the role keeps its name.
The replacement invocations allocate and verify the new snapshot with a grant for its exact ID.
Apply the saved plan with the same replacement options after verifying that all existing data volumes and attachments retain their IDs.

The component leaves the preparation snapshot in the account when you remove the stack.

## Verify an upgrade on a populated stack

Use a disposable AWS stack with a private subnet that can reach a running NATS hub.
The published baseline reads the event reader's seed from Secrets Manager, so keep that secret until the candidate runs.
Set `allowedAccountIds` to your trial account ID and supply its own `iamPath` and `permissionsBoundaryArn` when required.
Install the published baseline plugin first, then change the `envoy-infra` package version to the candidate version in the same project and stack.
For an unpublished candidate, install its built plugin and schema at that version in the Pulumi home used by the trial.
Keep the component name, configuration and explicit provider registrations.
This version adds the two seed Lambda functions, their invocation registrations, and a role with two inline policies even when the stack keeps every existing data volume.
The installer must be able to look up the regional EBS encryption key with `ec2:GetEbsDefaultKmsKeyId` and `kms:DescribeKey`, create the role and inline policies and pass the role to Lambda, and create and invoke those functions.
If you supply `permissionsBoundaryArn`, it must allow the seed role's snapshot allocation, upload, and readback operations and its use of the regional EBS key.
The upgrade check needs an already populated baseline if the released provider rejects the computed primary interface deletion flag on a clean install.
Record a baseline install failure separately from a compatibility fixture that omits that field.
This example uses Pulumi YAML with the published comparison version.
The example enables SSM in the baseline release so you can reach its private instance to seed and read the trial record.
To exercise an existing AL2023 host whose role lacked SSM permissions, omit `ssmSessions` and use an existing administrative path for the baseline reads.

```yaml
name: event-store-upgrade
runtime: yaml
packages:
  envoy-infra:
    source: envoy-infra
    version: 19.43.0
    pluginDownloadURL: https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}
config:
  region: {type: string}
  accountId: {type: string}
  vpcId: {type: string}
  subnetId: {type: string}
  natsSecurityGroupId: {type: string}
  natsUrl: {type: string}
  natsSeedSecretArn: {type: string}
  clickhouseImage: {type: string}
  readerImage: {type: string}
  iamPath: {type: string}
  permissionsBoundaryArn: {type: string}
resources:
  trial-aws:
    type: pulumi:providers:aws
    properties:
      region: ${region}
      allowedAccountIds: ["${accountId}"]
    options:
      version: 7.50.0
  trial-random:
    type: pulumi:providers:random
    options:
      version: 4.21.2
  event-store:
    type: envoy-infra:aws:EventStore
    properties:
      image: ${clickhouseImage}
      readerImage: ${readerImage}
      natsUrls: ["${natsUrl}"]
      natsSeedSecretArn: ${natsSeedSecretArn}
      natsSecurityGroupId: ${natsSecurityGroupId}
      vpcId: ${vpcId}
      subnetId: ${subnetId}
      iamPath: ${iamPath}
      permissionsBoundaryArn: ${permissionsBoundaryArn}
      diskSizeGb: 10
      ssmSessions: true
    options:
      providers:
        - ${trial-aws}
        - ${trial-random}
outputs:
  instanceId: ${event-store.instanceId}
  volumeId: ${event-store.volumeId}
```

After the baseline apply, insert a unique event through the hub and read its exact body from `events.bus`.
Run the same query with an unused marker first and require zero rows, then require the exact inserted body.
For a store-only trial without Dispatch migrations, create a small replicated table in `events` using the local administrator, insert a unique value and record its exact query result.
Write a separate marker under `/etc/event-store/` on the instance's root filesystem.
For Session Manager access, run `aws ssm start-session --target "$(pulumi stack output instanceId)"` from the operator's shell.
From the same shell and AWS region as the trial, capture the current EC2, network and volume IDs.
The following check requires one matching instance, one root volume, one primary interface and the attached, encrypted data volume reported by Pulumi.

```sh
store_ids() {
  local instance data
  instance=$(pulumi stack output instanceId) || return
  data=$(pulumi stack output volumeId) || return
  aws ec2 describe-volumes --volume-ids "$data" --output json |
    jq -e --arg data "$data" '
      .Volumes | length == 1 and .[0].VolumeId == $data and .[0].Encrypted
    ' >/dev/null || return
  aws ec2 describe-instances --instance-ids "$instance" --output json |
    jq -ce --arg instance "$instance" --arg data "$data" '
      [.Reservations[].Instances[] | select(.InstanceId == $instance)]
      | if length == 1 then .[0] else error("expected one EC2 instance") end
      | . as $host
      | [.BlockDeviceMappings[] | select(.DeviceName == $host.RootDeviceName) | .Ebs.VolumeId] as $root
      | [.NetworkInterfaces[] | select(.Attachment.DeviceIndex == 0) | .NetworkInterfaceId] as $eni
      | [.BlockDeviceMappings[].Ebs.VolumeId | select(. == $data)] as $attached
      | if ($root | length) == 1 and ($eni | length) == 1 and ($attached | length) == 1
        then {instance: .InstanceId, root: $root[0], data: $data, eni: $eni[0]}
        else error("expected the root disk, data disk and primary interface") end'
}
store_ids > before.json
```

As a control, change only `readerImage` while the published baseline is selected and run `pulumi preview --diff`.
The baseline preview must flag replacement of the instance for changed user data.
Restore the baseline image input before the candidate preview and leave the baseline stack running.

The candidate refuses `natsSeedSecretArn`.
Before you change the package version, make the trial's instance role, list it in the broker as [The reader's NATS sign-in](#the-readers-nats-sign-in) says, and let the broker roll out with the entry.
Then, in the same update that changes the version, replace `natsSeedSecretArn` with these inputs.

```yaml
      envoyImage: ${envoyImage}
      natsAudience: ${natsAudience}
      instanceRoleArn: ${instanceRoleArn}
```

The preview deletes the component's own `<name>-instance-role` and its policies, and points `<name>-instance-profile` at the role you give.

Keep `replicaSubnetIds` unset for the first upgrade.
Run `pulumi preview --diff --show-sames` after changing the package version.
The preview must preserve the instance, `<name>-data`, `<name>-data-attachment` and `<name>-eni`.
Review the plan before applying it.
The apply restarts the containers on the original instance.
It adds the backup and liveness units while the Elastic Block Store (EBS) root and data volumes stay attached.
The apply pauses scheduled backups and can interrupt an in-progress backup while the server restarts.
ClickHouse switches to the host network so it can use the EC2 role for backups.
Ensure that ports 8123 and 9000 are free on the host and that port 9009 is free when using replicas.
The attach check verifies the volume identity and requested capacity, and the data service requires `resize2fs` to succeed before ClickHouse starts.

```sh
set -e
store_ids > after.json
diff -u before.json after.json
instance=$(jq -er .instance after.json)
association=$(pulumi stack export | jq -er '
  .deployment.resources[] | select(.urn | endswith("::event-store-config-apply")) | .id')
execution=$(aws ssm describe-association-executions --association-id "$association" \
  --query 'sort_by(AssociationExecutions,&CreatedTime)[-1].ExecutionId' --output text)
aws ssm describe-association-execution-targets --association-id "$association" \
  --execution-id "$execution" --output json |
  jq -e --arg instance "$instance" '
    [.AssociationExecutionTargets[] | select(.ResourceId == $instance)]
    | length == 1 and .[0].Status == "Success"'
document=$(aws ssm describe-association --association-id "$association" \
  --query AssociationDescription.Name --output text)
version=$(aws ssm describe-association --association-id "$association" \
  --query AssociationDescription.DocumentVersion --output text)
aws ssm get-document --name "$document" --document-version "$version" --query Content --output text |
  jq -er '.mainSteps[0].inputs.runCommand[0] | capture("(?m)^revision=(?<hash>[a-f0-9]{64})$").hash'
```

On that same host, require the root marker and exact query result from before the upgrade.
Compare `applied-config` to the command document's revision and compare both running image digests to the program inputs.
The bootstrap configuration is fixed at instance creation.
Later updates change the command document and its association, and the host writes `applied-config` after it applies a new revision.
On subsequent updates, the preview can list replacement of the SSM association so Pulumi waits for the new execution.
On the candidate, add `backupBucket: ${event-store.backupBucket}` under `outputs` for the backup exercise.
If the execution fails, inspect the target's SSM output and the unit journal on the instance.
The command stages files on their destination filesystems before it stops any event-store unit.
When an apply fails and the script can exit, it attempts to restore the previous files and unit states and leaves the previous `applied-config` revision in place.
Rollback restarts the backup timer if it was running, and the timer schedules the next backup.
If Systems Manager kills the process group, the host reboots during the apply, or rollback cannot finish, a later apply refuses while an interrupted transaction's file list remains under `/etc/event-store/.apply.*/files`.
Use the failed execution's document revision and `applied-config` to check whether the change committed.
If the revision committed, keep its files and verify its services.
Each line of the file list names a destination and its staging directory.
A `revision.*` file in the transaction directory shows that staging finished.
If staging finished and the revision did not commit, stop the affected timers and services before restoring files.
A staging directory that still has `new` was never installed.
For each replaced file, restore the copy named `old` if it exists.
If that staging directory exists without `old`, the replaced path was new and can be removed.
If a staging directory is missing, verify its destination against the prior configuration before changing it.
Reload systemd and verify the files, unit enablement and running services before moving the recovered `.apply.*` directory out of `/etc/event-store`.
If `event-store-data.service` refused the device, verify its volume ID, filesystem and mount, and look for a `resize2fs` error in its journal.
An unrecognized disk with any nonzero data is left unformatted. Use the data volume's known filesystem, a verified restore, or a verified blank volume for a new store.
After correcting the cause, rerun the association with `aws ssm start-associations-once --association-ids "$association"` if the association exists.

```sh
sudo cat /etc/event-store/applied-config
sudo docker inspect --format '{{.Config.Image}}' clickhouse event-store-reader
for unit in event-store-backup.timer event-store-liveness-clickhouse.timer \
  event-store-liveness-event-store-reader.timer; do
  sudo systemctl is-active "$unit" || exit
done
```

For a later application update, change a digest to a known working image and repeat the same checks.
Require the corresponding running container to report the new digest.
For a custom AMI trial, set the same `amiId` in both runs and repeat the registration, association and read-back checks.
Changing `amiId` itself is an EC2 replacement operation.
Use the following backup and replication procedures to complete the trial.

## Backup and read-back

The primary runs `event-store-backup.timer` daily at 03:25 UTC.
ClickHouse writes a full `.tar` archive of the `events` database and `system.roles` to the bucket identified by `backupBucket`, below `backupPrefix`.
Amazon S3 expires current archives after 30 days, expires noncurrent versions after 30 days, and aborts incomplete multipart uploads after seven days.
The bucket has public access blocked, bucket-owner-enforced ownership, encryption at rest, and a policy that requires TLS.
The bucket, its versioning and lifecycle, and its access controls are retained if removed from the Pulumi stack after it is unprotected.

The ClickHouse container uses the host network so its S3 credential provider can reach EC2 Instance Metadata Service v2 with a token response hop limit of one.
The server refreshes the instance role's temporary credentials.
The role can list the dedicated bucket, read and write objects below `events/`, and delete backup lock objects there.
The `legion_backup` ClickHouse login connects over loopback and can back up the event database and its roles into that prefix.

For a trial with the Dispatch schema present, insert a marker on the primary before starting its backup.

```sql
INSERT INTO events.bus_in (stream, subject, body)
VALUES ('ENVOY_NOTIFICATIONS', 'notifications.envoy.aws_eventstore_trial', '{"marker":"aws-event-store-backup"}');
```

On the primary, set `scratch_mount` to a scratch filesystem with space for an archive and its restored data.
In a root shell, record the source ClickHouse usernames with the backup because ClickHouse can refer to them in the archived roles.
The query writes statements for placeholder users that cannot sign in.
Take the exact object name from the service log after starting the backup.
Set `bucket` to the `backupBucket` output, `backup_url` to the HTTPS URL in the log and `archive` to its basename.

```sh
restore_dir=$(mktemp -d "$scratch_mount/event-store-restore.XXXXXX")
docker exec clickhouse clickhouse client --query "
  WITH (name) -> concat(char(96), replaceAll(formatRowNoNewline('TabSeparated', name), char(96), concat(char(92), char(96))), char(96)) AS identifier
  SELECT concat('CREATE USER IF NOT EXISTS ', identifier(name), ' HOST NONE;')
  FROM system.users WHERE name != 'default' ORDER BY name FORMAT TabSeparatedRaw
" > "$restore_dir/source-users.sql"
test -s "$restore_dir/source-users.sql"
sudo systemctl start event-store-backup.service
sudo journalctl -u event-store-backup.service -n 30 --no-pager
aws sts get-caller-identity --query Arn --output text
aws s3api list-objects-v2 --bucket "$bucket" --prefix events/ --query 'Contents[*].[Key,Size]' --output table
aws s3api head-object --bucket "$bucket" --key "events/$archive"
```

Keep `source-users.sql` with the backup record if the original ClickHouse server will be unavailable for restore.

Repeat the object request without AWS credentials from an address that can reach S3.
A private archive returns HTTP 403.

```sh
curl --silent --output /dev/null --write-out '%{http_code}\n' "$backup_url"
```

For an authenticated scope control, use the deployment role to place a harmless object under `access-control/` in the trial bucket and confirm that role can read it.
On the EC2 host, use the same instance role as the positive archive read and require `aws s3api head-object --bucket "$bucket" --key access-control/probe` to return 403 for that object.
The positive archive read and the refused read must both use the same bucket and region.

Download the archive into the scratch directory for the rehearsal.
The scratch container uses the deployed ClickHouse image, a fresh local Keeper and no network.
The archive's basename has the form `YYYYMMDDTHHMMSSZ.tar`.

```sh
mkdir "$restore_dir/archive" "$restore_dir/data"
aws s3 cp "s3://$bucket/events/$archive" "$restore_dir/archive/$archive"
chmod 0644 "$restore_dir/archive/$archive"
cat > "$restore_dir/allow-backup.xml" <<'XML'
<clickhouse><backups><allowed_path>/restore-archive/</allowed_path></backups></clickhouse>
XML
restore_name=$(basename "$restore_dir")
restore_image=$(docker inspect --format '{{.Config.Image}}' clickhouse)
docker run -d --rm --name "$restore_name" --network none \
  -e CLICKHOUSE_SKIP_USER_SETUP=1 -e CLICKHOUSE_REPLICA=readback \
  -v "$restore_dir/data:/var/lib/clickhouse" \
  -v "$restore_dir/archive:/restore-archive:ro" \
  -v /etc/event-store/standalone-restore.xml:/etc/clickhouse-server/config.d/legion.xml:ro \
  -v "$restore_dir/allow-backup.xml:/etc/clickhouse-server/config.d/restore.xml:ro" \
  "$restore_image"
```

Once `docker exec "$restore_name" clickhouse client --query 'SELECT 1'` answers, create the source login names in the scratch container before restoring the archive.
ClickHouse needs these names to resolve references in the backup, and `HOST NONE` prevents the placeholders from accepting connections.

```sh
docker exec -i "$restore_name" clickhouse client --multiquery < "$restore_dir/source-users.sql"
docker exec "$restore_name" clickhouse client --query \
  "RESTORE DATABASE events, TABLE system.roles FROM File('/restore-archive/$archive')"
docker exec "$restore_name" clickhouse client --query \
  "SELECT body FROM events.bus WHERE subject = 'notifications.envoy.aws_eventstore_trial'"
docker exec "$restore_name" clickhouse client --query 'SELECT name FROM system.roles ORDER BY name'
docker stop "$restore_name"
```

If the object read fails, check the instance role, the bucket and the key before running ClickHouse.
The read-back container and data directory are for the rehearsal.
The production database stays on its original data mount.

## Liveness

The ClickHouse and reader systemd timers probe the loopback HTTP `/ping` endpoints.
Each service gets ten minutes after it becomes active before its first liveness probe.
After that, a poll gives the active service up to three five-second requests and checks that the same invocation is still active before requesting a restart.
An operator's stop leaves the service stopped.
The reader's `/ready` endpoint is separate and reflects connection readiness.

On a trial host, wait for the startup grace to elapse, record the container ID, then suspend its process while its unit is still active.
Use `clickhouse` and `8123` for one run, and `event-store-reader` and `4195` for a second.

```sh
sudo systemctl list-timers 'event-store-liveness-*'
sudo docker inspect --format '{{.Id}}' "$container"
sudo docker kill --signal=STOP "$container"
curl --fail --max-time 5 "http://127.0.0.1:$port/ping"
```

Wait for the timer to detect the stall and for systemd to stop and start the container.
Allow for ClickHouse's 120-second stop timeout when it cannot process SIGTERM.
Read `sudo journalctl -u "event-store-liveness-$container.service"` for the restart request, then verify that `docker inspect` shows a new container ID and `/ping` answers.
Read a fresh bus record after the reader recovers to check delivery through the shared pipeline.

## A copy in another availability zone

Give `replicaSubnetIds` as two private subnet IDs in the primary's VPC.
The primary `subnetId` and the two additional subnets must be in three distinct Availability Zones.
One Keeper member runs in each zone on its own retained volume and stable network interface.
The two additional subnets are ordered by Availability Zone name for placement.
The copy and Keeper member 2 use the first of those zones, and Keeper member 3 uses the other.
Keeper member 1 stays in the primary subnet.
Reordering the input list keeps the same placements, volumes and Keeper IDs.
Every Keeper and ClickHouse host uses the component's ClickHouse image and instance type.
Allow the nodes to pull that image and install their host packages from their subnets.
The store security group admits interserver replication traffic only from other ClickHouse hosts, and only those hosts may reach Keeper's client port.
Keeper members speak Raft only within their own security group.
On initial install each Keeper association can finish starting its own member while the other members are still unconfigured, including when the install is retried.
After installation, Systems Manager applies Keeper configuration updates one member at a time and waits for each member to rejoin quorum.
EC2 instance replacements can run in parallel, including when `amiId` changes.
ClickHouse starts only after a Keeper member reports that it has joined the quorum.

For a new store, set `replicaSubnetIds` and `replicaInstanceRoleArn` at installation and omit `replicaCount`, which defaults to two in this mode.
List the copy's role in the broker before that first apply, as [The reader's NATS sign-in](#the-readers-nats-sign-in) says.
The primary and replica share the `events` database metadata and replicated table parts.
`replicaHttpUrl` and `replicaNativeAddress` reach the copy directly with the existing ClickHouse logins.
`httpUrl` and `nativeAddress` keep pointing at the primary.
The reader and backup schedule are enabled on the primary.
The copy can read the primary's S3 archives through its own instance role.
To move the reader during recovery, stop it on the primary, then start `event-store-reader.service` on the copy.
To move the backup schedule, stop the primary's timer and wait for any running backup to finish.
Grant the copy's role the same scoped archive-write and lock permissions as the primary's `<name>-instance-backups` policy before starting `event-store-backup.timer` on the copy.
Remove the temporary write grant when backups move back to the primary.
Point clients at the copy's address while the primary is out of service.

On the copy, synchronize and check the record inserted on the primary.
Check both ClickHouse nodes report two replicas in the same shard.
Stop the primary on a trial installation and repeat the row read at the copy's address.

```sh
sudo docker exec clickhouse clickhouse client --query 'SYSTEM SYNC DATABASE REPLICA events'
sudo docker exec clickhouse clickhouse client --query 'SYSTEM SYNC REPLICA events.bus'
sudo docker exec clickhouse clickhouse client --query \
  "SELECT shard_num, replica_num, host_name FROM system.clusters WHERE cluster = 'events' ORDER BY replica_num"
sudo docker exec clickhouse clickhouse client --query \
  "SELECT body FROM events.bus WHERE subject = 'notifications.envoy.aws_eventstore_trial'"
```

## Enable replication on an existing store

Begin with a successful single-server upgrade and read-back as described above.
Leave the original instance, EBS disks and network interface in place when enabling replication.
Record the same cloud IDs and repeat the marker query after each step.

Before enabling the external Keeper, pause the bus reader and other event-store writers, take a fresh backup and read it back.
Record the event database engine and its data-table engines on the original server.

```sql
SELECT name, engine FROM system.databases WHERE name = 'events';
SELECT name, engine FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree%' ORDER BY name;
```

Stop `event-store-backup.timer`, the bus reader and ClickHouse on the primary.
Take an EBS snapshot of the data volume in `before.json` while ClickHouse is stopped and wait for it to complete.
The snapshot keeps the embedded Keeper and ClickHouse metadata together.
Keep ClickHouse stopped until the next apply starts the server against the external Keeper.
The component creates a new ensemble with its own Keeper state.

For a `Replicated` database whose data tables already use the `Replicated` family of MergeTree engines, set the two `replicaSubnetIds` with `replicaCount: 1`.
Keep writers paused while the primary starts against the empty Keeper ensemble.
On a disk with embedded Keeper data, a successful apply can leave the reader and all backups paused.
The reader and backup service stay stopped until recovery writes the marker to that disk's ClickHouse directory.
Run the documented ClickHouse recovery commands on the primary to publish the retained disk's database metadata and local table parts to the new ensemble.
Restore the roles from the S3 archive with the local administrator on that host.
Substitute the exact HTTPS backup URL from the backup service log.

```sql
SYSTEM RESTORE DATABASE REPLICA events;
WITH (name) -> concat(char(96), replaceAll(formatRowNoNewline('TabSeparated', name), char(96), concat(char(92), char(96))), char(96)) AS identifier
SELECT concat('SYSTEM RESTORE REPLICA ', identifier(database), '.', identifier(table), ';')
FROM system.replicas WHERE database = 'events' AND is_readonly ORDER BY table;
```

Run the table commands emitted by that query, accounting for each previously recorded replicated data table.
Then run the following from the primary with the `clickhouse` client setting `--s3_allow_server_credentials_in_user_queries=1`.

```sql
RESTORE TABLE system.roles FROM S3('https://example-bucket.s3.example-region-1.amazonaws.com/events/ARCHIVE.tar');
SYSTEM RELOAD USERS;
SELECT table, is_readonly, queue_size FROM system.replicas WHERE database = 'events' ORDER BY table;
```

Compare the marker and table counts on the primary, then release its reader and backup service.

```sh
sudo touch /var/lib/event-store/clickhouse/.ensemble-recovered
sudo systemctl start event-store-reader.service
sudo systemctl start event-store-backup.service
```

Before the copy joins, make its role and set it as `replicaInstanceRoleArn`, a role other than `instanceRoleArn`, as [The reader's NATS sign-in](#the-readers-nats-sign-in) says.
Add its `clickhouse/-/*=<role ARN>` entry to the broker's `BROKER_NATS_SERVICES` and roll out the broker: the copy's apply signs in as the reader with that role before it starts anything.
Resume other writers and apply again with `replicaCount: 2` and `replicaInstanceRoleArn` after the recovered database and roles are visible on the primary.
The copy then joins the recovered ensemble and fetches its data from the primary.

After both stores answer, record each Keeper's instance, root and data volume IDs, interface, subnet and Raft ID, and the same inventory for the copy apart from the Raft ID.
Reverse the two additional subnet IDs and run `pulumi preview --diff --show-sames`.
Require the same machines, disks, attachments and interfaces before applying, then compare the cloud inventories and read the same marker from the copy.
The published single-server release has no additional placement to migrate.
For an experimental stack that already put the copy in the later-sorting zone, do not apply a preview that moves a disk.

Older databases and tables need a schema migration before this procedure.
`ATTACH TABLE ... AS REPLICATED` applies to a detached MergeTree in an `Atomic` or `Ordinary` database, followed by `SYSTEM RESTORE REPLICA` to register its parts.
In a `Replicated` database, prepare a new table with the corresponding `Replicated` engine, copy and verify the old rows with writers stopped, and switch the names and dependent views while retaining the source table.
For an `Atomic` event database, prepare an `events` database with the supported `Replicated` schema before joining any copy, and migrate and verify its rows from the retained source.
Rehearse the migration from the exact installed schema using its backup or an EBS snapshot.
Keep the source and snapshot until the copy returns the pre-upgrade record and its table and role checks pass. [ClickHouse replica recovery](https://clickhouse.com/docs/sql-reference/statements/system#system-restore-replica) · [ClickHouse table conversion](https://clickhouse.com/docs/sql-reference/statements/attach#attach-mergetree-table-as-replicatedmergetree)

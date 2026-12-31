# Event store on AWS

`aws:EventStore` runs ClickHouse and a Redpanda Connect bus reader on Amazon EC2.
Set `image` and `readerImage` to image digests for the instance architecture.
Give the reader `natsUrls` and `natsSeedSecretArn` for a hub user with the `clickHouse` grant.
The hub and listener create the `clickhouse-notifications` and `clickhouse-ci` JetStream durables that the reader binds.
Dispatch applies the `events` schema using `httpUrl`, `schemaUser` and `schemaPasswordSecretArn`.

Provide `vpcId`, `subnetId`, and `natsSecurityGroupId` to admit a store to a hub in a deployment-managed VPC.
Use `clients` or `ingressCidrBlocks` to admit ClickHouse clients to TCP ports 8123 and 9000.
The reader connects to the primary on port 9000 through Docker's host gateway and sends the NKey seed and ClickHouse password from files fetched by the EC2 host.
Redpanda Connect answers `/ping` on the host's loopback port 4195.
Set `ssmSessions: true` if operators use AWS Systems Manager Session Manager to reach the ClickHouse hosts.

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

On the primary, start a backup and take the exact object name from the service log.
Set `bucket` to the `backupBucket` output, `backup_url` to the HTTPS URL in the log and `archive` to its basename.

```sh
sudo systemctl start event-store-backup.service
sudo journalctl -u event-store-backup.service -n 30 --no-pager
aws sts get-caller-identity --query Arn --output text
aws s3api list-objects-v2 --bucket "$bucket" --prefix events/ --query 'Contents[*].[Key,Size]' --output table
aws s3api head-object --bucket "$bucket" --key "events/$archive"
```

Repeat the object request without AWS credentials from an address that can reach S3.
A private archive returns HTTP 403.

```sh
curl --silent --output /dev/null --write-out '%{http_code}\n' "$backup_url"
```

To rehearse restore on a trial host, download the object under a scratch mount with space for the archive and restored data.
The scratch container uses the deployed ClickHouse image and a fresh Keeper on its own network.
Supply the directory `scratch_mount` and the archive's basename, which has the form `YYYYMMDDTHHMMSSZ.tar`.
Run the following in a root shell on the ClickHouse host.

```sh
restore_dir=$(mktemp -d "$scratch_mount/event-store-restore.XXXXXX")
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

Once `docker exec "$restore_name" clickhouse client --query 'SELECT 1'` answers, restore the archive and read the trial record and roles.

```sh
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
Each poll gives the active service up to three five-second requests and asks systemd to restart only the failing service.
The timer leaves a stopped service alone.
The reader's `/ready` endpoint is separate and reflects connection readiness.

On a trial host, record the container ID, then suspend its process while its unit is still active.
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
The ClickHouse copy uses the first additional subnet and its own retained volume.
All five nodes use the component's ClickHouse image and instance type.
Allow the nodes to pull that image and install their host packages from their subnets.
The store security group admits interserver replication traffic only from other ClickHouse hosts, and only those hosts may reach Keeper's client port.
Keeper members speak Raft only within their own security group.

For a new store, set `replicaSubnetIds` at installation and omit `replicaCount`, which defaults to two in this mode.
The primary and replica share the `events` database metadata and replicated table parts.
`replicaHttpUrl` and `replicaNativeAddress` reach the copy directly with the existing ClickHouse logins.
`httpUrl` and `nativeAddress` keep pointing at the primary.
The reader and backup schedule are enabled on the primary.
To move those workloads during recovery, first stop them on the primary, then enable `event-store-reader.service` and `event-store-backup.timer` on the copy.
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

Apply once with `replicaSubnetIds` unset to get the backup service on the single-server store.
The primary keeps its Pulumi logical names `<name>-instance`, `<name>-eni` and `<name>-data`.
A cloud-init change replaces the EC2 instance and reattaches the same network interface and EBS volume, so plan a maintenance window.
Use `pulumi preview --diff` to confirm the instance replacement and the retained volume and network interface.
Record their cloud IDs and read a previously inserted marker again after each apply.

Before enabling the external Keeper, pause the bus reader and other event-store writers.
Take a fresh backup, read it back, and record the event database engine and its data-table engines.
Take an EBS snapshot while ClickHouse is stopped to preserve the previous embedded Keeper and ClickHouse metadata together.
The component does not copy the embedded Keeper's state into the new ensemble.

```sql
SELECT name, engine FROM system.databases WHERE name = 'events';
SELECT name, engine FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree%' ORDER BY name;
```

For a `Replicated` database whose data tables already use the `Replicated` family of MergeTree engines, set the two `replicaSubnetIds` with `replicaCount: 1`.
Keep writers paused while the primary starts against the empty Keeper ensemble.
On a disk with embedded Keeper data, the reader and backup service wait for the recovery marker in that disk's ClickHouse directory.
Run the documented ClickHouse recovery commands on the primary to publish the retained disk's database metadata and local table parts to the new ensemble.
Restore the roles from the S3 archive with the local administrator on that host.
Substitute the exact HTTPS backup URL from the backup service log.

```sql
SYSTEM RESTORE DATABASE REPLICA events;
SELECT concat('SYSTEM RESTORE REPLICA ', backQuoteIfNeed(database), '.', backQuoteIfNeed(table), ';')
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

Resume other writers and apply again with `replicaCount: 2` after the recovered database and roles are visible on the primary.
The copy then joins the recovered ensemble and fetches its data from the primary.

Older databases and tables need a schema migration before this procedure.
`ATTACH TABLE ... AS REPLICATED` applies to a detached MergeTree in an `Atomic` or `Ordinary` database, followed by `SYSTEM RESTORE REPLICA` to register its parts.
In a `Replicated` database, prepare a new table with the corresponding `Replicated` engine, copy and verify the old rows with writers stopped, and switch the names and dependent views while retaining the source table.
For an `Atomic` event database, prepare an `events` database with the supported `Replicated` schema before joining any copy, and migrate and verify its rows from the retained source.
Rehearse the migration from the exact installed schema using its backup or an EBS snapshot.
Keep the source and snapshot until the copy returns the pre-upgrade record and its table and role checks pass. [ClickHouse replica recovery](https://clickhouse.com/docs/sql-reference/statements/system#system-restore-replica) · [ClickHouse table conversion](https://clickhouse.com/docs/sql-reference/statements/attach#attach-mergetree-table-as-replicatedmergetree)

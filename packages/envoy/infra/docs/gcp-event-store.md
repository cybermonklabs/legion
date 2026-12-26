# gcp:EventStore

[Envoy infrastructure](../README.md)

`envoy-infra:gcp:EventStore` runs Legion's event store on a GKE cluster you already have:
ClickHouse, one server with ClickHouse Keeper inside it or, with `replicas`, two or three servers
beside a Keeper ensemble of their own, and the bus reader, Redpanda Connect, beside it; with
`backup`, it backs the store up into Cloud Storage on a schedule. Dispatch applies the store's
schema in the background at its start once its
`DISPATCH_CLICKHOUSE_URL`, `DISPATCH_CLICKHOUSE_SCHEMA_USER` and
`DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD` name the store, and it tries again every 5 minutes until the
store answers; with a read login, it reads the store's views for the Legion board and each
project's Delivery and Pipeline pages as `DISPATCH_CLICKHOUSE_READ_USER`, with
`DISPATCH_CLICKHOUSE_READ_PASSWORD`. `gcp:Dispatch`'s `eventStore` input sets the first three from
the outputs `httpUrl`, `schemaUser` and `schemaPassword`, and its optional pair `readUser` and
`readPassword` sets the read login from `dispatchReaderUser` and `dispatchReaderPassword`; a
Dispatch without the pair, or without `eventStore`, says `telemetry not configured` where the
store's numbers would be. The reader binds the JetStream
durables `clickhouse-notifications` and `clickhouse-ci` and inserts each message into
`events.bus_in`.
`packages/envoy/internal/dispatch/telemetry/REFERENCE.md` says what the store holds, who reads what
and what a deployment must provide, which this component provides. The cluster, the namespace and
the reader's NATS seed are the consumer's; the component creates none of them.

A store whose `name` is `<n>` registers these resources, each a child of the store, in `namespace`
but for its StorageClass, which is the cluster's, and the Google objects of `backup`:

| Resource | Purpose |
| --- | --- |
| Kubernetes provider `<n>-kubernetes` | The store's own provider, built from `kubeconfig` with server-side apply and mutable ConfigMaps and Secrets, so a changed ConfigMap or Secret is updated in place under the running pods rather than deleted and made again. Every Kubernetes resource below runs on it. |
| RandomPassword `<n>-schema-password`, `<n>-connect-password`, `<n>-read-password`, `<n>-dispatch-password` | The passwords of `legion_schema`, `legion_connect`, `legion_read` and `legion_dispatch`, 32 letters and digits each, on the `random` provider the consumer passes the component. With `backup`, `<n>-backup-password` too, `legion_backup`'s. |
| Service account `<backup.accountId>` (only with `backup`) | The Google service account the servers sign their writes to the backups' bucket with, and the backup job its deletes, on the `gcp` provider the consumer passes the component (see [Backups](#backups)). |
| Bucket `<n>-backups-<suffix>` (only with `backup.location`) | The backups' bucket, in `backup.location`, with uniform bucket-level access and public access prevented, protected with Pulumi's `protect`. |
| BucketIAMMember `<n>-backups-object-user` (only with `backup`) | `roles/storage.objectUser` on the backups' bucket for the service account. |
| IAMMember `<n>-workload-identity`, `<n>-backup-workload-identity` (only with `backup`) | `roles/iam.workloadIdentityUser` on the service account for the Kubernetes ServiceAccounts `<n>` and `<n>-backup`, whose pods GKE's metadata server then gives its token. |
| StorageClass `<namespace>-<n>` (only without `storageClassName`) | `pd.csi.storage.gke.io` with `type: pd-balanced`, `reclaimPolicy: Retain`, so the disk outlives its claim, `volumeBindingMode: WaitForFirstConsumer`, so the disk is made in the pod's zone, and `allowVolumeExpansion: true`. |
| ConfigMap `<n>-config` | `legion.xml`, the server's `config.d` (see [The server](#the-server)), and with `backup`, `backup.xml`, the backups' endpoint. |
| Secret `<n>-users` | `users.xml`, the server's `users.d`: the logins, each by its password's SHA-256; with `backup`, `backup.xml`, `legion_backup` and its profile. |
| ConfigMap `<n>-scripts` | `access-sync.sh`, the script of the server pod's `access-sync` sidecar. |
| ServiceAccount `<n>` (only with `backup`) | The servers' account, which mounts no token and carries `iam.gke.io/gcp-service-account` naming the backups' service account. |
| ConfigMap, Service, NetworkPolicy and StatefulSet `<n>-keeper`, PodDisruptionBudget `<n>-keeper` (only with `replicas` above 1) | The Keeper ensemble (see [More than one replica](#more-than-one-replica)): `keeper.xml`; a headless Service of ports 9181 (client) and 9234 (Raft) that publishes the pods before they are ready; an Ingress policy admitting TCP 9181 from the server pods and TCP 9234 from the Keeper pods alone; three protected pods on claims `raft-<n>-keeper-<0..2>` of 10 GiB of the store's class; and `maxUnavailable: 1`. |
| Service `<n>` | Headless: ports 8123 (HTTP) and 9000 (native) of the server pods. |
| NetworkPolicy `<n>` | An Ingress policy on the server pods: TCP 8123 and 9000 from every pod of each `clientNamespaces` namespace, TCP 9000 from the reader's pod and, with `backup`, from the backup job's, and above one replica TCP 9009, the interserver port, from the server pods. Every other port, Keeper's among them, is admitted to nobody. |
| StatefulSet `<n>` | The servers, `replicas` pods `<n>-0` and up, protected (see [Its disk and the protected StatefulSet](#its-disk-and-the-protected-statefulset)). It waits on the StorageClass, both ConfigMaps, the Secret and, as there are, the Keeper ensemble, the ServiceAccount and the Google grants. |
| PodDisruptionBudget `<n>` (only with `replicas` above 1) | `maxUnavailable: 1` over the server pods, so a drain or an upgrade leaves a server up. |
| ConfigMap `<n>-reader` | `redpanda-connect.yaml`, Legion's reader configuration in its nkey form (`telemetry.ReaderNkeyConfig`), which Legion's store tests run too. |
| Secret `<n>-reader` | `legion_connect`'s password, under the key `clickhouse-password`. |
| Deployment `<n>-reader` | One reader pod, `Recreate`, since a second reader would bind the same durables (see [The reader](#the-reader)). It waits on its ConfigMap and its Secret. |
| NetworkPolicy `<n>-reader` | An Ingress policy on the reader's pod that admits nothing: nothing calls the reader. |
| ServiceAccount, Secret, ConfigMap, CronJob and NetworkPolicy `<n>-backup` (only with `backup`) | The backup job (see [Backups](#backups)): its account, carrying `iam.gke.io/gcp-service-account`; its `clickhouse client` file holding `legion_backup`'s password, under `client.xml`; its script, `backup.sh`; the CronJob, which waits on those three and on the Google grants; and an Ingress policy on its pods that admits nothing. |

### The server

The server's pod runs `image` on the image's own entrypoint and `config.xml`, as the image's user
`clickhouse` (uid 101, which is also the pod's `fsGroup`), at `cpu` and `memory`, beside the
`access-sync` sidecar at `100m` and `256Mi`. Its data is on the claim `data-<n>-0`, of
`diskSizeGb` GiB, at `/var/lib/clickhouse`. `config.d` and `users.d` are mounted whole, so no file
the image puts there applies:

- `config.d/legion.xml` listens on every address on 8123 and 9000 and closes the MySQL and
  PostgreSQL ports. It runs ClickHouse Keeper inside the server, a one-node ensemble on loopback,
  with `<zookeeper>` naming it; sets the macros `shard`, `01`, and `replica`, the pod's name;
  configures distributed DDL and the interserver port, without which an `ON CLUSTER` statement and
  the Replicated database engine are refused; and keeps the roles and grants Legion's migrations make
  in replicated storage, Keeper's, ahead of `users.xml`. Logs go to the container's output alone.
- `users.d/users.xml` limits the image's `default` user, which has no password, to loopback
  (`127.0.0.1`, `::1`), with access management: it is the pod's administrator, reached only from
  inside the pod. It holds `legion_schema` with `telemetry.SchemaGrants`: SELECT and INSERT with the
  grant option and every CREATE, ALTER and DROP of tables and views on `events.*`, CREATE ROLE, ALTER
  ROLE on `legion_reader` and on `legion_dispatch_reader`, and CLUSTER; `legion_connect` with INSERT and SELECT on `events.bus_in` granted directly, the grants of
  the role `legion_bus_writer`; `legion_read` with the role `legion_reader`; and `legion_dispatch`
  with the role `legion_dispatch_reader`, which carries Dispatch's read limits.

A change of `legion.xml` or of the sidecar's script restarts the server, since an annotation of the
pod holds each file's SHA-256; a change of `users.xml` reaches the running server, which reloads
`users.d` when a file in it changes.

The sidecar runs `clickhouse-client` as `default` over loopback every 30 seconds. While the server
has no database `events`, it makes it with the Replicated engine, before Dispatch's first migration,
which needs it. And when the roles `legion_reader`, `legion_dispatch_reader` and
`legion_bus_writer` exist and `legion_read` or `legion_dispatch` does not hold its role, it runs
`SYSTEM RELOAD USERS`: `users.d` grants a role only when the server reads the file, and Dispatch's
first migration makes the roles after the server starts. So the read logins hold their roles within
30 seconds of that migration, with no restart; until then they read nothing.

Each probe asks `/ping` on 8123: the startup probe gives the server ten minutes to load its tables,
then readiness asks every 10 seconds and a minute without an answer restarts the server.

### The reader

The reader's pod runs `readerImage` with `run /etc/legion/reader/redpanda-connect.yaml`, as the
image's user `connect` (uid 10001, also the pod's `fsGroup`), at `250m` and `512Mi`, with no
ServiceAccount token, since it calls no Kubernetes API. Its environment:

| Variable | Value |
| --- | --- |
| `LEGION_READER_NATS_URLS` | `natsUrls`, joined with commas |
| `LEGION_READER_NATS_NKEY_FILE` | `/var/run/secrets/envoy/nats-seed`, the key `natsSeedSecretKey` of the Secret `natsSeedSecretName`, mounted read-only with mode `0440` |
| `LEGION_READER_CLICKHOUSE_ADDRESS` | `<n>.<namespace>.svc.cluster.local:9000` |
| `LEGION_READER_CLICKHOUSE_USER` | `legion_connect` |
| `LEGION_READER_CLICKHOUSE_PASSWORD` | from the Secret `<n>-reader` |

The hub admits the reader by the public key of that seed, as a user of kind `clickHouse` among its
`users`, which grants it the durables' info, pulls and acknowledgements and `_INBOX.>`; the store's
namespace must be among the hub's `clientNamespaces`. A durable that does not exist yet fails its
input's connect, which the reader tries again, with no restart, until the durable appears: the
session listener makes `clickhouse-notifications` at its start, and the webhook listener makes
`clickhouse-ci`. A change of the configuration or of `legion_connect`'s password restarts
the reader. Its probes ask `/ping` on 4195.

### Its disk and the protected StatefulSet

The StatefulSet is protected with Pulumi's `protect`: a change of `diskSizeGb` or
`storageClassName`, which changes its claim template, would replace it, so the preview fails and
nothing is applied; so does a move between one replica and more (see
[More than one replica](#more-than-one-replica)). Each claim is kept when the StatefulSet is deleted
or scaled down (`persistentVolumeClaimRetentionPolicy`, `Retain` for both), and the component's
StorageClass keeps the disk when the claim is deleted. Without `backup` the store keeps no backup.

To grow the disk, expand the claim first, then bring the StatefulSet to the new size without
replacing the running pod, as [The protected StatefulSet](clustered-nats-hub.md#the-protected-statefulset) does for the
hub: patch `data-<n>-0` (above one replica, each `replica-<n>-<i>`) to the new size, which the
component's class allows, and wait for its capacity; delete the StatefulSet object alone
(`kubectl -n <namespace> delete statefulset <n> --cascade=orphan`); take it out of the stack's state
(`pulumi state unprotect` and `pulumi state delete` on its URN); then set `diskSizeGb` to the new
size, change nothing else, and run `pulumi up`, which creates the StatefulSet, protected again,
whose controller adopts the running pods and their claims.

To delete the store, first unprotect the StatefulSet with `pulumi state unprotect`, and above one
replica the StatefulSet `<n>-keeper` too, and with `backup.location` the bucket; the claims, the
disks and the bucket outlive them until you delete them.

### More than one replica

With `replicas` 2 or 3, ClickHouse Keeper runs apart from the servers, as the StatefulSet
`<n>-keeper` of three pods: a Raft quorum of three survives the loss of one member, and the pods
spread one per zone, held hard (`topology.kubernetes.io/zone`, `maxSkew: 1`, `DoNotSchedule`,
`minDomains: 3`), and one per node, so the loss of a zone takes one member. On a cluster with nodes
in fewer than three zones a member stays Pending rather than share a zone. Each member runs
`clickhouse keeper` from `image`, so both sides of the coordination protocol are one release, on
`keeper.xml`, which names the three at their stable names
`<n>-keeper-<i>.<n>-keeper.<namespace>.svc.cluster.local`; its Raft id is its ordinal plus one. It
is ready while it answers `mntr` on 9181 as the quorum's leader or a follower, and runs at a
request of `250m` and `1Gi` with a CPU limit of `1`, since the leader compacts its log after each
snapshot under a lock every heartbeat takes, which a limit at the request can stretch past the
election timeout. Its log and snapshots are on the claim `raft-<n>-keeper-<i>`, 10 GiB of the
store's class.

Each server's `legion.xml` names the three members instead of running a Keeper of its own
(`eventstore.EnsembleConfigXML`), and the server names itself to the other replicas as
`<pod>.<n>.<namespace>.svc.cluster.local`, where they fetch the parts they lack on port 9009. An
init container, `keeper-wait`, holds the server until a member answers as the quorum's leader or a
follower, since a server whose Keeper does not answer at its start exits. The macro `replica` is
the pod's name, and each server's `access-sync` sidecar makes the database `events` on its own
replica, which the Replicated engine joins to the others: the new replica takes every table from
the database's log in Keeper and fetches each part from another replica. The roles and grants
Legion's migrations make are in Keeper too, so every replica holds them. The servers spread over the
zones as the members do, `minDomains` their count, and the PodDisruptionBudget `<n>` keeps all but
one up. Dispatch, the reader and the backup job reach the store at
`<n>.<namespace>.svc.cluster.local`, the headless Service, whose name answers with the ready
servers' addresses.

Raising `replicas` from 2 to 3 adds a server that joins as above. Lowering it from 3 to 2 stops
`<n>-2` and leaves it a replica of the database in Keeper, where each of Legion's `ON CLUSTER`
statements waits for it for 180 seconds and then fails, as it does for any replica that is away.
So once the update has stopped it, drop it from a remaining server and delete its claim, so a later
raise starts `<n>-2` empty and it joins again; the component's StorageClass keeps the disk:

```sh
kubectl -n <namespace> exec <n>-0 -c clickhouse -- clickhouse client --query "SYSTEM DROP DATABASE REPLICA '<n>-2' FROM SHARD '01' FROM DATABASE events"
kubectl -n <namespace> exec <n>-0 -c clickhouse -- clickhouse client --query "SYSTEM DROP REPLICA '<n>-2' FROM DATABASE events"
kubectl -n <namespace> delete pvc replica-<n>-2
```

A server whose claim still holds the database after its replica was dropped serves it read-only.
Neither change touches the claim template.

A store of one server keeps its Keeper's log on its own claim, `data-<n>-0`, and the metadata of its
tables and roles in that Keeper, which a store of several does not run. So the servers of several
take claims of the template `replica`, and a change of `replicas` between 1 and more on a running
store changes the StatefulSet's claim template: the preview plans to replace the protected
StatefulSet and fails, and nothing is applied. The move is a backup and a restore into a store on
empty claims:

1. With `backup` set and applied, stop the reader, so each message from here on stays in its
   durables until the reader runs again: `kubectl -n <namespace> scale deployment <n>-reader
   --replicas=0`.
2. Take a backup now and wait for it:
   `kubectl -n <namespace> create job --from=cronjob/<n>-backup <n>-backup-move`, then
   `kubectl -n <namespace> wait --for=condition=complete job/<n>-backup-move --timeout=3h`. The
   job's log names the backup's object.
3. Delete the StatefulSet `<n>`, which stops the servers, and take it out of the stack's state: its
   URN is the line of `pulumi stack --show-urns` that ends in `kubernetes:apps/v1:StatefulSet::<n>`;
   run `kubectl -n <namespace> delete statefulset <n>`, `pulumi state unprotect '<urn>'` and
   `pulumi state delete '<urn>'`. Moving to one server, also unprotect the StatefulSet `<n>-keeper`
   (its URN ends in `kubernetes:apps/v1:StatefulSet::<n>-keeper`), which the next update deletes.
4. Delete each claim an earlier move left that the new servers would take: moving to several,
   `replica-<n>-<i>` and the Keeper's `raft-<n>-keeper-<i>`; moving to one, `data-<n>-0`
   (`kubectl -n <namespace> get pvc` lists them). The component's StorageClass keeps their disks;
   with a `storageClassName` of your own, check its reclaim policy first.
5. Set `replicas`, or unset it, and run `pulumi up`. It makes the StatefulSet on empty claims, and
   the Keeper ensemble or, moving to one, deletes it; Dispatch's migrations make the tables in the
   new store within five minutes.
6. Restore the backup into the new store, as [Restoring a backup](#restoring-a-backup) says.
7. Start the reader again, which stores what its durables held since step 1:
   `kubectl -n <namespace> scale deployment <n>-reader --replicas=1`. `pulumi up` leaves the
   Deployment's live replica count as it is while its inputs are unchanged.

The claims of the store you moved from stay until you delete them.

### Backups

With `backup`, the CronJob `<n>-backup` backs the store up on `backup.schedule`, in UTC, one run at
a time (`concurrencyPolicy: Forbid`), starting no run more than an hour late, each run given 3 hours
in all and one retry. Each backup is one object of the backups' bucket, the bucket `backup.bucket` names
or one the component makes in `backup.location`, named `<backup.prefix><UTC second>.tar`
(`events/` by default), which ClickHouse's own `BACKUP DATABASE events, TABLE system.roles TO
S3(...)` writes: the database and the roles Legion's migrations make, with their grants and read
limits, which a restore needs beside the tables. Every backup is full, since an incremental rests on
its base and a count of backups kept says nothing of which bases they need. After each backup the
job deletes every object of the prefix of that name's form but the newest `backup.keep` (7 by
default).

No key exists anywhere. The server signs its writes with the token of the backups' Google service
account, which GKE's metadata server gives the server's pods: `config.d/backup.xml` names the
prefix as an `<s3>` endpoint with ClickHouse's `gcp_oauth` client, the pods run as the Kubernetes
ServiceAccount `<n>`, which names the Google account, and the account holds
`roles/iam.workloadIdentityUser` for that ServiceAccount and `roles/storage.objectUser` on the
bucket. The cluster runs Workload Identity, as every Autopilot cluster does, in the project of the
`gcp` provider, whose pool, `<project>.svc.id.goog`, the grant names.

The job runs `image` as the server's user, with `clickhouse client` as the login `legion_backup`,
whose password, generated, the job's Secret holds and `users.d/backup.xml` holds only as its
SHA-256. `legion_backup` holds `BACKUP` on `events.*` and on `system.roles` and `WRITE` on the S3
URLs under the prefix alone, and its profile sets `s3_allow_server_credentials_in_user_queries`,
without which ClickHouse refuses a query the server's own credential signs. The job lists and
deletes the prefix's objects through Cloud Storage's JSON API, with the same account's token, which
its ServiceAccount `<n>-backup` gives it. A run's log names each object it writes and deletes; a
failed run leaves the CronJob's Job failed, which `kubectl -n <namespace> get jobs` shows.

Setting `backup` on a running store restarts its servers once: the server reads the endpoint file
only at its start, and its pods move to the ServiceAccount `<n>`.

A backup holds what the server it reads held when ClickHouse fixed each table, during the
statement. Above one replica it reads the server the headless Service's name answers with, which
holds every part within moments of the others.

### Restoring a backup

A backup restores into a new store, such as one on new claims: before Dispatch's migrations reach
it, or after, when they have made the tables and the roles and the reader has stored rows there.

1. Choose the backup: `gcloud storage ls gs://<bucket>/<prefix>` lists them, the newest last
   (`<bucket>` is the output `backupBucket`).
2. In a server pod, as the pod's administrator, restore it once:

   ```sh
   kubectl -n <namespace> exec <n>-0 -c clickhouse -- clickhouse client \
     --s3_allow_server_credentials_in_user_queries=1 \
     --query "RESTORE DATABASE events, TABLE system.roles FROM S3('https://storage.googleapis.com/<bucket>/<prefix><name>.tar') SETTINGS allow_non_empty_tables = true"
   ```

   The server reads the object with its own Google token. Each table that exists already takes the
   backup's rows beside its own, so a second run of the statement would hold each of them twice; a
   table or a role the migrations made already is left as it is, the same release's migrations
   having made the backup's. Above one replica, the other replicas fetch the restored parts.
3. Within 30 seconds the `access-sync` sidecar reloads `users.xml`, so the read logins take the
   restored roles.

The backup holds no row the reader stored after it. When the store being replaced still runs, stop
the reader before the backup, as [More than one replica](#more-than-one-replica) does, so those
messages stay in its durables and reach the new store.

### Inputs

| Input | Default | What it is |
| --- | --- | --- |
| `kubeconfig` | required | A secret: the kubeconfig of the cluster the store runs on, from which the store builds its Kubernetes provider. May come from another resource or stack. |
| `namespace` | required | The existing namespace every namespaced child is created in, a DNS label. The component never creates it. |
| `name` | `event-store` | The StatefulSet's and its headless Service's name, and the stem of every other child's: a DNS-1035 label of at most 45 bytes, a letter first, so `<n>-reader` stays within the 52 bytes a Deployment's name may have. |
| `image` | required | The ClickHouse server, pinned by digest: `<name>@sha256:<64 lowercase hex digits>`. Legion's store tests run `clickhouse/clickhouse-server` 26.8.34.13. It also runs the `access-sync` sidecar, with its `clickhouse-client`. |
| `readerImage` | required | Redpanda Connect, pinned by digest. Legion's store tests run `redpandadata/connect` 4.123.0. |
| `diskSizeGb` | `100` | The server's claim, in whole GiB, at least 10, the least size of a pd-balanced disk. See [Its disk and the protected StatefulSet](#its-disk-and-the-protected-statefulset) for growing it. |
| `storageClassName` | the component's own class | The claim's StorageClass, a DNS subdomain. Unset, the component declares `<namespace>-<n>` (see the table above). |
| `cpu`, `memory` | `2` and `8Gi` | The server container's size, Kubernetes quantities, each rendered as both its request and its limit. With the sidecar's, the pod must hold between 1 and 6.5 GiB of memory per CPU, or Autopilot raises the smaller of the two. |
| `natsUrls` | required | The NATS servers the reader reads the bus from, at least one, none holding a comma, nothing but spaces or a control character. May come from another resource, such as the hub's `serviceUrl`. |
| `natsSeedSecretName`, `natsSeedSecretKey` | required | The existing Secret in `namespace`, a DNS subdomain, and its key, holding the reader's NATS nkey seed. The component mounts it by reference and never reads it. |
| `clientNamespaces` | required | The namespaces admitted to the server's ports 8123 and 9000, Dispatch's among them: at least one, each a DNS label, none repeated. |
| `replicas` | `1` | How many servers run, each a replica of the database `events`: 1, 2 or 3. Above 1, Keeper runs as `<n>-keeper` (see [More than one replica](#more-than-one-replica)); a running store moves between 1 and more by a backup and a restore. |
| `backup` | none | A scheduled backup (see [Backups](#backups)), with the `gcp` provider among the component's providers: `schedule`, required, a CronJob schedule in UTC, five fields separated by single spaces or a macro such as `@daily`; `keep`, `7` by default, how many backups the prefix keeps, 1 to 1000; exactly one of `bucket`, an existing bucket's name, which may come from another resource such as a bucket of the deployment's own, checked once it resolves, and `location`, where the component makes one; `prefix`, `events/` by default, segments of lowercase letters, digits, `.`, `_` and `-`, each ending in `/`; and `accountId`, `<n>-backup` by default, the id of the Google service account the component makes, 6 to 30 lowercase letters, digits and `-`, a letter first. The other fields are plain. |

Every plain string input holding an nkey seed is refused naming the input, never quoting the value,
as is a `kubeconfig`, a URL of `natsUrls` or a `backup.bucket` holding one once it resolves.

### Outputs

`namespace` is `namespace`; `httpUrl` is `http://<n>.<namespace>.svc.cluster.local:8123` and
`nativeAddress` `<n>.<namespace>.svc.cluster.local:9000`. `schemaUser` is `legion_schema`,
`readerUser` `legion_read` and `dispatchReaderUser` `legion_dispatch`; `schemaPassword`,
`readerPassword` and `dispatchReaderPassword` are their passwords, secrets. With `backup`,
`backupBucket` is the backups' bucket and `backupPrefix` their prefix; without, both are empty.

### YAML example

Add the `hub` and `dispatch` properties below to the
[clustered NATS hub example](clustered-nats-hub.md#yaml-example) and the
[Dispatch example](gcp-dispatch-operations.md#yaml), respectively.

```yaml
resources:
  random:
    type: pulumi:providers:random
  gcp:      # the gcp provider of the cluster's project, which the backup's bucket and account take
    type: pulumi:providers:gcp
    properties:
      project: example-project
  hub:      # add to envoy-infra:gcp:ClusteredNatsHub
    properties:
      clientNamespaces: [envoy, dispatch, event-store]
      users:
        - name: clickhouse
          nkey: <public key of the reader's seed>
          clickHouse: true
  store:
    type: envoy-infra:gcp:EventStore
    properties:
      kubeconfig: ${kubeconfig}
      namespace: event-store
      image: example/clickhouse-server@sha256:<digest>
      readerImage: example/connect@sha256:<digest>
      natsUrls: ["${hub.serviceUrl}"]
      natsSeedSecretName: event-store-reader-seed
      natsSeedSecretKey: nats-seed
      clientNamespaces: [dispatch]
      replicas: 2
      backup:
        schedule: "25 3 * * *"
        location: us-central1
    options:
      providers:
        - ${random}
        - ${gcp}
  dispatch: # add to envoy-infra:gcp:Dispatch
    properties:
      eventStore:
        url: ${store.httpUrl}
        schemaUser: ${store.schemaUser}
        schemaPassword: ${store.schemaPassword}
        readUser: ${store.dispatchReaderUser}
        readPassword: ${store.dispatchReaderPassword}
```

The Secret `event-store-reader-seed` holds, under `nats-seed`, the seed whose public key the hub's
`clickhouse` user names.

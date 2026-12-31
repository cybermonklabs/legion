# envoy-infra

## Deployment components

| Component | What it deploys |
| --- | --- |
| <a name="hostlistener"></a>`host:Listener` | A listener on a Docker host. |
| <a name="the-aws-components"></a>`aws:NatsService` | NATS with JetStream on Amazon ECS Fargate, reachable through Cloud Map and Tailscale. |
| `aws:WebhookListener` | The webhook listener on Fargate, with a load balancer target and alarms. |
| <a name="awsdispatch"></a>`aws:Dispatch` | Dispatch on Fargate, with PostgreSQL, object storage, and backups. See [database role setup](docs/gcp-dispatch-inputs.md#database-roles-on-an-instance-of-your-own). |
| <a name="awssecretsbroker"></a>`aws:SecretsBroker` | The secrets broker on Fargate, with Aurora PostgreSQL and nightly dumps. |
| <a name="awseventstore"></a>`aws:EventStore` | ClickHouse and its event reader on one Amazon EC2 instance, with a retained disk. |
| `gcp:NatsHub` | NATS with JetStream on one Google Cloud virtual machine on a tailnet. |
| <a name="gcpclusterednatshub"></a>`gcp:ClusteredNatsHub` | Three NATS servers on Google Kubernetes Engine (GKE), with an optional session listener and tailnet entry. |
| <a name="gcpdispatch"></a>[`gcp:Dispatch`](docs/gcp-dispatch-inputs.md) | Dispatch on GKE with Cloud SQL. Configure [inputs](docs/gcp-dispatch-inputs.md#inputs) and [database roles](docs/gcp-dispatch-inputs.md#database-roles-on-an-instance-of-your-own). |
| <a name="gcpeventstore"></a>`gcp:EventStore` | ClickHouse and its event reader on GKE, with optional replication and Cloud Storage backups. |

Component names use the `envoy-infra:` prefix in Pulumi, for example `envoy-infra:gcp:Dispatch`.
Both GCP hubs take `protectedConsumers {projects, listenerMachineIds}` beside a static listener, daemon or seeded hub listener.

## Commands and runbooks

- <a name="envoy-infra-buckets"></a>[`envoy-infra buckets`](docs/buckets.md): create copied key-value buckets, diagnose missing buckets, and prepare a restore. See also [break-glass creation](docs/buckets.md#until-the-cutover-create---break-glass).
- <a name="envoy-infra-topology"></a>`envoy-infra topology`: list, check and apply declared JetStream stores and consumers.
- `envoy-infra routes`: check a clustered hub's routes after an authorization change.
- `envoy-infra barrier-read` and `step-read`: check a clustered hub stack with a census that they start, before a barrier capture or a layout step.
- [`envoy-infra waiting-items-metrics`](docs/nats-hub.md#waiting-items-monitoring): serve the count, bytes and oldest age of the hub's waiting items beside a NATS server.
- `envoy-infra census read`: start one UID-fenced census and report a reading or a no-reading reason.
  The `envoy-infra:index:CensusGate` resource refuses an envelope with a field that its release does not know, so take this command and the provider from one release.
  Every command outcome exits zero, including a refused read and a failed stdout write.
  An exit of zero is not a usable reading.
  A gate protects only a resource that depends on it (`dependsOn`): with `--continue-on-error`, an update whose gate is refused still applies each resource that does not.
- [`envoy-infra census readers`](#census-readers): name each reader whose deliveries a store of the hub takes, before a NATS server build refuses such readers.
- <a name="envoy-infra-fanout"></a>`envoy-infra fanout marks`: end the mark of a suspended session, or close the wait for an owner that is gone, where the owner does not do it itself.
- <a name="envoy-infra-render"></a>`envoy-infra render`: print AWS startup scripts, listener environment or metric filters without Pulumi.

## Install

### Start the message server, listener and Dispatch in one update

On Amazon, define `aws:NatsService` with `authorization`.
Give `configPath` a writable path such as `/tmp/nats-server.conf` and give `configHeader` a line such as `Managed by Pulumi`.
Configure the server's Tailscale OAuth client in `tailnetClientSecretArn` with permission to register a node with the specified `tailnetTags`.
Put the message server, listener, and Dispatch in the same Virtual Private Cloud (VPC).
Allow the listener and Dispatch task security groups to connect to port 4222 on the message server.
Give each caller its own NATS user and grant.
Use the listener release's `core.ListenerPermissions` to generate the shared listener's grant for its configured machine ID. [NATS users and grants](docs/nats-hub.md#the-hubs-users)
Register the public key of a dedicated bucket operator with the [bucket grant](docs/buckets.md#the-bucket-operators-grant).
Pass the operator's secret ARN in `aws:WebhookListener.bucketsSeedSecretArn` and the listener's separate seed ARN in `seedSecretArn`.
When the same update creates the secrets, pass each `SecretVersion` resource's `secretArn` output so the task waits for the value.
Give the listener the explicit `aws` and `command` providers.
Set `natsServiceArn` and `natsTaskDefinitionArn` from the message server's `serviceArn` and `taskDefinitionArn` outputs, and take `natsUrls` from its `internalUrl`.
Run Pulumi on a machine with Bash, the AWS CLI, and standard shell utilities.
The AWS CLI uses its own credentials. It needs `ecs:DescribeServices`, `ecs:ListTasks`, `ecs:DescribeTasks`, `ecs:RunTask`, and `iam:PassRole` for the services and roles involved.
Give the AWS CLI credentials enough lifetime for the bucket provisioning command, which can take up to 115 minutes.
The command waits up to 100 minutes for the current NATS task definition to have a healthy primary deployment in Amazon Elastic Container Service (ECS).
The provisioning task connects to the first address in `natsUrls`.
The listener's one-off task creates missing copied buckets at the listener's replica count before its service starts.
The update fails before starting the listener if an existing bucket has a different replica count or configuration.

Give `aws:Dispatch` the NATS address and a separate Secrets Manager seed in `natsSeedSecretArn`.
Use the `SecretVersion` resource's `secretArn` output if this update creates the Dispatch seed.
Set the listener's `internalUrl` as Dispatch's `envoyUrl` and pass the listener component in Dispatch's Pulumi `dependsOn` option.
The listener creates the `ENVOY_NOTIFICATIONS` stream that Dispatch needs to start.
For a database with ownerless projects, set `projectOwnerFallback` to the lowercase email of a full member.

On Google, give `gcp:ClusteredNatsHub` a `listener` and set `bucketProvisioning.seedSecretName` and `bucketProvisioning.seedSecretKey` to a Kubernetes Secret in the hub's namespace.
Register that seed's public key with the same [bucket grant](docs/buckets.md#the-bucket-operators-grant).
Omit `bucketProvisioning` during `heldRender` and when both `streamsOperatorMade` and `authCallout` are enabled. These modes remove permissions the Job needs.
The static bucket grant is for hubs without `privateProjects`.
For a private-project hub, follow the [operator procedure for a first deployment](docs/buckets.md#first-deployment-replacement-and-restore) before starting the listener.
Include the Dispatch namespace in the hub's `clientNamespaces`.
If the stack creates the Secret, make the hub depend on it.
The hub runs the bucket creation Job after its three message servers are ready and before its listener starts.
On an existing hub, the Job can retry for up to ten minutes while the running servers reload the operator's grant.
For in-cluster Dispatch, set `natsInCluster: true` and use the hub's `serviceUrl` as `natsUrl`.
Pass the hub component in Dispatch's Pulumi `dependsOn` option so the bucket Job and listener finish starting first.
Set `natsReplicas: 3` and give each listener and Dispatch its own credential.

Use an Envoy image that includes `envoy-infra` for the listener and the provisioning task.
Apply the components and their credentials with one `pulumi up`.
On upgrades, check the preview for replacement of a database, disk or store before applying.
Before upgrading an existing Amazon deployment, check whether its message server already enforces authorization.
Plan for the Amazon message server to be unavailable during its first restart after the upgrade while it loads the existing store.
Configure a credential for every caller before applying the upgrade to a server that currently accepts anonymous traffic.
If the server has an anonymous fallback, make each publish and subscribe allow start with a literal subject token.
Keep JetStream administration on authenticated users.

### Dispatch on Amazon

Provide `listener` for a multi-task deployment. Point `listener.listenerArn` at an HTTPS Application Load Balancer listener with a certificate for `listener.hostname`. Set the load balancer DNS name, ARN suffix, security group and an available rule priority. Give `listener.trustedProxyRanges` the subnets of the proxy addresses and set the load balancer's `routing.http.xff_header_processing.mode` to `append`. For sign-in, set `signIn` to the Cognito pool, identity provider, issuer and admitted group. Dispatch registers the HTTPS `/auth/callback` on the client it creates.

With `tailnet`, the Tailscale sidecar provides HTTPS for its DNS name. Its persisted node identity is held by one API task, so an update of that task interrupts traffic until its replacement is ready. A separate worker can scale independently.

For replicas behind the load balancer, set one `roles` entry with `roles: [all]`, or choose `[api, rooms]` and `[worker]` in two entries. Give each a `name` and either `replicas` or an `autoscaler` with `minReplicas`, `maxReplicas`, and `targetCpuUtilization`. `cpu` uses ECS CPU units and `memory` uses MiB. Set `poolSizes` on each role to tune its PostgreSQL pools. Set `connectionBudget` to the connections reserved for Dispatch. The check includes the migration and all tasks ECS can start during the rollout.

The image supplies `/srv/dispatch-web`, `curl`, and `/bin/sh`.
The component runs the image's migration once after database bootstrap and before updating the app services, load balancer target group, listener rule, or private DNS.
Keep the old release serving during compatible migrations.
The new services wait for `/readyz` before they take traffic.
Use `startService: false` while restoring data into a new stack, then turn it back on to migrate and start the servers.

Set `databaseStandby: true` for an Aurora instance in a second Availability Zone. With `existingDatabaseServer`, supply the database server and let its owner manage failover. `databaseEngineVersion` selects the version of the managed cluster. `databaseClientImage` applies to bootstrap, dump and restore. For an external server newer than the default PostgreSQL 18 client, configure an Alpine client image at least as new as the server. `databaseConnectRoles` grants database connection permission to existing roles. Keep the database and storage resources in the preview when upgrading, and use the published restore task for recovery.
If the existing database's master secret stores the password in a JSON field named `password`, append the ECS selector `:password::` to `existingDatabaseServer.masterSecretArn`.

When Dispatch creates its VPC, each Availability Zone has its own NAT gateway.
On upgrade, traffic from the second private zone starts using the Elastic IP of its new NAT gateway with the same subnet and route table association.
Include the new Elastic IP in any external allowlists.
For a supplied VPC, configure egress routes in each private subnet.

`appSettings` configures issue write policies, inbound identity and route allowlists, GitHub App and verdict settings, browser origins, embedding, profiling and NATS. Set `pushKeySecretArn` to reuse an existing VAPID web push key. Set `legionStateTokens` to `{url, secret}` entries with each project's exact Dispatch origin and its Secrets Manager token ARN. Supply a digest-pinned `mergeWindowImage` and `appSettings.mergeWindowRepos` to enable the private merge-window conflict service.

Use `envoyAwsTokenAudience` for Dispatch's calls to the listener and `broker: {url, audience, awsRoleToken: true}` for calls to the broker's HTTPS API. Use each recipient's configured audience. The broker's endpoint needs a certificate the Dispatch image trusts. The component's task role name is `<namePrefix><component name>-task-role`, under `iamPath`, which defaults to `/<component name>/`. Configure that full role ARN in the listener's AWS allowlist and as `dispatchPrincipal`, and grant it the required operations in the broker. In a single update, form the ARN from the account, path and name so the listener need not wait for the Dispatch component that waits for it. Read back `taskRoleArn` from the component after the update.

### The AWS provider for `aws:NatsService`

#### The consumer contract

Set both the version and the download URL of the corrected provider on the consumer's existing explicit AWS provider registration.
Pass that provider in the component's `providers` option.
Installing an archive or changing the Envoy-infra SDK pin alone does not select an AWS provider for the component.

To move an existing stack, make one update.
In it, the same `aws` provider registration changes only its version and download URL, with no change to its name or configuration, and the component moves to the Envoy-infra release that requires the corrected provider.
Run a preview of that update first, and apply it only when the preview shows no replacement of the Cloud Map service or the ECS service.
The component refuses any other provider version, so an update that moves the component without the provider fails before it changes anything.

Every other resource that uses the same registration moves to the corrected provider too, which is built on the Pulumi AWS release its version starts with.
Nothing here proves that move for those resources: for a registration on a newer AWS provider it can be a downgrade, so read their part of the preview as well.
A separate `aws` provider instance for the component suits a new stack only: moving an existing component's children to another provider instance is a change no proof covers.

## Census readers

`envoy-infra census readers` names each reader that delivers to a subject that a store of the same account takes.
A reader is a JetStream consumer, and a store is a stream.
The command asks each NATS server's monitoring port, changes nothing and needs no credential:

```sh
envoy-infra census readers \
  --server n-0=http://<address of n-0>:8222 \
  --server n-1=http://<address of n-1>:8222 \
  --server n-2=http://<address of n-2>:8222
```

Name every server of the hub, each by the address of its own port and never by an address that they share.
From outside the cluster, forward port 8222 of each pod to a port of its own.
Use the release that you are going to deploy, because the command compares the readers with the stores that this release declares too.

### What a finding means

The store stores each message that the reader delivers as a new message.
A NATS server with the rule against this refuses to make such a reader, and refuses to give a store a subject to which a reader delivers.
A reader from before that rule goes on, but nobody can make it again after it ends.
So find these readers before you roll out a server build with the rule.

| The line begins with | Meaning |
| --- | --- |
| `found, now:` | A store takes the subject now. |
| `found, only after the deploy:` | No store takes the subject now, but a store of this release does: the notification stream or a store of `envoy-infra topology list --json`. |

Each line gives the account, the store, the subject, the reader, the stream that it reads and a server that knows it.
A reader's name and its subject can hold the name of a project or a session, so keep the output out of public places.

### What to do with a finding

1. Find the program that made the reader, from the reader's name and subject.
2. Change the program so that it delivers to a subject that no store takes, such as an inbox, or stop it if nobody needs it.
3. Delete a reader that stays: `nats consumer rm <stream> <reader>`.
   A cluster does not find a direct reader by its name.
   A direct reader is only in the memory of the server that the line names, so restart that server to end it.
4. Run the command again until its last line says `total: 0 found`.

### When the command gives no result

It exits 0 when every server answered, also when it found readers.
It exits 1 when the reading is not complete, names the reason and says nothing of the readers.
Then correct the cause and run it again:

- A server did not answer.
- The cluster has more JetStream servers than `--server` names.
- Two names lead to one server.
- JetStream is off on a server, or its answer has no accounts, streams, consumers or configuration.

It exits 2 for a flag that it cannot use.

### What the command cannot show

- An answer does not show that direct readers were left out, because nats-server does not count them.
  The command always asks for them.
  A program that gives its own answers to `natscensus.FindStoredReaders` must ask for them too: `direct-consumers=true` at `/jsz`, or `direct_consumer` in the request to the system account.
- The reading is of one moment.
  A server that still loads its stores reports only a part of them, so run the command when each server's `/healthz` is good.
- On a hub with an account layout, a store that moves to another account is compared only where it is now.
  A store that no account has yet is compared in every account.

## `envoy-infra roles generation`

### How the commands are proved

`rolegeneration`'s tests run against `rolegeneration/rolegenerationtest`, a fake of the two Cloud Storage JSON API calls the package makes, a media read and a multipart upload under `ifGenerationMatch`, which applies the condition as Cloud Storage does and logs each request.
They check the body's rules and bounds, that an advance is idempotent on its recovery id, that concurrent advances with one id make one step and with two ids two, that a stale update makes an advance read again, that `CreateAt` only creates, that an unreadable body is refused and never written over, and that a body exactly 64 KiB long is written and read back while one a byte longer is refused as a refused write and never sent.
CI's build graph selects them as `//packages/envoy/rolegeneration:rolegeneration_test`, which runs under the race detector.

The command lives in package `roles`, beside `seed`, `render`, `buckets`, `routes` and `topology`.
Its tests, `cmd/envoy-infra/generation_test.go`, are part of `//packages/envoy/infra/cmd/envoy-infra:envoy-infra_test`, which CI's build graph selects and which runs under the race detector, against the same fake, through `STORAGE_EMULATOR_HOST`.
The tests check that missing or malformed flags fail before any request, that `show` prints
`object_generation` above 2^53 without rounding, and that `advance` does not store that field.
`TestRolesGenerationCommandNeedsNoNATS` runs the built binary's create, advance and show commands
against the local storage fake. Both `NATS_URL` and `NATS_URLS` point at a loopback listener, and the
test requires it to receive zero connections. The credential tests check that an unusable
credentials file causes exit 1 without printing its contents, and an invalid `--object` causes
exit 2 before the client reads that file.

### The released command

`scripts/generation-release-check.sh` proves a published release of the command against Cloud Storage.
It runs in a Kubernetes Job in namespace `builds`, after `release-envoy-infra.yaml` has published a release that contains the change, and never in CI.
It reaches Cloud Storage with the Job's Application Default Credentials and GitHub with no token.
Its three inputs, all required, come from the environment: `GENERATION_TEST_RELEASE`, the release's tag, `envoy-infra-v<version>`; `GENERATION_TEST_OBJECT`, a new object `gs://<bucket>/<name>` for this run; and `GENERATION_TEST_MERGE_COMMIT`, the full 40-hex commit the release must contain.

Before it extracts anything, it fetches the tag's history without trees, with no token, takes the tag's commit from it, and checks that the merge commit is an ancestor of that commit.
It downloads this machine's archive and `SHA256SUMS` with `gh release download`, and checks the archive's SHA-256 against its one line of `SHA256SUMS`.
Then it verifies the archive's provenance with `--repo cybermonklabs/legion`, `--cert-identity` set to this repository's `release-envoy-infra.yaml` read from `main`, `--source-ref refs/heads/main` and `--deny-self-hosted-runners`, plus `--source-digest` set to the tag's commit.
`gh attestation verify` fetches attestations only with a token, so the script fetches the archive's attestation bundles itself, with no token, from the public endpoint `https://api.github.com/repos/cybermonklabs/legion/attestations/sha256:<digest>`, and verifies the archive against them with `--bundle`.
Each attestation of that answer holds its bundle inline or names a `bundle_url` in its place; for the latter the script downloads the bundle with no token, at most 16 MiB of raw Snappy, and decodes it with `python3`, which only that form needs.
A failed download, bytes that do not decode, or a decoded bundle that is not one JSON object fails the check before anything is extracted; the downloaded bundle is verified like an inline one.
It extracts the binary alone, requires `--version` to print the tag's version, and builds nothing from source.

The object must not exist yet.
gcloud, not the command, reads the object for each comparison: its generation, then the bytes of exactly that generation.
The sequence:

1. `advance --object <object> --recovery-id A --create-at 1` exits 0 and prints `1`.

2. `advance --object <object> --recovery-id B` exits 0 and prints `2`.

3. `show --object <object>` prints one JSON object of exactly the six keys: `generation` 2, `recovery_id` `B`, `state` `moving`, `from` and `stamp` null, and `object_generation` a decimal string.
   The bytes gcloud then reads hold exactly the five fields, equal to `show`'s, and `object_generation` equals the generation gcloud read.

4. `advance --object <object> --recovery-id B` again exits 0 and prints `2`, and a second `show` passes the same checks; gcloud reads the same generation and identical bytes (`cmp`), and `object_generation` still equals that generation.

5. `advance --object <object> --create-at 1 --recovery-id C` exits 0 and prints `2`; gcloud reads the same generation and bytes, and a last `show` still reports `recovery_id` `B` and that generation.

It prints an evidence block: the merge commit, the tag and its commit, the archive's SHA-256, the verified certificates, the binary's version, the object, every command with its exit status, stdout and stderr, each read's generation and bytes, and each comparison's result.
It prints no credential and no token.
It exits 0 when every step held, 1 with `generation-release-check: FAIL: <reason>` when one did not, and 2 on a missing or malformed input, a missing tool or a platform with no archive.

## Writer hold recovery

### Restoring a lost hold row

The route stores a restored row only at one above the highest gen
its log holds, which no command can read: a restore at any other gen is refused naming that gen
(`restore_gen`), which `Bootstrap` answers as a `RestoreGenError` once the log holds entries. Each
log entry carries the row the operator signed, with its signing time and signature, and the route
judges a restore only by a latest entry that verifies and that its floor of the row takes, so it
refuses a restore at or below a row it served, read or wrote, and a log emptied under one: each is
409 `below_floor`, and nothing is stored. The client bounds the gen too: once it has verified a row
at gen N (read, moved or restored it), every restore it sends, `released` and `Bootstrap`'s gen 1
included, goes at N+1 alone, and any other gen is `ErrUnknown` with nothing sent. A client that has
seen no row, a process that has just started, has no seen gen, and then only the route bounds it.
A row lost mid-hold is restored `held` with its hold id (`RestoreRow`, which sends it at N+1, or
follows `restore_gen` once when it has seen no row); `RestoreRow` reads the hold's journal first and
refuses `held` for a hold whose `hold release` or `hold abort` is done, and the route stores `held`
only after a verified `prepare` or `held` entry of the same hold id, so a hold that `hold abort`
from `prepare` ended, which leaves no journal entry, is not held again. A row lost after a hold
ended, or before the first, is restored `released`: take the gen the `RestoreGenError` names and run
`RestoreRow` with it, `released` and no hold id (or the ended hold's), which reads no journal and
sends the row once at that gen. A row lost while the hold is `prepare`, before its journal starts
or after, is restored the same way, `released` with that hold's id, the row `hold abort` from
`prepare` would have written. When the journal was written, `hold abort` then runs on the released
row: Admit admits it while the journal shows prepare (no done `hold set`, no ended entry), the
cohort-delete route deletes the hold's cohort on that row, and abort's done entry ends the journal.
When the row was lost before the journal was written, there is nothing for Admit to read: run
`hold abort`, whose cohort delete the route admits on the released row of a hold with no done
record, and which writes no entry. The next hold starts with `hold set` and a new hold id. The route
stores `released` only after a verified `released` entry; after a `prepare` entry only with that
entry's hold id, since a `prepare` row refuses no client and a `released` row under another id, or
none, would leave the prepared hold's cohort and journal where no command reaches them (409
`hold_mismatch`, whose `hold_id` field names the prepared hold, `RouteError.HoldID` in the
operator's client: name it and restore again); or after a `held` one whose hold's signed journal
shows `hold release` or `hold abort` done. After any other `held` entry it refuses
`bad_transition`, so no restore frees every client while a command of a hold may run. Whatever the
latest entry, it first reads every hold's journal, an ended hold's included, against the broker's
record floor, its signature and the log: an older version than one the broker wrote or served,
one that does not verify, or one bound to rows this log does not hold is unknown (409
`below_floor`). A journal is bound to the log by its entries: each names the hold row it was
written under, its gen and signing time (`Operation.Row`: the row `Admit` read for an intent, the
row read when a done or stop entry is written), and a journal one of whose entries names a row
the verified log does not hold, or names none, is refused: another history's journal put back
without the log entries it names, or one whose hold's log entries were cut or deleted. An entry
whose row's log entry is there but does not verify is refused naming that entry's signature error,
and the key id when its key has left `BROKER_NATS_HOLD_SIGNING_KEYS`. A journal whose entries all
name rows the log holds binds, another history's included when the writer puts back its log
entries too (the cases that still store, below). It then refuses a `released` row, naming a hold
or none, while a hold's signed journal shows `hold set` done and no end, or shows `hold set` not
done while the verified log holds that hold's `held` entry: that hold is held by its own record. A
done `hold release` or `hold abort` shows a hold ended. A verified `released` entry naming a hold,
at any gen, shows it ended only while its journal shows the end that history admitted: `hold
release`'s or `hold abort`'s intent as that command's latest entry, cut before its done entry, and
no other command's intent pending. Nothing else shows a hold ended. After a point-in-time restore,
or saved rows put back into a log cut back, the log holds entries of two histories: gens and
signing times say nothing across holds, so a later hold's `prepare` says nothing of a hold, and the
live hold's own `released` entry from the other history says nothing of whether this history ended
it, so it ends a hold idle between commands, stopped, or running one no more than it ends one whose
journal admitted no end. Each refusal names the hold, and for a signature whose key has left
`BROKER_NATS_HOLD_SIGNING_KEYS` that key's id (`RouteError.Message` in the operator's client); it
advises restoring the row `held` with the hold's id only when the route admits that restore, after
a log whose latest entry is that hold's own `prepare` or `held` entry, and otherwise names the
log's latest entry by its phase, gen and hold id. The log and the floors are per database and per
process: a database writer who empties the log, or cuts it back to an earlier entry, lets
`Bootstrap` or a restore at the gen it names write a row again on a replica that has served no row
since it started, sent by a client that has seen no row; the journals stop a `released` row then
only while a hold's journal shows it held.

Three cases still store a `released` row while a hold is live, each a database writer's. First,
the live hold's own `released` entry from another history put back with `hold release`'s or `hold
abort`'s intent written and the row not yet moved: the end was begun, but in `hub-restore` its
check may not have run, `hold release`'s disk check or the check in which `hold abort` compares
each disk with the done prove's record, and may write a stop, before it moves the row. Refusing it
would refuse a genuine end cut after its intent. Second, the live hold's `held` entry deleted while
`hold set` runs, which makes the log look like an abort from `prepare`. Third, another history's
journal of the live hold put back together with the log entries it names, from a fork taken while
the row was `held`: every entry that history wrote while the row sat at `held` names the `held`
row both histories share, and each entry it wrote under a row it moved to, its release's done
entry, names that history's own `released` row, which the writer puts back too, so the journal
binds, with no restart; nothing in the database tells that state from that history's own lost
row. A history cut after its row's move and before its release's done entry wrote no entry under
a row it moved to: every entry of its journal names the shared `held` row, so the journal binds
even put back alone, and the restore is then refused 400 `bad_transition`, since the journal
shows `hold set` done and no end. Put back with that history's `released` entry, it stores, not
because of the binding but because that entry ends the hold by the rule for a `released` entry
above: its journal shows `hold release`'s intent as that command's latest entry, cut before its
done entry. Any copy of the hold tables taken while a hold was live is the third case's input, so
a saved copy of them from mid-hold is as sensitive as a writer's access. A floor both
replicas share, kept outside the database, is the remedy for this case.

The residual: a database writer can leave the operator no restore on any route, and that lasts
after the writer stops. Each of these does it: one unsigned insert of a done record under a hold
id no hold uses; an older version of any hold's journal put back, an ended hold's included,
whether on a replica that saw the newer one or, for a version from while the hold was held, on
any replica; another history's journal of a hold put in this one's place without the log entries
it names; a live hold's done record deleted; an ended hold's `released` entry deleted; the log cut
back under any hold's entries while that hold's journal stays; or an entry from another history
put back above a live hold. Every `released` restore is then refused, and a `held` one too unless
the log's latest entry is that hold's own and its done record is there; with
`BROKER_NATS_HOLD_READ=true` every client but the operator and the `connection-cut` login is refused meanwhile. No route can tell
such a record from a live hold's journal a writer broke, and skipping it would free every client
mid-hold. The refusal names the rows: 409 `below_floor` naming the hold whose done record does not
verify, is older than one the broker saw, or holds an entry whose hold row the log does not hold
(naming the entry and that row's gen) or whose log entry does not verify (naming the entry, the
signature error, and the key id when its key has left the list, with step 4 of the rotation below
as the repair); 400 `bad_transition` naming the hold whose journal shows it held while the log's
latest entry, named by its phase, gen and hold id, is not that hold's, and when the log names that
hold released, the released entry's gen with the two causes the route cannot tell apart: that
entry put back from another history, or an older version of this hold's journal put back; or 400
`bad_transition` naming the hold of a latest `held` entry that has no done record. The hand repair,
by an admin of the database that holds the hold's rows, starts by reading the named hold's rows (`select * from nats_hold_records
where hold_id = '<hold>'` and `select * from nats_hold_log where hold_id = '<hold>' order by gen`),
then by cause:

- A done record no hold of the operator's wrote: delete it by name (`delete from nats_hold_records
  where hold_id = '<hold>' and kind = 'done'`), then send the restore again.
- A journal put back, another history's or an older version, or a done record or log entries
  deleted: restore them from a backup, then send the restore again. A journal whose entry names a
  row the log lost to a cut-back, of a hold whose journal shows it ended, may instead be deleted by
  name; then restart each broker replica that served the row before the cut, since a replica that
  did not start again keeps refusing the cut log under the row it served (409 `below_floor`), and
  send the restore again.
- An entry from another history put back above a live hold, which the refusal names as the log's
  latest entry or as the `released` entry naming the hold: first compare the named hold's journal
  with a backup. When the backup holds a later version of it, one that shows `hold release` or
  `hold abort` admitted or done, the journal was put back older and that `released` entry is the
  hold's genuine end: restore the journal (the case above) and keep the entry, since deleting it
  would hold an ended hold again. Otherwise delete the entry by gen
  (`delete from nats_hold_log where gen = <gen>;`); restart each broker replica that answered a
  restore since it was put back, since judging that restore took the entry into the replica's
  floor of the row, which then refuses the log below it until the replica starts again; then
  restore the row `held` with the live hold's id.

### Rotating the hold signing key

`BROKER_NATS_HOLD_SIGNING_KEYS` is the one list every hold row,
record, log entry, record delete and cutover row verifies against, and so is every records-only
copy (`internal/bus/kvrecords`), which is signed with the same key. Every signature names its key:
it is `<key id>.<signature>`, the key id the unpadded base64url of the first 8 bytes of the public
key's SHA-256 (`signedrecord.KeyID`), which holds no key material. A record whose key has left the
list reads as unknown, and a done record that does then refuses every `released` restore, naming
the hold and the key id; so does a journal the new key wrote last whose entries name log entries
the old key signed, naming the entry and the old key id. The log and the journals are kept: no
route deletes a log entry or a done record, so after any hold the old key signed, its rows stay
until step 4, the hand repair, deletes them, and until then the old key stays in the list,
verify-only. Verify-only is the operator's practice, not a rule the broker enforces: the broker
takes any write a listed key signs. So a rotation goes in this order:

1. Add the new public key to `BROKER_NATS_HOLD_SIGNING_KEYS` beside the old one, and roll it out to
   the broker and to every command that verifies the hold's rows.
2. Sign with the new key alone, and destroy the old private key: the operator's commands hold only
   the newest private key. Then, in a routine rotation, run one hold under the new key, which
   re-signs the hold row, and within it re-sign each family's cutover row with `PutCutover` at the
   state it holds, so the first read in step 3 lists neither and step 4 deletes neither.
3. Read which stored rows the old key signed, by its id (`<old>` below), in the login's database: the
   one that `BROKER_NATS_LOGIN_DATABASE_URL` names, or the broker's own where it is unset. In the
   other one the read lists nothing, or rows that nobody reads any more. A signature written before
   signatures named their key has no dot, so `split_part` gives the whole signature and the read
   lists it too:

   ```sql
   select 'nats_hold' as tbl, gen::text as row from nats_hold where split_part(sig, '.', 1) in ('<old>', sig)
   union all select 'nats_hold_log', gen::text from nats_hold_log where split_part(sig, '.', 1) in ('<old>', sig)
   union all select 'nats_hold_records', hold_id || ' ' || kind || ' ' || key from nats_hold_records where split_part(sig, '.', 1) in ('<old>', sig)
   union all select 'nats_hold_record_deletes', hold_id || ' ' || kind || ' ' || key from nats_hold_record_deletes where split_part(sig, '.', 1) in ('<old>', sig)
   union all select 'nats_cutover', family from nats_cutover where split_part(sig, '.', 1) in ('<old>', sig);
   ```

   Then read which records-only copies it signed, with `<copies>` the directory the copies are
   kept under: each copy is a directory whose `manifest.sig` opens with its key's id and a dot, or
   holds no dot when it was written before signatures named their key. The read first counts the
   copies, and when the directory holds none it says so on stderr, naming the directory. Its exit
   status is 0 when it lists a copy the old key signed, 1 when the directory holds copies and none
   is the old key's (the clean answer), and 2 when the directory holds no copy at all, so a wrong
   directory never reads as clean, to a person or to a script that reads stdout or the exit status.
   It runs in a subshell, so pasted into an interactive shell its exit does not close that shell:

   ```sh
   ( count=$(find <copies> -name manifest.sig | wc -l)
   if [ "$count" -eq 0 ]; then echo "no manifest.sig under <copies>: not the records-only copies' directory" >&2; exit 2; fi
   grep -rlE --include=manifest.sig '^(<old>\.|[^.]+$)' <copies> )
   ```

4. The hand repair, which removes the old key. With no hold live, a database admin deletes by name,
   in the same database, every row the first read lists, the hold row and the cutover rows included,
   and for each log entry it lists, first the journal of that entry's hold, since the journal names
   the entry (one the new key wrote last, of a hold that began under the old key, still names rows
   the old key signed, and the restore reads a journal naming rows its log does not hold as
   unknown):

   ```sql
   delete from nats_hold where gen = <gen>;
   delete from nats_hold_records where kind = 'done' and hold_id in (select hold_id from nats_hold_log where gen = <gen>);
   delete from nats_hold_log where gen = <gen>;
   delete from nats_hold_records where hold_id = '<hold>' and kind = '<kind>' and key = '<key>';
   delete from nats_hold_record_deletes where hold_id = '<hold>' and kind = '<kind>' and key = '<key>';
   delete from nats_cutover where family = '<family>';
   ```

   When the read listed the hold row, deleting it leaves the auth service's view unknown, so with
   `BROKER_NATS_HOLD_READ=true` every client but the operator and the `connection-cut` login is refused from that delete until the
   restore; the hold step 2 runs under the new key re-signs the row, and then the read lists no
   hold row to delete. The read lists a cutover row only when step 2's re-signing was skipped, or
   for a leaked key, whose cutover rows are deleted, not re-signed. A deleted family has no cutover
   row until a hold's conversion or rollback writes one again (`Cutovers()`, which reads every
   family's row, fails on one left signed by a key no longer listed), and the streams census, which
   runs only once every family it declares has a `done` cutover row (INFRA-4015's plan), exits
   naming that step until the family is converted again, so a `hub-restore` hold, which a census
   completes, cannot complete either. Each copy the second read lists stops reading once the old
   key leaves the list: take it again with the new key, and delete the old one. Then remove the old
   key from the list, restart each broker replica (a replica that served the old row refuses an
   emptied or cut-back log under it until it starts again), and restore the row, when the read
   listed the hold row: `Bootstrap` when the log is empty, otherwise the restore at the gen its
   `RestoreGenError` names.

A key removed because it leaked takes step 4 as soon as no hold is live, since what it signed can
no longer be trusted, and its cutover rows are deleted rather than re-signed, since it may have
signed one no conversion wrote. When a hold is live, do steps 1 and 2 first, end the live hold
with the new key (`hold release`, or `hold abort` once a command stopped), and only then run both
reads in step 3 with the leaked key's id and follow step 4 as written.

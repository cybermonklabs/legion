# `envoy-infra:gcp:NatsHub`

NATS with JetStream on one Google Cloud VM that joins a tailnet, where its clients reach it, as
the NATS server `envoy-infra:host:Listener` connects to. How to install the plugin, give a
component its providers, and write a host's NATS seed is in [the module's README](../README.md).

`envoy-infra:gcp:ClusteredNatsHub` serves the same users from three NATS servers on a GKE cluster
instead of one VM: [The clustered hub](#the-clustered-hub-gcpclusterednatshub), at the end of this
document, says how it differs in running, updating and watching it.

## Purging the CI copy stream

Use `envoy-dispatch ci-purge --token-file <file> --seq <n>` or `--all` to purge
`ENVOY_CI_COPIES`, under a writer hold, while the hold row reads `held`; this build of `envoy-infra` has no command that starts one.
The purge is refused also while the row reads `held` where the broker runs with `BROKER_NATS_HOLD_READ` unset or on a hub with a layout step.
The command connects as the deployment's operator, the `BROKER_NATS_SERVICES`
entry of kind `operator`: it presents the operator's platform identity token, read once from
`<file>`, as the password of the user `service`, and takes its replies under the operator's inbox
prefix, `_INBOX_envoy._operator`. The auth service answers with `natsgrant.Operator` of the hold's
phase. Only `held` holds the stream's stored-message get and its purge: outside a hold the command
fails with the server's permissions violation on the get, before it writes a gap row or purges.
Dispatch's own user holds neither the purge nor the delete of `dispatch-ci`. A hub without the auth
service admits no such token. Before purging, the command records one gap row in Dispatch's
database, from the first `dispatch-ci` message above its acknowledgement floor to the purge's last
sequence. It needs `DATABASE_URL` and the hub's NATS URLs. That span may hold messages already
acknowledged out of order, since NATS does not report those message identities. Do not replace
the stream or change the `dispatch-ci` consumer while the command runs:
its identity recheck and purge are not atomic. Dispatch checks that the copy stream's first
retained sequence passed the recorded gap before it spends a GitHub read. The purge does not
touch `ENVOY_CI_RECEIPTS` or `ENVOY_NOTIFICATIONS`; do not delete individual copies.

## The stores of the role service

[The role service](../../cmd/role-service/README.md) keeps nine stores, and `envoy-infra topology apply` makes them before its first start:

| The run | The stores that it makes |
| --- | --- |
| `--set native` | the buckets `envoy_role_leases`, `envoy_role_succession` and `envoy_role_outcomes`, and the streams `ENVOY_ROLE_MAILBOXES_0` to `ENVOY_ROLE_MAILBOXES_3` |
| `--set today`, the default | the buckets `envoy_role_groups` and `envoy_role_groups_copy` |
| `--set one` | all nine |

Go in this order:

1. Deploy this release's auth service on every deployment that answers the hub's sign-ins.
   The run's rights come from the one that answers it, and an older one refuses the calls on these stores, which ends the run with an error.
2. Deploy the servers with [`accountLayout: native`](#the-layout-of-new-servers) from this release.
   Their accounts file gets the imports for the run's calls on the seven stores there.
   The two `envoy_role_groups` buckets can be made only on a hub with no layout step.
   At the step `first-hold` the run makes them but cannot write their records, so it fails, and so does each later one.
   At `containment` it cannot make them.
3. Set [the login level](#the-login-level) to 4 or higher.
   From level 1 on, `notifications.envoy.mailbox.>` is denied to every client that is no writer of it, and only from level 4 on are both `envoy_role_groups` buckets denied to every other login too.
   No run looks at the level.
4. Run `envoy-infra topology apply` on each set of servers, and give the run that makes the two `envoy_role_groups` buckets `ENVOY_COPIED_BUCKET_REPAIR=first:envoy_role_groups` in its environment.
5. Start the role service ([Move to the role service, and back](../../cmd/role-service/README.md#move-to-the-role-service-and-back)).
   On a hub with two sets of servers, give it both addresses ([On two sets of NATS servers](../../cmd/role-service/README.md#on-two-sets-of-nats-servers)).
6. On a hub with two sets of servers, take the variable out before a group moves to the role service.
   With `--set one` it can stay.

**Why the two buckets need the variable.** They hold the record of each role group, which says who serves its roles.
With the variable, a run that finds no store of the role service on its servers makes the two buckets first and writes the first record of each group, which names the listener.
Only then it makes the other stores of its row.
Without the variable, such a run makes none of them, prints a line that says so and ends with exit code 0, and so does `check`.
A run with `--set native` needs no variable, since the two buckets are not on its servers.

After a group has moved to the role service, a new record that names the listener gives each of its roles a second holder.
So no run may take a loss of both buckets for a first time:

- **On one set of servers,** a run with `--set one` makes both buckets before any other of the nine.
  Where another one stands without them, they are lost: a run makes neither, with or without the variable and whatever its `--set` is, names the two and ends with exit code 1.
  Where all nine are lost, no record of a role is left, and a run with the variable makes them as on a new hub.
- **With two sets,** the run for today's servers finds no other store of the role service there, and cannot tell the two apart.
  So there a person says which it is, and takes the variable out after the first run.

More about the two buckets:

- Never make the two buckets by hand without their records: a listener takes such a bucket for a lost one and serves no role.
- Where one of the two stands, each run makes the other, empty, with or without the variable, and the role service copies the records into it.
- A run that is stopped before it has written both records leaves `envoy_group_keys` at `unwritten` in the metadata of `KV_envoy_role_groups`.
  The next run writes the records that are missing and takes that entry out, with or without the variable.
- The variable can also hold a list with `first:envoy_role_groups` as its last word, behind a comma.
  This release reads no other word of it.
- `--stores` takes the two buckets only together.
- Do not make one of the other seven alone on a hub with one set, as `--stores` can: each later run then takes the two buckets for lost.

Each run with `--set native`, and each with `--set one` where the two buckets stand or are lost, makes each of the other seven that is missing, also one that the hub has lost, and it comes back empty.
So while one of them is lost, keep the topology Job from running until you have followed [When one store is lost](../../cmd/role-service/README.md#when-one-store-is-lost).
While both `envoy_role_groups` buckets are lost, keep it from running until you have followed [The two buckets of the groups' records](../../cmd/role-service/README.md#the-two-buckets-of-the-groups-records).

The seven add 27.41 GiB of file store on each native server, and the two buckets 0.14 GiB on each of today's servers.
`--max-store-bytes` makes them smaller where a run makes them.

## Deleting the role service's nine stores

The role service keeps its data in nine streams (`natsgrant.RoleServiceStores`). The operator that
the section above describes may delete each of them by its exact name while the hold row reads
`released` or `prepare`. In those phases it may not read, purge, create or change one of them, and it
may delete no other stream. In `held` it may delete every stream on a hub with no layout step. On a
hub at a step, the user `service` may delete none of the nine in `held`
(`natsgrant.HeldClientsOperator`), and has the nine deletes again once the hold has ended. At the step
`containment` none of these deletes reaches its store.

While the hold row cannot be read, the operator may delete none of the nine, since a hold may stand.
The deletes work again once the row can be read. A broker with `BROKER_NATS_HOLD_READ` unset reads no
row, and answers as in `released`.

The phase counts when the login signs in.
An open connection keeps its rights until it ends, ten minutes at most, also when a hold starts or the row can no longer be read.

**On two sets of servers** ([Two sets of servers](#two-sets-of-servers)) `KV_envoy_role_groups` and `KV_envoy_role_groups_copy` stand on today's servers, and the other seven on the new ones.
The steps below are for one set.

Use this when one of the nine is lost, but not when the lost ones are `envoy_role_groups`, `envoy_role_groups_copy` or both.
These two hold the same keys, so a lost one comes back alone while the other stands: the next run of the deploy job makes that store again, and the role service copies the keys.
Delete nothing then.

**When both are lost and the other seven stand,** delete none of the seven, because they hold good leases and unread mail.
The one exception is in step 2.
On two sets of servers that is the loss of both on today's servers while the new ones stand.
Start no listener again and roll none out until step 3 is done: a listener that starts before then finds a hub without a role service, and serves every role itself.
Keep the topology Job from running until the last step is done, on both sets of servers.
With `ENVOY_COPIED_BUCKET_REPAIR=first:envoy_role_groups`, a run for today's servers takes the loss for a first time and writes records that name the listener.
And once step 2 has deleted the leases, a run makes that bucket again at once, which is too early.

1. Make the two again with a login of your deployment that may, in the form that [Connections and stores](../../cmd/role-service/README.md#connections-and-stores) lists.
   Leave the entry `envoy_group_keys` out of their metadata: a run of the topology Job takes a bucket that has it for a new one, and writes records that name the listener.

2. If the listeners' bucket `envoy_roles` was lost too, delete `KV_envoy_role_leases`, although it is whole.
   A claim that a listener took without the records can be newer than the lease, and the service would go by the older lease.
   Do this before step 3, because the service uses the leases again as soon as the records stand.

3. Write the record of each group with the side that served it last, as [The two buckets of the groups' records](../../cmd/role-service/README.md#the-two-buckets-of-the-groups-records) says.
   Until then each call for a role hears `unavailable`.

4. If you deleted the leases in step 2, give both commands of step 3 `--leases-lost` as well.
   Make the bucket again once both have said `The store can be made now.`, in the form of step 1.
   Each agent then claims its role anew, above the old lease and above the claim at the listener.

The deploy job is the provisioning Job that runs `envoy-infra topology apply`.
Both ways need a release whose deploy job makes one of the nine again only where `ENVOY_COPIED_BUCKET_REPAIR` names it with `create:`.
The deploy job of this release reads no such value, and it makes a lost store of the native servers again at each run.
So with this release stop nothing and delete nothing, and keep that job from running while one is lost ([The stores of the role service](#the-stores-of-the-role-service)).

The steps are for [the clustered hub](#the-clustered-hub-gcpclusterednatshub): `envoy-infra barrier-read`, which they need, refuses a hub on one machine.
Without the setting, the deploy job of such a release makes none of the nine again.
**Before you stop or delete anything,** check each of these.
While one does not hold, stop nothing, delete nothing, and wait:

- A reviewed change that sets `ENVOY_COPIED_BUCKET_REPAIR` to `create:` with the names of all nine, separated by commas, is approved and ready to deploy.
  Name the five buckets there without `KV_`, as in `envoy_role_groups`, and the four mail streams as the commands below do.
  Where the setting still stands from an earlier repair, the change that takes it back is deployed first.

- Every server of the hub answers and is at the login level that keeps other clients from writing role mail, and no client is connected that an older login service let in.
  `envoy-infra barrier-read` with `--deny 'notifications.envoy.mailbox.>'` passes only then ([The login level](#the-login-level)).
  Else the deploy makes no store for the role mail.

Then a person deletes those that are left, and the deploy makes all nine again, empty:

1. Stop every replica of the role service, and wait until each process has ended.
   The listeners run on.
2. Send the nine deletes:

   ```sh
   for store in KV_envoy_role_groups KV_envoy_role_groups_copy KV_envoy_role_leases \
       KV_envoy_role_outcomes KV_envoy_role_succession ENVOY_ROLE_MAILBOXES_0 \
       ENVOY_ROLE_MAILBOXES_1 ENVOY_ROLE_MAILBOXES_2 ENVOY_ROLE_MAILBOXES_3; do
     printf '%s: ' "$store"
     NATS_USER=service NATS_PASSWORD="$(cat <file>)" nats req --raw --server nats://<hub>:4222 \
       --inbox-prefix _INBOX_envoy._operator "\$JS.API.STREAM.DELETE.$store" ''
   done
   ```

   `<file>` holds the operator's platform identity token.
   Judge each delete by its answer, not by the exit status:
   - `"success":true` says that the store is deleted.
   - `stream not found` (`err_code` 10059) says that it was lost already.
   - `Permissions Violation` says that the hub refused the call, whether the store stands or is lost.

   The operator may not list the streams, so send all nine.
   Where the hub refuses all nine, look at `broker_nats_callout_hold_unknown`: while it is 1, the broker cannot read the hold row.
   Send the nine again once it is 0.
3. Once each of the nine has answered with success or with `stream not found`, deploy the approved change at once.
   While one of the nine still stands, the deploy job makes none, names that store and ends with an error: delete the store and deploy again.
4. Start the role service once the job has made the nine.
5. Deploy the change that takes the setting back.

The deletes remove the holder of each role that the service has, and each role message that its holder
has not confirmed. If the service still runs, it also answers `unavailable` to each call and each send
from the first missing store on. A message that it stores before the delete of that mailbox is lost,
although its sender was told that it is stored. Once the nine are made again, a write that it decided
on an old store can land in the new one.

## Deleting the stream `KV_envoy_waiting_items`

A hub can hold a stream `KV_envoy_waiting_items`, which the declared table does not name and which no program reads or writes.
`envoy-infra topology apply` and `check` neither report nor change it, so an operator deletes it.
Until then its limit of 4 GiB counts toward each server's `maxFileStoreGb`, and `fileStore` in the output of `envoy-infra topology list --json` leaves it out.

The operator that [Purging the CI copy stream](#purging-the-ci-copy-stream) describes may list the streams and delete this one only while the hold row reads `held`, and only on a hub with no layout step.
On a hub with a layout step, only the operator user of the account that holds the stream may (`natsgrant.OperatorHeldIn`).
There, put that user in the place of `service` in both commands: `operator-notifications` at `first-hold`, where the stream stands in `JETSTREAM`, and `operator-store` at `containment`, where it stands in `STORE` (`natslayout.OperatorUser`).

1. List the streams:

   ```sh
   NATS_USER=service NATS_PASSWORD="$(cat <file>)" nats req --raw --server nats://<hub>:4222 \
     --inbox-prefix _INBOX_envoy._operator "\$JS.API.STREAM.LIST" ''
   ```

   `<file>` holds the operator's platform identity token.
   Delete nothing unless `state.messages` of `KV_envoy_waiting_items` is 0.
2. Delete the stream:

   ```sh
   NATS_USER=service NATS_PASSWORD="$(cat <file>)" nats req --raw --server nats://<hub>:4222 \
     --inbox-prefix _INBOX_envoy._operator "\$JS.API.STREAM.DELETE.KV_envoy_waiting_items" ''
   ```

   Judge the delete by its answer, not by the exit status:
   - `"success":true` says that the stream is deleted.
   - `stream not found` (`err_code` 10059) says that the hub does not hold it.
   - `Permissions Violation` says that the hub refused the call, whether the stream stands or not.

## Deleting the stream `KV_envoy_privacy_answer`

A hub can also hold a stream `KV_envoy_privacy_answer`, which the declared table does not name and which no program writes.
It can stay: it holds nothing, it has no byte limit to take from `maxFileStoreGb`, and only an earlier `envoy-infra topology` reads its state.
To delete it, follow the steps for [`KV_envoy_waiting_items`](#deleting-the-stream-kv_envoy_waiting_items) with its own name in both: at the same time, with the same user in each account, and only where its `state.messages` is 0.
Wait until no earlier `envoy-infra topology apply` runs on the hub, since that command makes the stream again, or stops where its grant refuses that.

## What `gcp:NatsHub` deploys

A hub whose `hostname` is `<h>` registers these resources, each a child of the hub and named after
`<h>` rather than after the hub's own name:

| Resource | Type | What it is |
| --- | --- | --- |
| `<h>-hub` | `gcp:serviceaccount/account:Account` | The VM's service account, account id `<h>-hub`. |
| `<h>-tailnet-auth-key` | `gcp:secretmanager/secret:Secret` | The secret `<h>-tailnet-auth-key`, replicated automatically. |
| `<h>-tailnet-auth-key` | `gcp:secretmanager/secretVersion:SecretVersion` | Its version, holding `tailnetAuthKey`. |
| `<h>-tailnet-auth-key-accessor` | `gcp:secretmanager/secretIamMember:SecretIamMember` | The service account's grant of `roles/secretmanager.secretAccessor` on that secret. |
| `<h>-listener-seed-accessor` | `gcp:secretmanager/secretIamMember:SecretIamMember` | Only with `listener`: the same grant on `listener.seedSecret`, a secret the consumer declares and writes. |
| `<h>-listener-log-writer` | `gcp:projects/iAMMember:IAMMember` | With `listener.alarms`, the VM service account's `roles/logging.logWriter` grant in the hub's project. |
| `<h>-listener-<condition>` | `gcp:logging/metric:Metric`, `gcp:monitoring/alertPolicy:AlertPolicy` | With `listener.alarms`, a log counter and alert policy for each of the nine listener conditions. The VM group waits for these and the log writer grant. |
| `<h>-network` | `gcp:compute/network:Network` | Only without `network`: an auto-mode network, with a subnetwork in every region. |
| `<h>-health-checks` | `gcp:compute/firewall:Firewall` | The hub's one firewall rule: tcp/8222 from Google's health-check ranges, `130.211.0.0/22` and `35.191.0.0/16`, to the VM's network tag `<h>-hub`. |
| `<h>-healthz` | `gcp:compute/healthCheck:HealthCheck` | An HTTP check of NATS's `/healthz` on port 8222, every 10 seconds, unhealthy after 6 failures. |
| `<h>` | `gcp:compute/instanceTemplate:InstanceTemplate` | The VM: `machineType`, a boot disk from Container-Optimized OS's `cos-stable` image family, the data disk, an external address for its way out to the image registries and the tailnet (see [The VM's external address](#the-vms-external-address)), the service account with the `cloud-platform` scope, the tag `<h>-hub`, and the cloud-config as its `user-data` (see [What the hub's VM runs](#what-the-hubs-vm-runs)). |
| `<h>` | `gcp:compute/instanceGroupManager:InstanceGroupManager` | The zonal group of that one VM, in `zone`. It keeps the data disk (see [The hub's data disk](#the-hubs-data-disk)), recreates the VM once the health check finds it unhealthy, from an initial delay after the VM is created that covers the first boot's read of the data disk (see [The first boot's read](#the-first-boots-read)), and replaces it when the template changes (see [Updating a hub](#updating-a-hub)). It is created after the key's version and the account's grants, since its first VM fetches the key when it boots and its listener fetches its seed when it starts, and `pulumi up` waits until it is `STABLE`. |

Every resource is in the gcp provider's project. The template's name is `<h>-` and a suffix the
provider adds, and the network, the firewall rule, the health check and the group are named after
their resource names with a random suffix, such as `<h>-healthz-292ee38`. The account id and the
secret id are exact, so two hubs in one project need two hostnames.

The hub's outputs are `natsUrl`, `nats://<h>:4222`, where its clients reach it over the tailnet,
and `instanceGroup`, the group's name.

## The hub's inputs

| Input | Default | What it is |
| --- | --- | --- |
| `users` | none | The NATS server's nkey users. See [The hub's users](#the-hubs-users). At least one is required unless the hub has a `listener`. |
| `protectedConsumers` | required with a consumer-naming user | `{projects, listenerMachineIds}`, two nonempty lists used to deny protected consumer calls that a static user's owner does not keep. Required beside a `listenerMachineId` user, a `daemon` user or the hub's own seeded listener. Where present, every listener and dispatch machine id, including the hub's own listener, must be listed; a host's `machineId` user is exempt. An invalid or repeated entry is refused. The denies grow with each project and listener machine id, and this hub carries its configuration in one instance metadata value, of which Compute Engine takes at most 256 KB; a hub that would pass that limit uses `gcp:ClusteredNatsHub`. |
| `tailnetAuthKey` | required | A secret: the Tailscale auth key the VM joins the tailnet with. Use a single-use, pre-approved key: the hub's service account can read it for as long as the hub exists, and so can root on the VM, the NATS container included, until the node has joined, so a reusable key would let either add devices with the hub's tags. The tailnet must let it advertise `tags`. May come from another resource or stack. |
| `hostname` | required | The VM's name on the tailnet and `natsUrl`'s host: 2 to 26 lowercase letters, digits and hyphens, starting with a letter and not ending with a hyphen (`^[a-z][a-z0-9-]{0,24}[a-z0-9]$`). It also names every child. |
| `tags` | required | The tailnet tags the VM advertises when it joins, each `tag:<name>`. At least one. |
| `zone` | required | The zone of the VM and its data disk, such as `us-central1-a`. Changing it makes a new group, with a new data disk: see [Updating a hub](#updating-a-hub). |
| `machineType` | `e2-small` | The VM's machine type. |
| `diskType` | `pd-balanced` | The type of the data disk the group creates for the hub's first VM: `pd-balanced` or `pd-ssd`, the types whose documented read rates the first boot's read of the disk is timed by (see [The first boot's read](#the-first-boots-read)). |
| `diskSizeGb` | `20` | The size, in GB, of that disk: at most 252 for `pd-balanced` and 506 for `pd-ssd`, the largest whose first-boot read fits the group's initial delay. |
| `natsImage` | required | The NATS server image, pinned by digest: `<name>@sha256:<64 lowercase hex digits>`, where `<name>` may end in a tag. Its entrypoint takes nats-server's arguments, as the official `nats` image's does. |
| `tailscaleImage` | required | Tailscale's image, pinned the same way. The unit configures it through containerboot's `TS_*` variables, as Tailscale's own image reads them. |
| `tailnetDnsName` | unset | The tailnet's DNS name, one label under `ts.net` (`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.ts\.net$`), such as `example-tailnet.ts.net`. Required for a hub with a `listener`, since the hub renders the address that listener answers on, `<h>.<tailnetDnsName>`, from it into the listener's `ENVOY_ALLOWED_HOSTS`; a hub without a listener may leave it unset. A plain value the program knows when it runs, never another resource's output. |
| `network` | created | The name or self link of the VPC network the VM and the firewall rule are in. Unset, the hub creates one, which has no firewall rule but the hub's. The VM has an external address and takes the network's rules for all its instances, so on a network whose firewall admits SSH from anywhere, as the default network's `default-allow-ssh` does, its sshd is reachable from the internet: see [The VM's external address](#the-vms-external-address). May come from another resource or stack. |
| `subnetwork` | unset | The VM's subnetwork, for a network with custom subnetworks: one in `zone`'s region. Only with `network`. May come from another resource or stack. |
| `listener` | unset | The hub's own Envoy listener: `image`, the listener's image pinned as the images above are; `seedSecret`, the id of a Secret Manager secret in the hub's project holding its NATS user's seed; `nkey`, that seed's public key; `allowedHosts`, any further address a client dials this hub by, beyond the hub's own `<h>.<tailnetDnsName>`, which it always serves; and the listener's broker check, `agentSecretsUrl`, `agentSecretsAudience` and `publicUrl`, set together or not at all. Each `allowedHosts` entry is a plain host name or IP address, rendered as written into the listener's `ENVOY_ALLOWED_HOSTS`. Two more inputs are optional: `senderMessagesPerMinute`, from 1 to 60000, and `senderMessageBurst`, at least 1 and only with a rate, the listener's limit on the messages each agent session sends. Set `alarms` to enable [the VM listener's log alarms](#the-vm-listeners-log-alarms). See [The hub's listener](#the-hubs-listener), [The listener's broker check](#the-listeners-broker-check) and [The listener's sender limit](#the-listeners-sender-limit). |
| `sessionUser` | unset | `name` and `nkey`, the NATS user a client presenting no credential becomes, granted `SessionPermissions`. See [The hub's users](#the-hubs-users). |
| `authCallout` | unset | The auth service's callout, a `nats:AuthCallout`, each of whose fields is required: `issuer`, the account public key whose seed signs the service's answers; `xkey`, the curve public key the server seals each request to, without which nats-server sends each connecting client's token to the service unsealed; and `serviceUser`, the `name` of the entry of `users` the service connects as. See [The auth service](#the-auth-service). Unset, the hub renders exactly what it rendered before callouts existed. |
| `privateProjects` | `false` | The deployment may make a Dispatch project private, as its own requirement for private projects asks. Refused without `authCallout`, beside a `sessionUser`, beside any entry of `users` but `authCallout.serviceUser`, beside the hub's own `listener`, whose user connects by a stored seed, and when `authCallout.serviceUser` is not a `permissions` entry or is granted more than the auth service's grant. `gcp:ClusteredNatsHub` takes one user more, the one that its `privateProjectsDaemon` names. See [The auth service](#the-auth-service) and [The daemons' shared login](#the-daemons-shared-login). |

`tailnetAuthKey`, `network`, `subnetwork` and `listener.alarms.notificationChannels` may come from another resource's output.
Every other input takes a value the program knows when it runs. The plugin refuses an output there and names the input, so the cloud-config is known at preview.

The hub refuses these before it registers anything. Each refusal of an input is a
`core.InputError` naming it: an entry of a list of strings by the list's own name, with its index
in the message (`tags` for `tags[1] "…" must match …`); a user of `users` as `users`, or by the
field's own path for its machine id (`users[0].machineId`) and for its `githubWebhook`
(`users[0].githubWebhook`); and the authorization's refusals of
the listener's user as `listener`, with an empty `listener.nkey` as `listener.nkey` and a user of
`users` named after `hostname` as `users`, and of the session user as `sessionUser`. A seed in the
hub's own name and a missing provider refuse no input, so neither is one.

It refuses:

- an nkey seed, found as `envoy-infra seed` finds one (`bus.HoldsSeed`: any type, either case,
  whole, inside a longer value, split by `.`, `-`, `_` or whitespace, or percent-encoded), in the
  hub's own name or an input it carries into the user data, a child or a refusal: `hostname`,
  `tailnetDnsName`, a tag, `zone`, `machineType`, `diskType`, an image, a user's `machineId`,
  `listenerMachineId` or `dispatchMachineId`, or the listener's `image`, `seedSecret`,
  `agentSecretsUrl`, `agentSecretsAudience`, `publicUrl` or one of its `allowedHosts`. The
  error names the input by its path and never its value, as
  `users[0].machineId: an nkey user seed, which is never an input of the hub (not echoed)`, and a
  seed in the hub's own name as `envoy-infra:gcp:NatsHub: the component's name holds an nkey seed
  (not echoed)`. `network`, `subnetwork` and `tailnetAuthKey` may come from another resource, so a
  seed in any of them fails the preview or update once it resolves, with the same error, before
  any child is registered with it: a NATS seed passed as the Tailscale key is refused before a
  Secret Manager version holds it, and the error never carries the secret. A seed in a user's
  `name` or a rule entry is refused by the authorization, as [The hub's users](#the-hubs-users)
  says, and a seed as a user's `nkey` is refused as an `nkey` that is no public key, without
  quoting it;
- a `hostname` outside the rule above;
- a `tailnetDnsName` outside the rule above, whenever it is set;
- no `tags`, or a tag that is not `tag:` followed by a letter and then letters, digits and
  hyphens, Tailscale's rule for a tag;
- an empty `zone`;
- an image that is not `<name>@sha256:<64 lowercase hex digits>`, with only letters, digits and
  `._/:-` in `<name>`: whitespace, `$` or `%` would split or expand the unit's command;
- an empty `machineType` or `diskType`, or a `diskSizeGb` below 1;
- a `diskType` other than `pd-balanced` or `pd-ssd`: `pd-standard` reads 0.12 MiB/s per GiB with
  no baseline, so its first-boot read takes over 8,500 s at any size, past the most the group
  waits, and an E2 VM, as the default `e2-small` is, attaches `hyperdisk-balanced` only by
  arrangement with Google's account team;
- a `diskSizeGb` above the largest for its `diskType`, with an error naming that size, as
  `diskSizeGb 253 is too large for a pd-balanced data disk: … the largest diskSizeGb that fits is
  252`;
- no `tailnetAuthKey`;
- `subnetwork` without `network`, since the firewall rule needs the network;
- no `users` and no `listener`, or a user refused as [The hub's users](#the-hubs-users) lists;
- a `listener` whose `image` is not pinned as above, whose `seedSecret` is not a secret id
  (`^[A-Za-z0-9_-]{1,255}$`, Secret Manager's rule, so a resource path such as
  `projects/<p>/secrets/<s>` is refused) or is the hub's own `<h>-tailnet-auth-key`, or whose
  `nkey` is empty. The hub also refuses a `listener.senderMessagesPerMinute` outside 1 to 60000,
  a `listener.senderMessageBurst` below 1, and a `listener.senderMessageBurst` with no rate, as
  `listener.senderMessageBurst is given without listener.senderMessagesPerMinute, and the service
  refuses a burst with no rate when it starts`
  ([The listener's sender limit](#the-listeners-sender-limit));
- a `listener` on a hub with no `tailnetDnsName`, since the hub renders the address its listener
  answers on from it, as `tailnetDnsName is required for a hub with a listener: …`. Pulumi
  refuses the hub while it previews it, before anything is registered;
- a `listener.allowedHosts` entry that is not a plain host name or IP address, named by its own
  index in that list, as `listener.allowedHosts[0] is "hub.internal.example:9020": want a host
  name or address with no port, scheme or path`: an entry carrying a port, a scheme, a path or a
  wildcard such as `*.example-tailnet.ts.net`. The listener refuses every such entry in its own
  `ENVOY_ALLOWED_HOSTS` when it boots, so a hub whose listener could not serve is refused before
  anything registers; the plugin additionally refuses an entry that is empty or carries
  surrounding whitespace, which the listener would have trimmed and served, since the entry is
  rendered into a comma-joined `docker run` argument where a space would split it;
- a `listener` broker check that sets one or two of `agentSecretsUrl`, `agentSecretsAudience` and
  `publicUrl` and not all three, naming the input left out and the one that asks for it, as
  `listener.publicUrl is required when listener.agentSecretsUrl is set: …`. The listener reads
  the three as one set and refuses a partial one when it boots, so the hub refuses it while
  Pulumi previews, rather than deploying a VM whose listener will not start;
- a value of that broker check carrying whitespace or a control character, as
  `listener.agentSecretsUrl holds whitespace or a control character, which
  ENVOY_AGENT_SECRETS_URL cannot carry (not echoed)`: each is rendered as one `docker run`
  argument, which a space would split, and the listener trims what it reads, so a value that is
  whitespace alone is no value at all there;
- a `sessionUser` whose `nkey` is empty;
- a missing provider.

## The hub's users

`users` holds the NATS server's nkey users, and `listener` and `sessionUser` add one each. Each of
`users` is `name`, `nkey` and exactly one of:

- `machineId`: the user of one host, whose listener and sessions all connect as it, granted
  `HostPermissions(machineId)`. Give it the
  listener's own `machineId`: the set names that machine's durable consumer and queue group. The set
  holds no stream's create or update, so that listener (`ENVOY_LISTENER_ROLE=host`) creates and
  raises no stream or bucket: a listener of a user of its own (`listener` or `listenerMachineId`)
  makes them first.
- `listenerMachineId`: the user of one listener alone, which no session shares, granted
  `ListenerHostPermissions(listenerMachineId)`: the listener's own set, the session consumers'
  calls included, with a plain `notifications.>` subscribe nothing
  uses any more. Give it that
  listener's `machineId`. Use it where the listener's process is the only one holding the seed,
  so it keeps its sessions' consumers; a host whose sessions connect as the same user takes
  `machineId` instead, since a session holding this set could create, pull and delete any
  session's consumer. Set `githubWebhook: true` beside it on the user of the one listener that
  receives GitHub's webhook (its `ENVOY_WEBHOOKS` names `github`). That user is granted
  `WebhookListenerHostPermissions(listenerMachineId)`: the same set, which may also publish
  GitHub's lane, `notifications.github.>`, and the CI lane, `notifications.ci.>`, and read and
  create the `ENVOY_CI_EVENTS` stream and ClickHouse's durable on it, `clickhouse-ci`. Every other
  set but `DispatchPermissions` denies GitHub's lane and the CI lane, so the server refuses a
  webhook listener's publishes as a user without the flag, unless it holds Dispatch's grant.
- `dispatchMachineId`: the user shared by `envoy-dispatch` and the listener beside it, granted
  `DispatchPermissions(dispatchMachineId)`. Give it that listener's `machineId`, since the set
  names its durable consumer and queue group. A `gcp:Dispatch` given `natsAudience` needs no such
  user: its two pods connect through the auth service instead, for machine id `<hostname>`, the app
  under a `dispatch` entry of the broker's `BROKER_NATS_SERVICES`, with the same grant, and the
  listener under a `dispatch-listener` entry, with the rights that it uses (`gcp:Dispatch`'s inputs).
- `daemon: true`: the dedicated user of one Legion daemon, granted `DaemonPermissions()`. Its seed belongs only to that daemon. The set
  holds no consumer delete, so the server refuses the delete each daemon start sends for the
  consumer its earlier releases made,
  `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-<project>-dispatch-server`: the server
  logs a `Publish Violation` naming it, which an `aws:NatsService`'s `auth-error` filter counts
  into `AuthErrors`; the daemon logs `NATS refused the daemon a permission` at error and
  `intake: an earlier release's durable consumer's delete was not answered in time` at warn, and
  starts. A daemon user that should delete that consumer takes `permissions` instead: the set's
  entries, that delete for its project, and a copy of the publish denies that the hub renders for
  `daemon: true`, since the hub adds no protected-consumer deny to a `permissions` user (below).

  The set also publishes the state lane and the worker lane of each project, `notifications.legion.*.state` and `notifications.legion.*.worker`.

  The set holds nothing of the task bucket `legion_tasks`.
- `clickHouse: true`: the user of the event store's NATS reader, Redpanda Connect, granted
  `ClickHousePermissions()`: the info, pull
  and acknowledgements of ClickHouse's durables, `clickhouse-notifications` on
  `ENVOY_NOTIFICATIONS` and `clickhouse-ci` on `ENVOY_CI_EVENTS`, and every reply inbox,
  `_INBOX.>`, the same grant the auth service answers the reader's broker-minted credential with.
  Its seed belongs only to the reader. The set holds no consumer create, so the reader binds only
  durables that exist: a listener whose user holds the session consumers' calls (`listener` or a
  `listenerMachineId` user) creates `clickhouse-notifications` at its start, and
  `envoy-infra topology apply`, or the webhook listener before it, creates `clickhouse-ci`.
  A hub with a layout step (`accountLayout`) refuses such a user ([The account layout](#the-account-layout)).
- `permissions`: `{publish, subscribe}`, each a `nats:Rules`, an `allow` list and an optional
  `deny` list of subject patterns, for any other client. The hub renders these rules as they are
  given: it adds neither the protected-consumer denies nor the denies of the subject families that
  only named writers publish. A user that copies a built set therefore copies the denies that the
  hub renders for that kind too, and copies them again when `protectedConsumers` or the
  `envoy-infra` release changes. On a clustered hub `staticPublishDeny` can still add publish denies
  to every static user, this kind included ([A reload, not a replacement](#a-reload-not-a-replacement)).
  A hub with a layout step refuses a user whose rules lack a deny of what fan-out keeps
  ([The account layout](#the-account-layout)).

`daemon: false`, `clickHouse: false` and `githubWebhook: false` select no permission set.
`nats:Rules` is the one rules type for a NATS component on either cloud.
In `aws:NatsService`, put these users in `authorization.users`.
Put `protectedConsumers`, `loginLevel`, `loginJudge`, `accountLayout`, `accountLayoutEdgeMachines`, `heldRender`, `streamsOperatorMade` and `staticPublishDeny` in `authorization`.
AWS also accepts the explicit `publish` and `subscribe` rules directly on a user.

Amazon Elastic Container Service (ECS) counts the rendered NATS configuration toward its
64 KiB task-definition limit. Extra generated listener users and longer protected-consumer lists
can make ECS refuse the task definition before updating the service. A listener that uses the
broker's NATS callout needs no generated static listener grant.

The topology identity, which runs `envoy-infra topology apply` and `check` to make and check the stores of the public `topology` table, is no kind of `users`.
On a hub with `authCallout` it is a service of the auth service ([The auth service](#the-auth-service)), so the hub renders no user for it.
On a hub with no auth callout it is a `permissions` user whose rules are a copy of `natsgrant.Topology()`, from a seed only the provisioning Job holds: the grant makes and updates the declared streams and their declared consumers by name, updates `ENVOY_NOTIFICATIONS`, and deletes `ENVOY_CI_REVISIONS`, and a create or update carries a configuration of its holder's choosing.
A hub with a layout step refuses a user with these rules: such a hub has `authCallout`, so its topology identity is the auth service's.
On AWS, `authorization.heldRender` removes a static topology user's JetStream access.
For a topology job on a held hub, configure `authorization.callout` and use `topology.natsAudience` with `topology.taskRoleArn`.

`ListenerPermissions`, and through it `ListenerHostPermissions`, `WebhookListenerHostPermissions`,
`EdgePermissions`, `HostPermissions` and `DispatchPermissions`, holds the notification stream's
stored-message get, `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS` (a read-only read of one stored
message at a time; it can create, change or delete nothing), and `$JS.API.STREAM.NAMES` (read from
the meta leader after a stream-not-found answer to `STREAM.INFO` on a bucket write or stored
publish so a lagging assigned member is distinguished from a deleted stream). `SessionPermissions`
holds neither, so a session holding that set alone reads no stored message itself and takes its
own from the consumer its listener relays. `DaemonPermissions` holds the stored-message get, for
`legion state`'s read of each durable consumer's lag, and not `$JS.API.STREAM.NAMES`.

A listener also uses this get to answer which sessions replaced a session.
It reads the last message on `notifications.envoy.list.<session>`, the list of a session that gets its mail from the read service.
A replacement on that path stands in no handover record of the listener, and the same entry says which person or service the session is, so the listener names no successor of anyone else.
The lookup uses these rights, which `ListenerPermissions` held before it:

- `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS` reads that one entry from the stream's leader, so the answer is never an older one of a lagging server.
- `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS` shows that the stream holds no message on the subject.
- The two leader reads of `KV_envoy_transfers` show whether a session with a list is back on the old path, where the list no longer says who it is.
  A host's listener holds neither and goes by the list alone.

For a caller from whom it may have to hide a session, the listener reads no list.

`ListenerPermissions` and the sets built on it (except `EdgePermissions`) hold, for each key-value
bucket they open, the update of the bucket's stream, `$JS.API.STREAM.UPDATE.KV_<bucket>`, beside
its info and create: a start, and the program's keeper every 30 seconds after, raises a bucket with
fewer copies than `ENVOY_NATS_REPLICAS` with that update. This hub is one server, which refuses a
replica count above 1, so the programs that use it run with `ENVOY_NATS_REPLICAS` unset or 1 (the
hub's own listener sets none), and at 1 neither sends a raise.

The buckets those sets grant are each one `bus.ListenerBuckets()` names, `envoy_interests`,
`envoy_roles`, `envoy_sessions`, `envoy_known_sessions`, `legion_agents`, `envoy_ci_state`,
`envoy_merge_state` and `envoy_dpop_proofs`, with `envoy_webhook_redelivery` for
`DispatchPermissions` alone.
`ListenerPermissions`, and the sets built on it, also hold `$JS.API.STREAM.PURGE.KV_envoy_merge_state`,
which retires one merge-state key's old generation.
Each is granted to every one of these users.
A listener whose user's grant does not yet carry `envoy_known_sessions` runs without that bucket
until the grant reaches it.

`ListenerPermissions`, `ListenerHostPermissions` and `WebhookListenerHostPermissions`, which hold
the session consumers' calls, and `DispatchPermissions` beside them, hold the read of a page of
the stream's consumer names, `$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS`
(`bus.StreamConsumerNamesSubject`), the one stream's alone, with which a listener's start that
moves the role lanes off a stream an older listener created with them lists the stream's consumers.
`DispatchPermissions` holds it for the listener beside `envoy-dispatch`, which connects as
Dispatch's user; `envoy-dispatch` itself owns no stream.
A `machineId` or `sessionUser` user holds none of it, and an edge listener's grant takes it out.
Render the hubs' users with that read first, and, where listeners connect through the auth
callout, move the auth service to a release that grants it
(`packages/envoy/internal/cipher/natscallout/decide.go`), and only then deploy a listener that
lists the consumers this way: on a hub whose grant lacks the read, such a listener's start fails at
its first page while the stream still carries the role lanes.

The listener's send route asks whether a session's plugin still holds a NATS connection with one
core request on the session's relay subject, `notifications.envoy.deliver.<session id>`, answered
on a reply subject that names the session, `<reply inbox>.<session id>.<random token>`
(`bus.SessionReplySubject`: a new reply inbox of the listener's, the session's id, and 128 random
bits). Each relay frame's reply subject has the same shape under the relay's one reply inbox. The
probe waits only on the subject it made for that session, and the relay moves a frame only on a
reply whose subject names the session the frame was sent to.
It needs no rule of its own.

The listener, listener-host, webhook-listener, host, Dispatch, dispatch-listener, session and edge
grants hold no subject of the task bucket `legion_tasks`.
The topology service keeps its declared store's provisioning calls.

`nkey` is the public key `envoy-infra seed generate` prints, and the seed stays in the secret
store it wrote: a host's listener reads it from there
into its `seed` with the hub's `natsUrl` as its `natsUrls`, and a Legion daemon reads its own. In the authorization `core`
renders (see NATS authorization), each of `users` is a keyed
user with `HasSeed` set. The listener's user follows them, named `<h>`, with `listener.nkey` and
`ListenerPermissions(<h>)` and `HasSeed` set. `sessionUser` comes last, with
`SessionPermissions()` and no seed, as the authorization's `noAuthUser`: a client that presents no
credential becomes that user, and one that presents a key the server does not know is refused.
Without `sessionUser`, no user stands for a client presenting no credential, so the server refuses
every client without the seed of one of its users. Give `sessionUser.nkey` a public key whose seed
nobody keeps (`nk -gen user -pubout`, keeping only the `U…` line): no client presents it, and a
client holding its seed would only be the same session user. The rendered file, headed
`# Rendered by envoy-infra. Public keys only.`, is `/etc/nats/nats-server.conf` on the VM; the
VM's metadata holds it in the clear.

A session user lets anything that reaches 4222 publish and subscribe as `SessionPermissions()`
allows: it reads the relay subject of any session, so it can take another session's messages and
acknowledge them away, and it publishes agent stream frames and answers stream replay requests
for any session id, so it can fake any agent's live stream in Dispatch. Beyond the relay
subjects and the agent stream's control subject it reads no notification topic at all. With one,
the tailnet's policy is the gate on 4222: which devices it lets reach the hub's 4222 decides who
is on the bus.
A `listener` opens a second door, port 9020, with or without a session user, and it grants far
more ([The hub's listener](#the-hubs-listener)).

A user is refused when it names more than one of `machineId`, `listenerMachineId`,
`dispatchMachineId`, `daemon: true`, `clickHouse: true` and `permissions`, or none, or when its
`nkey` is empty, named by its index alone, as `users[1]: nkey is required`, since these come before
the authorization has checked the names. `githubWebhook: true` beside any kind but
`listenerMachineId` is refused, naming it, as
`users[0].githubWebhook is set beside machineId; it names the listener that receives GitHub's webhook, so only a listenerMachineId user takes it`.
A `machineId`, `listenerMachineId` or `dispatchMachineId` names the durable consumer
`listener-<id>` and queue group `envoy-listener-<id>`, spelled as the listener spells them: an
ordinary space, accepted only inside the id, becomes a hyphen, and each `.`, `*`, `>`, `/` or `\`
becomes `%` and two hex digits, so `host.example.internal` names
`listener-host%2Eexample%2Einternal`. The shared machine-ID rule refuses an empty id; leading or
trailing whitespace; a control character; any whitespace other than an ordinary space; an id
holding `%`, which starts every escape and so could give another id's names; an id whose durable
is `listener-ci-repairs`, which the CI repair reader owns; and an id whose durable is over NATS's
255-byte consumer-name limit, each escape counted as three bytes.
The listener refuses the same reserved durable, `%` and length at start.
The refusal names the field itself, as
`users[1].dispatchMachineId holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names`. Two ids that give one durable name, of any kind
(`a b` and `a-b` collide), or one giving the hub's own listener's (the `hostname`'s), would make
two machines one: their listeners would share one durable, one queue group and one delivery lease
(`lease.listener-<id>` in the `envoy_listener` bucket), so one listener would silently become the
other's standby rather than deliver for its own machine. The later one is refused, as
`users[2]: dispatchMachineId gives the same durable name as users[0].machineId` or
`… as the hub's own listener`.
Every `dispatchMachineId` user also reserves Dispatch's fixed durables
(`core.DispatchReservedDurables()`): `delivery-events`, `delivery-jobs`, `legion-state-events`,
`delivery-pull-requests`, `dispatch-ci`, `dispatch-ci-notifications` and `merge-bot-runner-events`,
so a second one is refused the same way, as `users[3]: dispatchMachineId gives the same durable name as users[2].dispatchMachineId`.
Dispatch creates `dispatch-ci-notifications` on `ENVOY_NOTIFICATIONS` itself and binds the
`dispatch-ci` that the topology declares on `ENVOY_CI_COPIES`; its grant permits deleting neither.
So a machine's credential is rotated in its single entry, never beside it: the consumer declares
a new secret, empty; `envoy-infra seed generate`
writes the new seed into it (it refuses a secret that does not exist or already holds a version);
the entry's `nkey` becomes the key it printed; and the client is pointed at the new secret and
restarted. A change to the hub's users rewrites its user data, which replaces the VM, and from the
`nkey` change until its own restart the client is refused. A user is refused too for each of the
authorization's own refusals under NATS authorization, named as
`users[<index>] "<name>"`: a name of another form or one two users share, an `nkey` that is not a
user public key (a seed included), or an empty `allow`. The authorization refuses a seed in a
user's name or a rule entry before any of those, naming the path and not the value, as
`users[1]: name holds an nkey seed (not echoed)` or
`users[1] "example-operator": publish.allow[0] holds an nkey seed (not echoed)`. The listener's
user and the session user are named by their inputs in the same refusals, as
`listener "<h>": nkey repeats users[0] "example-host-a"` or
`sessionUser "<name>": nkey is not a user public key …`; a user of `users` named `<h>` is refused
as the listener's user repeating it, as `listener "<h>": name repeats users[<index>]`, naming
`users`, since that entry is the one to rename.

Last, a hub refuses a user whose publish rules admit a stream barrier,
`notifications.envoy.hold.barrier`, `notifications.envoy.mailbox.hold.barrier` or, for `<n>` from 0
to 3, `notifications.envoy.mailbox.role.<n>.hold.barrier`, which only the held operator publishes, or
either flow-control form of the retired store `envoy_context_records`,
`$JS.FC.KV_envoy_context_records.>` and `$JS.FC._.*.KV_envoy_context_records.>`, as
`users[1]: its publish rules admit notifications.envoy.hold.barrier, …, which every static user of the hub must be refused: deny each explicitly in publish.deny`,
naming each subject that they admit, and the listener's input or `sessionUser` for those two users.
An allow that overlaps one of them passes beside an explicit deny of each it admits, judged by
nats-server's own matcher: a deny that covers only part of a subject leaves the rest of it admitted.
Every user the hub builds from a kind passes; a `permissions` user that publishes `>` needs a deny of
each (the example in [A NATS hub, in YAML](#a-nats-hub-in-yaml)), where
`notifications.envoy.mailbox.role.*.hold.barrier` covers the barriers of role mail. So every render a
hub applies, and the one a refused reload leaves a server on, refuses each of them to every static
user. No hub refuses a user over the three role-lease keys, `$KV.envoy_role_leases.dropped.rebuilt.>`,
`$KV.envoy_role_leases.hold.barrier` and `$KV.envoy_role_leases.accounts.moved`, which the held
operator alone writes; `envoy-infra barrier-read --role-lease-keys` refuses a user that admits one
(`envoy-infra barrier-read` and `step-read`).

### The auth service

With `authCallout`, the server admits every client that is not one of its users through the auth
service, which reads the client's token and answers with that connection's
grant, as NATS authorization renders it: one `auth_callout`
block inside the authorization block, whose `auth_users` is the key of every user above, the
hub's own seeded listener's and the session user's included; a `gcp:ClusteredNatsHub` listener
given `natsAudience` has no key there (below), a `loginLevel` adds the level's name, and `loginJudge` adds
the judge's ([The judge's queue](#the-judges-queue)). After the
authorization block come the ping lines, `ping_interval: "20s"` and `ping_max: 2`, so a hung
replica of the auth service leaves the callout's queue group within 80 s. A static user
connects by its seed and the session user's client with no credential, and neither reaches the
callout.
The authorization block sets `timeout: 2`, preserving the two-second budget even if the client port uses TLS.
The auth service must answer within 1.5 s.
Older Go clients (nats.go) fail at about 2 s even with a longer timeout, since the server sends its first
PING after 2 s plus up to 20% (nats-server's server/client.go `setFirstPingTimer`) even while its
CONNECT still waits for the callout, and nats.go reads that PING as an error (the README's
NATS authorization gives the measurement). `authCallout.xkey`
is required: without it nats-server sends each connecting client's token to the auth service
unsealed, on `$SYS.REQ.USER.AUTH`. The service connects as `authCallout.serviceUser`, an entry of
`users` granted, as `permissions`, publish `$SYS._INBOX.>` and subscribe `$SYS.REQ.USER.AUTH`, alone or
with the queue `envoy-auth`; with `privateProjects` the hub enforces it, refusing a service user of any
other kind and one granted more (below), and with `streamsOperatorMade` it refuses one granted more.
There is no `accounts` block: the service places each client in the global
account, beside the static users, so turning the callout on moves no stream.

A hub with `authCallout` keeps its own session listener (`listener`, or `gcp:ClusteredNatsHub`'s
`tailnet.listener`). With a seed, the listener connects as a user whose seed the hub stores, so its
key is in `auth_users` beside every other static user's, and it is admitted by its nkey with its
listener grant and never reaches the auth service (`gcp/clusteredhub_callout_live_test.go`,
`TestAClusteredHubsSeededListenerSkipsTheCallout`). `privateProjects` refuses that seeded
listener, as it refuses every user but the service's and one that `privateProjectsDaemon` names
(below). `gcp:ClusteredNatsHub`'s listener
may connect through the auth service by its service identity instead: given `natsAudience`, it
presents a projected token of its own ServiceAccount, `<n>-listener`, for that audience, the hub
renders no user for it and `auth_users` holds no key of it, and the auth service admits it by the
broker's `BROKER_NATS_SERVICES` entry
`listener/<machine id>/*=system:serviceaccount:<namespace>:<n>-listener` as
`listener/<machine id>`, with the listener grant of that machine id (the same file,
`TestAClusteredHubsTokenListenerIsAdmittedThroughTheCallout`, against a stand-in auth service).
The listener is declared once, as `listener`
or as `tailnet.listener`; `<l>`
stands for the path it is declared at.
The auth service admits the listener as
`listener/<l.machineId>`, with the listener's grant for that machine id, only where four things
hold:

- the broker's `BROKER_NATS_SERVICES` lists the listener's account as a listener of that machine
  id, with `*`: `listener/<l.machineId>/*=system:serviceaccount:<namespace>:<n>-listener`. With
  `-` in place of `*` the auth service refuses the connection, since it cannot hold a listener's
  grant to projects. The grant it answers is the whole listener grant, held to no project, as the
  seeded listener's user is;
- `<l>.natsAudience` is the broker's `BROKER_NATS_K8S_AUDIENCE`. The component cannot read the
  broker's setting. It refuses an audience holding whitespace or a control character anywhere, as
  it refuses one in `<l>.oidcAudience`: the broker trims its own audience, so one with leading or
  trailing whitespace would never verify. It refuses one equal to `<l>.oidcAudience`, since the
  listener receives its callers' tokens for that audience and the auth service admits a token by
  its account alone, and one equal to `<l>.oidcIssuer`, since on GKE the cluster's API server takes
  its issuer's URL as an audience, so the NATS token would be spendable there and a token minted
  for the API server would be a bearer the auth service admits. The component does not compare
  `<l>.natsAudience` with the hub cluster's own issuer, which is not an input, unless
  `<l>.oidcIssuer` is that issuer, and a `tailnet.listener` with no `clientNamespaces` takes no
  `<l>.oidcIssuer`: do not give the cluster's own issuer as `<l>.natsAudience` either, since on GKE
  its API server takes that URL as an audience too;
- the broker's `BROKER_K8S_OIDC_ISSUER` is the issuer of the cluster the hub runs in, which GKE
  gives as `https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster name>`.
  The auth service picks the verifier of a token by the token's own `iss`, and its one Kubernetes
  issuer is that setting, so it refuses a token of any other cluster. The component cannot read
  this setting either. On a broker of another issuer the update below leaves the listener off
  NATS until it is rolled back: the auth service refuses the new pod's token, and the same update
  has taken the seeded listener's key out of `auth_users`, so the old pod's seed no longer admits
  it either;
- `<l>.image` is `legion-envoy-v32.9.0` or later, the first release whose listener reads
  `NATS_SERVICE_TOKEN_FILE`. An older listener ignores the variable and connects with no
  credential, which a hub with a `sessionUser` admits as that user, with a session's grant, and
  whose connection the auth service refuses on a hub without one. The component cannot refuse an
  older image, for the reason above.

Move a running listener to `<l>.natsAudience` in this order. First add its entry to the broker's
`BROKER_NATS_SERVICES` and let the broker roll out with it, so the entry is live before any
listener presents a token. Then, in one update, set `<l>.natsAudience` and unset `<l>.nkey`,
`<l>.seedSecretName` and `<l>.seedSecretKey`. That update rolls the listener pod onto the token,
and, since `auth_users` loses the listener's key, it changes the hub pods' callout annotation and
restarts them one at a time as well. With `privateProjects` a
listener with `<l>.natsAudience` is taken only where it requires a credential on `/v1`, the hub's
own `listener` or a `tailnet.listener` with `clientNamespaces`; a `tailnet.listener` with no
`clientNamespaces` is refused, naming `tailnet.listener`, since its `/v1` would answer every
project's sessions and messages, a private project's among them, to every caller the tailnet hosts
forward.

The fan-out service has two logins under one Kubernetes ServiceAccount: the entries `fanout/-/*=system:serviceaccount:<namespace>:<name>` and `fanout-answer/-/*=` with the same account.
A connection names its kind as its CONNECT user.
The broker does not start with a second entry of either kind, or with two entries that differ in the account or its issuers.
`fanout` gets `natsgrant.Fanout()`, which stores mail and the service's own keys and answers nobody.
`fanout-answer` gets `natsgrant.FanoutAnswer()`, which hears `envoy.fanout.ask`, answers under `_INBOX_envoy._dispatch.fanout` and reaches no store.
Each of the two logins ends at the latest ten minutes after the hub's request (`natsgrant.MailLoginLife`).

On AWS, the account of fan-out is the role of its ECS tasks, and so is the account of the read service.
Give fan-out a role of its own and the read service another one, each a role that ECS alone can take on and that no other task uses.
An entry for a role that both used would give each of them the rights of the other.
The two entries of one service, such as `fanout` and `fanout-answer`, name the same role.
The broker sees only the role's name, so it cannot check this.
The role of an EC2 instance does not do, since every program on the machine has it.
Neither does a role that a person or a CI job can assume.

The provisioning Job that runs `envoy-infra topology apply` is admitted the same way, by its
service identity: the broker's entry `topology/-/*=system:serviceaccount:<namespace>:<name>`
answers its projected token as `topology/<account>` with `natsgrant.Topology()`, and the commands
connect with the inbox prefix `_INBOX_envoy._topology` (`natsgrant.TopologyInbox`), the grant's one
subscribe.
While the broker's `BROKER_NATS_STREAMS_OPERATOR_MADE` is `true`, this service keeps that grant
whole, and of the logins that the auth service answers, only it and the operator can create or update
a stream: this service only the streams of the topology table, by name, and `ENVOY_NOTIFICATIONS`,
which it can update and not create. It can delete `ENVOY_CI_REVISIONS` and no other stream. A
static user that holds a copy of the grant does not keep it: with the hub's `streamsOperatorMade`
input true, the render takes the stream calls out of every static user's rules but the auth service's
own. So on such a hub, run the Job with its service identity. The auth service's own user renders as
given, so with that input true the hub refuses it a wider grant than the auth service's, as
`streamsOperatorMade: callout.serviceUser "<name>": <publish|subscribe>.allow[<i>] "<entry>" is wider
than the auth service's grant, …`.

The two settings take effect apart. A login that the auth service answered keeps its grant until it
ends, after 15 minutes at most, and a broker replica that still runs without the setting still
answers with the four stream calls. A static user never asks the auth service: it keeps those calls
until the hub's `streamsOperatorMade` is true and each server has loaded the new rules. So the hub is
closed to every other login once each server has loaded the new rules and 15 minutes have passed
since the last broker replica without the setting stopped.

**The stores that the Job does not make.** With both settings `true`, no other login can make a store
outside the writer hold: the operator's grant holds a stream create or update only while the hold is
held. The topology table does not declare `ENVOY_NOTIFICATIONS`, nor the buckets
`envoy_session_consumers`, `envoy_interests`, `envoy_roles`, `envoy_sessions`,
`envoy_known_sessions`, `envoy_ci_state`, `legion_agents` and `envoy_dpop_proofs`, so the Job cannot
make them. Before you set the two settings to `true`, the hub must hold every one of these stores that
a running program needs. When one of them except `envoy_session_consumers` is missing later:

1. Set `BROKER_NATS_STREAMS_OPERATOR_MADE` to `false`, and the hub's `streamsOperatorMade` input too.
2. Make the store. [`envoy-infra buckets create`](buckets.md) makes a copied bucket. The start of the
   hub's session listener makes the others, and with the input `false` it runs without
   `ENVOY_STREAMS_OPERATOR_MADE`.
3. Set both to `true` again.

The same steps add a subject that a release brings to the subjects of `ENVOY_NOTIFICATIONS`: a
listener with `ENVOY_STREAMS_OPERATOR_MADE=1` leaves the stream as it is. In step 2, start the session
listener of that release. Do step 3 only once `nats stream info ENVOY_NOTIFICATIONS` lists the
subject: a listener that could not add it can start all the same.

These steps are for a hub before the layout step `containment`
([The account layout](#the-account-layout)). At that step the account `CLIENTS` imports no stream
create or update, so neither the listener nor `buckets create` can make a store in it, with the
settings on or off.

No program's start makes `envoy_session_consumers`, with the settings on or off: only the operator's
grant holds its create, and only while the hold is held. A listener needs that bucket only with
`ENVOY_CONSUMER_NAMES=fresh`.

Nor does a program's start make the role service's nine stores. The topology Job makes them, before the
role service starts ([The stores of the role service](#the-stores-of-the-role-service)). The service is not ready until each store is there in the right form: its `/readyz` names a store that
is missing or wrong ([Connections and stores](../../cmd/role-service/README.md#connections-and-stores)).

After the stores of the topology table, the Job makes fan-out's sixteen readers of `ENVOY_NOTIFICATIONS`, `fanout-log-<slice>` and `fanout-oldlog-<slice>`, each by its name.
With `--set native` it makes none of them, and with `--stores` only where `--set` is given too.
The grant holds no other create on that stream.
On a hub that has no such stream yet, run the Job again once the stream stands.

With `--set native` or `--set one` the Job also makes `ENVOY_MAILBOXES`, the stream of the sessions' mail, and its reader `catchup-old-mail`.
Before that run, each auth service that answers the hub's sign-ins runs a release that declares the stream, since the Job's rights come from the auth service that answers it.
An older one that answers refuses the Job, and the run fails with the refused call in its error.
At [login level](#the-login-level) 8 or higher, no auth service that offers only lower levels can answer.
With [`accountLayout: native`](#the-layout-of-new-servers) the Job also needs an auth service that answers such servers, [as a second set or as the only one](#two-sets-of-servers).
An older release refuses each sign-in there with `layout_unknown`.

Without `--set native` the Job also makes `KV_envoy_transfers`, the records of the sessions' moves ([Moving a session to the native path](../../deploy/session-move.md)).
Here too, each auth service that answers the hub's sign-ins first runs a release that declares the store.
On a hub with no auth callout, copy `natsgrant.Topology()` into the topology user's rules again.
Each server needs room for 1,181,116,007 more bytes within its `maxFileStoreGb`: the store's limit of 1 GiB and a tenth of it.
To make this store alone, run `envoy-infra topology apply` with `--stores KV_envoy_transfers` and without `--set`.

Without `--set native` the Job also makes `KV_envoy_transfers`, the records of the sessions' moves ([Moving a session to the native path](../../deploy/session-move.md)).
Here too, each auth service that answers the hub's sign-ins first runs a release that declares the store.
On a hub with no auth callout, copy `natsgrant.Topology()` into the topology user's rules again.
Each server needs room for 1,181,116,007 more bytes within its `maxFileStoreGb`: the store's limit of 1 GiB and a tenth of it.
To make this store alone, run `envoy-infra topology apply` with `--stores KV_envoy_transfers` and without `--set`.

Where the Job makes fan-out's readers of `ENVOY_NOTIFICATIONS`, it also turns on two settings of that stream, `deny_delete` and `deny_purge`.
Nothing is to be set on the Job for that.
From then on nats-server refuses every delete and every purge of a message in this stream, so `nats stream rmm` and `nats stream purge` fail there, and a message leaves only by the stream's age and size limits.
Fan-out waits until both are on, because it reads the stream by number and a deleted number looks to it like a lost message.

There is no way back: nats-server refuses an update that turns either of them off.
Only a delete of the whole stream ends them, and that loses every message in it.

Before the Job runs, update each auth service that answers the hub, since it gives the Job the right to update the stream.
An older one refuses the update, and the run fails with the refused call in its error.
On a hub with no auth callout, copy `natsgrant.Topology()` into the topology user's rules again.

Make the first such run while no listener starts.
A listener that starts writes the stream's whole configuration too, so the later of two writes at one time undoes the earlier one, or is refused if it would turn one of the two settings off.

The Job sends both settings in one update, and only under a leader that has led the stream for a minute; until then it runs again every second.
It prints `stream ENVOY_NOTIFICATIONS: set deny_delete from false to true` and the same for `deny_purge`.
A later run sends no update and prints `stream ENVOY_NOTIFICATIONS holds deny_delete and deny_purge: nothing to set`.
`envoy-infra topology check` prints each of the two that is off as a difference, and exits 1.

The Job does not ask whether messages were deleted before.
To see that, read `num_deleted` in the `state` of the stream's info; it is absent when none was.
A number deleted among the newest 20,000 can hold up fan-out's first start until the stream's first number has passed it.

The Job changes one more part of that configuration, and only where `ENVOY_TOPOLOGY_ADD_LANES` is set: it adds the lanes that the setting names to the stream's subjects.
The setting is a comma-separated list, and it may name `notifications.envoy.list.*`, `notifications.envoy.notice.>`, `notifications.envoy.deadletter.*.*` and `notifications.envoy.brokerwake.>`.
Follow this order on each hub:

1. Update each auth service that answers the hub, since it gives the Job the right to update the stream.
   On a hub with no auth callout, copy `natsgrant.Topology()` into the topology user's rules again.
2. Raise the hub to [login level](#the-login-level) 1 or higher.
   Each of these levels denies the four lanes to every login but those that write them.
   Without it any client that may publish `notifications.>` can write them, and the services that read the lanes trust what they find.
3. Before you name `notifications.envoy.deadletter.*.*`, update each session listener.
   An earlier listener lets a session follow the records of refused messages.
4. Then set `ENVOY_TOPOLOGY_ADD_LANES` on the Job, and run it while no listener starts.
   A listener that starts writes the stream's configuration too, and the later of two writes at one time undoes the earlier one.

With `accountLayout: native` the Job waits here for the same release of the auth service as for `ENVOY_MAILBOXES`.

The Job refuses a stream with interest retention (`ENVOY_NOTIFICATIONS_RETENTION=interest`), because the server would confirm a message of an added lane and not store it.

`envoy-infra topology check` with the same setting names each of these lanes that the stream lacks, and exits 1.
A listener keeps the added lanes at its start.
To take a lane out again, an operator updates the stream: a run that no longer names the lane leaves it.

Where a run takes fan-out's readers of `ENVOY_NOTIFICATIONS`, `apply` also deletes the stream `ENVOY_CI_REVISIONS`, if it was never used.
No release makes or reads this stream any more, and its byte limit still counts toward each server's store limit.
It stays if a message was ever stored in it, if a program waits on its consumer `dispatch-ci-revisions`, or if it has another consumer.
`apply` prints one line that says which, and `check` prints one while the stream stands.
Neither run fails for it.
An `apply` that fails never looks for this stream, so a change that needs the freed bytes has to come in a later run than the delete.
Update each auth service that answers the hub before the Job: an earlier one refuses these calls, and the Job then says so in one line on standard error and leaves the stream.
On a hub with no auth callout, copy `natsgrant.Topology()` into the topology user's rules again.

**What the callout alone does not change.** While the hub has a `sessionUser`, a TCP client presenting
no credential still becomes it without reaching the auth service, with the session user's grant:
publish to every `_INBOX.` subject and subscribe to every session's relay subject
(`core.SessionPermissions`). nats-server gives a client that presents no user name, password,
token or nkey the `no_auth_user`'s key, and skips the callout for a key in `auth_users`
(nats-server v2.15.4 `server/auth.go:932-938` and `:779`); the same test measures it. So turning
the callout on gives a client that presents a token its own grant, and narrows no TCP client that
presents none. That needs the `sessionUser` removed, which refuses every client that presents no
credential: do it only once every client presents one. On a clustered hub with `websocket`, the
server refuses the anonymous fallback and every static NKey user on that listener; authenticated
WebSocket clients go through the same callout as other clients.

`privateProjects` says the deployment may make a Dispatch project private, which the deployment's
requirement for private projects allows only while every client connects through the auth service, but
for the daemons' shared login that `privateProjectsDaemon` names. So it is
refused, as a `core.InputError` naming `privateProjects`, without `authCallout`
(`privateProjects: a project can be private only while the server admits each client through the
auth service, and the authorization has no callout`); beside a `sessionUser`
(`privateProjects: sessionUser "<name>" is noAuthUser: a client presenting no credential would
become it while a project is private`); beside any entry of `users` but the service's
(`privateProjects: users[<i>] "<name>": a stored client seed while a project is private`), but for
the one that `privateProjectsDaemon` names ([The daemons' shared login](#the-daemons-shared-login)); beside
the hub's own session listener with a seed (`listener`, or `gcp:ClusteredNatsHub`'s
`tailnet.listener`), whose user connects by a stored seed (`privateProjects: listener "<machine id>": a stored client
seed while a project is private; …`, the machine id being `gcp:NatsHub`'s `hostname`); beside a
`gcp:ClusteredNatsHub` `tailnet.listener` given `natsAudience` and no `clientNamespaces`, which
renders no user but serves `/v1` with no credential, naming `tailnet.listener` and not
`privateProjects` (`tailnet.listener and privateProjects: a tailnet.listener with no
clientNamespaces serves /v1 with no credential (ENVOY_API_ALLOW_UNAUTHENTICATED), …`), while a
listener given `natsAudience` that requires every caller's token is taken; with an
`authCallout.serviceUser` that names an entry of `users` other than a `permissions` entry
(`privateProjects: authCallout.serviceUser "<name>" names users[<i>], a
<machineId|listenerMachineId|dispatchMachineId|daemon|clickHouse> user, whose seed its client stores; the auth
service connects as a permissions user of its own`); and with a service user granted more than
the auth service's own grant, which subscribes `$SYS.REQ.USER.AUTH`, alone or with a queue group,
and publishes only its replies, under `$SYS._INBOX.` (`privateProjects: callout.serviceUser
"<name>": <publish|subscribe>.allow[<i>] "<entry>" is wider than the auth service's grant, which
subscribes $SYS.REQ.USER.AUTH and publishes only its replies under $SYS._INBOX.; with a wider grant
the service user is a client that connects past the auth service`). A refusal of the callout
itself, such as an `issuer` that is no account public key, a missing `xkey` or a `serviceUser`
naming no user, names `authCallout`, as `authCallout: callout.issuer is not an account public key
…` or `authCallout: callout.xkey is required: …`. A seed in any of its fields is refused naming the
field by the hub's path, as `authCallout.issuer: an nkey user seed, which is never an input of the
hub (not echoed)`.

nats-server's monitoring port, 8222, answers `/connz`, `/subsz` and `/jsz` with no authentication,
and they name every client's subjects, connections and consumers, a private project's among them.
So `gcp:ClusteredNatsHub` refuses `monitorNamespaces` beside `privateProjects`, as
`monitorNamespaces and privateProjects: nats-server's monitoring port, 8222, answers /connz, /subsz
and /jsz with no authentication, …`, and a private hub's NetworkPolicy admits 8222 from no pod. Its
chart's headless Service, `<n>-headless`, also lists 8222, but it adds no reach: it has no cluster
address (`clusterIP: None`), so its name resolves to the pods' own addresses, and the NetworkPolicy
on those pods admits only the ports its rules name, whatever name a caller dialled. No reader of the
hub needs 8222 from another namespace: the kubelet probes from the pod's own node, which the
NetworkPolicy does not fence; the exporter in each pod reads `localhost:8222`; `kubectl
port-forward` and `exec` reach a pod through the API server; and Managed Prometheus reads the
exporter's port, 7777. `gcp:NatsHub` opens 8222 only to Google Cloud's health-check probe ranges,
`130.211.0.0/22` and `35.191.0.0/16` (its firewall `<h>-health-checks` and the VM's own iptables
rule), from which its group's health check reads `/healthz`; no input widens that, so it has
nothing to refuse.

`privateProjects` is checked when the hub is planned, and renders one thing itself: the server tag
`server_tags: ["envoy-private-projects"]` after the ping lines (the README's
NATS authorization). nats-server copies it into every
authorization request. The auth service does not read it yet: its private-hub admission, later
work, is to admit Dispatch's hub-admission proof only on a request that carries it, and there to
admit a listener only in required privacy mode. A change that brings
the hub to what `privateProjects` demands (the callout, no session user, no client user beside the
auth service's but the one that `privateProjectsDaemon` names) reaches a running server only when that server restarts: it changes `auth_callout`,
its `auth_users` or `no_auth_user`, and nats-server 2.15.4 refuses that whole reload, the tag that
comes with it included (`server/reload.go:2639-2650`, `:2680-2689`). On `gcp:ClusteredNatsHub`
each pod takes such a change as the pod roll restarts that pod (below), and until then it keeps
its old `no_auth_user`, seeded users and tags.
The tag alone arrives sooner. When it is the only change in `auth.conf`, as when `privateProjects`
is set or removed on a hub that already has the callout and no user that `privateProjects` refuses, the
reloader's reload adds it to (or removes it from) a pod before the roll restarts that pod, and that
reload closes each client the auth service admitted to that pod, since nats-server 2.15.4 closes
every callout connection on a reload that changes the server tags, and each reconnects through the
callout ([A reload, not a replacement](#a-reload-not-a-replacement)). Beside `privateProjects` the chart
waits on the hub pods' NetworkPolicy, so no pod takes the tag, by reload or by restart, before the
policy that closes 8222 is applied. On `gcp:NatsHub` the VM takes the demands and the tag when the
group replaces the VM. Switch no Dispatch project to private (its owner's or an administrator's
`PUT /api/v2/projects/{key}/access` naming `"visibility": "private"`, which Dispatch refuses
`409 PRIVATE_SWITCH_UNAVAILABLE` unless `DISPATCH_PRIVATE_SWITCH` names the project) until the hub's
update has completed on every server: every pod of the clustered hub has restarted, or the VM hub's
new VM is up.

Turn the hub's `privateProjects` off only after every project is public again; a project switched
back to public releases what was written while it was private. Nothing orders the apply that
removes it: without `privateProjects` the chart does not wait on the NetworkPolicy, so a policy
that opens 8222 in the same apply can do so before a pod drops the tag, and a pod keeps the tag
until its reload or its restart. With every project public, an open 8222 names no private
project's subjects or connections, and a pod that still carries the tag has no private project to
admit anyone to. On `gcp:ClusteredNatsHub`, give `monitorNamespaces` back only in a later apply
than the one that removes `privateProjects`, after that apply has restarted every hub pod on the
untagged lines (each pod's `envoy-infra.sjawhar.dev/auth-callout` annotation is the untagged
hash), so that no pod carries the tag while 8222 is open, the order the chart keeps when the tag
comes.

#### The daemons' shared login

Legion daemons that still share one login connect with one key of the hub's file, past the auth service.
So that a project can turn private before that key is gone, `gcp:ClusteredNatsHub` takes the optional input `privateProjectsDaemon`: the `name` of one entry of `users`, which may then stand beside the auth service's user while `privateProjects` is on.
`gcp:NatsHub` and the `aws:` components have no such input.

**This user reads every message of the hub's log and every answer that the server sends to a client on `_INBOX.>`, those of private projects too.**
Whoever holds its seed can do this, so set the input only where the person who answers for the private projects accepts it.

The input is an exception for one login and one time: take the user out of `users` and the input out in the same apply, once no daemon signs in with that key.
The preview refuses the input when no user with a key has that name, so the exception cannot outlive the login.

The other conditions of `privateProjects` stay.
The preview also refuses these, as a `core.InputError`:

- Each further user, naming `privateProjects`: also an older key of the same daemons.
  So a new key replaces the old one in one apply, and does not stand beside it.

- The auth service's own user as the named one, naming `privateProjectsDaemon`.

- `privateProjectsDaemon` without `privateProjects`.

- A named user with a right that a daemon does not have, naming the entry (`privateProjectsDaemon "<name>": <publish|subscribe>.allow[<i>] "<entry>" is no right of a daemon: …`).
  Each entry of `publish.allow` has to be one that `DaemonPermissions()` may publish ([Permission sets](../README.md#permission-sets)), or the delete of one project's earlier reader by its full name, `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-<project>-dispatch-server`.
  Each entry of `subscribe.allow` has to be one that `DaemonPermissions()` may hear, or `notifications.dispatch.engine.>`.
  The comparison takes the rights of the release that renders, so a release that takes a right from `DaemonPermissions()` refuses a login that still holds it.

The user may be one of `daemon: true` or one of `permissions`.
The component adds no deny to a `permissions` user, and a missing one lets this login pull another program's messages.
It judges only the denies of what fan-out keeps, and those on a hub with a layout step, which refuses a user that lacks one ([The account layout](#the-account-layout)).

The input changes no byte of `auth.conf` by itself: the file is that of the same hub without `privateProjects`, with the server tag added.
On a hub with a `loginLevel` or an account layout, the entry `envoy-file` changes with the tag, since it holds a digest of the file.

### The cut of a connection

The hub closes a connection when its login ends: 10 to 15 minutes after it began, or sooner where its token ends sooner.
A login of the operator or of the broker's own `connection-cut` entry lasts one minute at most where the broker could not read whether its pod or account has ended.
To cut one sooner, within 10 seconds of the end of its right, the auth service lists and ends connections by a login of its own in the hub's system account (`natsgrant.ConnectionCut`).
A connection on servers [where the broker does not look](#two-sets-of-servers) stays until its login ends.
A right ends when a session's mail path changes or gets a new link, when a person loses access to a project, and when a token, a machine login, a person's sign-in or an agent's binding is revoked.
The operator also ends a pod, or the tokens of a Google service account or an AWS role, with `POST /v1/nats/ends`, at the hub and on every route of the broker.
The broker's guide says how to send that, what stays stored, and what to alert on: "The cut of a connection whose right has ended" in `docs/site/src/content/docs/broker/operate.md`.
It needs two settings of the broker, and the broker refuses to start with one of them alone:

- A `connection-cut` entry in `BROKER_NATS_SERVICES` for each service account that the broker runs under.

- `BROKER_NATS_SERVER_NAMES`, the name of every server of this one hub, parted by commas, each as the server reports its `server_name`.
  On `gcp:ClusteredNatsHub` these are the pods' names, `<n>-0,<n>-1,<n>-2`, and on `gcp:NatsHub` the hub's `hostname`.
  Change the names in the same step as the servers: while the setting lacks a server that answers, or names one that is gone, no end counts as done, and `broker_nats_cut_overdue_total` rises once at each.
  A second set of servers has its names in `BROKER_NATIVE_NATS_SERVER_NAMES` ([Two sets of servers](#two-sets-of-servers)).

The broker also needs its own pod's token for the audience of `BROKER_NATS_K8S_AUDIENCE` in the file that `NATS_SERVICE_TOKEN_FILE` names.

While the writer hold is held the auth service refuses each new login of this kind.
A connection that a broker already has goes on cutting until its login ends, 15 minutes later at most.
After that nothing is cut, and an end stays open: `broker_nats_cut_overdue_total` counts it as `server_silent`.
A broker that has no connection left signs in again within a few seconds after the release.
One that still has a connection can take up to half a minute until it signs in at a server that it lacks.
Until then it cuts there over the connections that it has.

The hub's `authorization` timeout has to stay at 2 seconds or less, the server's default and what the render leaves.
A sign-in can take twice that time, and the cut waits 5 seconds after it finds an end for a sign-in that was judged just before it.

### The login's own database

The auth service decides a login at the hub by tables of its own: the row of the writer hold with
its log, records and cutovers, the mail path of each session with its changes and kept refusals, the
list of projects of each session on `native`, the key of the connections' labels, and the ended pods,
accounts, paths, tokens, credentials and bindings whose connections are cut.
Six more tables stand beside them, and nothing uses them yet.
`login_database` has one row with the id of the database, and each new database gets an id of its own.
`login_contacts` is for the addresses at which a copy of the login has asked the broker.
`old_path` has one row, for the time at which the old mail path ends for every session.
`signin_list_positions` is for how far the login has applied the list of ends that a sign-in service signs.
`signin_list_ends` is for each record that such a list has ended, for good.
`signin_list_seen` is for each position that such a list has named and that the login has not applied yet.
`BROKER_NATS_LOGIN_DATABASE_URL` names the Postgres database that all these tables stand in.
Unset, they stand in the broker's own database, and rows that are there stay.

- **The address.** It is a URL as `BROKER_DATABASE_URL` is, and the broker signs in with it in the
  same way. The tables stand in the one schema that its `search_path` names, or in `public`. Write
  that name with the letters `a` to `z`, digits and `_` alone: a start refuses each other name,
  since Postgres reads `Login` as `login`. The broker makes the tables at its start, so its user
  needs the right to create tables there. The startup message of each connection names
  `search_path`, `default_transaction_isolation`, `jit` and `idle_in_transaction_session_timeout`:
  `jit` with `off`, and the last with a minute unless the URL sets another time. The two pools that
  serve logins also name `enable_seqscan`, with `off`. A pooler on the way has to pass all five.
- **A pooler that refuses `enable_seqscan`** lets no session in at the hub, and with
  `BROKER_NATS_HOLD_READ=true` nobody but the operator. The start still logs `the NATS login's database`
  with `state` `ready`, but not where the address is unset. Before that line stands the warning
  `the NATS login's database: connections without the statements of a login`, with the pooler's own
  error. PgBouncer's is `unsupported startup parameter: enable_seqscan`. Name the setting in its
  `ignore_startup_parameters`.
  PgBouncer then drops it and sessions get in, but a sign-in can read whole tables by a plan from the
  time when they were nearly empty.
- **A dead connection** gives up its place in the broker when a login on it gets no answer: within 2
  seconds where nobody answers at the database's address, and else within 15, as behind a proxy to
  the database that runs beside the broker. One that nobody
  uses, one whose statement runs long and one whose statement never arrived, the broker's machine
  finds out within 25 seconds, since the other machine's kernel no longer answers it. Behind such a
  proxy, only the proxy can find that out.
- **While that database is away** the broker starts, and hands out secrets and tokens. A login that has
  to be read there is refused. A broker that has not read the database since its start admits the
  operator alone, and tries again every 2 seconds. In `broker_nats_callout_decisions_total` it then
  refuses a service as `login_database_unread`. A session's path is read before that, so a session is
  refused as `path_try_again` or, with `BROKER_NATS_HOLD_READ=true`, as `hold_unknown`. A start waits 5
  seconds for the database, so that a rollout does not take logins from the older pods too soon.
  Each try gives up a connection that does not answer for 5 seconds, and the next one takes a new
  connection. Only where tables have to be made can a try last longer (below).
- **Which database is away** is in `broker_nats_callout_reads_total`: `no_answer` under `stop_record`,
  `path`, `project_list`, `label_key` or `end` is the login's own database, and under `token` the
  broker's.
- **Why the path of a session could not be read** is in the broker's log. Three lines have the numbers
  of the read that failed: `broker: a token request could not be told its session's mail path`,
  `broker: an introspection could not read its session's mail path` and
  `broker: an introspection could not read the list of projects that its session holds`. The numbers are
  `used_ms`, how long the request had run when the read began; `left_ms`, the time that was left for it;
  `pool_busy`, `pool_open` and `pool_opening`, the connections of the read's pool at its start; and the
  same three with `_at_end`. The line of the token request also has `pod_cluster_ms`, how long the
  request's calls to the cluster of the persons' pods took. The line
  `natscallout: refused NATS connections` has the first refusal of each reason with its time, and in
  `path_try_again_first`, where a read failed, the numbers of that read. Its `left_ms` is the time for
  all that the sign-in asks about the path, or about the list: each question may take 0.2 seconds of it,
  and only a write that shares its commit with others may take more. A `left_ms` of 0 is a request
  that came too late to the read. A `pool_busy` as large as the pool is a pool with no free connection.
  With time left and a free connection, the database or the way to it was probably slow. That is not
  certain: a sign-in can take several connections one after another, and the pool can have been full
  between the two readings. `broker_nats_path_pool_connections` and `broker_nats_path_pool_waits_total`
  show the pool all the time.
- **Where tables have to be made**, at the first start with a database and at a release that adds a
  table, a try gets 10 minutes. The copies of the broker take one lock for it, so one of them makes the
  tables and the others wait, and the hub admits the operator alone: a copy is healthy after its first 5
  seconds, so a rollout has replaced the older ones by then. In the log each copy that waits has a line
  `the NATS login's database` with `state` `migrating`, and none with `ready` after it. If the connection
  of the one that makes them goes silent, the server ends it a minute after its last statement, and the
  next copy makes the tables. To end it sooner, end that connection on the database's server. This finds
  it:

  ```sql
  select a.pid, a.client_addr, a.state, a.state_change
  from pg_locks l join pg_stat_activity a using (pid)
  where l.locktype = 'advisory' and l.objid = 8330001 and l.granted and a.datname = current_database();
  ```

  `active` says that it still makes the tables: leave it. `idle in transaction`, with a `state_change`
  that is many seconds ago, says that the server waits for a copy that does not answer. Then run
  `select pg_terminate_backend(<pid>);`. The next copy makes the tables at once, and the others follow.
  Behind a proxy beside the broker, the copy that had the connection may not learn that it is gone, and
  wait for its 10 minutes: restart the one that still has no line with `ready`.
- **A database that another build wrote to** stops the start, as the broker's own does, where it records
  another file for a version that this release has. A later version that this release does not have stops
  no start, so an older release still runs on the database. Its `envoy-broker versions` exits 1 there,
  so a deploy that runs that command first cannot go back to it. Where the database is reached only after
  the start's first 5 seconds, such a refusal is only in the log, and the hub admits the operator alone.

Rows do not follow the setting from one database to the other. So set it before the stack has rows to
keep, in this order:

1. Set the address on every auth pod, and wait until the last pod without it has ended.
2. Write the first `released` row of the writer hold ([Restoring a lost hold
   row](../README.md#restoring-a-lost-hold-row)).
3. Set `BROKER_NATS_HOLD_READ=true`.
4. Offer `native` by the steps of the next section.

After that, treat a change of the address as a restore of that database. Never roll the broker back
below the release that knows the setting: an older one ignores the address, reads the broker's own
database, and so knows neither the newest hold nor a stored path.

### Two sets of servers

`BROKER_NATS_URLS` names today's servers. `BROKER_NATIVE_NATS_URLS` names a second set beside them, whose
servers render `accountLayout: native`. Each copy of the broker then answers both, on a connection to
each, with the same seed files and entries. A request belongs to the set over whose connection it came.

- **On the new servers** each program gets the account that the layout names for it. One that has no
  account there is refused `no_account`.

- **Each set answers only servers of its own layout.**
  While both are set, a server in `BROKER_NATIVE_NATS_URLS` that does not name the step `native`, and one in `BROKER_NATS_URLS` that does, has each client refused `layout_unknown`.
  With `BROKER_NATS_URLS` alone, the broker answers each server by the layout that it names ([When today's servers go](#when-todays-servers-go)).

- **Each set lets in the sessions of its own paths.**
  The new servers let in sessions on `native` alone.
  Today's let in both paths until `BROKER_NATS_PATHS_LET_IN` is `legacy`.
  The path that the session's token was told counts.
  So while both are set, a program that is too old for `native`, in a session that is on it, still gets its two subscribes without mail at today's servers, and nothing at the new ones.
  Every other sign-in at the wrong set is refused `path_not_here`, and the refusal leaves nothing stored.

- **A fault of one set stops no sign-in on the other.** The start, the health of a copy and its rollout
  go by today's servers alone, because the same copy gives out every secret. A new set that is away, or
  refuses the service, is tried again until it answers.
- **An end of a right needs both sets**, once `BROKER_NATIVE_NATS_SERVER_NAMES` names the new servers. The
  broker then cuts the connections on both within 10 seconds, and the end is finished when every server of
  both has answered. A set that is away holds up no cut on the other one, but no end finishes until it
  answers again. Until then a session that moves waits for its old logins to end, 12 minutes at most, and
  so does one that brings another list of projects.
- **While that setting is unset, the broker cuts connections on today's servers alone.** On the new ones it
  does not look. A connection there whose right has ended stays until its login ends, 15 minutes at most.
  - **An end of a right is finished later.** Today's servers alone do not prove that the last connection
    of an ended login is gone. So an end that they have answered stays open until 16 minutes after the
    broker found it, which is longer than any login from before it lasts.
  - **Nothing comes sooner by a look.** A move's `from_path_ended` comes at `from_path_ends`, 12 minutes
    after the change. A session's other list of projects gets in once the last login with the first one is
    over, at most 12 minutes after that login began.
- **During a recovery of the new servers** only the administrator can sign in there. So
  `broker_nats_callout_login_refused{hub="native"}` is 1, which pages where an alert covers that series. With
  their names set, each end also reads as unfinished and overdue (`server_silent`) until they open again.
- **The writer hold is that of today's servers alone.** It refuses nobody on the new ones. So while it is
  held the broker still cuts connections there. Once its own login at today's servers is over, no end
  finishes until the release.

**To add the new servers**, in this order:

1. The release that knows the setting runs on every auth pod, at a login level that the new servers take.
2. The new servers run with `accountLayout: native` and the same public keys in `authCallout` as today's.
   The broker's pods may reach them, and they hold no store yet.
3. Set `BROKER_NATIVE_NATS_URLS`, in a test deployment first. The address must not lead to today's
   servers by another name: the broker refuses an address that both lists name, but it cannot see an
   alias. It would then refuse a part of today's sign-ins with `layout_unknown`. So look for that reason in
   `broker_nats_callout_decisions_total` before you go on. With the two lists swapped, both sets refuse
   every sign-in, while each auth pod still reports healthy.
4. Wait until `broker_nats_callout_login_level{hub="native"}` on each auth pod is the level that the new
   servers run at. Only then make their stores. Until then, offer `native` to test sessions alone. An auth
   pod without `BROKER_NATIVE_NATS_URLS` decides by today's servers alone that a session's old connections
   are gone, so one that is connected to the new servers could get a second list of projects.
5. Where the broker cuts connections, set `BROKER_NATIVE_NATS_SERVER_NAMES` to the name of every new server,
   and change it in the same step as those servers from then on. Each auth pod then logs
   `broker: the login that cuts NATS connections signed in` once for each of them. Until then a connection
   there stays until its login ends, also when its right has ended.
6. Give the programs the second address.
   The role service takes it as `NATIVE_NATS_URLS`, and then looks for seven of its nine stores on the new servers alone.
   Make those seven there first with `envoy-infra topology apply --set native` ([The stores of the role service](#the-stores-of-the-role-service)), and delete them on today's servers ([On two sets of NATS servers](../../cmd/role-service/README.md#on-two-sets-of-nats-servers)).

**To go back**, prepare the role service first.
A replica of it that starts without `NATIVE_NATS_URLS` looks for all nine stores on today's servers, and takes no request while one is missing.

1. Move each group of roles that is on `service` back to `listener`, since its leases and its mail lie on the new servers alone.
2. While both groups are on `listener`, make the seven stores on today's servers again.

Then take the second address off the programs. Empty both settings 16 minutes later, or
run the older release then. If they go first, today's servers finish an end whose connection may still stand
on the new ones, for 15 minutes at most. The older release also asks again about each end that still waits
for its 16 minutes, and counts it once in `broker_nats_cut_overdue_total` with the reason `server_silent`,
before its login has a connection. That page is a false alarm. `BROKER_NATIVE_NATS_SERVER_NAMES` alone can
be emptied at any time, as when the new servers are gone for good: each end then finishes 16 minutes after
the broker found it.

**To move the sessions on `native` to the new servers**, once the steps above are done:

1. The release that knows `BROKER_NATS_PATHS_LET_IN` runs on every auth pod. An older one lets no session
   in on the new servers.
2. What a session on `native` needs answers on the new servers: the service that reads its mail, and
   whatever sends it some. Try that with one session, whose host you start with the new address.
3. Set `BROKER_NATS_PATHS_LET_IN=legacy`. From then on no session on `native` signs in at today's servers.
   One that is connected there stays until its login ends, 15 minutes later at most.
4. Start the other agents with the new address, and offer them `native`.

No token and no setting of the broker tells an agent where a set of servers is. Its host is given one
address, so an agent changes servers only with a new start. While the new servers are away, an agent on
`native` cannot sign in, and it does not return to today's servers by itself.

**To take the sessions back**, go the other way round.
Move them to `legacy` and start their hosts with today's address.
Then empty `BROKER_NATS_PATHS_LET_IN`.
Go back further, as above, 16 minutes later.
While today's servers still run and a session is on the new ones, run no older release and leave `BROKER_NATIVE_NATS_URLS` set.
Without either, the session's sign-ins end within 15 minutes.
A move can then also be finished while the session still has a connection from before it, and two programs of one session could take its mail.

The broker does not start with a list that leaves out `legacy`.
Nor does it start with `native` offered, `BROKER_NATS_PATHS_LET_IN` at `legacy` and `BROKER_NATIVE_NATS_URLS` unset.

**Memory.** At worst a copy holds 2,048 more waiting requests of 32 KiB each for the second set, so give
the pod 64 MiB more.

#### When today's servers go

Then `BROKER_NATS_URLS` names the new servers, and there is no second list.
The broker answers them as it did under `BROKER_NATIVE_NATS_URLS`, since each of them names the step `native`.

1. The release whose guide has this section runs on every auth pod.
   With the settings of step 4, an older one refuses every sign-in at the new servers `layout_unknown`, and its pods still report healthy.

2. New sessions start on `native`.
   Each copy of the broker that gives out tokens has `BROKER_NATS_SESSION_PROFILES=legacy,native`, `BROKER_NATS_NEW_SESSION_PATH=native`, a line in `BROKER_NATS_NATIVE_INSTALL`, and no `BROKER_NATS_NATIVE_SESSIONS`.
   By default, a new session gets a token for `legacy`, and the new servers refuse it `path_not_here` each time.
   To test this, start one new session with the address of the new servers, and see it sign in there.

3. Every session, and every program that you still need, has left today's servers.
   Programs that are too old for `native` cannot leave first: step 6 is for them.
   A session whose id [`native` cannot name](#a-sessions-mail-path) stays on `legacy`, and has no server left.
   Many programs have no account on the new servers, among them the listeners, the daemon and ClickHouse, and are refused there `no_account`.
   [The layout of new servers](#the-layout-of-new-servers) lists who has one.
   Do not go on while you need one of the others: it would have no server left.
   Then wait 16 minutes more.

4. In one change, write the address of the new servers into `BROKER_NATS_URLS`.
   Where the broker cuts connections, write their names into `BROKER_NATS_SERVER_NAMES` too.
   Without a `connection-cut` entry in `BROKER_NATS_SERVICES`, leave the names out, or the broker does not start.
   In the same change, take `BROKER_NATIVE_NATS_URLS`, `BROKER_NATIVE_NATS_SERVER_NAMES` and `BROKER_NATS_PATHS_LET_IN` away.
   The broker does not start while one of these three stands in the way, and its error names the setting.
   `BROKER_NATS_STREAMS_OPERATOR_MADE` may stay as it is: at a server that names the step `native`, no program but the topology Job gets a right to make streams.

5. Restart every copy of the broker with these settings.
   From then on no copy answers today's servers, so nobody can sign in there.

6. At once after that, let the address of today's servers lead to the new ones, and switch today's servers off.
   Until then, a program that is too old for `native` gets no answer to its sign-in.
   Do not do this before step 5 is done.
   While a copy still names both lists, such an address gives it two connections to the same servers, and the one for today's list refuses every sign-in that it gets with `layout_unknown`.
   So about half of the sign-ins would fail.

**To go back**, in this order:

1. Start today's servers, and let their address lead to them again.
   If both lists came back first, about half of the sign-ins would fail, as in step 6.

2. At once after that, give all the settings of step 4 their values from before it, in one change, and restart every copy.
   Until then nobody answers today's servers.

3. Only then run an older release that knows these settings, or start programs at today's servers again.
   With one list, the older release refuses every sign-in at the new servers `layout_unknown`.

What else changes with step 4:

- **Why the 16 minutes.**
  A copy with the new names alone finishes an end once the new servers have answered.
  A connection that still stood at today's servers would stay until its login ends, 15 minutes at most.

- **If today's servers go before the settings,** connections at the new ones are still cut within 10 seconds.
  But no end is finished, and each counts in `broker_nats_cut_overdue_total` as `server_silent`, until every copy has the new names.
  A copy that restarts meanwhile is ready after 10 seconds.

- **The series of the new servers lose the label `hub="native"`,** and the log line of each sign-in there loses the field `hub`.
  An alert or a search that asks for it finds nothing any more, so change it with the settings.

- **The writer hold is asked for nowhere then,** also with `BROKER_NATS_HOLD_READ=true`, since it says nothing of a server that names the step `native`.

- **A new server without its tag counts as one of today's.**
  With both lists, such a server has each client refused `layout_unknown`.
  With one, its programs are placed in the account of `BROKER_NATS_ACCOUNT`, and sessions on `legacy` get in too.

- **A program that is too old for `native`** knows today's address alone, and so does one that names no path when it asks for its token.
  From step 5 on it cannot sign in, until that address leads to the new servers.
  A connection that it still has at today's servers is no longer cut when its right ends, and stays until its login ends, 15 minutes at most.
  At the new servers it gets in if its session is stored on `native`, with the same two subscribes as before, and no right to send.
  As at today's servers, such a sign-in can store which paths the program can run and when the session was last used, and it changes no path.
  In a session that is stored on `legacy`, or has no stored path, the program is refused `path_not_here`, and the refusal stores no path.
  While the stored path cannot be read, the refusal is `path_try_again`.

- **The broker's own wakes** (`broker-wake`) have no account on the new servers.
  Without `BROKER_ENVOY_WAKE_NATS_URLS` they go to `BROKER_NATS_URLS`, and are refused there `no_account`.

### A session's mail path

The auth service stores one mail path for each session: `legacy`, today's way, or `native`. A
session gets its path at its first connection and keeps it, whatever the settings say later. Its
program learns the path from its token answer, and the hub gives the connection the rights of the
stored path. A session on `legacy` that has not connected for 33 days counts as new. Envoy forgets a
session 30 days after its last heartbeat, and the noted use can be almost two days older than that: a
use is noted again only once it is a day old, and it is also noted when a listener says that it serves
the session (below).

A host whose mail comes over a listener's relay never signs in at the hub. So a listener says it when it
is about to serve a session on the old path: `POST /v1/oauth/introspect` with the session's token,
`envoy_path=stored` and `envoy_serves=legacy`. It says so with each registration, each heartbeat and each
relay socket that it opens. An auth service from before that word passes over it. Where the listener's
account lacks the right, the listener asks without the word and serves as before. It logs that once and
counts it on `envoy_listener_serves_untold_total`, which has to stay 0: until then a session without a
path can be on both sides.

| The session | What is stored | What the listener is told |
| --- | --- | --- |
| No path, and the hub would store `legacy` at a sign-in with this token | `legacy`, as a first sign-in stores it | `legacy`: it serves the session |
| No path, and the hub would store `native` or refuse the token, for example because Dispatch holds its person | nothing | `none` and the problem `try_again`: it does not serve |
| On `legacy` | the day of its last use | `legacy`: it serves |
| On `native` | nothing | `native`: it does not serve |
| A path that cannot be told, also during a restore | nothing | `unknown` and the problem `try_again` |

The hub also refuses a token whose entry in `BROKER_EXCHANGE_INTROSPECTORS` leaves out `nats`. That
alone does not count here: where the entry names the listener, the session gets `legacy` as in the
first row, since the listener is the only one that serves it. For the same reason such a token is never
told `native` for a session without a path, whatever the setting for new sessions says. If the entry
names `nats` later, the session is on `legacy` at the hub too, until someone moves it.

Only a caller with the name `listener` in `BROKER_API_ACCOUNTS` may say it. The name `token-reader` is
for every other service that reads tokens back.

A new session whose program names the sessions that it replaces starts on `native` where the newest
of them that the same person or service stands behind is on `native`. A person who signs in to a
session takes the place of the machine's service there, and a later token of the machine does not put
the service back.

Four settings of the broker, all of them optional:

| Setting | Values | Default |
| --- | --- | --- |
| `BROKER_NATS_SESSION_PROFILES` | `legacy`; `legacy,native`, with which the stack offers `native`; `restore`, while the paths are set again after a restore of their database | `legacy` |
| `BROKER_NATS_NATIVE_SESSIONS` | session ids parted by spaces, at most 256: `native` is offered to these alone | empty: to every session |
| `BROKER_NATS_NEW_SESSION_PATH` | `legacy` or `native`: the path of a new session whose program can run it | `legacy` |
| `BROKER_NATS_NATIVE_INSTALL` | one line with the versions of the programs that can run `native`, for the owner of an older one. The line stays while any session is on `native`, also after the offer has ended | empty |

A copy of the broker without `BROKER_NATS_URLS` takes the four settings too, for the tokens that it gives out.
Each copy that gives out tokens needs the same four values, the same `BROKER_NATS_LOGIN_DATABASE_URL` and the same entries in `BROKER_EXCHANGE_INTROSPECTORS`, the word `nats` in them included.
Otherwise two copies tell one session different paths, and a copy at the hub that offers `native` refuses an actor that was told `legacy`.
A key, an account or an audience of the hub's logins without `BROKER_NATS_URLS` still stops the start.

`native` can name only a session whose id is letters, digits, `-`, `_`, `=` and `/`. Any other session
starts on `legacy` and stays there, whatever the settings say. A move of it to `native` is refused as
`not_offered`, and the broker does not start where `BROKER_NATS_NATIVE_SESSIONS` names one.

A session on `native` gets the rights of `natsgrant.NativeSession` under its own id and the context id of
its token's `authority`. The hub refuses it, as `path_try_again`, where the broker's answer names no
authority or one that cannot be read, and on a hub whose layout step (`accountLayout`) places sessions
in `CLIENTS`, as each step but `native` does. The auth service logs `natscallout: refused NATS connections`
at most once a minute. For each label, that line names the cause of the first refusal and counts the
others, so another cause in the same minute can hide this one. The session's own line, `natscallout:
refused a session for its mail path`, names the label alone.

The broker does not start with `native` offered and no install line, with new sessions on `native`
that is not offered to every session, or with session ids named and no offer.

**The requests.** The operator's entry of `BROKER_NATS_SERVICES` may send them, and so may the entry
of the tool that moves sessions, `session-move/-/*=<account>`, except where the table says otherwise.
Each presents its platform token for the audience of `BROKER_NATS_K8S_AUDIENCE`,
`BROKER_NATS_GOOGLE_AUDIENCE` or `BROKER_NATS_AWS_AUDIENCE`.

| Request | What it does |
| --- | --- |
| `PUT /v1/nats/sessions/{session}/path` with `{"transfer": "<id>", "from": "legacy", "to": "native", "after": "<link>"}`, or the other way round | Moves the session. `transfer` is the move's id, 32 lower-case hex characters. `after` is the `link` of the stored path, 64 lower-case hex characters, as the move read it at its start. The same request again gets the first change again and changes nothing |
| The same with `{"from": "any", "to": "<the present path>", "after": "<the present link>"}` | Gives the path a new `link`. Where [the cut](#the-cut-of-a-connection) is on, the connections by the old one end within 10 seconds, but not those on servers [where the broker does not look](#two-sets-of-servers). The operator's alone, and not with `restore`. A session without a path gets `no_path` |
| The same with `{"from": "none", "to": "legacy"}` | Stores `legacy` for a session that has no path. A session with one keeps it |
| The same with `{"from": "any", "to": "<path>", "transfer": "<id>", "place": <number>}`, or without the last two | Sets the path whatever is stored. The operator's alone, and only with `restore` |
| `GET /v1/nats/sessions/{session}/path` | The path, its `link`, what the program can run (`program_paths`, which holds both for an actor, a session that acts for others), whether the stack offers `native` to this session (`offered`), and each change |
| `GET /v1/nats/sessions?changed_since=<time>` | Each session with a change since then, in pages |

These requests have a limit of their own for each address and each copy of the broker: 1,000 at once and
500 a second. One over it gets a 429 with the code `RATE_LIMITED`. Send it again later.

The answer to a move names `from_path_ends`: 12 minutes after the change, no login from before it is
left. Do not compare that time with another clock. Send the same request again until
`from_path_ended` is `true`. Where [the cut](#the-cut-of-a-connection) is on, that comes as soon as each
server of the hub, and of a second set, has said that it holds no connection from before the change, about
5 to 10 seconds after it. While a server gives no answer, it comes at `from_path_ends` and no later. So it
does while there are servers [where the broker does not look](#two-sets-of-servers).

Some refusals end a move: `no_path` and `other_path`, and, while the move has made no change yet,
`program_too_old` and `not_offered`. The broker keeps them, so each later request of the session with
that `transfer` gets the same `error` again, in both directions. A request whose change was made gets
that change, as always. A new try takes a new `transfer`. After any other refusal, such as
`change_open` or a 503, the same request can still succeed.

**A late request.** The `link` is the random id of the stored path. A move reads it once, before its
first request, and names it in `after`; its way back names the `link` that the answer to its change
gave. After a new link (below), the way back names the one in the new record: a repeat of the change
still shows the older one, and a way back with that one is refused for good. If the path has another
`link` by the time a request comes, the answer is `other_path`, and nothing changes. So a request
that was held up while another move went there and back moves no session. The answer to a repeated
request shows the `link` of the change that it repeats, never the present one.

**Give a session's path a new link** when the record of its move is lost and a new record is to be
written. From then on each older request for the session is late, also one whose `transfer` nobody knows
any more. The session's token stays good. Where the cut is on, a connection that is signed in ends within
10 seconds, and the session signs in again with the same token. Elsewhere it notices nothing.

1. Read `path` and `link` with `GET /v1/nats/sessions/{session}/path`. A session whose `path` is `none`
   has no link, and each request to move it is refused with `no_path`.
2. As the operator, send `{"from": "any", "to": "<path>", "after": "<link>"}` with `PUT` to the same
   address.
3. After a 200, write the new record with the `link` of that answer. After `no_path`, go on in the same
   way, without a `link`: the path has lapsed, so no late request can name one, and the session gets a
   new one when it signs in again.
4. After `other_path`, or where no answer came, go back to step 1. The request without an answer may have
   been carried out, and then the path has a `link` that nobody was told.

**One list of projects.** A session on `native` has one list at a time: the projects that its token
sees, the kind of access to them, and the person or service behind the token. Mail is copied by that
list. A sign-in at the hub stores it, and the same list always gets in again. A program of the session
that brings another list is refused with `path_another_list` in
`broker_nats_callout_decisions_total`, and the connection that runs goes on. The other list gets in
once the last login with the first one is over, at most 12 minutes after that login began, with the
token that the program holds. It can be up to 1.4 seconds later where the login's database was slow to
store the first list.

Where the cut is on (`BROKER_NATS_SERVER_NAMES`), it gets in sooner when no connection of the session is
left, so an agent that is started again with another list is back within 20 seconds. The refused sign-in
asks the auth service to look. That asks each server two times for the session's connections, at once
and at least 5 seconds later, and ends none of them. The next try is let in if every server has said
both times that it holds none, and if no sign-in took the first list meanwhile. A server that shows a
connection, or such a sign-in, ends the look, and the next refused try starts a new one. A server that
gives no answer is asked again, and until it answers the 12 minutes stay. They also stay while there are
servers [where the broker does not look](#two-sets-of-servers). Once the other list is in, a
sign-in with the first one is refused.

While a list is refused, the token's answer says `another_list` and which of
`projects`, `access` and `identity` differ, and names no project. The token still works for Dispatch
and for secrets.

**Before a stack offers `native`:**

1. Each listener with `ENVOY_INBOUND=listener` reads the stored path before it opens a session's
   relay socket, on every replica. A session that takes its mail there passes no login at the hub.
2. The release that stores the paths has run on every auth pod for at least one token's life
   (`BROKER_ACCESS_TOKEN_SECONDS`). Offer `native` in a later deploy than the one that brings it.
3. The address of the login's own database is set, where the stack has one. An offer that names a session
   comes only once that session's path is stored. An offer to every session and credentials of actors stand
   together only after the 72 hours of point 7, whichever of the two comes first. Together they give
   `native` to each actor without a path, away from the mail on its old one, and nothing lists those actors.
4. The release on every auth pod has the rights for `native`, and today's servers have no layout step that
   places sessions in `CLIENTS`. On the new servers, whose step is `native`, sessions on `native` have a
   place of their own.
5. The broker is never rolled back below that release. One that stores the paths and has no rights for
   `native` refuses each session on it, and does not start with the offer. An older one ignores a
   stored `native` and gives the session today's rights, so its mail comes from the wrong side.
6. Before the first agent that is not a test session, the release that stores the lists of projects runs
   on every auth pod, and from then on the broker is never rolled back below it: an older one lets a
   second list in. Each program that says it can run `native` then has the client of that release. An
   older client ends its own running connection when its token names `another_list`.
7. Before the first agent that is not a test session, and before new sessions get `native`, the release
   that takes a listener's word runs on every auth pod and every copy that gives out tokens, and every
   replica of each listener says which session it serves. `BROKER_NATS_NEW_SESSION_PATH=native` comes at the
   earliest 72 hours after the last auth pod and the last listener have ended that stored no path, or
   stored it in another database than the one in use now. So setting or changing
   `BROKER_NATS_LOGIN_DATABASE_URL` starts the 72 hours anew. After a loss of that database, they count
   from step 5 below. Until then a session without a path can have unread mail on its old path, and it
   would leave that behind.
   Before `BROKER_NATS_NEW_SESSION_PATH=native`, the hub also lets in no machine without a login of its
   own, and the listener can serve a session that began on `native` and whose machine connects without a
   token.
   From the first agent on that is not a test session, the broker is never rolled back below that release,
   and no listener below the one that says it. Else a session that only a listener serves has no path, and
   an update of its program takes it to `native` without a move, away from its unread mail.
8. The role service and the read service are built from a release that reads the word `member` in a
   session's rights, and every auth pod runs a release that gives it. A program that names its mail
   paths asks for the word. An older service refuses such rights. An older auth pod leaves the word out
   of its introspection, so the hub grants subjects that the program does not use.

**To go back below the release that gives the word `member`**, first take the mail paths off the
programs: then nothing is lost. If the auth service goes back first, each token with the word fails in
its calls until its program has a new one, after at most one token's life. No new token has the word, so
each session counts as limited until the auth service is forward again.

**On each stack, the auth service goes last.** It takes the word `member` as the token has it, so until
the token expires only Dispatch's message about a person who became a restricted member
(`POST /v1/access-losses`) ends a `full` that is no longer true. Before the auth service runs this
release:

- Dispatch and each copy of the broker that gives out tokens have run a release with that message. None of
  them goes back below it afterwards.
- Dispatch has `DISPATCH_AGENT_SECRETS_URL` set. Without it, Dispatch tells the broker nothing, and deletes
  each such loss after a day.
- `cipherd` and `envoy-broker` have the same `BROKER_PROJECT_ACCESS_URL`, or neither has it. One without it
  goes by the address alone, and gives `full` to a colleague whom Dispatch restricts.

A `full` that an older copy of the broker gave out, or whose person became restricted before Dispatch ran
that release, stands until its token expires, `BROKER_ACCESS_TOKEN_SECONDS` at most.

Dispatch's gauge `envoy_dispatch_access_loss_oldest_seconds` rises while there is a loss that the broker has
not taken, also where the setting is missing.

**To take only the read service back below the release that judges by the word `member` what a session
may follow**, take the mail paths off the programs first, too. The older service judges the topics of
each session as those of a limited member. So a session's next heartbeat takes its topics of GitHub,
teams, meetings and Slack off its list, with the reason `limited_member`. Nothing adds them again by
itself, also not once the service is forward again: each session has to follow them anew.

Right after the offer to every session, move each actor that is stored on `legacy`: until then the
hub refuses it.

**These steps are for the loss of the database that holds the paths, and for a change of its address once
the login has rows to keep.** That database is the login's own, or the broker's where the login has none of
its own. If only the broker's database came back and the login has one of its own, the login keeps it,
since it is alive, and nothing here applies. Follow "After a restore of the broker's database" in
`docs/site/src/content/docs/broker/operate.md` alone.

**After a restore of the database that holds the paths**, the stored paths would be those of the backup. A
session that was moved since would read as `legacy`, and nothing would refuse it, so its unread mail would
stay behind. So the login gets a new, empty database, and the paths of the sessions that were moved are set
again:

1. End each run of the tool that moves sessions, since the restore also loses the refusals that the
   broker kept and the new links that it gave. Then set `BROKER_NATS_SESSION_PROFILES=restore` on every
   auth pod before you restore the database, also while the old database still serves.
   Set it on each copy without `BROKER_NATS_URLS` that gives out tokens too. No session is let
   in at the hub from then on. The operator and the services are, until step 2 takes the hub's addresses
   away. The tool gets 503 `try_again` to each
   request, and so does the operator to each move, `"from": "legacy"` or `"from": "native"`.
2. If the broker's own database was lost too, restore that one alone. The login gets a new, empty one, and
   nobody loads a backup into it. Before any broker or auth process starts on a restored database of the
   broker, end each right that the backup brought back: "After a restore of the broker's database" in
   `docs/site/src/content/docs/broker/operate.md`.
   Close the login's old database first. Each pod that gives out tokens gets the new address together with
   `restore`, never before it. Each pod that reaches the hub gets three things together: the new address,
   `restore`, and an address at which nothing listens in `BROKER_NATS_URLS` and, where it is set, in
   `BROKER_NATIVE_NATS_URLS`. Use a different one in each, since the broker refuses an address that both
   name. The pod takes the operator's requests all the same, and lets nobody in at the hub.

   **Once no pod with the old address runs, send the ends of pods and accounts again** with
   `POST /v1/nats/ends`, until each one has its 200. The empty database knows none of them, so an ended pod
   that still runs would be let in again. Send the end of each pod that is ended and not yet deleted, also
   one from before the backup. Send the end of an account only where it is at most two hours old: an older
   one would end the sessions that its machines have enrolled since. The broker's own table `service_ends`
   has them. Where that database came back too, only the log has those since its backup:
   `login: an operator's act was stored`, with `pod_ended` or `account_ended` as its `act`.

   Wait until 12 minutes after the last auth pod without `restore` has ended. Then set the row of
   the writer hold by its own log, before any path
   ([Restoring a lost hold row](../README.md#restoring-a-lost-hold-row)). An empty database takes `released`
   alone as its first row. Where a stop stood when the last older pod ended, set no row: without one, a hub
   with `BROKER_NATS_HOLD_READ=true` lets in no program, as during the stop.

   **Give the pods the hub's addresses back** once three things are true:
   - Each end has its 200. Before that, a pod that has ended would be let in again.
   - The hold row is set, or left out because a stop stood.
   - 15 minutes have passed since the last pod with the old address ended. The cut does not recognise a
     connection from before the loss.
3. Set the path of each session that has a change in the move tool's record or a list in the log. Read
   every record and every list before the first request, and go on only when each could be read: a wrong
   path can lose mail. Every other session gets no request. Take the first line that fits:

   | The session | Send |
   | --- | --- |
   | Its newest stored change has a `place` as high as the tool's record and the log, or higher | nothing |
   | The log's last record for it, its list or the list's end by a move back (`left_by`), names a change with a higher `place` than the tool's record | that `place` with a new `transfer`: `native` for a list and for an end that the session wrote itself, `legacy` for an end by a move back |
   | The tool's record has changes that were made | the `transfer`, `place` and path of the newest of them |
   | Its list has not ended, or the session ended it itself | `{"from": "any", "to": "native"}` |

4. While each run of the tool is still ended, write the `link` that `GET` now answers for a session into
   the tool's open record of it: as the record's `path_link` and, where a request is open, as that
   request's `after`, in one write. A record that holds two different links there does not decode. A
   path that was set again has another `link` than before the restore, and a request that names the old
   one is refused with `other_path` for good. Give up each move that was opened and has made no change: its
   session may have no path now, and then `GET` names no `link`.
5. If Dispatch's database came back older too, keep `restore` until you have followed "After a restore of
   Dispatch's database" in `docs/site/src/content/docs/broker/operate.md`, and Dispatch has given out its
   list after its own comparison. Until then it gives a session the projects of its backup.
   One minute after the last request, set `BROKER_NATS_SESSION_PROFILES` to `legacy` on each of these
   copies, and take out `BROKER_NATS_NATIVE_SESSIONS` and `BROKER_NATS_NEW_SESSION_PATH`, since neither
   goes without the offer. A session that is on `native` stays there. The programs ask every 30 seconds in
   that time and come back by themselves. Each session without a path gets `legacy` when it signs in, or
   when a listener says that it serves it. Only one that replaces a session on `native` gets `native`.
6. An offer that names a session may come as soon as that session's path is stored. An offer to every session
   together with credentials of actors comes at the earliest 72 hours after step 5, and so does
   `BROKER_NATS_NEW_SESSION_PATH=native`: until then a session without a path, an actor too, can have unread
   mail on its old one, and nothing lists those. Right after the offer to every session, move each actor that
   is on `legacy`, since the hub refuses it from then on.

One loss stays, and nothing reports it: a session that began on `native` without a move has no record. If it
was away for more than 72 hours when the log was read for step 3, and comes back while new sessions begin on
`legacy`, it gets `legacy` too. Its topics count only from its return there, and it does not get what was
sent to it on `native` meanwhile. After more than 30 days nothing knows a session any more, and it gets the
path of a new one.

A `place` is the broker's own count of the session's changes, from 1 to 9007199254740991, so no
clock is compared. A request whose `place` is not above the stored one changes nothing and answers
the stored change. A session whose newest change has the highest `place` cannot be moved: a move gets
400 `invalid`, and its path stays.

Both `GET`s answer `unknown` for a stored path that this release does not know, and for such a word in
a change. The hub refuses a session on such a path, and a move of it gets a 503. Over such a path, a
request of these steps first stores the path of the session's newest change. If that change goes to
such a word too, it stores the path that it names itself, as a new change with the next `place` or
under the change that it made before.

**The connections' labels.** Each connection of a session, a service or the ClickHouse reader carries
labels in its user's tags, `envoy-<kind>:<32 hex digits>`, one for each record behind its right:
`token`, `credential`, `signin`, `registration`, `binding`, `person`, `service`, `pod`, `path` and
`list`, the list of projects that the session's connections on the new path hold. A
`registration` is one session's own, also where several sessions share a pod or a machine. The digits
are a keyed hash of the record's id, for a `person` the address in lower case. The key belongs to
the login's database (`connection_label_key`), so a label tells an outsider nothing and differs from
stack to stack. An operator that signs in before the broker has read that key carries no label.
A connection of the operator, a session or a service without a label is cut with the first right that ends, whoever's it is, since nothing tells whose the connection is.
Its program signs in again at once, but a running `envoy-infra` command stops with an error: start it again.

The `path` label is made from the path's `link`. So after a new link a connection from before carries the
old label until it ends: within 10 seconds where the cut is on, and else with its login, 10 minutes at most. Find the connections of a session after a move by the
session's name, `session/<session>` as `authorized_user` in the hub's list, and not by that label.

## The hub's listener

With `listener`, the VM runs Envoy's listener beside NATS, as machine `<h>`. It listens on the
VM's loopback, `127.0.0.1:9020`, and reaches NATS there too, on `nats://127.0.0.1:4222`. Tailscale
Serve forwards the tailnet's connections to the hub's port 9020 to that address. A self-subscribed
client such as pi-envoy or claude-envoy registers and sends through
`http://<h>.<tailnet>:9020`; it receives directly from NATS, with no listener of its own. A client
that registers a port is refused: the listener answers 400 naming `port`, since it pushes to no
session's port. Register with no port and receive from the session's own NATS consumer. The
listener's `/v1` API takes no bearer, which the listener allows on a loopback address, or off
loopback where `ENVOY_API_ALLOW_UNAUTHENTICATED=1` says something else fences the port, as the
clustered hub's tailnet-only session listener sets it (`packages/envoy/cmd/listener/apiauth.go`).
On this VM the listener is on loopback, so the tailnet's policy for port 9020 is the only thing that
decides who may call it; on the clustered hub the listener's own NetworkPolicy is a second fence
there, and a clustered hub listener that pods of the cluster reach requires a token instead
([The session listener](#the-session-listener)).
Either way a caller that gets through gets the whole API with no credential: it can publish to any
topic outside the agent topics with a `source` of its choosing, under the listener's user's
publish grant (Dispatch, GitHub, Slack, Legion and role notifications included), claim a role,
list every session and delete one, and read any session's row by naming its id (the listener
does not check that the caller is that session). That holds whether or not the hub has a
`sessionUser`, so a hub without one still has an open bus for any device the policy lets reach
9020: grant 9020 only to devices that may act as any agent.

Because the API takes no bearer, a web page open on any device the policy lets reach 9020 could
otherwise post to it: a browser sends a cross-site form without asking. The listener refuses any
request body whose `Content-Type` is not `application/json`, which a page can send cross-site only
after a CORS preflight the listener never grants (`apiauth.go`). That refusal shipped in
legion-envoy-v13.9.0, so pin `listener.image` to that release or a later one; an older image
leaves 9020 open to any page a tailnet user visits. The `Content-Type` refusal alone would not
stop DNS rebinding, so the listener checks the request's `Host` too: a listener whose `/v1` takes
no bearer and no OIDC verifier serves loopback and the names in `ENVOY_ALLOWED_HOSTS` alone,
which the hub renders from `tailnetDnsName` and `listener.allowedHosts`, and answers every other
`Host`, an empty one included, with 421 (`packages/envoy/cmd/listener/apiauth.go`, `apiAuth` and
`servesHost`; `/healthz`, `/metrics` and the `/webhook/` routes are exempt, and `/livez` never
reaches the check). A page whose own name an attacker repoints at the hub's tailnet address
sends that name as the `Host`, so it is refused with the rest. A client that dials the hub by any
other address, its bare MagicDNS label `<h>` or its tailnet IP among them, is refused the same
way unless that address is in `listener.allowedHosts`. The guard shipped in
legion-envoy-v13.11.1, so an image older than that release checks no `Host` at all, and on such
an image a rebinding page still has the whole API.
A browser that asks before a public page reaches a private or tailnet address (Chrome's Local
Network Access) blocks that; any other browser on a device the policy admits to 9020 is a way in,
which is one more reason to grant 9020 narrowly.

The deployment that builds this hub hands its clients `http://<h>.<tailnetDnsName>:9020`, the
address the hub renders into `ENVOY_ALLOWED_HOSTS`, so those clients are served as they stand.
Whoever moves a hub's listener to an image carrying the guard should check what its clients
actually dial before the move — a bare MagicDNS label, a tailnet IP address, a name of their
own — and put everything but the hub's own `<h>.<tailnetDnsName>` in `listener.allowedHosts`:
an address left out of both is answered 421 from the moment the new VM boots.

The listener connects as the listener's user (see [The hub's users](#the-hubs-users)) with the
seed `listener.seedSecret` holds. The hub's service account gets
`roles/secretmanager.secretAccessor` on that secret and nothing more; the consumer declares the
secret and writes the seed with `envoy-infra seed generate`, whose printed key is `listener.nkey`. The seed reaches the listener's environment as
`NATS_NKEY_SEED` through `docker run --env-file`, which Docker reads as root, since the listener's
image runs as an unprivileged user.

The hub runs one listener for machine `<h>`, so `<h>` has no standby: while the listener restarts, or while a new VM boots, `<h>`'s durable holds its deliveries until the listener is back.
The listener's user holds a grant on the `envoy_listener` bucket (`ListenerPermissions`),
where a listener keeps its machine's delivery lease, the delivery state every listener of the machine shares
and the failed renewals of role claims that its pods share (see `packages/envoy/cmd/listener/README.md`).
By a key write, each user may write only its own machine's keys there:
`lease.listener-<machine id>` (the lease),
`handback.listener-<machine id>.*` (the lease's hand-back marks),
`standby.listener-<machine id>.*` (the standby marks of a listener that delivered without a lease),
`delivery.listener-<machine id>.*.*` (the delivery ledger)
and `renewal.listener-<machine id>.*` (the renewal failures, which the role grant guard of each
pod reads)
(`natsgrant.ListenerState`),
with the machine id spelled as in the bucket's keys (`bus.ListenerLeaseKey`).
[Updating a hub](#updating-a-hub) says what the release that adds this grant does to each hub.
The users of a hub that an earlier envoy-infra rendered lack this grant: a listener image that uses it then logs
`listener lease unavailable: the NATS user lacks the grant for KV bucket envoy_listener; delivering without a lease`
at ERROR once and delivers without a lease, as the machine's only deliverer, keeping that state in
its own process until it joins the lease. Meanwhile it tries the bucket again, and logs
`listener state bucket refused by the NATS grant; delivering without a lease and retrying` at ERROR
at each try the grant refuses, with a `retry_in` that starts at 2 s and doubles up to 30 s. Once a
grant lets it open the bucket, it joins the lease with no restart and records that state in the
bucket from then on (`joinDeliveryLease`). The grant reaches the hub with the update that renders
its users again, which replaces the VM. A hub rendered with the bucket's writes not yet scoped to
each machine's keys runs this listener as it is; the update narrows them.
A listener elsewhere started with `ENVOY_MACHINE_ID=<h>` would share the hub listener's lease and
become its standby, or its deliverer, so no other listener takes the hub's `hostname` as its id.

The listener's user also holds a grant on the `envoy_last_seen` bucket,
where every listener keeps each session's last-seen record, `seen.*`.
Each user may write and read every session's record there (`natsgrant.LastSeen`),
because a role claim names its holder session and no machine,
so a record is read across machines.
A grant acts on subjects alone, so every listener user can still purge either bucket
with a `Nats-Rollup: all` write to a key it may write
and change either bucket's configuration through `$JS.API.STREAM.UPDATE`.
The same release adds this grant ([Updating a hub](#updating-a-hub)).
A listener image that uses it under a grant rendered before then logs
`last-seen bucket refused by the NATS grant; keeping last-seen in process and retrying` at ERROR at each try,
with a `retry_in` that starts at 1 s and doubles up to 30 s,
serves all the same with last-seen times kept in its own process,
and opens the bucket with no restart once its grant carries it.

The listener's user also has the refusal-history grant of the listener's user.
It can request a read or write of its own machine's refusal records by key. A shared host
user cannot create or update the bucket, and an edge listener has no access to it. The grant
does not open the bucket or change which subjects the notification stream stores.

### The listener's broker check

`listener.agentSecretsUrl`, `listener.agentSecretsAudience` and `listener.publicUrl` are what
this listener needs to check a caller's broker access token, and the hub renders each, as
written, into the listener's `docker run` command: `ENVOY_AGENT_SECRETS_URL`,
`ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE` and `ENVOY_PUBLIC_URL`, in that order, after the variables
above.

- `agentSecretsUrl` is the secrets broker, the origin whose introspection route the listener asks
  about each token it is presented.
- `agentSecretsAudience` is the audience this VM's own Google identity token is minted for, read
  from the metadata server at call time: it is the identity each introspection presents, which is
  how the broker knows which service is asking. This hub is a VM, so it is the VM's answer; the
  projected Kubernetes token a listener in a pod presents instead is no input here, since the
  listener refuses that file beside an audience.
- `publicUrl` is the origin a caller reaches this listener's `/v1` at, such as
  `http://<h>.<tailnetDnsName>:9020`. A DPoP proof's target URI is checked against it and the
  request's path, never against a forwarded header, so a caller behind a proxy cannot choose the
  URL its proof names.

The listener reads the three as one set: with none of them it takes no broker token at all, and
with any of them it requires all three. So the hub takes them the same way and refuses a partial
set while Pulumi previews, naming the input left out. A hub that sets none of the three renders
the cloud-config it rendered before these inputs existed, byte for byte, so they replaced no
running hub's VM.

### The listener's sender limit

`listener.senderMessagesPerMinute` and `listener.senderMessageBurst` limit how many messages one
agent session sends through this listener, on `/v1/messages/send` and `/v1/messages/publish`
together. The hub renders each into the listener's `docker run` command only when it is set:
`ENVOY_SENDER_MESSAGES_PER_MINUTE` and `ENVOY_SENDER_MESSAGE_BURST`, in that order, after
`NATS_URLS` and before the broker check's variables. The rate is a whole number from 1 to 60000,
and unset it sets no limit. The burst is at least 1 and only with a rate, and unset it equals the
rate.

The listener keeps one count for each sending session. The count starts at the burst and gains
one message every 60 seconds divided by the rate, up to the burst.
The limit is each listener pod's own: what that lets a session send with more than one pod, and
when a pod's counts are full again, is stated on the docs site's Envoy page ("The sender limit").
The sender is the session that a secrets-broker token proves, else the request's
`source_session`.
A message with another `source`, such as `dispatch` or `envoy`, is not counted, with a
secrets-broker token or without one.
Neither is a message with no sender, which is how the Legion daemon sends its notices.

A message that finds its sender's count at 0 is answered HTTP `429`. The listener does not store
it, keep it for a later holder of a role or report a wake for it. `Retry-After` gives the whole
seconds, rounded up and at least 1, until the count holds one message again. The JSON body holds
`reason: "sender_rate_limited"`, `retry_after_seconds`, `messages_per_minute`, `burst`, and an
`error` that is the sentence `Your sending is rate limited. This message was not sent. This
listener lets one session send <rate> messages a minute and <burst> at once. You can send it again
after <seconds> seconds.` with the values filled in. Where a value in the sentence is 1, its noun
is singular: `1 message a minute`, `after 1 second`. The request's log line has the outcome
`sender_rate_limited` and the field `sender`.

A counted message costs one when the listener stores it, may have stored it (any answer after an
earlier forward of the same role send, or a `503` after the listener sent the message to the
stream and no acknowledgement came: the write's did not arrive in time, or the connection's loss
took it and no resend answered) or reports a wake for it. When the connection's loss takes a
publish's acknowledgement, the bus sends the publish again under the same `Nats-Msg-Id` once the
connection is back, within the request's budget, so the stream keeps one copy. A write under an
expected sequence and a write with no `Nats-Msg-Id` are sent once and answer the loss. Under a
held lock, or on the session consumers' client, whose callers all hold one, the caller sends the
publish again itself once the connection is back; a send there that went to a connection the
client had already replaced sent nothing, and is made at once on the current connection when it is
up, or answers the loss, unsent, when it is down. `/v1/messages/send` and `/v1/messages/publish`
answer that `503` with `code: "maybe_stored"` and `Retry-After: 1`. A retry under the same
event-naming key answers the stored copy with `duplicate: true` and costs nothing if the first send
landed, or one for a role send that the listener forwards to a live holder again. If another live session holds the role by then, the retry stores a copy for that session too, without `duplicate`, and costs one. If the first send stored nothing, the retry stores the first copy and costs one. A role
send's `504` costs one whether or not a forward went out, also when the window ended before the
first forward. A refusal before any store or wake report, such as a `400`, `403`, `413` or
a `503` before the listener sent anything (one while it waits for NATS to reconnect), costs
nothing. A repeat the listener recognises costs nothing too: the stream's `duplicate` answer to a send or a topic publish, a
repeat of a role message kept for the role's next holder, and a repeat of a role forward the same
pod's route made in the last 10 minutes. So does an echo, a role message from the session that holds
the role. A `duplicate` that answers the listener's own second send, the bus's resend after the
connection's loss took the first send's answer or a publish made again after an unanswered send was
refused as still in process, costs one, since the first may have stored the message. A role send's
echo, repeat or `403` costs nothing only while the send has made no forward, since an earlier
forward may have stored the message. A repeat that finds the count at 0 is refused as a new
message is. The clients show the sentence and do not send the message again by themselves, except
the Legion stall notice, whose sender waits the seconds and sends it again at most 3 times
(The listener's sender limit).

### The VM listener's log alarms

Set `listener.alarms: {}` to enable the nine listener log alarms.
To receive incidents, set `listener.alarms.notificationChannels` to the Cloud Monitoring channel names.
Enable the Cloud Logging and Cloud Monitoring APIs in the hub's project and use the explicit Google provider for that project.
The deployer needs `resourcemanager.projects.getIamPolicy` and `resourcemanager.projects.setIamPolicy` to grant Logs Writer to the hub's service account.

The listener's Docker container sends its output to the `gcplogs-docker-driver` log.
The metric filter selects the hub's project, zone and exact `envoy-listener-hub` container label, including after the group replaces its VM.
Each policy evaluates matches from the last five minutes.
Enabling or disabling alarms replaces the group's VM once and keeps its existing data disk.
With Container-Optimized OS log collection enabled for the project, that collector can emit warnings about the listener's Docker log driver. [Container-Optimized OS logging limitations](https://cloud.google.com/container-optimized-os/docs/how-to/logging#known_limitations)

## What the hub's VM runs

The VM boots Container-Optimized OS (COS), which mounts `/` read-only and keeps `/etc` and
`/mnt/disks` on a tmpfs that does not outlive a boot
([COS file system](https://cloud.google.com/container-optimized-os/docs/concepts/disks-and-filesystem)),
so cloud-init applies the hub's cloud-config at every boot. The whole document, for the hub of
[A NATS hub, in YAML](#a-nats-hub-in-yaml), is `gcp/testdata/cloud-config.golden` in this module.

`bootcmd` runs first, in this order:

1. It loads the `tun` module unless `/dev/net/tun` exists, and makes the mount point,
   `/mnt/disks/data`.
2. It mounts the data disk, `/dev/disk/by-id/google-data`, formatting it first only when it is
   proven empty end to end: `blkid -p` finds no filesystem on it (exit status 2), and GNU `cmp`,
   which COS ships, reads the whole device, as many bytes as `blockdev --getsize64` reports,
   against `/dev/zero` and finds only zeros. cmp stops at the first byte that is not zero. A disk
   blkid finds a filesystem on is not read: it is checked with `fsck.ext4 -p` and mounted when fsck
   left no error it could not fix (exit status below 4). Every other disk is left unmounted and
   unwritten. Among them is an ext4 disk whose first MiB or primary superblock was zeroed: blkid
   finds no filesystem on it, yet it still holds its files' blocks, which `mkfs.ext4`'s discard
   would destroy, and a damaged superblock alone `e2fsck` repairs from a backup.
3. A disk left unmounted gets one line, at every boot that leaves it, naming the device and the
   reason and nothing the disk holds, as
   `envoy-hub: data disk /dev/disk/by-id/google-data left unmounted: blkid finds no filesystem on it, and it does not read as zeros to its end; see docs/nats-hub.md, "Repairing the data disk"`.
   The other reasons are `blkid -p exited <n>`, `blockdev --getsize64 exited <n>` or
   `cmp exited <n> reading it` after blkid found no filesystem, `mkfs.ext4 exited <n>`,
   `fsck.ext4 -p exited <n>` and `mount exited <n>`. An unmounted disk keeps NATS and Tailscale
   down, since their units refuse to start without it, so the group recreates the VM on the same
   disk, again and again, and no boot formats it: see
   [Repairing the data disk](#repairing-the-data-disk).
4. It makes `nats/` and `tailscale/` under the mount point, `/run/envoy`, mode 0700, and an empty
   `/run/envoy/tailnet-auth-key`, mode 0600, so the key's bind mount into the Tailscale container
   is always of a file.

`write_files` then writes the authorization to `/etc/nats/nats-server.conf`, the secret fetcher to
`/etc/envoy/fetch-secret`, the joined script to `/etc/envoy/tailnet-joined`, and Tailscale Serve's
configuration to `/etc/tailscale-serve/serve.json`. With a `listener`, it also writes the seed
script to `/etc/envoy/listener-seed-env`, and the Serve configuration forwards port 9020; without
one, the configuration is `{}`, which clears a forward from a previous VM. It then writes the
systemd units to `/etc/systemd/system/`, and `runcmd` reloads systemd and starts the units in this
order. They are started and never enabled, since `/etc` does not outlive the boot.

| Unit | What it does |
| --- | --- |
| `fetch-tailnet-key.service` | A oneshot, after `network-online.target`, that stays active once it exits: `/etc/envoy/fetch-secret /run/envoy/tailnet-auth-key <h>-tailnet-auth-key`. It runs only on a mounted data disk without `/mnt/disks/data/tailnet-joined`, so no boot after the node has joined fetches the key. |
| `tailscaled.service` | `docker run --name tailscaled` of `tailscaleImage` on the host's network, with `NET_ADMIN` and `/dev/net/tun`, its state in `/mnt/disks/data/tailscale`, the key file mounted read-only, `TS_AUTHKEY=file:/run/envoy/tailnet-auth-key`, `TS_AUTH_ONCE=true`, kernel networking (`TS_USERSPACE=false`), `TS_HOSTNAME=<h>` and `--advertise-tags` with `tags`. It mounts `/etc/tailscale-serve` read-only and sets `TS_SERVE_CONFIG=/etc/tailscale-serve/serve.json`: containerboot applies that configuration once the node is up, and again whenever the file changes, watching its directory (tailscale v1.104.1 `cmd/containerboot/serve.go`). With a `listener`, the configuration forwards port 9020; without one it is `{}`, which clears a prior forward. It wants the fetch and starts after it ends, but does not require it. |
| `tailnet-joined.service` | Started after `tailscaled`, on a mounted data disk without the marker: `/etc/envoy/tailnet-joined /mnt/disks/data/tailnet-joined /run/envoy/tailnet-auth-key`. Every 5 seconds the script asks the Tailscale container's CLI for `status --json`, and once its `BackendState` is `Running` it empties the key file, which stays for the container's bind mount, and only once that has succeeded writes the marker. A simple service, so its start returns at once; a run that fails, as one whose key drop fails does, is run again 10 seconds later. |
| `nats-firewall.service` | A oneshot that stays active once it exits: it adds `INPUT -p tcp -s 130.211.0.0/22,35.191.0.0/16 --dport 8222 -j ACCEPT` and `INPUT -i tailscale0 -p tcp --dport 4222 -j ACCEPT` to the host's iptables with COS's own `/sbin/iptables`, each unless it is there. COS's host firewall accepts incoming connections for SSH alone ([COS firewall](https://cloud.google.com/container-optimized-os/docs/how-to/firewall)): it filters with nf_tables and drops INPUT by default. So without the first rule the health check never reaches NATS, and without the second the tailnet never does either, since Tailscale's image writes its own accept rule for `tailscale0` with iptables-legacy, which does not admit what nf_tables drops. |
| `nats.service` | `docker run --name nats` of `natsImage` on the host's network, with `/mnt/disks/data/nats` as `/data` and the configuration file mounted read-only, and the arguments `-c /etc/nats/nats-server.conf -js --store_dir /data -m 8222 --server_name <h>`. It is stopped with `docker stop -t 30`. It wants `nats-firewall` and starts after it. |
| `envoy-listener.service` | Only with a `listener`. Before each start, `/etc/envoy/listener-seed-env /run/envoy/listener.env <seedSecret>` writes the seed to that env file; then `docker run --name envoy-listener` of `listener.image` on the host's network, with `--env-file /run/envoy/listener.env`, `PORT=9020`, `ENVOY_LISTEN_HOST=127.0.0.1`, `ENVOY_ALLOWED_HOSTS=<h>.<tailnetDnsName>` and each of `listener.allowedHosts` after it, comma-separated, `ENVOY_MACHINE_ID=<h>` and `NATS_URLS=nats://127.0.0.1:4222`, in that order, as `gcp/testdata/cloud-config.golden` shows. `ENVOY_SENDER_MESSAGES_PER_MINUTE` and `ENVOY_SENDER_MESSAGE_BURST` follow them, each only when its input is set ([The listener's sender limit](#the-listeners-sender-limit)). `TimeoutStartSec=600` exceeds the fetcher's 590-second maximum: six attempts, each with three 30-second curl limits, separated by five 10-second waits. A seed that cannot be fetched fails the start, and the restart fetches again. It is stopped with `docker stop -t 30`, since the listener's own shutdown takes up to about 20 seconds. It wants `nats` and starts after it. |

The container units require `docker.service`, refuse to start unless `/mnt/disks/data` is a mount
point, so that their state never lands on the tmpfs beneath, and restart 10 seconds after their
container exits, or after their start fails.

The secret fetcher runs under `/bin/sh` with curl, jq and base64. It takes the VM's project id and
an access token for its service account from the metadata server, reads the secret's `latest`
version through Secret Manager's REST API, and moves the decoded value onto the file it is given
from a temporary file readable by root alone, only when the value is not empty. A new grant can
take a while to reach Secret Manager, so it tries six times, ten seconds apart, and exits 1 after
the sixth failure. Nothing of the value or the token is printed or passed in a command's
arguments. `GCE_METADATA_HOST` and `SECRET_MANAGER_ENDPOINT` replace the metadata server's host
and Secret Manager's base URL, which its tests use. The seed script fetches the listener's seed
with it into a temporary file, refuses a seed of more than one line, which would add a variable of
the secret's choosing to the listener's environment, and writes `NATS_NKEY_SEED=<seed>` to
`/run/envoy/listener.env`, readable by root alone, removing the fetched file.

NATS listens for clients on 4222 and serves its monitoring endpoints on 8222, on every interface.
The hub's VPC firewall rule and `nats-firewall` admit Google's health checks to 8222, and
`nats-firewall` admits the tailnet's interface, `tailscale0`, to 4222; the hub opens nothing else. So
the tailnet's policy decides which peers reach 4222. 8222's `/varz`, `/connz` and `/jsz` stay
closed to the tailnet, as does every port that neither `nats-firewall`, Serve nor COS's own SSH
rule (tcp/22, accepted on every interface) opens, since Tailscale's own accept rule for
`tailscale0` does not admit what COS's nf_tables policy drops (see
[What a first Google Cloud deployment proves](#what-a-first-google-cloud-deployment-proves)). The
listener's port 9020 needs no host firewall rule: tailscaled takes a connection to a port Serve
publishes before the host's iptables sees it, and opens its own connection to `127.0.0.1:9020`.
On a Linux host with tailscaled 1.104.1 in kernel mode, a port Serve published still answered
over the tailnet while iptables dropped that port on `tailscale0`, and a port Serve did not
publish timed out. Serve publishes nothing else.

## The VM's external address

The template gives the VM an ephemeral external address, and the hub has no input that drops it.
The address is the VM's way out: to the registries `natsImage` and `tailscaleImage` are pulled
from, and to Tailscale's coordination and relay servers. A VM without one reaches the internet only
through [Cloud NAT](https://cloud.google.com/nat/docs/overview) on its subnetwork's region, which
a consumer's network need not have.

The address is also a way in. Besides the hub's own rule, the VM takes every ingress rule of
`network` that applies to all of the network's instances. The default network has four
([pre-populated rules](https://cloud.google.com/firewall/docs/firewalls)): `default-allow-ssh`
(tcp:22 from `0.0.0.0/0`), `default-allow-rdp`, `default-allow-icmp` and `default-allow-internal`
(every port from `10.128.0.0/9`). COS's host firewall then accepts SSH and nothing else that the
hub has not opened, so on such a network the VM's sshd is reachable from the internet. To avoid
that, leave `network` unset, so the hub creates a network holding only its own rule, or name a
network with no ingress rule from outside it that applies to every instance. The hub offers no
way to run with Cloud NAT and no external address: a consumer whose VMs must have no external
address can't use this version of `gcp:NatsHub`.

## The hub's data disk

The template's second disk has the device name `data` and outlives its VM (`autoDelete: false`),
and the group holds it as a stateful disk it never deletes (`deleteRule: NEVER`). Google Cloud
keeps a stateful disk through autohealing, updates and recreation and reattaches it to the new VM,
and when the group itself is deleted it detaches the disk and leaves it
([preserved state](https://cloud.google.com/compute/docs/instance-groups/preserved-state)). The
disk holds both containers' state:

- `/mnt/disks/data/nats`, the NATS container's `/data`: JetStream's store, the stream and the
  key-value buckets;
- `/mnt/disks/data/tailscale`, the Tailscale container's `/var/lib/tailscale` (`TS_STATE_DIR`):
  the node's keys and its login.

Keeping the tailnet state there is what lets a recreated VM rejoin the tailnet as the same node,
under the same name, without logging in again. With `TS_AUTH_ONCE=true`, containerboot logs in
with `TS_AUTHKEY` only when the state holds no login (tailscale v1.104.1
`cmd/containerboot/main.go:583-682`), so the VM logs in with `tailnetAuthKey` at its first boot
alone. Once the node runs, `tailnet-joined` empties the key file, then writes
`/mnt/disks/data/tailnet-joined`, and no later boot fetches the key: it is on the VM no longer
than the first login needs. A drop that fails writes no marker, so the unit tries again this boot
and every later boot fetches and drops the key again until a drop succeeds.
The marker is not tailscaled's own state file, which tailscaled writes before it logs in (tailscale
v1.104.1 `ipn/ipnlocal/local.go:3185-3190`), so a first boot whose login failed fetches the key
again. The same is why `tailscaled.service` does not require the fetch: on a later boot the key file
stays empty, and the node comes up from its state. A node removed from the tailnet therefore does
not log in again; to have it join anew, put a new key in `tailnetAuthKey`, run `pulumi up`, delete
`/mnt/disks/data/tailnet-joined` on the VM and restart it.

The group reattaches the same disk to every later VM, so a later `diskSizeGb` or `diskType`, which
changes only the template, should leave the disk at the size and type it was created with. Google
Cloud's documentation implies this without saying it, and a first deployment confirms it (see
[What a first Google Cloud deployment proves](#what-a-first-google-cloud-deployment-proves)).
Keep both at the disk's own values: the group's initial delay is derived from them. Deleting the
hub leaves the disk, detached, in `zone`, as the preserved-state page documents, and leaves the
hub's node on the tailnet; remove both yourself once you no longer need them.

### The first boot's read

A boot on a disk blkid finds no filesystem on reads the whole disk before it formats it: the
first boot does, on a new disk, and so does every boot on a disk it leaves unmounted. A boot on
the hub's own ext4 disk reads nothing. The group's initial delay, the time it waits after creating
a VM before the health check counts, is derived so that the read fits, in seconds:

```text
initialDelaySec = 300 + ceil(1.25 × (S + S/64 + 1024) / R)
```

`S` is the disk's size in MiB, `diskSizeGb` × 1024 (taking GB as GiB, the larger reading), and `R`
the read rate assumed for `diskType`, in MiB/s. 300 seconds cover the boot and the two image
pulls. `S` is the read, and `S/64` and 1024 MiB are what `mkfs.ext4` writes, its inode tables (256
bytes per 16 KiB, all written at once) and at most 1 GiB of journal. A quarter more is the margin.
`R` is 100 MiB/s for `pd-balanced`, below the 140 MiB/s baseline Google Cloud documents for it,
and 200 MiB/s for `pd-ssd`, its documented floor: an E2 shared-core VM, as `e2-small` is, reads a
persistent disk at 200 MiB/s at most, below `pd-ssd`'s 240 MiB/s baseline
([persistent disk performance](https://cloud.google.com/compute/docs/disks/performance)). The
default, 20 GiB of `pd-balanced`, waits 573 seconds. A group waits at most 3600 seconds, so the
largest disks are 252 GiB of `pd-balanced` (3589 seconds) and 506 GiB of `pd-ssd` (3596), and the
hub refuses a larger `diskSizeGb`. Once the delay has passed, the health check, every 10 seconds
and unhealthy after 6 failures, finds a VM still reading unhealthy within another minute, and
the group recreates it; the next boot reads from the start again. `pulumi up` waits for the group
to be stable, which a group is once its VMs are running and healthy
([MIG status](https://cloud.google.com/compute/docs/instance-groups/getting-info-about-migs)), so
the group's create and update timeouts are the initial delay after the provider's own 15 minutes
(pulumi-gcp v10.1.0's upstream `resource_compute_instance_group_manager.go:49-53`): 24 minutes 33
seconds by default.

On a Linux workstation, cmp itself reads far faster than those rates: GNU cmp 3.10, reading a loop
device over a sparse file against `/dev/zero` as the entry does, took 18.1 seconds for 20 GiB
(1133 MiB/s), 222.7 for 252 GiB (1158 MiB/s) and 458.2 for 506 GiB (1131 MiB/s). A sparse file's
holes are read from no disk, so these numbers are cmp's and the kernel's cost alone, on a faster
CPU than an e2-small's shared core, and say nothing of a persistent disk's rate, which only a
first deployment measures (see
[What a first Google Cloud deployment proves](#what-a-first-google-cloud-deployment-proves)).

## Repairing the data disk

A disk the boot leaves unmounted (see [What the hub's VM runs](#what-the-hubs-vm-runs)) keeps NATS
down, so the health check fails and, once the initial delay has passed, the group recreates the
VM on the same disk. Nothing writes a disk the boot refuses, so the next VM refuses it again, with
the same line, and the group recreates that one too: the loop goes on, and no boot formats the
disk, until the disk is repaired. To repair it, stop the group's repairs, keep a snapshot, repair
the disk on the hub's own VM, which keeps it attached, restart the VM, then undo each step.

The commands below follow gcloud 561.0.0's help for each and parse under it; none has been run
against a real group. `<group>` is the hub's `instanceGroup` output, `<zone>` its `zone` and `<h>`
its `hostname`.

1. Stop the group recreating the VM. The health check stays; the group no longer repairs a failed
   or unhealthy VM:

   ```sh
   gcloud compute instance-groups managed update <group> --zone <zone> --default-action-on-vm-failure=do-nothing
   ```

2. Find the VM, its data disk and its network, and read the line naming why the disk is unmounted
   (the data disk is the one whose `deviceName` is `data`; `<disk>` and `<network>` are the last
   part of its `source` and of the network's link):

   ```sh
   gcloud compute instance-groups managed list-instances <group> --zone <zone>
   gcloud compute instances describe <vm> --zone <zone> --format='yaml(disks[].deviceName,disks[].source,networkInterfaces[].network)'
   gcloud compute instances get-serial-port-output <vm> --zone <zone> | grep 'envoy-hub: data disk'
   ```

3. Keep a snapshot of the disk before anything writes it:

   ```sh
   gcloud compute disks snapshot <disk> --zone <zone> --snapshot-names=<h>-data-before-repair
   ```

4. Reach the VM. The network the hub creates admits no SSH, so add a rule for the range IAP's TCP
   forwarding connects from
   ([IAP TCP forwarding](https://cloud.google.com/iap/docs/using-tcp-forwarding)), for the VM's
   tag alone, and connect through IAP, which needs `roles/iap.tunnelResourceAccessor`:

   ```sh
   gcloud compute firewall-rules create <h>-repair-ssh --network <network> --allow tcp:22 --source-ranges 35.235.240.0/20 --target-tags <h>-hub
   gcloud compute ssh <vm> --zone <zone> --tunnel-through-iap
   ```

5. On the VM, repair the disk as its line says. For a filesystem whose primary superblock is
   damaged, check it from the first backup superblock, at block 32768 of the 4 KiB blocks
   `mkfs.ext4` makes on a disk of 1 GiB or more, and let e2fsck fix what it finds:

   ```sh
   sudo e2fsck -fy -b 32768 -B 4096 /dev/disk/by-id/google-data
   ```

   e2fsck exits 1 when it has fixed errors. On a 1 GiB loop disk whose superblock alone was
   zeroed, this brought back every file, byte for byte. A disk whose whole first MiB is gone has
   also lost the start of its inode tables, the root directory's among them: the same command
   makes it mountable but empty, every file gone (on the same loop disk it left none). Run it there
   only if you mean to give up what the disk held; until then the files' blocks are still in the
   snapshot from step 3, for a recovery tool to read. A disk that holds nothing worth keeping, such
   as one whose first format stopped partway, is formatted only by your decision:
   `sudo mkfs.ext4 -m 0 -E lazy_itable_init=0,lazy_journal_init=0,discard /dev/disk/by-id/google-data`.

6. Restart the VM, so that its boot finds the filesystem and mounts the disk, and check that the
   line is gone and the health check turns `HEALTHY`:

   ```sh
   gcloud compute instances reset <vm> --zone <zone>
   ```

7. Undo steps 4 and 1, and delete the snapshot once the hub is healthy and you no longer need it:

   ```sh
   gcloud compute firewall-rules delete <h>-repair-ssh
   gcloud compute instance-groups managed update <group> --zone <zone> --default-action-on-vm-failure=repair
   gcloud compute snapshots delete <h>-data-before-repair
   ```

Whether the line reaches the serial console, whether `do-nothing` stops the loop, and whether
e2fsck's repair, on a real disk, leaves what JetStream needs are for a first deployment to show
(see [What a first Google Cloud deployment proves](#what-a-first-google-cloud-deployment-proves)).

## Updating a hub

An instance template cannot change once it is created
([instance templates](https://cloud.google.com/compute/docs/instance-templates)), and the hub's
holds the cloud-config, so a change to anything the cloud-config is rendered from (`users`,
`protectedConsumers`, `listener` and its `allowedHosts`, `sessionUser`, `authCallout`, `tags`,
`tailnetDnsName`, `natsImage`, `tailscaleImage`) or to `machineType`, `diskType`, `diskSizeGb`, `network` or
`subnetwork` makes a new template. So does a plugin release that changes the rendering itself:
the release that added `listener` and `sessionUser` renamed the secret fetcher and gives every hub
a Serve configuration, so upgrading to it replaces every existing hub's VM once, with the outage
below, even a hub that sets neither input. The release that rendered `ENVOY_ALLOWED_HOSTS` into
the listener's unit
replaced, once and with that same outage, the VM of every hub that runs a listener, and no hub
without one. This release adds `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS`, the `envoy-roles`
role-lane subscription and, for each key-value bucket the set opens,
`$JS.API.STREAM.UPDATE.KV_<bucket>` to `ListenerPermissions`, and so to `HostPermissions` and
`DispatchPermissions` (which also gains the update for the webhook redelivery bucket), and the
session consumers' entries to `ListenerPermissions` alone, so a hub's own `listener` user gains
them while its `machineId` and `dispatchMachineId` users keep their per-durable scope; that
changes the rendered users of every hub with a `listener`, a `machineId` user or a
`dispatchMachineId` user: moving such a hub to it replaces its VM once, with the outage below, and
a hub with none of them keeps its VM. It also adds the `listenerMachineId` kind, whose user holds
those entries beside the plain `notifications.>` subscribe, for a listener whose user no session
shares; a hub gains it only when its own users name it.
The release that adds `envoy_known_sessions` to `bus.ListenerBuckets()` adds that bucket's calls to
`ListenerPermissions`, and so to `ListenerHostPermissions`, `HostPermissions` and
`DispatchPermissions`, which changes the rendered users of every hub with a `listener`, a
`machineId`, a `listenerMachineId` or a `dispatchMachineId` user: upgrading such a hub to it
replaces its VM once, with the outage below, and a hub with none of them keeps its VM.
The release that grants `envoy_listener` and `envoy_last_seen` adds their calls
(`natsgrant.ListenerState`, `natsgrant.LastSeen`) to `ListenerPermissions`, and so to
`ListenerHostPermissions`, `WebhookListenerHostPermissions`, `HostPermissions` and
`DispatchPermissions`, which changes the rendered users of every hub with a `listener`, a
`machineId`, a `listenerMachineId` or a `dispatchMachineId` user: upgrading such a hub to it
replaces its VM once, with the outage below, and a hub with none of them keeps its VM. A clustered
hub without accounts reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that limits Dispatch's lane and GitHub's lane adds a publish deny to every set built
on the listener grant: `notifications.dispatch.>` and `notifications.github.>` to
`ListenerPermissions`, `ListenerHostPermissions` and `HostPermissions`, and
`notifications.github.>` with the listener's resume lane, `notifications.envoy.resume.>`, to
`DispatchPermissions`. That changes the
rendered users of every hub with a `listener`, a `machineId`, a `listenerMachineId` or a
`dispatchMachineId` user: upgrading such a hub to it replaces its VM once, with the outage below,
and a hub with none of them keeps its VM. A clustered hub without accounts reloads its users instead
([A reload, not a replacement](#a-reload-not-a-replacement)). The same release adds
`githubWebhook`. A deployment whose `listenerMachineId` user is the user of the listener that
receives GitHub's webhook sets `githubWebhook: true` on that user in the same change that moves
the pin. If the pin moves without it, the user is rendered with GitHub's lane denied, and the
server refuses every GitHub event that listener publishes, its webhook deliveries and its CI
settlements alike, until the input is set. The auth service answers a connection with the same
sets, deny included, since it and the hub's renderer both read `natsgrant`. It denies GitHub's
lane to a `listener` entry of `BROKER_NATS_SERVICES`, so list a listener that receives GitHub's
webhook through it as a `webhook-listener` entry, whose grant publishes that lane.
The release that adds the CI lane adds `notifications.ci.>` to the publish deny of
`ListenerPermissions`, `ListenerHostPermissions` and `HostPermissions`, a subscribe deny of it to
`HostPermissions`, and the `ENVOY_CI_EVENTS` stream's info and create to
`WebhookListenerHostPermissions`; `DispatchPermissions` keeps the lane open. That changes the rendered users of every hub with
a `listener`, a `machineId` or a `listenerMachineId` user: upgrading such a hub to it replaces its
VM once, with the outage below, and a hub with none of them keeps its VM. A clustered hub without accounts reloads
its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that declares ClickHouse's durable `clickhouse-ci` on `ENVOY_CI_EVENTS` adds its info
and creates to `WebhookListenerHostPermissions`, which changes the rendered user of every hub with
a `githubWebhook` user: upgrading such a hub to it replaces its VM once, with the outage below, and
a hub with none keeps its VM. A clustered hub without accounts reloads its users instead
([A reload, not a replacement](#a-reload-not-a-replacement)). The same calls join
`natsgrant.Topology()`, so a topology `permissions` user that holds a copy of the earlier grant is
refused the durable's info and create until its copy is taken again.
The release that takes the reports of failed role messages out of `DaemonPermissions()`
(`notifications.envoy.exceptions.notifications.role.>`) changes the rendered user of every hub with
a `daemon: true` user: upgrading such a hub to it replaces its VM once, with the outage below, and a
hub with none keeps its VM. A clustered hub without accounts reloads its users instead
([A reload, not a replacement](#a-reload-not-a-replacement)). The daemon's release and the hub's can
come in any order: an earlier daemon under the new user logs one refusal at each sign-in and works
on. A user with a `permissions` list of its own keeps the right until that list changes: take the
subject out of it before the first project turns private.
The release that adds the state and worker lanes to `DaemonPermissions()` changes the rendered user of every hub with a `daemon: true` user: upgrading such a hub to it replaces its VM once, with the outage below, and a hub with none keeps its VM.
A clustered hub without accounts reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
A `permissions` user that holds a copy of the earlier grant lacks the two lanes until its copy is taken again.
The release that adds the fresh consumer names (`ENVOY_CONSUMER_NAMES`) adds the selection bucket
`envoy_session_consumers`'s calls, with no create or update of its stream, to `ListenerPermissions`,
and so to `ListenerHostPermissions` and `WebhookListenerHostPermissions`, which changes the
rendered users of every hub with a `listener` or a `listenerMachineId` user: upgrading such a hub
to it replaces its VM once, with the outage below, and a hub with neither keeps its VM. A
clustered hub without accounts reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that adds `listener.senderMessagesPerMinute` and `listener.senderMessageBurst` renders
neither variable for a hub that sets neither input, so such a hub keeps its VM. Setting, changing
or removing either input changes the listener's `docker run` command in the cloud-config, so it
replaces the VM once, with the outage below, and the new VM's listener starts with every sender's
count full (the docs site's Envoy page, "The sender limit").
The release that removes the task bucket's reads from `ListenerPermissions` also removes them
from `ListenerHostPermissions` and `WebhookListenerHostPermissions`.
This changes the rendered users of every hub with a `listener` or a `listenerMachineId` user.
Upgrading such a hub replaces its VM once, with the outage below.
A hub with neither keeps its VM.
A clustered hub without accounts reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that adds `$JS.API.STREAM.NAMES` to the listener grant adds that subject to
`ListenerPermissions`, `ListenerHostPermissions`, `WebhookListenerHostPermissions`,
`HostPermissions`, `DispatchPermissions` and `EdgePermissions`, while `SessionPermissions` and
`DaemonPermissions` gain nothing of it; that changes the rendered users of every hub with a
`listener`, a `machineId`, a `listenerMachineId` or a `dispatchMachineId` user: upgrading such a
hub to it replaces its VM once, with the outage below, and a hub with none of them keeps its VM. A
clustered hub without accounts reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that takes every stream's create and update out of `HostPermissions`, and adds a
subscribe deny of `notifications.ci.>` to every set built on the listener grant but the edge
listener's and Dispatch's (`ListenerPermissions`, `ListenerHostPermissions`,
`WebhookListenerHostPermissions`; `HostPermissions` had it), changes the rendered users of every
hub with a `listener`, a `machineId` or a `listenerMachineId` user:
upgrading such a hub to it replaces its VM once, with the outage below, and a hub with none of them
keeps its VM. A clustered hub without accounts reloads its users instead
([A reload, not a replacement](#a-reload-not-a-replacement)). Its host listener then starts only
where the notification stream and the buckets it opens already exist.
The release that adds the stream barriers' deny adds `notifications.envoy.hold.barrier` and
`notifications.envoy.mailbox.hold.barrier` to the publish deny of every set built on the listener
grant, `ListenerPermissions`, `ListenerHostPermissions`, `WebhookListenerHostPermissions`,
`HostPermissions` and `EdgePermissions`, and of the auth service's kinds built on them, and denies
both to Dispatch's user where a hub renders it and where the auth service issues it; that changes the rendered users of every hub with a `listener`, a `machineId`, a
`listenerMachineId` or a `dispatchMachineId` user: upgrading such a hub to it replaces its VM once,
with the outage below, and a hub with none of them keeps its VM. A clustered hub rolls its pods
once instead ([The stream barriers' release](#the-stream-barriers-release)).
The release that adds the `clickHouse` kind changes no rendered user of a hub that names none, so
such a hub keeps its VM; adding a `clickHouse` user is a change to the hub's users like any other.
The release that adds the read of the stream's consumer names,
`$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS`, adds it to `ListenerPermissions`, and so to
`ListenerHostPermissions` and `WebhookListenerHostPermissions`, and to `DispatchPermissions`,
while `HostPermissions`, `SessionPermissions` and `DaemonPermissions` gain nothing; it changes the
rendered users of every hub with a `listener`, `listenerMachineId` or `dispatchMachineId` user
and replaces such a hub's VM once, and a hub with none of them keeps its VM. A clustered hub without accounts
reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that grants Dispatch its reply prefix adds the subscribe
`_INBOX_envoy.dispatch.<machine id>.>` (`natsgrant.DispatchReplyPrefix`) to `DispatchPermissions`
alone; it changes the rendered user of every hub with a `dispatchMachineId` user and replaces such
a hub's VM once, with the outage below, and a hub without one keeps its VM. A clustered hub without accounts reloads
its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that adds the `session-move` kind gives two rights on `envoy_transfers`: its two leader reads, and the addresses of the server's answers to them (`bus.TransferReplyPrefix`).
`ListenerPermissions`, `ListenerHostPermissions`, `WebhookListenerHostPermissions` and `DispatchPermissions` get both, `EdgePermissions` gets the reads alone, and `HostPermissions`, `SessionPermissions` and `DaemonPermissions` get neither.
It changes the rendered users of every hub with a `listener`, a `listenerMachineId` or a `dispatchMachineId` user and replaces such a hub's VM once, with the outage below, and a hub with none of them keeps its VM.
A clustered hub without accounts reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).

The release that removes `envoy_waiting_items` takes the calls on that store, the addresses of the server's answers to them and the subjects of the edge hand-over out of `ListenerPermissions`, and so out of `ListenerHostPermissions` and `WebhookListenerHostPermissions`, and the edge's own two hand-over subjects out of `EdgePermissions`.
It changes the rendered users of every hub with a `listener` user, a `listenerMachineId` user or a user on `EdgePermissions` and replaces such a hub's VM once, with the outage below, and a hub with none of them keeps its VM.
The listener's users lose two denies with it, so a clustered hub with a `listener` or a `listenerMachineId` user rolls its pods once, through its deny digest.
A clustered hub with an edge user alone reloads where it is without accounts ([A reload, not a replacement](#a-reload-not-a-replacement)), and restarts its servers where it has them ([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)).
Take the release in this order:

1. Delete the alert policies of `envoy_waiting_items_near_full`, `envoy_waiting_items_old` and `envoy_waiting_items_unreadable`, and each value that a deployment sets for them: the last one fires five minutes after the store's collector ends.
2. Take `waitingItemsMetricsImage` out of the hub's inputs, and `KV_envoy_waiting_items` out of each `--stores` and `topology.stores` list, since this release refuses a name that it does not declare.
3. Take the grants and the command `envoy-infra topology` of this release together.
   An `apply` or a `check` from before it reads the store's stream info, which these grants refuse, and stops there, before the stores after it, such as `ENVOY_CI_COPIES`.

On the way back, take the earlier grants first and the earlier command after them.

The release that removes `envoy_privacy_answer` and the session-access service takes the leader read of that bucket out of every set built on the listener grant: `ListenerPermissions`, `ListenerHostPermissions`, `WebhookListenerHostPermissions`, `HostPermissions`, `EdgePermissions` and `DispatchPermissions`.
It takes the service's subjects and the addresses of its answers out of each of these but `HostPermissions`, which never held them, and the key writes of the bucket out of `DispatchPermissions`.
The addresses of the server's answers about the bucket go too: `_INBOX_envoy._privacy_answer.>` out of `ListenerPermissions`, `ListenerHostPermissions`, `WebhookListenerHostPermissions` and `DispatchPermissions`, and `_INBOX_envoy._session_use_floor.>` out of `DispatchPermissions`.
It changes the rendered users of every hub with a `listener`, a `machineId`, a `listenerMachineId` or a `dispatchMachineId` user, or with a user on `EdgePermissions`, and replaces such a hub's VM once, with the outage below, and a hub with none of them keeps its VM.
No user loses a deny, so no clustered hub rolls its pods through its deny digest: one without accounts reloads where it is ([A reload, not a replacement](#a-reload-not-a-replacement)), and one with accounts restarts its servers ([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)).
Take `KV_envoy_privacy_answer` out of each `--stores` and `topology.stores` list before the command `envoy-infra topology` of this release runs, since it refuses a name that it does not declare.

Under a login with the rights of `natsgrant.Topology()`, take the grants and that command in any order, on the way back too.
An `apply` or a `check` from before this release reads the stream's info, and `natsgrant.Topology()` keeps that one right on it.
A `permissions` user with a list of its own keeps `$JS.API.STREAM.INFO.KV_envoy_privacy_answer` in that list as long as an earlier command runs as it: without it the command stops there, before the stores after it, such as `ENVOY_CI_EVENTS`.

The release that lets Dispatch publish the private form of a project's Legion records adds the
publish `private.*.notifications.dispatch.record.>` to `DispatchPermissions` alone; it changes the
rendered user of every hub with a `dispatchMachineId` user and replaces such a hub's VM once, with
the outage below, and a hub without one keeps its VM. A clustered hub without accounts reloads its users instead
([A reload, not a replacement](#a-reload-not-a-replacement)).

The release that adds the ACP relay adds the publishes `envoy.acp.*.open` and `envoy.acp.*.down.*`
and the subscribe `envoy.acp.*.up.*` to `DispatchPermissions` alone, and to the grant that the auth
service gives a session (`natsgrant.Session`) the other end for that session; it changes the
rendered user of every hub with a `dispatchMachineId` user and replaces such a hub's VM once, with
the outage below, and a hub without one keeps its VM. A clustered hub without accounts reloads its users instead
([A reload, not a replacement](#a-reload-not-a-replacement)). A session gets its new grant from the
auth service of that release when it next connects.

The release that grants the listeners their account replies adds the subscribe
`_INBOX_envoy.listener.<machine id>.<word>.>` (`natsgrant.ListenerAccountReplyPrefix`) for each
store account's word to `ListenerPermissions`, and so to `ListenerHostPermissions` and
`WebhookListenerHostPermissions`, and to `DispatchPermissions`; it changes the rendered users of
every hub with a `listener`, `listenerMachineId` or `dispatchMachineId` user and replaces such a
hub's VM once, with the outage below, and a hub with none of them keeps its VM. A clustered hub without accounts
reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that shares the failed renewals of role claims adds the direct get and the key write of
`renewal.listener-<machine id>.*` (`natsgrant.ListenerState`) to `ListenerPermissions`, and so to
`ListenerHostPermissions`, `WebhookListenerHostPermissions`, `HostPermissions` and
`DispatchPermissions`, which changes the rendered users of every hub with a `listener`, a
`machineId`, a `listenerMachineId` or a `dispatchMachineId` user: upgrading such a hub to it
replaces its VM once, with the outage below, and a hub with none of them keeps its VM. A clustered
hub without accounts reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).

The release that adds the listener's endpoints for Dispatch adds to `DispatchPermissions` alone the
five request subjects of its own machine id (`native.DispatchEndpoints`), to publish and, in the
queue group `envoy-dispatch-endpoints` alone, to subscribe, and the publish of the answers under
`_INBOX_envoy.dispatch.<machine id>.endpoints.`; it changes the rendered user of every hub with a
`dispatchMachineId` user and replaces such a hub's VM once, with the outage below, and a hub
without one keeps its VM. A clustered hub without accounts reloads its users instead
([A reload, not a replacement](#a-reload-not-a-replacement)).
The cloud-config is the instance
template's `user-data`, and a template cannot change. The group then replaces its VM at once
(`PROACTIVE`, minimal action `REPLACE`), deleting it before it creates the next (`RECREATE`, no
surge, at most one unavailable). NATS is down from the old VM's stop until the new one's `nats`
unit starts, and its clients reconnect then. The new VM gets the same data disk, so it keeps the
stream and rejoins the tailnet as the same node. Its boot disk comes from the `cos-stable` family
as it is then, so a new template also brings whichever COS release the family names at that
moment. Once the new VM is up, check what its listener serves, which the replacement itself does
not prove: its `listener API hosts:` boot line (`docker logs envoy-listener` on the VM, or the
serial output) must name `<h>.<tailnetDnsName>` as the clients dial it, or a `/v1` route at
`http://<h>.<tailnetDnsName>:9020` must answer 200 from a device on the tailnet. The group's
autohealing check reads NATS's `/healthz` on 8222 and nothing dials 9020, so a `tailnetDnsName`
that passes the shape rule without being this tailnet's name, or a MagicDNS collision that gave
the node `<h>-1` rather than `<h>`, leaves a healthy group whose listener answers 421 to every
client.

Three inputs work otherwise:

- `tags` reach the tailnet only when the node first logs in. containerboot runs `tailscale up`,
  with `--advertise-tags`, for a node that is not logged in, and otherwise `tailscale set`, which
  passes `--accept-dns=false` and `--hostname` and never `TS_EXTRA_ARGS` (tailscale v1.104.1
  `cmd/containerboot/main.go:583-682`, `cmd/containerboot/tailscaled.go:145-146` and `:169-185`).
  A change to `tags` still replaces the VM; change a joined node's tags on the tailnet itself.
- `hostname` names every child, so a new one is a new hub: Pulumi creates a new set of children,
  whose VM gets a new data disk, so a new tailnet node and an empty stream, then deletes the old
  children, all but the old disk; the old node stays on the tailnet. The new node logs in with
  `tailnetAuthKey`, which must then be a new single-use key: the hub's first login spent the last.
- `zone` replaces the group itself, whose zone cannot change (pulumi-gcp v10.1.0's upstream
  `resource_compute_instance_group_manager.go:120-126`). The group's name is generated, so Pulumi
  creates the new group, under a new name, before it deletes the old one. The new group's VM gets
  a new, empty data disk, so the stream starts empty, and logs in with `tailnetAuthKey`, which must
  then be a new single-use key. It asks for `<h>` while the old node still holds it, so
  Tailscale names it `<h>-1` ([machine names](https://tailscale.com/docs/concepts/machine-names)),
  and `natsUrl` names the old node, which goes offline when the old group is deleted. The old disk
  is left detached in the old zone. To move a hub to another zone:

  1. Set `zone`, and a new single-use `tailnetAuthKey`, and run `pulumi up`. It returns once
     it has deleted the old group, and with it the old VM.
  2. Remove the old node from the tailnet
     ([remove a device](https://tailscale.com/docs/features/access-control/device-management/how-to/remove)).
  3. Rename the new node from `<h>-1` to `<h>` (Edit machine name, on the machine names page
     above), which also renames it in MagicDNS.

  Until the rename, `natsUrl` names the old, offline node, so the hub's clients reconnect only
  after it, to the new VM's empty stream.

A hub that comes up on a new, empty data disk (a new `hostname` or `zone` above) needs the operator-managed key-value buckets ([the module README](../README.md#envoy-infra-buckets)).
While a required bucket is missing, an already running listener answers 503 to writes that need it and reports 200 `degraded` on `/healthz` if its other checks pass.
A listener starting up waits for its required buckets and reports 503 `waiting` on `/healthz`.

The steps below are for a `gcp:NatsHub` that its clients still use. A deployment that has moved
its clients to [the clustered hub](#the-clustered-hub-gcpclusterednatshub) creates a missing bucket
on that hub, as [the module README](../README.md#envoy-infra-buckets) says, and runs none of these
steps against its former VM.

Once `pulumi up` has brought the hub up, run `envoy-infra buckets create --nats
nats://<h>.<tailnetDnsName>:4222` at the deployment's copies, as a user of the hub whose
permissions grant the command's subjects (`buckets.Grant`, listed in
[the module README](../README.md#envoy-infra-buckets)), with its seed in `NATS_NKEY_SEED_FILE`.
It makes only the buckets that are absent and takes no writer proof, so it needs no listener
stopped, the hub's own included: an absent bucket holds no write to lose. A first deployment of a
hub is the same. A replacement that keeps the disk (`recreate-instances`, a new template) keeps
every bucket, and needs none of this.

On a JetStream cluster, the run prints `created <bucket> (<n> copies)` only when the create's
answer has `did_create`. If another client makes the same bucket after the run's read and the run
loses no create answer, it prints `<bucket> present at <n> copies with its own configuration, made
by another client after the read: left as it is`. If the cluster answers without `did_create`
after a lost create answer, the run reports the bucket as present without saying who made it.
A standalone server cannot tell the two successful creates apart, so the run prints
`created <bucket> (<n> copies), unless another client created it at the same moment`.

An operator who holds no such user's seed creates each missing bucket with
`envoy-infra buckets create --break-glass` instead, until the auth service's cutover gives the
operator an identity the auth service admits. It
runs as the NATS user of a listener of the same hub, with one `--bucket` for each bucket.
Read the seed of that hub's listener `<listener>` from its secret, `<listener-seed-secret>`, for
that run alone, through a pipe, and never write it to disk.
Use that hub's address for `<hub>` below:

```sh
NATS_NKEY_SEED_FILE=<(gcloud secrets versions access latest --secret=<listener-seed-secret> \
    --project=<the deployment's project>) \
  envoy-infra buckets create --break-glass --operator <you> --bucket envoy_sessions \
  --nats nats://<hub>:4222
```

It is `create` with another credential: each `--bucket` is judged and made as `create` does, at
`--replicas` or `ENVOY_NATS_REPLICAS` copies (set it to the deployment's count, 3 on a clustered
hub), present when it is there with its own configuration and refused naming each difference when
it is there with another, and nothing is updated or deleted. Besides:

- it takes its replies on the default `_INBOX.` prefix, which a listener's user may receive on;
- it logs one line to standard error before each create, naming the operator (`--operator`,
  required), the hub, the bucket and `break-glass`;
- it is refused with `check`, beside `--inbox-prefix` (it takes `_INBOX.` already), and without a
  `--bucket`.

It is the same create:
it makes only an absent bucket, leaves a bucket that is there as it is, and needs no listener
stopped. The pull request that
removes the listener users' create grant at the cutover deletes the flag and this paragraph.

### The protected denies' release

The release that adds `protectedConsumers` denies each static user that the hub builds from
`natsgrant` the consumer calls that belong to another owner, and denies the users built on the
listener grant the subject families that only named writers publish.
The upgrade restarts the pods of a clustered hub that has such a
user once, one after another, since a render that adds a deny changes the annotation
`envoy-infra.sjawhar.dev/deny-render` ([A reload, not a replacement](#a-reload-not-a-replacement)).
It replaces the VM of a `gcp:NatsHub` that has such a user once, with the outage above. A later
change of `protectedConsumers` does the same.

The release that protects the session watch's durable, `theorem-session-watch-wake` (`natsgrant.SessionWatchDurable`),
adds a deny of its calls to each such user whose allow reaches them: a listener user's create, pull, acknowledgement, delete, pause and reset of it,
and a daemon user's create, pull and acknowledgement.
It changes no allow.
Its upgrade restarts or replaces a hub that has such a user once, as above.
A hand-written `permissions` user gets no deny from it, as it gets none for the other protected consumers:
give one whose allow reaches the durable's calls, such as one that publishes `>`, an explicit deny of each.
Also deny it the stream's bare create, `$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS`, which names the consumer only in its body, so no name deny refuses it:
through it such a user can replace the durable's configuration.
A user that needs the bare create keeps that reach.

### The stream barriers' release

The release that adds the stream barriers' deny changes every grant built on the listener grant (above), and from it every hub refuses to render a static user whose publish rules admit a stream barrier or either flow-control form of `envoy_context_records` without an explicit deny of each ([The hub's users](#the-hubs-users)).
So before a hub's pin moves to it, give each hand-written `permissions` user whose allow covers one of these subjects, such as one that publishes `>`, an explicit deny of each.
The release that lays role mail into four streams adds the barriers of role mail, so such a user whose allow covers one of those needs an explicit deny of `notifications.envoy.mailbox.role.*.hold.barrier` too.
The upgrade:

- replaces each `gcp:NatsHub` VM that renders a user built on the listener grant, once, with the outage above;

- rolls each `gcp:ClusteredNatsHub` once, one pod at a time, whatever its users, through the pod template's new annotation `envoy-infra.sjawhar.dev/deny-render` ([A reload, not a replacement](#a-reload-not-a-replacement)): each client reconnects at least once, and at most once per server.

Take the auth service's release first, then the hub's pin: the hub's roll then restarts every pod after the auth service answers with the denies.
Where the hub's pin moved first, run a rollout restart of the hub's pods once the auth service's rollout has ended, `kubectl -n <namespace> rollout restart statefulset/<n>`.
`envoy-infra barrier-read` requires a fresh census showing every declared server at the needed login level, that level or a higher one in the hub's own `auth.conf`, no old client outside a held hold, and the hub's deny-render revision (`envoy-infra barrier-read` and `step-read`).

The way back.
Rolling a clustered hub's pin back below this release, before any stack's `ENVOY_NOTIFICATIONS` captures a barrier subject, restores the earlier render with one more roll, since the pod template loses the annotation.
End such a rollback with a rollout restart of the hub's pods; the instruction is no proof that a restart occurred.
A hub rolled back past this release and forward again before that roll reached every pod keeps a pod that never left this release's revision, which Kubernetes reuses with its hash when the StatefulSet goes forward, so `barrier-read` passes that pod though its deny rests on reloads alone.
That is accepted for the two barrier subjects only, also past the first hold, since a stored barrier message moves no floor; retirement and every other subject need a forced and observed restart, or a proof read from the live configuration.
Once a stack's `ENVOY_NOTIFICATIONS` captures a barrier subject, roll neither the hub's pin nor the auth service back below this release until that capture is removed: the deny is what keeps every identity but the held operator off the barriers.
And never roll the auth service back below this release while any hub's render carries a layout step's tag (`accountLayout`): an earlier auth service reads no tag and places every client in the one account `BROKER_NATS_ACCOUNT` names, `$G` by default, which has lost JetStream under a layout step.

### The release without the context records' store

This release declares the store `envoy_context_records` no longer.
No program of this release reads it, writes it or makes it.
A hub that has the store keeps it, since nothing in this release deletes a store.

The checks that compare a hub with the declared stores do not see it:

- `envoy-infra topology check` and `apply` read the stores of the topology table alone.
  The table never held this store, so `check` reports no difference for it, `apply` leaves it as it is, and `list` does not name it.

- The layout steps placed it in `JETSTREAM` at the first hold and in `STORE` at the containment cut.
  They place it nowhere now, and the render refuses no hub over it.
  On a hub with a layout step it stays in the account that holds it, and the operator's user gets no row for it.

The two flow-control denies of the store stay, and so do the four denies that every static user needs ([The hub's users](#the-hubs-users)).
From login level 4 on, a grant also denies the two subjects of the store's hold barrier, `$KV.envoy_context_records.hold.barrier` and `$KV.envoy_context_records.hold.barrier.*`, and these denies stay too.
The record of each login level holds the denies of that level, and the auth service answers at a level only while its grants keep each of them.

At the containment cut `CLIENTS` now answers flow control only for a stream whose consumers it may create ([The account layout](#the-account-layout)).
A hub at that step takes the change by a restart ([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)).

### The release without the control store

This release declares the store `ENVOY_CONTROL` no longer.
No program of this release reads it, writes it or makes it.
A hub that has the store keeps it, since nothing in this release deletes a store.

The checks that compare a hub with the declared stores do not see it:

- `envoy-infra topology check` and `apply` read the stores of the topology table alone.
  The table never held this store, so `check` reports no difference for it, `apply` leaves it as it is, and `list` does not name it.

- The layout steps placed it in `JETSTREAM` at the first hold and in `STORE` at the containment cut.
  They place it nowhere now.
  On a hub with a layout step it stays in the account that holds it, and the operator's user gets no row for it.

So in a hold, four logins of the operator lose their rows for the store:

- The user `service` on a hub with no layout step, and `operator-notifications` at the containment cut, can take no snapshot of it.

- `operator-notifications` at the first hold, and `operator-store` at the containment cut, cannot restore it.

Each of the four can still delete it, by `$JS.API.STREAM.DELETE.*`.
A login that the auth service admitted before keeps its rows until it connects again.

The grant of Dispatch loses its two reads of the store, `$JS.API.STREAM.INFO.ENVOY_CONTROL` and `$JS.API.STREAM.MSG.GET.ENVOY_CONTROL`:

- A clustered hub without accounts that has a `dispatchMachineId` user takes the change by a reload ([A reload, not a replacement](#a-reload-not-a-replacement)).
  No deny changes, so no pod restarts.

- A hub at the first hold that has such a user, and each hub at the containment cut, takes it by a restart ([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)).
  At the containment cut `CLIENTS` imports the two reads no longer.

- A `gcp:NatsHub` that has such a user replaces its VM once.

- A connection of Dispatch that the auth service admitted before keeps the two reads until it connects again.

The denies of `notifications.envoy.control.>` and of the two lanes below it stay, since the record of each login level holds the denies of that level.

### Moving the hub's nats-server

nats-server v2.15.4 answers "not found" for a block it cannot read, so a write that expects an
empty subject can be stored over a live one
([nats-io/nats-server#9072](https://github.com/nats-io/nats-server/issues/9072)). Each service on
the hub serves only while `bus.HubGate` passes the hub's build against `natsversion`'s hub rule
(`packages/envoy/README.md`, "The hub's nats-server build"), so the pull request that moves a hub's
`natsImage` to another nats-server carries or follows these, and its author and reviewer check
them against this section, as for any other pinned dependency. No workflow or deploy check
enforces the order; the services' own check does, and fails closed: a move in the wrong order
stops the services at their next reconnect, until releases that pass the image deploy, and loses
no write.

Whether a NATS release carries the fix is decided by the test that each service's go-live read
applies to NATS's published releases, the go-live read's test: "NATS says so of that release or
of an earlier published release of its line, where its notes name the closing or a backport pull
request, or its tag holds the closing pull request's merge commit". The fault cases' judge reads
no release notes and checks the records below only against each other, so each statement that
this test decides is checked by a reviewer.

- The order: each service's release whose rule passes the new image is deployed first, and the
  hub moves after, so no service is refused by its hub mid-move.
- The module move, for every pin move to another NATS release, a rollback included. Envoy's tests
  run the nats-server release that production runs, a listed patched build counting as its base
  release, so a cybermonklabs/legion pull request moves the module to that release first, back as
  well as forward.
  It edits the nats-server of `packages/envoy/go.mod`, `packages/daemon/go.mod` and `packages/envoy/infra/go.mod`, and the `go.mod` and `go.sum` files that `go work sync` changes; `testnats.HubImage`; and `testnats.Image`.
  `TestTheStampValueIsTheReplacedCommit` (`packages/envoy/internal/testnats`) refuses a `replace` in only some of the three files, or one at another commit than the stamp's.
  `TestTheHubImageAnnouncesTheReplacedRelease` (the same package) holds `testnats.HubImage` to the release and commit that `packages/envoy/go.mod` links, and `TestTheHubHoldsTheAdmittedUsersCappedExpiry` (`packages/envoy/internal/cipher/natscallout`) holds the server in the `ci_nats_hub` pull to them.
  `//bazel/images/nats-hub:nats_hub_image_test` holds the image that this repository builds to the release and commit that all three modules link.
  No test holds `testnats.Image` to the module's release, so the moving pull request's reviewer checks that one.
  The fault cases need no edit for the release: their backstop
  holds the first build's servers to the release the head's files link, the cut's `VERSION` under a
  `replace` and otherwise the release `go.mod` requires, so a raise that no file names fails there.
  It also ports the hooks to the release
  (`packages/envoy/internal/testnats/testdata/hooked/v<release>/`) and updates the fault cases'
  expected outcomes, dropping the earlier declarations on the run that links the release, while
  build (2)'s run (below) keeps them until its window ends.
  A move to a stock NATS release removes the nats-server `replace` from all three modules together, records the release tag's commit in `NATS_SERVER_RELEASE_COMMITS` in `bazel/go/nats_server_stamp.bzl`, and moves `NATS_SERVER_GIT_COMMIT` to that commit's first seven characters.
  Where `go.mod` names a NATS release with no `replace`, the moving pull request's reviewer also checks that release by the go-live read's test.
  The one exception to the module going first is an incident rollback to
  the hub's previous pin, whose release's fault cases already ran: it may go first, with the module
  pull request following, and the gap between the two is a residual risk. Where the rule holds a
  service on a list of patched builds that names only the patched build, a rollback to a stock
  release fails closed for that service, which refuses the hub until a release it passes runs
  again.
- The regression run: the module pull request's `ci` run of the `lastseqfault_*` and
  `lastseqfault_listener_*` targets (`packages/envoy/scripts/lastseqfault.bzl`), those of build
  (2), named `_without_fix_`, among them, which its change of nats-server reaches through the
  build graph. The reviewer reads their reports. Approve the pin pull request only after the
  module pull request merges with a clean regression run. Where the run's linked nats-server is
  at or above the rule's minimum, or, with no minimum set, at or above the first fixed release
  (`FirstFixed`) that the shipped-fix record of its own line names in
  `packages/envoy/internal/lastseqfault/asks`, the judge fails every harm, a declared one and a
  varying trial's included, since a fixed release has none to declare. A record of another line
  does not count. On harm there, the pin does not move: the release goes on the rule's refused list
  instead, and that refused version reaches each service's release from `main` before any later pin
  move, so a running check refuses it before the hub can run it. Below the minimum, or with none
  set and the release below its line's first fixed release or on a line with no shipped-fix record,
  the release still has the fault, so the regression judge does not apply and the person's answer
  governs: on "decline a patch" a pin move passes, and on "patch" only a move to a listed patched
  build passes.
- A move to a later cut of the same base release. The release line's pull request that moves the
  module's `replace` to the cut moves with it the stamp's value (`NATS_SERVER_GIT_COMMIT` in
  `bazel/go/nats_server_stamp.bzl`, the one value the repository's Go build stamps as the linked
  nats-server's `gitCommit`) and `testnats.HubImage` with its `ci_nats_hub` pull and loader tag
  (`bazel/images/images.MODULE.bazel`, `bazel/images/tags.bzl`).
  While the rule has a value, a hold or `General`, and no minimum is set,
  that pull request also lists the cut by its `version` and `git_commit`; only while the rule is
  unset may it go without a listing. Each pull request that makes the `replace` name a cut of the
  release line, or lists a build that no `replace` names, writes that cut's record,
  `packages/envoy/internal/testnats/testdata/hooked/cuts/<the cut's 7-character commit>`, with two
  statements, both of which the cut's reviewer checks: whether the cut carries the fix's member, a
  statement that matches the knives series' member list, and whether its base carries the fix, a
  statement that matches the go-live read's test for the cut's `VERSION`. The record does not state
  the base release, which is `VERSION` in nats-server's `server/const.go` at the cut's commit, in
  the linked module's copy. A cut is listed only once it carries the fix and is confirmed: its whole
  diff from the stock release reviewed, the fix's member under these conditions and each other
  member cited to its own review; the fix shown on the cut's build with no test hooks, under real
  file-system and compressed-store failures, on a lone server and a replicated stream; the guarded
  writers themselves run against the stock and the patched server; and the original record kept, not
  only an error or a timeout given to the second writer. The hub's pin moves to the cut only once
  the cut is listed and each service has released with that list.
- The record and the hold, in the pull request that first lists a cut carrying the fix: it writes
  or completes the answered ask's record in `asks` and the rule's hold, both naming each service
  whose declarations on build (2) the answered ask covers. A listed patched build checks no
  service by itself (`HubRule.SetFor`), so without the hold the listing holds no service on it.
  A listing can go without the record and the hold: it then only tells a reader which fixes a
  build carries (`HubRule.Carries`).
  The hold stays until `General` or the minimum is set, and no release drops it before then; a
  service whose rows land on `main` later declares its harm on build (2), and its declaring pull
  request adds that service to the record and to the hold.
- The sequence-0 mapping, merged before the pull request that makes the `replace` name a cut with
  the fix. A server with the fix refuses a write that expected sequence 0 over a block it cannot
  read with error 10071 naming sequence 0, which a real conflict never names.
  The mapping, in `packages/envoy/internal/bus`, answers that refusal as `ErrUnreadableSubject`, never as a conflict.
  `packages/envoy/cievidence/kvask` needs the same mapping, since its `Ask` reads a conflict as a read that is asked already.
  Without the mapping in `internal/bus`, the trials of row A2, a claim's handover record, fail on build (1).
- Build (2), from each pull request that makes `go.mod` name a release that carries the fix, a cut
  carrying the fix's member or a NATS release at or above the first fixed release that the
  shipped-fix record of that release's line names in its `FirstFixed`, until `General` or the
  minimum is set. In that window `ci` runs the fault cases on two hooked builds: the
  linked release, where no trial of Envoy's own code may show harm, and build (2), the build without
  the fix, where the declarations apply. Each such pull request makes its release's build (2): for a
  cut on a release without the fix, the cut with the fix's member reverted by the fix's own diff,
  kept beside the hooks as `v<base>/loadlastseq-fix.patch`, with its hooks; for a fixed NATS release
  or a cut on one, NATS's last release without the fix, or, where the line has none, its first
  fixed release with the fix's commits reverted. The pull request that first moves Envoy's
  nats-server, or its `replace`, to a release of a line that NATS says carries the fix, or to a cut
  on such a release's base, writes that line's shipped-fix record in `asks` where the line has none:
  `asks.AnswerMinimum`, `Build` (the release's `version` and `git_commit`), the line (its major and
  minor version) and `FirstFixed`, the first published release of the line that carries the fix,
  which the record's reviewer checks by the go-live read's test.
- The files a build (2) of a NATS release needs, in that same pull request: the module tree of the
  release it copies, which `go.mod` does not name (`bazel/tools/nats-server-modules/v<release>/`,
  its `go.mod` and `go.sum` listed in `_PROXY_SRCS["workspace"]` of `bazel/go/module_proxy.bzl`),
  since the build runs offline; and that release's hook set
  (`packages/envoy/internal/testnats/testdata/hooked/v<release>/`), with `revert.patch` and
  `revert.commits` where the build reverts the fix's commits.
- The member's diff for a new base, `v<base>/loadlastseq-fix.patch`, in each pull request that makes the `replace` name a cut on a base below its line's first fixed release or on a line with no shipped-fix record.
  The cut needs it even where its record says that it does not carry the member: build (1) reads the cut's source against the record with that diff, and is refused without it.
- Any edit to the rule: its minimum, its patched builds or its refused list. An edit that a
  running check must hold first reaches each service's release before the pin moves. A patched
  build leaves the list only by a reviewed pull request, because the build must not serve again,
  and the list keeps it until then, so a rollback to that build is not refused.
- The pinned list of fixed hub image digests that the deployment repository keeps beside each
  stack's `natsImage`, a missing list reading as one that lists none. It stays: the deploy reads
  it to know when every hub image digest is listed, and once every one is listed after a "patch"
  answer, a cybermonklabs/legion pull request sets the rule's `General`. The hub's upgrade pull
  request changes it, and that pull request's review checks the claim that the image carries the
  fix against the release notes or the patch, with a link. The first entry, the digest of the
  release line's first cut that carries the fix, goes in with the hub's upgrade pull request to
  that cut, if no earlier change wrote it.

A cybermonklabs/legion pull request sets the minimum, since the pin and the rule live in different
repositories. Where the rule is unset, with no hold, `General` or minimum, it follows the pull
request that moves every stack's hub to the NATS release that carries the fix, once every stack's
hub runs it, so the rule never refuses the hub's current image before it has a value. Where the
rule has a value, the minimum comes before the pin moves, by the order above. Where NATS ships the
fix before the pull request that adds the hub check (#11358) merges, the module move has no fault
cases to run, so its clean run is no regression run: the pin's review reads #11358's recorded
fault run at its pushed head, rebased on the module move, with the hooks ported, and #11358 adds
the minimum in a later push. Once the minimum is set, a hub upgrade to any later NATS release
passes with no release of the services, and a rollback below the minimum is refused unless it is
to a listed patched build.

## What a first Google Cloud deployment proves

The unit tests run the hub under Pulumi's mocks, check its cloud-config against the golden, and
run the secret fetcher, the listener's seed script, the joined script and the data disk's entry
under `/bin/sh` against fakes and stubs; the seed command's Secret Manager store runs against a
fake too. The live tests run the listener as the listener's user and a session with no credential
as the session user on real NATS servers. None of them runs
Google Cloud, COS or a tailnet, so the first deployment is where these hold or fail. Watch them on
its first `pulumi up`:

- `/dev/net/tun` is present at boot on COS 121 without `modprobe`, as it was on a scratch VM;
  `bootcmd`'s `modprobe tun` stays for a release where it is not. The Tailscale container starts
  with it.
- `docker exec tailscaled tailscale --socket=/tmp/tailscaled.sock status --json` answers on COS
  with Tailscale v1.104.1's image, and reports `"BackendState": "Running"` once the node has
  joined, so `tailnet-joined` empties the key file and writes its marker.
- The data disk is at `/dev/disk/by-id/google-data` when `bootcmd` runs, and a new persistent
  disk reads as zeros to its end, so the first boot formats it; `fsck.ext4` runs on COS as its
  documentation shows; and after `gcloud compute instance-groups managed recreate-instances` the
  new VM finds its filesystem (`blkid -p` exits 0), reads nothing and formats nothing, and keeps
  the stream and its tailnet node.
- How long the first boot's read of a real persistent disk takes, unmeasured: the initial delay
  assumes 100 MiB/s for `pd-balanced` and 200 MiB/s for `pd-ssd` (see
  [The first boot's read](#the-first-boots-read)). The first boot's serial output, or
  `journalctl -b` on the VM, shows when the read began and when `mkfs.ext4` ran.
- The line a disk left unmounted gets reaches the serial console and the journal, and the steps of
  [Repairing the data disk](#repairing-the-data-disk), none run against a real group:
  `--default-action-on-vm-failure=do-nothing` stops the group recreating the VM, and IAP's SSH
  reaches COS.
- Two statements this README takes from Google Cloud's documentation: a later `diskSizeGb` or
  `diskType` leaves the kept data disk at the size and type it was created with, and deleting the
  hub leaves that disk behind, detached (see [The hub's data disk](#the-hubs-data-disk)).
- The health check turns `HEALTHY` through COS's host firewall once `nats-firewall` has run, and
  `pulumi up`'s wait for `STABLE` ends within the provider's timeout despite autohealing's
  initial delay, 573 seconds for the default disk. Google Cloud accepts `maxSurgeFixed: 0` with
  `maxUnavailableFixed: 1` on a zonal group of one, and the template's `namePrefix`.
- Clients reach 4222 over the tailnet through `nats-firewall`'s rule with a real tailscaled. COS
  121 filters with nf_tables (`iptables -V` prints `iptables v1.8.13 (nf_tables)`) and drops INPUT
  by default, while Tailscale v1.104.1's image writes its own accept rule for `tailscale0` with
  iptables-legacy. On a scratch COS VM, with a veth named `tailscale0`, a connection to 4222 on
  that interface timed out until the rule was added and then opened, and one to 8222 there, with
  no rule, still timed out. tailscaled itself did not run on that VM.
- The key fetcher runs on COS's `/bin/sh`, curl, jq, base64 and mktemp, and the service account's
  grant reaches Secret Manager within the fetcher's six attempts at the first boot. When every
  attempt fails, containerboot, finding no key, exits at its 60-second boot timeout
  (`TS_BOOT_TIMEOUT`), and `tailscaled.service`'s restart runs the fetch again; that loop was
  measured on systemd 255, not on COS's own.
- containerboot applies `/etc/tailscale-serve/serve.json` once the node is up, so
  `tailscale serve status --json` on the VM's Tailscale container shows the forward of 9020, and
  `http://<h>.<tailnet>:9020/healthz` answers over the tailnet from a device the policy lets reach
  port 9020. That containerboot watches the file's directory was read in its source, not run.
- `envoy-listener.service`'s `ExecStartPre` failing, as it does until the seed's grant reaches
  Secret Manager, is restarted by `Restart=always` 10 seconds later. That was measured on systemd
  255, not on COS's own.
- `envoy-infra seed` against Secret Manager itself: that `versions/latest` names a newest version
  that is `DISABLED` or `DESTROYED`, that `GetSecretVersion` on `latest` answers `NOT_FOUND` for a
  secret with no version, that `ListSecretVersions` with no filter lists `DESTROYED` versions, and
  that `GetSecret` answers `expire_time` for a secret given a `ttl` or an `expireTime`. The store's
  lines under What `check` and `verify` print rest on
  these. Also that `AccessSecretVersion` on `versions/1` answers `NOT_FOUND` for a secret with no
  version and `FAILED_PRECONDITION` for a disabled or destroyed version 1, which `generate`'s check
  before the write rests on; that, after `generate`'s write, `AccessSecretVersion` on a `latest`
  that names no version yet answers `NOT_FOUND`; and how often the listing and `latest` show the
  write within `generate`'s pauses, 7.75 seconds in all. Google documents both as eventually
  consistent, and such operations as converging typically within minutes, but may take a few
  hours. A write they do not show in time ends as an error after writing, though `generate` read
  version 1 back by number; `generate` run again then refuses the secret, which holds version 1,
  and `check` and `verify` confirm the write once `latest` names it.

## A NATS hub, in YAML

The whole `Pulumi.yaml` of a project with one hub in the project `example-project`, reading the
tailnet auth key from a secret config value. `example-hub`, `example-project`, the
`example.invalid` images and each `<...>` are placeholders for your own values. Its users are
`example-host-a`, the host whose listener the module's YAML example
runs; `example-operator`, a client with permissions of its own, which publishes every subject but
those its eight denies name: the stream barriers, where one deny covers those of role mail, and both flow-control forms of `envoy_context_records`, each of which
the hub refuses every static user unless it denies them explicitly, and the three role-lease keys,
which `envoy-infra barrier-read --role-lease-keys` holds every static user to; and `example-dispatch`, the user
`envoy-dispatch` shares with its listener. It runs a listener of its own, whose seed is in the secret `example-hub-listener-seed`, and admits a client presenting no
credential as `example-sessions`. The users' public keys are the placeholders `core`'s tests use,
and the listener's and the session user's are placeholders too: put in the ones
`envoy-infra seed generate` printed for your users and your listener, and one whose seed you
discarded for the session user.
Its `pluginDownloadURL` is the address the release built into the plugin from the repository it
ran in, `https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}` today.

```yaml
name: envoy-nats
runtime: yaml
packages:
  envoy-infra:
    source: envoy-infra
    version: <version>
    pluginDownloadURL: https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}
config:
  tailnetAuthKey:
    type: string
    secret: true
resources:
  gcp-example-project:
    type: pulumi:providers:gcp
    properties:
      project: example-project
    options:
      version: 10.1.0
  example-hub:
    type: envoy-infra:gcp:NatsHub
    properties:
      hostname: example-hub
      tailnetDnsName: example-tailnet.ts.net
      zone: us-central1-a
      tags:
        - tag:example-host
      tailnetAuthKey: ${tailnetAuthKey}
      natsImage: example.invalid/nats@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
      tailscaleImage: example.invalid/tailscale@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210
      protectedConsumers:
        projects: [INFRA]
        listenerMachineIds: [example-hub, envoy-hub, example-dispatch, example-listener-a]
      users:
        - name: example-host-a
          nkey: UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO
          machineId: example-host-a
        - name: example-operator
          nkey: UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG
          permissions:
            publish:
              allow: [">"]
              deny:
                - "notifications.envoy.hold.barrier"
                - "notifications.envoy.mailbox.hold.barrier"
                - "notifications.envoy.mailbox.role.*.hold.barrier"
                - "$JS.FC.KV_envoy_context_records.>"
                - "$JS.FC._.*.KV_envoy_context_records.>"
                - "$KV.envoy_role_leases.dropped.rebuilt.>"
                - "$KV.envoy_role_leases.hold.barrier"
                - "$KV.envoy_role_leases.accounts.moved"
            subscribe:
              allow: [">"]
              deny: ["$SYS.>"]
        - name: example-dispatch
          nkey: UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD
          dispatchMachineId: example-dispatch
        - name: example-listener-a
          nkey: UCKA5BQ7T62SA4THAXWQYT3TKRWD6SGKDXMPYZR2D7EQBYBTWA4RPYVW
          listenerMachineId: example-listener-a
      listener:
        image: example.invalid/envoy@sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff
        seedSecret: example-hub-listener-seed
        nkey: UBZEZDPQNFYMZ4J4XOLTB2IN5PBPZ6FZEGY55R623A4GPBPZLTQFKDYV
      sessionUser:
        name: example-sessions
        nkey: UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA
    options:
      providers:
        - ${gcp-example-project}
outputs:
  natsUrl: ${example-hub.natsUrl}
  instanceGroup: ${example-hub.instanceGroup}
```

The gcp provider is pinned at 10.1.0, the pulumi-gcp release the hub is built against. In the
project's directory, with your Pulumi backend selected:

```sh
pulumi stack init <stack>
pulumi config set --secret tailnetAuthKey <tailnet auth key>
pulumi preview
```

The preview plans `+ 13 to create`: the stack, the gcp provider `gcp-example-project`, the hub
`example-hub`, and the hub's ten children as
[What `gcp:NatsHub` deploys](#what-gcpnatshub-deploys) lists them, the network and the listener's
seed grant among them. The secret `example-hub-listener-seed` must exist in `example-project`
before `pulumi up`, and hold the listener's seed before the VM starts its listener. Its
outputs are `natsUrl: "nats://example-hub:4222"` and `instanceGroup`, `example-hub-` and a random
suffix. The template's `user-data` is `gcp/testdata/cloud-config.golden` byte for byte. `pulumi up`
then applies it. The listener of the module's first example reaches this hub with `natsUrls` set
to `nats://example-hub:4222` and the seed of `example-host-a`.

## The clustered hub, `gcp:ClusteredNatsHub`

`envoy-infra:gcp:ClusteredNatsHub` serves this hub's users from three nats-server pods of a GKE
cluster, one per zone, rather than from one VM. [Its section of the module's
README](../README.md#gcpclusterednatshub) lists what it deploys, its inputs and refusals, its
sizing and what the consumer prepares, with an example. This section is what differs from
`gcp:NatsHub` in running it.

### The same users

Both hubs render their users through one function, `authorization` in `gcp/natshub.go`, and
`core`'s `Render` under the same header. Without `staticPublishDeny`, `loginLevel`, `loginJudge` or a WebSocket listener,
the same `users`, seeded listener and `sessionUser` give the same authorization byte for byte
(`TestClusteredNatsHubRendersTheVMHubsAuthorization`).
A clustered listener given `natsAudience`, which `gcp:NatsHub` has no input for, renders no user:
`auth.conf` holds no `listener "<machine id>"` user and `auth_users` no key of it, while its
durable stays reserved ([The auth service](#the-auth-service)). Everything
[The hub's users](#the-hubs-users) says holds for the clustered hub, with one difference: the
seeded listener's user is named after its `machineId` (`listener.machineId` or `tailnet.listener.machineId`,
wherever the listener is declared), which defaults to `tailnet.serviceName` with `tailnet` and is
required without it, where the VM names it after its `hostname`. A deployment that moves from a
`gcp:NatsHub` whose `hostname` is `envoy-hub` keeps the machine id `envoy-hub`, by naming its
Tailscale Service `envoy-hub` or by setting `machineId`: the listener's user is then the one the
VM rendered, with `ListenerPermissions(envoy-hub)`, and its durable is the VM listener's
`listener-envoy-hub`, so a durable restored with the streams is the one the new listener binds.
The hub runs one listener, in a pod of its own, as that machine id.

A move that restores the VM hub's streams into the clustered hub (`nats stream restore`) restores
each key-value bucket from its snapshot, a bucket created again, so every writer of the buckets
must have ended first: a write the old hub acknowledged after the snapshot is in no restored bucket
(the module README's [`envoy-infra buckets`](../README.md#envoy-infra-buckets)).
Before you stop any writer, hold a credential the destination clustered hub accepts for each stream
you restore:

- for the copied buckets, a user granted `buckets.Grant`. That grant holds each copied bucket's
  restore subjects, `$JS.API.STREAM.RESTORE.KV_<bucket>` and `$JS.SNAPSHOT.RESTORE.KV_<bucket>.*`,
  and no other stream's.
- for `ENVOY_NOTIFICATIONS`, and for each other stream you restore, a user granted that stream's
  restore and upload subjects, `$JS.API.STREAM.RESTORE.<stream>` and
  `$JS.SNAPSHOT.RESTORE.<stream>.*`, and the inbox its restore's replies take.

Hold also a complete inventory of every place a writer of either hub runs. Do not start without
all of them. `create --break-glass` cannot replace `check` or a restore credential. In this order:

1. Stop every listener and envoy-dispatch that reaches either hub, the clustered hub's own listener
   included (scale it to 0), and confirm on each host that it has ended.
2. Run `envoy-infra buckets check` against the destination clustered hub as the buckets user, with
   the complete inventory. It must pass. On a GKE Autopilot cluster it never passes: for each
   `--kube-context`, `check` reads every node's runtime list
   (`kubectl get --raw /api/v1/nodes/<node>/proxy/runningpods/`), which Autopilot refuses
   (`nodes/proxy`), and a node whose list does not answer blocks. This build does not include the
   writer hold, `envoy-infra hold`, needed to make this move safe there.
3. Restore each copied bucket's stream as the buckets user, with
   `--inbox-prefix=_INBOX_envoy_buckets`.
4. Restore `ENVOY_NOTIFICATIONS`, and each other stream you move, under the credential granted that
   stream's restore subjects.
5. While every writer is still at zero, run `envoy-infra buckets create` against the same hub as
   the buckets user: it creates any copied bucket the restore did not bring, and leaves the
   others. A restored bucket at other copies than the run asks for, or with another configuration
   than its own, stops the run with exit 1, a `differs:` line naming each difference, and nothing
   is created, the missing buckets included: run it again with a `--bucket` for each bucket the
   restore did not bring, which leaves the restored ones as they are.
6. If the restore brought `envoy_roles`, run `envoy-listener raise-holder-epochs` against the same
   hub while every listener is still at zero
   ([Raise the role claims' epochs](buckets.md#raise-the-role-claims-epochs-after-a-restore)).
7. Start them.

Nothing holds the state `check` found through the restores: a writer that starts between steps 2
and 7 gets past it, the "unheld restore" the command warns of on every `check` run, until
the coming server-side hold lands, which leaves no writer but the operator a connection.

The rendered `auth.conf` is a key of the chart's ConfigMap `<n>-config`, beside `nats.conf`, which
includes it, or stands in a ConfigMap of its own on a hub with a layout step
([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)). Like the VM's
metadata, the ConfigMap holds it in the clear, public keys only.

### A reload, not a replacement

A hub with a layout step (`accountLayout`) takes each change of its file by a restart
([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)). This section is
about a clustered hub without one.

A users change replaces the VM of a `gcp:NatsHub` (see [Updating a hub](#updating-a-hub)). On the
clustered hub it rewrites `auth.conf` in place, since the hub's own provider updates ConfigMaps
rather than replacing them, and the chart's config reloader beside each server, which watches
`nats.conf` and `auth.conf`, signals nats-server to reload once the kubelet has updated the mounted
file. No server restarts: on three local nats-server 2.15.1 processes with the real reloader
0.24.0, a client kept its connection id with zero reconnects while a user was added (it could then
connect) and removed (it was then refused), and every server's PID stayed the same. That client
was a static user. nats-server 2.15.4 decides each static user's connection again against the
reloaded users: it closes one whose entry is gone or now names another account, and holds every
other to its entry's new grant (`server/reload.go:3058-3068`, `:3118-3145`, `:3181-3224`).

A callout connection keeps the grant the auth service gave it across a reload.
nats-server 2.15.4 skips its authorization check on a reload and closes it only when its account is gone from the new configuration (`server/reload.go:3124-3145`, `:3192-3199`), or when the reload changes a callout input, one that decides which clients go to the callout (`calloutInputsChanged`, `server/reload.go:2702-2704`, `:3228-3266`; closed at `:3058-3068`, `:3118-3121`).
On a server with an `auth_callout` and no trusted operator, the callout inputs are:

- the server tags;
- the top-level authorization settings: the `user`, `password`, `token` and `proxy_required` of the authorization block itself, `no_auth_user`, the client TLS block's `verify_and_map`, and the `--tlsverify` flag;
- the number of `user` entries and the number of `nkey` entries;
- a `user` entry's name, password, account, connection deadline, `proxy_required` or `allowed_connection_types`;
- an `nkey` entry's key, account, `proxy_required` or `allowed_connection_types`.

A change of a user's permissions, or of the users' order, is none of them.
A change of the `auth_callout` block itself is no reload: nats-server refuses it, and only a roll applies it (the third exception, below).
A callout connection that a reload closes reconnects through the callout, which decides it again.
So a change of the grant the auth service answers reaches no callout connection that is already open, and no reload, even one every server took, shows the grant a callout connection holds.
Static users, the auth service's own among them, keep their connections while their entries stay.
The chart's own checksum annotation, which would restart the pods on any change to the ConfigMap, is off.

`staticPublishDeny` adds publish-only subject denies to every resolved static user, including the
seeded listener and the anonymous session user, and in the held render to each held grant too. It
leaves subscriptions and the grants to clients admitted by the auth callout unchanged.

The session user is the exception. nats-server 2.15.4 refuses a whole reload that sets or changes
`no_auth_user`, logging `config reload not supported for NoAuthUser`, and keeps the users it had
(`server/reload.go:2639-2650`), so a new session user takes effect only when a server restarts. The hub therefore writes the
session user's public key into the hub pods' annotation `envoy-infra.sjawhar.dev/no-auth-user`
(absent without a session user): adding, removing or changing the session user changes the pod
template, and the StatefulSet replaces its pods one at a time, each server restarting on its own
claim while the other two serve. Without `authCallout`, any other users change leaves the pod
template as it was, unless it adds or drops a deny (the deny digest, below); while `authCallout`
is set, a users change that adds, removes or rekeys a user rolls the pods too (the callout, below),
and only a change of an allow, or of the name of a user with no deny, which is only a comment
beside its key, leaves the template as it was. A users change made in the same update as
a session-user change applies, with it, as each pod restarts. The roll must start from the new
`auth.conf`: a pod restarted on the old file keeps the old session user, and the reload that later
brings the new file is refused. The same holds for the store's roll below, from the new
`nats.conf`, and for the callout's, from the new `auth.conf`. So the StatefulSet's annotation
`config.kubernetes.io/depends-on: /namespaces/<namespace>/ConfigMap/<n>-config` makes pulumi-kubernetes
apply the StatefulSet only after the ConfigMap, with or without a session user, and a ConfigMap
update that fails stops the update before any pod rolls.

The file store's limit is the second exception. nats-server 2.15.4 refuses a reload that lowers
`max_file_store`, logging `config reload not supported for decreasing jetstream max memory and
store` (`server/reload.go:2517-2557`), and a reload is all or nothing against the options the server runs with: once `nats.conf`
holds a lower limit, every later reload is refused too, a users change in `auth.conf` among them,
until the server restarts. The local cluster test shows it: with a lower `max_file_store` written
beside a new user, the reload was refused and the user was refused too, and the restarted server
admitted it. The hub therefore also writes the limit into the hub pods' annotation
`envoy-infra.sjawhar.dev/max-file-store`, so any change of `maxFileStoreGb`, given or derived from
`streamMaxBytes` and `diskSizeGb`, rolls the pods onto the new `nats.conf`; a raise, which
nats-server could reload, rolls them as well. Each pod the roll restarts starts on the new
`nats.conf`, by the same depends-on order as the session user's roll: a pod restarted on the old
file would keep the old limit, and the reload that later lowers it would be refused, with every
reload after it. A disk growth whose limit follows `diskSizeGb` therefore rolls the pods too,
unless `maxFileStoreGb` holds the limit the hub runs with.
To grow the disks, expand the three volume claims first, then bring the StatefulSet to the new size without replacing it, and raise `maxFileStoreGb` last: a changed `diskSizeGb` alone makes Pulumi plan to replace the protected StatefulSet and fail.

The callout is the third exception. nats-server 2.15.4 refuses a whole reload that adds, removes or
changes `auth_callout`, logging `config reload not supported for AuthCallout` (`server/reload.go:2680-2689`)
(`gcp/clusteredhub_callout_live_test.go` measures it, with a grant change on the same server as the
control that reloads), and `auth_users` lists every user's key, so adding or removing a user changes
it too, as does a clustered listener's move between a seed and `natsAudience`, which adds or removes
its key. The ping lines that follow the authorization block beside a callout (the README's
NATS authorization) come and go only with that block, so the one
reload of them the server would take is an edit of their value (`server/reload.go:2419-2422`).
`pingIntervalOption.Apply` only logs (`server/reload.go:1171-1173`), and `setPingTimer` reads the
interval when it re-arms (`client.go:6280-6300`), so each connection would take such an edit at
its timer's next re-arm, within one interval of 20 s. The hub writes the SHA-256 of `auth.conf`'s
callout lines, `core.Authorization.CalloutLines()` (the `auth_callout` block, the ping lines,
the server tags, `privateProjects`' and the layout step's, and the login level's line, excluding the
reloadable `timeout: 2`),
into the hub pods' annotation `envoy-infra.sjawhar.dev/auth-callout` (absent without
`authCallout`), which rolls the pods, by the same depends-on order as the session user's roll, on
a change of any of them: a pod restarted on the old `auth.conf` would keep the old callout, and
the reload that later brings the new one would be refused. nats-server also reloads `server_tags`
(`server/reload.go:381-391`, `:2343-2344`), so a change of the tags alone reaches a pod by its
reloader before the roll restarts it, and that reload closes every callout connection of that
pod, which reconnects through the callout (above). The roll
is there so that every server takes a change of these lines at one known moment, its pod's restart,
after the ConfigMap is applied; a reload comes when the kubelet updates the mounted file, which
nothing orders. The ping lines are in the digest so that every server applies an edit of them at
that moment, with every connection's timer started fresh. The routes' own ping in
`nats.conf`'s `cluster` block
([below](#two-ports-guarded-by-the-networkpolicy-alone)) appears and goes with the callout, so it
always arrives with a roll.

The explicit `authorization.timeout: 2` line reloads without rolling a clustered hub's pods.
The server keeps its established connections and its ten-second write deadline.
The VM hub embeds this text in its user data, so changing it replaces the instance template as any user-data change does.

The deny digest is the fourth exception. The hub writes into the hub pods' annotation
`envoy-infra.sjawhar.dev/deny-render` the SHA-256 of what `auth.conf` denies
(`core.DenyRenderDigestOf`): each static user's name and nonempty deny set alone, in the order
`core.ConfUsers` reads the users. nats-server would reload each of these, but a reload
proves neither that every server took a new deny, since a refused reload leaves a server on the old
file while the ConfigMap holds the new one, nor that a callout connection took a new grant, since
it keeps the grant it was given (above). So a render that adds or drops a deny of any user, or
renames a user that has one, rolls the pods, by the same depends-on order, and each pod restarts on
that render, its callout clients reconnecting through the auth service; a change of
`staticPublishDeny` is such a render. The digest holds no
account, no step and no held marker: the step rides the callout annotation (above) and the held
marker its own (below), so a step's render, which moves the users into accounts, or the held marker
alone leaves it unchanged. `envoy-infra barrier-read` holds every pod to the template
of the StatefulSet's update revision, and that template to this digest of the `auth.conf` that the
StatefulSet mounts (`envoy-infra barrier-read` and `step-read`).

The held render is the fifth exception. The hub writes the annotation
`envoy-infra.sjawhar.dev/held-render` only on a render whose `auth.conf` holds the held render's
marker line ([The held render](#the-held-render)), so applying the held render and applying the
release render after it each roll the pods, by the same depends-on order, also where the held
grants change no deny: a reload proves neither that every server took the held grants nor that it
gave them back.

`syncAlways` is the sixth exception.
nats-server 2.15.4 refuses a whole reload that adds or removes `sync_interval: always`, logging `config reload not supported for SyncAlways` (`server/reload.go:2680-2689`).
The hub therefore writes the annotation `envoy-infra.sjawhar.dev/sync-interval: always` on its pods only while the input is true, so turning it on or off rolls the pods, by the same depends-on order as the session user's roll ([Synced writes](#synced-writes)).

A change of a user's allow alone, or of the name of a user with no deny, leaves the lines, the
digest and the pods as they were, and the reloader applies it. A
`gcp:NatsHub` needs none of this: its configuration is the instance template's `user-data`
(`gcp/natshub.go:807`), and the group replaces its VM on a new template (`PROACTIVE`, `REPLACE`,
`RECREATE`: `gcp/natshub.go:834-840`), so any configuration change restarts its server already.

### Synced writes

`syncAlways: true` sets JetStream's `sync_interval: always` on every server of the hub.
Unset or `false`, the hub renders no `sync_interval`, and nats-server syncs its files to disk every 2 minutes.

- Without it, an acknowledged write survives the crash of a server's process.
  A server whose machine fails can lose what it wrote since its last sync.
- With it, a server syncs each write of a replicated store's Raft log to disk: the leader before it sends the write, a follower before it answers.
  So an acknowledged write to a store of three copies is on disk on two of the three servers, and survives the failure of one server's machine.
- It makes every write slower.
- **On a hub with more than one server, turn it on only with our builds of 2.15.4 that report `ef3146f`, `4eafb22` or `c9a39b0`, or with a later build made from one of them.**
  Neither NATS's own 2.15.4 nor a release of `sjawhar/nats-server` up to `release-v2.15-2026-12-30.1` (commit `79eeb311ff14`) may have it on.
  With this setting, such a server cuts each replicated stream back at its next start after a kill, and that can leave a wrong entry in the stream's index: a new message then reads as deleted or as not there.
  All these builds report version `2.15.4`.
  `git_commit` in the server's `/varz` tells them apart, and so does `Git:` in its log at the start.

A change of the input restarts the hub's pods one at a time ([A reload, not a replacement](#a-reload-not-a-replacement)).

### A start that reads the whole store

A server keeps an index of each stream in the file `index.db`.
With it, a server opens even a large stream in less than a second.
It can't use the file after a kill if the stream has newer messages than the file, or if another build wrote the file in a form that this build doesn't know.
It then reads the whole stream from disk first and writes a new index, without any help.
Don't delete or move an `index.db`: that only causes such a start.

Measured with one stream of 40 million messages, 132 GB on each of three servers.
Each server had its own disk and `sync_interval: always`, and all three started at once.
Two runs with disks of the same kind took very different times:

| Start | First run | Second run |
|---|---|---|
| With a usable index | Up to 0.4 seconds | Not read off |
| Without one, after a normal stop | 10 minutes 19 seconds | 19 minutes 41 seconds |
| After all three servers were killed: the first read | 10 minutes 21 seconds | 19 minutes 23 seconds |
| After all three servers were killed: until the stream answered | 19 minutes 44 seconds | 36 minutes 27 seconds |

The time grows with the number of messages.
By these numbers, the first read takes about 15 to 30 seconds for each million messages.

- **The log names the first read.**
  It begins with `Starting restore for stream '<account> > <stream>'`.
  After a kill, `Stream state outdated, last block has additional entries, will rebuild` follows.
  It ends with `Restored <n> messages for stream`, and then comes `Server is ready`.
- **After a kill, a second read can follow, and the log says nothing about it.**
  A server that has to cut the end of its stream reads all of it again.
  Meanwhile the stream gives no answer, not even to `nats stream info`.
  Then the stream gets a leader.
  Just before that, the log has `WriteFullState took <time>` if the new index took more than a minute to write.
- **Wait for it.**
  A restart in the middle begins the read again.
  Kubernetes gives a server of this hub 90 minutes for its start (`NATSStoreStartup` in `core/nats_startup.go`).

### A change of the server's build

**Change one server at a time, and stop the next only when the one before is whole again.**
This holds on the way to a later build, and above all on the way back to an earlier one.
Never do it with all three stopped.
If all three are down, start them with the build that they ran last.

A server is whole again when all of these are true:

- `/healthz` on port 8222, without a parameter, gives 200 and `"status":"ok"`.
- `git_commit` in `/varz` is that of the new build.
  Builds of one release all report the same version.
- `nats stream info <stream> --json` names a `leader` under `cluster` for each replicated stream, and each of its `replicas` has `"current": true`.

**Why not all at once:** a build that doesn't know the form of an `index.db` deletes it, and that can be an earlier or a later build.
The newest sequence of a stream can stand in that file alone, when its newest messages are deleted.
One server at a time gets it back from the other two.
If all three lose it, the stream can stay without a leader, or give a sequence twice.

**Never take a stream with one copy back to a build that doesn't know its `index.db`.**
It has no other copy to get its newest sequence from.
In 2,296 of 3,000 histories its state was wrong at once, although the server had been stopped cleanly.
Mostly the newest sequence was too low, and some replaced messages were back.
So look for such streams before you go back: `nats stream info <stream> --json` has `"num_replicas": 1` under `config`.

Tested with random histories of writes, deletes and stops, on three servers that went back to a build that doesn't know the newer form:

| The way back | Streams without a leader |
|---|---|
| One server at a time, each healthy before the next one stopped | None in four series of 60, 40, 59 and 200 histories |
| All three killed, then started with the earlier build | 39 of 80 in each of two series, 25 of 25 in a third |
| All three killed, then started with the build that they ran last | None of 80 |

On the way back one at a time, a server could start with a last sequence that was too low.
It had the right one from the others within 10 seconds, and `/healthz` didn't say `ok` before that.

#### From NATS's own 2.15.4 to a build with synced writes

**On a hub with a layout step (`accountLayout`), one change is enough:** the new `natsImage` and `syncAlways: true` together.
Each server gets both by its own restart, since `nats.conf` is part of its pod ([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)).
A server that the roll hasn't reached yet keeps its build and its file, also after a crash.
The way back is one change too.

**On a hub without a layout step, make two changes, and never one:**

1. Change `natsImage` alone, and leave `syncAlways` unset.
   Wait until all three servers run the new build and are whole.
2. Then set `syncAlways: true`.
   That restarts the servers one at a time once more.

There, `nats.conf` lies in one ConfigMap for all three servers, and the deploy writes it before it restarts the first one.
With both changes in one, a server that still runs NATS's own build and crashes before its turn would start with `sync_interval: always`.
That build may not have it on ([Synced writes](#synced-writes)).
The way back has the other order: first `syncAlways`, then the build.

Look at these besides the list above:

- **The start is short.**
  A later build reads the `index.db` of NATS's own 2.15.4, so after a normal stop a server doesn't read its whole store.
  If `Stream state outdated` is in its log, it does, and that takes its time ([A start that reads the whole store](#a-start-that-reads-the-whole-store)).
- **The setting is on.**
  After its restart with `syncAlways`, `jetstream.config` in `/varz` has `"sync_always": true` on each server.
- **Writes get slower with `syncAlways`.**
  Compare the time of a write, and the use of the disks, with those before it.
- **A quiet subject is slow once more.**
  With a build that keeps each subject's newest sequence in its index, the first write with `Nats-Expected-Last-Subject-Sequence` still reads from disk if its subject had no write since the change.

### The account layout

`accountLayout` names the layout step the hub's `auth.conf` declares.
A hub has a step from its first start or never: no deploy gives a running hub its first step or takes the last one away ([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)).
Unset, the hub renders one account's users with no step tag, and the auth service places every client in the account `BROKER_NATS_ACCOUNT` names; three users alone sit apart, in `$SYS`: the hold census's, only while the writer hold is held, `connection-cut`, only while it is not, and `role-move-census`, which lists the connections for a move of roles.
`first-hold` and `containment` each render that step's accounts block, in place of the users' block, from the step's declaration in `packages/envoy/natslayout`: each account under a comment saying why it stands apart, with its JetStream, its exports and its imports, the hub's static users in the callout's account `CLIENTS`, the `auth_callout` block naming `account: "CLIENTS"`, and after the ping lines the server tag `envoy-layout-<step>`, in one `server_tags` line beside `envoy-private-projects` with `privateProjects`.
nats-server copies the tag into each authorization request, and the auth service places each client where that server's step places it, so while a hub rolls from one step to the next, each server's connections follow its own step (the broker's settings, "The Envoy hub's NATS auth service").
A session on the mail path `native` is refused at each step but `native`, since those steps place sessions in `CLIENTS` ([A session's mail path](#a-sessions-mail-path)).
A step needs `authCallout`, since it places every client the callout admits.
A step refuses the hub's own session listener, given by `listener` or `tailnet` ([The comparison in a deploy](#the-comparison-in-a-deploy)).
A step refuses a `clickHouse` user, naming `accountLayout`, the step and the user's index (`users[<i>]`), never its name: the step would write it into `CLIENTS`, where its subscription of every reply inbox would receive every other client's replies, so at a step the event store's reader connects through the auth service, which places it.
A step also refuses, naming the user, a static user whose publish rules admit catch-up's session subjects, `envoy.catchup.v1.*.session.>`, which only a session's own native user, outside `CLIENTS`, may publish on.
It refuses in the same way a static user whose publish rules admit one of the operator's three calls to the read service, `envoy.catchup.v1.report.operator`, `envoy.catchup.v1.give_again.operator` and `envoy.catchup.v1.set_place.operator`, which only the operator's login may publish on, or a subject under `envoy.catchup.v1.move_end.>`, which only the move tool's may.
So on a hub with a step, a `permissions` user that publishes `>` needs a deny of these subjects beside the denies every hub requires, and `envoy.catchup.v1.>` denies them all; a hub with no step asks for no such deny.
A hub that has a step already needs these denies before it takes a release that asks for them.
A step also refuses a static user whose publish rules, less their denies, admit a call that changes what fan-out keeps or takes a message from it.
What fan-out keeps is its two stores, `envoy_fanout` and `envoy_fanout_liveness`, and its 24 readers: `fanout-rows-<slice>` on `KV_envoy_fanout`, and `fanout-log-<slice>` and `fanout-oldlog-<slice>` on `ENVOY_NOTIFICATIONS`, with the slices 0 to 7.
The calls are the write of a key, each `$JS.API.STREAM` call that changes a store, each `$JS.API.CONSUMER` call that changes a reader, the pull of a reader, and an acknowledgement for it (`natsgrant.FanoutCalls`).
The create of a consumer that names only the stream is one of them, since its body can name a reader.
A call that only reads, or that moves a leader, is none of them.
The refusal names the user, the stores and readers, and the calls.
Deny those calls in the user's own publish rules, or for every static user in `staticPublishDeny`.
`$JS.API.CONSUMER.>` and `$JS.ACK.>` deny every call on a reader, for a user that reads through no consumer.
A user of a set that the component builds carries the denies of the readers where the hub sets `protectedConsumers`.
A hub with no step asks for no such deny.
`native` is a third step, for servers that start with it ([The layout of new servers](#the-layout-of-new-servers)); what the rest of this section says of a step is about the other two.

Every store sits in `JETSTREAM` at the first hold, and the containment cut moves each into its store account; `envoy_merge_state` and `envoy_private_projects` move into `CISTATE` beside `envoy_ci_state`, and `envoy_consumer_repairs`, the claims of a session consumer's repair, into `STORE` beside `envoy_session_consumers`, where `CLIENTS` imports its key writes and calls but no create of its stream.
From `CISTATE`, `CLIENTS` imports the private-projects bucket's key writes, which Dispatch makes, the `STREAM.INFO` and `STREAM.MSG.GET` calls of each listing of it, and the create and delete of the consumer that a listing makes where the stream's leader cannot read a key.
For installations with the legacy hub intake login, `INTAKE` has no JetStream.
The two stores declared by `internal/intake/stores`, `ENVOY_INTAKE_DELIVERIES`
and `OBJ_envoy_intake_bodies`, sit in `JETSTREAM` at the first hold and in
`STORE` at the containment cut. The owning account exports the GitHub and Slack
delivery publishes and body chunks and metadata to `INTAKE` alone at both
steps. `INTAKE` imports these subjects and the store-specific JetStream calls
under their original names.

When cloud webhook intake is enabled, webhook listeners in `CLIENTS` use
`envoy_webhook_handled` for delivery claims and handled IDs. The bucket sits in
`JETSTREAM` at the first hold and in `STORE` at the containment cut. Use
`--webhook-intake` to include it in `topology list`, `check` and `apply`. Follow
the [cloud intake provisioning steps](../../deploy/README.md#cloud-webhook-intake)
from the account that owns the bucket.

`CATCHUP_STORE`, the read service's storage account, has no JetStream.
A supplied `CatchupStorageCalls` row creates a same-name service import from the target store's account.
Its own store, `KV_envoy_session_records`, sits in `JETSTREAM` at the first hold and in `STORE` at the containment cut, with no storage route into `CLIENTS`.
Of the records of moves it has only the reads.
Production supplies one row for each call that the grant of `catchup-store` publishes, so at either step `CATCHUP_STORE` imports each of those calls and `$JS.API.INFO`.
`SERVING`, which holds `catchup-answer`, exports none of the addresses at which that login answers the sessions, the operator and the move tool, so the answering login needs a hub with one account or with the layout `native`.
At either step the account that holds `ENVOY_MAILBOXES` exports the live names of the stored copies, `envoy.live.session.>`, to `CLIENTS` alone.
`CatchupStreamSubjects` supplies capture-validation facts, not stream provisioning; the notification stream captures `notifications.envoy.list.*`, `notifications.envoy.deadletter.*.*` and `notifications.envoy.notice.>` only once the topology Job has added them (`ENVOY_TOPOLOGY_ADD_LANES`).

`ROLE`, the account of the role service's storage identity and of the tool that moves role groups, has no JetStream: each entry of `natsgrant.RoleStorage` and `natsgrant.RoleMove` that a store answers is a same-name service import from the account that holds the store, and the watch on the leases delivers through the one inbox prefix that the leases' account exports to it.
Of the two, `role-move` alone may write the cutoffs of a move in the notification stream (`notifications.envoy.kept.cutoff.>`).
An answer of the server that `role-storage` aims at such a subject returns through a service import, and the server does not store such an answer; `TestEachImportCarriesOnlyItsDeclaredOperation` holds that at both steps with another subject of the same stream.
`role-move` could do the same with the two purges that `ROLE` imports for `role-storage`: it names one as the address of an answer of the server, and that purge empties `KV_envoy_role_leases` or `KV_envoy_role_succession`.
The shared account is accepted for both.
`role-storage` belongs to the role service, and `role-move` to the tool with which an operator moves role groups; no agent can read either key, and each of the two can purge the role mail already.
Nothing crosses from `ROLE` to the live subject of a session: the role service's other login, `role-service` in `CLIENTS`, tells a session that mail waits.
Its stores `ENVOY_ROLE_MAILBOXES_0` to `ENVOY_ROLE_MAILBOXES_3` move into `MAILBOXES` at the containment cut, and `KV_envoy_role_groups`, `KV_envoy_role_groups_copy` and `KV_envoy_role_outcomes` into `STORE`.
At that cut `CLIENTS` imports of the role service's stores only the requests that a listener's entry allows (`natsgrant.RoleListenerReads`): the info and the stored-message get of `KV_envoy_role_groups` and `KV_envoy_role_groups_copy`, and the info of `KV_envoy_role_leases`, `KV_envoy_role_succession`, `KV_envoy_role_outcomes` and each of `ENVOY_ROLE_MAILBOXES_0` to `ENVOY_ROLE_MAILBOXES_3`.
On a hub without a role service those four streams do not exist: `MAILBOXES` answers so, and a listener needs that answer.
A listener that reads who serves a role needs these imports on every server before it starts: [Move to the role service, and back](../../cmd/role-service/README.md#move-to-the-role-service-and-back) has the order.
While the hold is held, the operator may also purge each of the four streams, since a stream refuses a barrier as long as the one of an earlier hold is in it.

`MOVETOOL` is the account of the tool that moves a session between message paths, and it holds that tool's login alone.
It has no JetStream: each call of the login on a store (`natsgrant.SessionMove`) is a same-name service import into it from the account that holds that store, and it imports `$JS.API.INFO`, which the login does not hold, as each account without JetStream does.
Of `KV_envoy_fanout` and `KV_envoy_session_records` it imports the two leader reads alone, `STREAM.INFO` and `STREAM.MSG.GET`: the tool reads there how far a session's mail has gone on the new path.
The records of moves, `KV_envoy_transfers`, sit in `JETSTREAM` at the first hold and in `STORE` at the containment cut, and their key writes, `$KV.envoy_transfers.>`, cross into `MOVETOOL` alone at each step.
At the containment cut `CLIENTS` imports of them only the two leader reads of the listeners and of Dispatch, `$JS.API.STREAM.INFO.KV_envoy_transfers` and `$JS.API.STREAM.MSG.GET.KV_envoy_transfers`.
`Measure`, whose grant holds `STREAM.INFO` for every stream, can list the bucket's keys through the first of these, which are session ids, as it can on a hub without a layout step, and it reads no record.
At the first hold `CLIENTS`' whole JetStream imports from `JETSTREAM` reach them, as they reach every store there.
The calls of catch-up's storage input may read the records, and the declaration refuses every other call of it on them.
At the containment cut nothing but the tool's login, and the operator while the writer hold is held, can put anything into the records:

- no other login's publish on a record's key crosses;

- an answer that a client aims at a record's key, as the reply address of its request, comes back into the client's own account;

- no create or update of a stream or a consumer in `STORE` crosses.

The first two hold at the first hold too, but a client of `CLIENTS` that may create or update a stream in `JETSTREAM` can still aim the stream's republish at a record's key, and one that may create a consumer there can aim its deliveries, which start once somebody in that account subscribes to exactly that key.
The role service's storage login, in `ROLE`, can aim deliveries the same way, since it may create consumers on the role leases, which sit in `JETSTREAM` until the containment cut gives them the account `ROLELEASES`.
With no step every client sits in one account, where the grants alone keep the records, and an aimed answer can land in them.

`FANOUT`, the account of fan-out's storing login, has no JetStream: each call of `natsgrant.Fanout` that a store answers is a same-name service import from the account that holds the store.
Its stores `KV_envoy_fanout` and `KV_envoy_fanout_liveness` sit in `JETSTREAM` at the first hold and in `STORE` at the containment cut.
At the first hold `CLIENTS` imports `$JS.API.>`, `$JS.ACK.>` and `$JS.FC.>` from `JETSTREAM`, so each call on the two stores crosses, and the grants and denies alone hold a client back.
At the containment cut the operator's two calls on the notes of a lost message, `sign.<slice>` of `envoy_fanout`, cross into `CLIENTS`: the direct get of one and the write that ends it.
At either step `CLIENTS` also takes the operator's step-down and stored-message get of the log and of `ENVOY_MAILBOXES` from the accounts that hold them (`natsgrant.FanoutSignCalls`, for [`envoy-infra fanout sign`](../README.md#a-lost-message-stops-fan-out)).
The answering login sits in `CLIENTS`, where Dispatch asks it.

The `broker-wake` kind sits alone in `BROKER_WAKE`, with no JetStream and only a same-name service import of `notifications.envoy.brokerwake.*` from `JETSTREAM`.
The notification stream's acknowledgement returns through that service response to the brokers' `_INBOX_envoy._broker_wake` prefix.
No stream import or JetStream API import is needed, and the broker's grant admits no stream read or subscription to its wake lane.

At the containment cut a push consumer's deliveries reach `CLIENTS` only under its connection's per-account prefix, so a deployment's clients must use their per-account prefixes before the cut is applied.
The listener names its inboxes under `_INBOX.` and an edge listener under `_INBOX_envoy_edge_<machine id>`, neither per account.
The deliveries cross through the inbox prefixes that the account holding the consumer's stream exports to `CLIENTS`.
At the first hold `JETSTREAM` exports each inbox root whole: `_INBOX.>`, the reply root's `_INBOX_envoy.>`, and `_INBOX_envoy_edge_<machine id>.>` for each edge listener.
At the containment cut each inbox export carries the exporting account's word: `notifications` for `JETSTREAM`, and the account's name in lower case for every other.
`JETSTREAM` exports `_INBOX.notifications.>`, `_INBOX_envoy.notifications.>` and `_INBOX_envoy_edge_<machine id>.notifications.>`.
Every store account exports the listeners' prefix under its word, `_INBOX_envoy.listener.<listener id>.<word>.>`, which a listener's, the webhook listener's, a `dispatch-listener` entry's and Dispatch's own user each subscribe for their own machine id alone.
Each store account that holds a stream an edge listener creates consumers on exports that listener's inbox prefix under its word, `_INBOX_envoy_edge_<machine id>.<word>.>`: `JETSTREAM` for the notification stream, and `LEGACY`, `ROLECLAIMS` and `CISTATE` for the buckets the edge listener watches.
`CISTATE` and `REDELIVERY` also export nats.go's root under their word, `_INBOX.<word>.>`, for the clients of that root that watch their buckets, each through an ordered push consumer: envoy-dispatch's watches of the CI state, merge-state and webhook redelivery buckets, and the watch of `envoy_private_projects` that a listing of Dispatch's writer or of a listener other than an edge listener makes where the stream's leader cannot read a key.
`LEGACY` and `ROLECLAIMS` export no default-root prefix: their buckets' only watchers are the listeners and edge listeners, which at the cut watch under their own prefixes.
So a consumer of `ENVOY_NOTIFICATIONS` that delivers to `_INBOX.notifications.<nuid>` reaches its client, and one that delivers to `_INBOX.<nuid>` reaches none: the server keeps its messages pending.
A request's reply comes back through its service import's response under either prefix.
theorem-session's watch needs no export either: it pulls its wake durable and looks up the private projects bucket by requests alone, and each answer comes back through the service import's response.
The flow-control replies of a push consumer cross only beside its stream's create: `CLIENTS` imports `$JS.FC.<stream>.>` for each stream whose consumers it may create, and for no other.
At each step the account that holds `ENVOY_CI_COPIES` also exports the stream's create and delete advisories, `$JS.EVENT.ADVISORY.STREAM.CREATED.ENVOY_CI_COPIES` and `$JS.EVENT.ADVISORY.STREAM.DELETED.ENVOY_CI_COPIES`, to `CLIENTS`, which the webhook listener host watches (`natsgrant.CICopyAdvisories`).

`accountLayoutEdgeMachines` lists the machine ids of the edge listeners whose inbox prefixes the step's delivery exports name.
Set it from the same edge-listener list as the broker's `BROKER_NATS_SERVICES`, its `edge-listener` entries, so each edge listener the auth service admits has its exports.
It is refused without `accountLayout`.
With a step, an id that is empty or holds a wildcard, a space or a control character, an id the edge listener refuses (one holding `%`, or one that makes its durable longer than NATS's 255-byte limit), and an id named twice are refused, naming `accountLayoutEdgeMachines[<i>]`, the refused id's index, or for a repeat its second mention's.

Before it writes a step's text, the renderer runs the layout's verifier (`packages/envoy/natslayout/verify`) on that step's declaration with the grants of the hub's static users, and then its own check of the text, read back with nats-server's parser: its imports, and a name of its accounts, exports or imports that nats-server would read as a wildcard; a refusal of either names `accountLayout` with each rule and subject it refuses, and the hub renders nothing.
At the containment step the verifier judges `natslayout/reviewed`'s cut writer sets, the grants each cut leaves its writers, not the rendered listener grants, which hold more; a static user that the hub renders is judged by its rendered grant.
With a step, each change of the file rolls the pods ([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)).
`envoy-infra step-read` runs first in each step's apply (`envoy-infra barrier-read` and `step-read`).
A `gcp:NatsHub` has no `accountLayout`: no layout step and no barrier capture runs on a VM hub.

#### The layout of new servers

`accountLayout: native` is for a hub of its own, with new servers that hold the mail of sessions and roles, the role stores, fan-out's state, and the session records.
The notification stream and the listeners stay on the servers with one of the other layouts.
Never set it on a hub that has stores: nats-server keeps a stream under the name of its account, so a store in another account would not be found.

Everybody connects through the auth service, whose user is the one user of the file, in nats-server's global account.
The render refuses each other user, a right of that user beyond the auth service's own, and `accountLayoutEdgeMachines`.
The component refuses `listener`, `tailnet` and `bucketProvisioning` here as at each step: the programs that they start have no place on these servers.
The servers carry the tag `envoy-layout-native`, and an auth service whose release does not carry that layout refuses each sign-in there with `layout_unknown`.

Four accounts have stores, and no program stands in them:

| Account | Stores |
| --- | --- |
| `MAILBOXES` | `ENVOY_MAILBOXES`, `ENVOY_ROLE_MAILBOXES_0` to `ENVOY_ROLE_MAILBOXES_3` |
| `ROLELEASES` | `KV_envoy_role_leases` |
| `ROLESUCCESSION` | `KV_envoy_role_succession` |
| `STORE` | `KV_envoy_fanout`, `KV_envoy_fanout_liveness`, `KV_envoy_session_records`, `KV_envoy_role_outcomes` |

Role mail stands in the four numbered streams alone.

Each of them also holds its operator user and a place for the login of its backup, `backup-<account>`, and has a reader account, `READER_<account>`.

The logins stand in ten accounts without stores:

| Account | Who stands there |
| --- | --- |
| `SESSION` | every session |
| `PROGRAMS` | every program that follows topics under its own name |
| `CLIENTS` | `catchup-answer`, `role-service`, `fanout-answer`, Dispatch, the operator's `service`, the audit reader |
| `CATCHUP_STORE` | `catchup-store` |
| `ROLE` | `role-storage` |
| `ROLE_MOVE` | `role-move` |
| `FANOUT` | `fanout`, the login with which fan-out stores |
| `TOPOLOGY` | the job that makes the stores |
| `STEPDOWN` | the login that moves a store's leader |
| `MOVETOOL` | the tool that moves a session between message paths |

`MOVETOOL` has of the stores only the leader reads of `KV_envoy_fanout` and `KV_envoy_session_records`; the records of moves stay with the notification stream.
Its request that ends a session's list on the native path crosses to the read service in `CLIENTS` as a stream, and the answer comes back as a service that `MOVETOOL` offers.
Servers that started with an earlier release get this account by a restart, and until then the auth service can let the tool in nowhere on them.

`role-move`, the login of the tool that moves role groups, stands apart from `role-storage`: in one account it could have an answer of the server delivered to the call with which the role service empties the leases or the successions.

A kind of login without a row has no place on these servers, and the auth service refuses it there.
Nobody gets a right for repairs there from a maintenance stop, so `hold-census` has no place either.
The operator's `service` only reads and asks the read service, which answers it in the same account; the operator's user of the account that holds a store of the role service deletes it by its name.
Who moves a reader's leader with the login in `STEPDOWN` right after the reader was made can get `consumer not found` from a server that has not heard of the reader yet, and the move can happen all the same, so look at the reader's leader before you try again.

What the read service and the role service send a session crosses from `CLIENTS` to `SESSION` as services that `SESSION` offers.
nats-server carries no answer of its own through a service import, so nobody can have the server's answer to a question delivered to a session by naming one of these subjects as its reply address.
What Dispatch sends a session for the live view crosses as streams: `agentstream.*.control`, `envoy.acp.*.open` and `envoy.acp.*.down.*`.
A stream can carry an answer of the server, so a login of `CLIENTS` that may ask the server something can aim the answer at one of these.
In `CLIENTS` no login may send a session's call, and only the login that answers a call may hear it or send at the session's address for the answer.
The copies of a session's stored mail cross as a stream from `MAILBOXES`, where no program stands.
A session can send no call that the server itself answers.

A call on a store crosses by the name that the login's right gives it.
An import of a call carries `share: true`, so the server's report on the call names the login that made it.
The reports of each account with stores cross into `CLIENTS` as `envoy.audit.<account>`, with the account's name in lower case.
The audit reader hears them with `--audit-subject 'envoy.audit.*'`.
The question that it asks itself goes to `STORE`, so its own report comes as `envoy.audit.store`.

A login that moves to another account of this layout needs a new name of the layout and a new login level, because servers and auth services of two releases run side by side while they are replaced.

### The held render

`heldRender: true` renders the held render, which the writer hold applies for a hold's length: each static writer with no stop path of its own holds a held grant, which makes no JetStream request and acknowledges nothing.

- The session user holds `natsgrant.HeldSession()`, the session grant without its `_INBOX.>` publish.

- A `daemon` user holds `natsgrant.HeldDaemon()`: it publishes only `_ENVOY_HELD.none`, a subject nothing uses, and keeps its subscribe.

- A `permissions` user whose publish allow overlaps `$JS.API.>` or `$JS.ACK.>`, as an allow of `>` does, holds `natsgrant.HeldAPI` of its rules: each allow entry under either prefix removed, the denies `$JS.API.>` and `$JS.ACK.>` added after its own, and every other entry kept.
  The lanes that a Legion daemon publishes are removed too, so a daemon configured through `permissions` is held as a `daemon` user is.
  An edge listener rendered as such a user is held too, though its supervisor could stop it: its kind does not tell it apart.

- A `listener`, `machineId`, `listenerMachineId` or `dispatchMachineId` user keeps its grant, since the hold stops those clients another way, and so does a `permissions` user whose allow overlaps neither prefix.

- A `clickHouse` user keeps its grant, `ClickHousePermissions()`, the grant the auth service gives the reader's broker-minted credential in every phase, held included.

The held render writes one comment line after the header, `# envoy-infra held render: each static writer holds its held grant until the release render`, and only a text with that line carries the pod annotation `envoy-infra.sjawhar.dev/held-render`, so applying the held render and applying the release render, `heldRender` unset or `false`, each roll the pods; the release render gives every held grant back.
A held grant keeps every deny of the grant that it replaces, those of the hub's protected consumers among them.
The deny digest changes with the held render only where a held grant adds a deny, as `natsgrant.HeldAPI`'s `$JS.API.>` and `$JS.ACK.>` do.
Without `heldRender` the hub writes the release render: no marker line, and every user keeps its own grant.
It refuses a user whose kind it does not know, naming `heldRender` and the user, since it cannot tell whether that user has a stop path; every user the hub builds carries its kind.
With a layout step, the verifier judges the held grants.

### The file that each server runs

A clustered hub's `auth.conf` names itself where it has a login level or a layout step.
Its `server_metadata` line then holds the entry `envoy-file`: the name of the ConfigMap that holds the file, and the SHA-256 of the file without the entry.
Each server reports the entry at `/varz`, as `metadata."envoy-file"`, and in its answers to the system account.
So a server that has not taken the file of now names another one.
The entry changes with every change of the file.
On a hub without a layout step it rolls no pod.
A program that changes the text of the file writes the entry anew with `natslayout.WithFileEntry`:

- On a hub without a layout step, under the name of the ConfigMap that holds the file, which stays.
- On a hub with one, under the name that `hubfile.ConfigMapName` gives for the new text.
  The ConfigMap's name holds the hash of the text there, and `infra/hubfile` refuses a new text under the old name.

**Before the component writes the entry on a stack,** run a release that knows it everywhere the hub's file is read: `barrier-read`, `step-read` and the legacy-subjects gate.
An older release refuses a file with the entry.

**To show that every server runs the accounts of the file,** a program calls `natsproof.Compare`, or `natsproof.Prove` to keep the result.
`Prove` keeps it in the ConfigMap `envoy-deny-proofs`, under the key `layout`: the digest of the file's accounts.
The key stands only while the last comparison passed.
Both also refuse a hub on which a store takes what a reader delivers, now or after the deploy, since the store then stores each message again without end.
So the program gives them a look: the stores with the subjects that each takes after the deploy, and how to read each server's stores, such as `natscensus.ReadMonitoredStores`.
A refusal names each server, each account and the kind of what differs, and each store with the number of its readers:

- A server that names another file until the caller's time ends has not taken the file.
  Read its log for the refused reload.
  The refusal names it also while another server does not answer.
- A server that names the file and runs other accounts met an error while it took them in.
  Restart it.
  nats-server also keeps the top-level `mappings` of a file on the server when the next file has no such block.
- A server that "took the hub's file while it was read" named another file before its first answer.
  Run the comparison again.
- "No second reading shows again" says that the caller's time ended while only one reading had shown a difference.
  Run the comparison again with more time.
- "A store takes what a reader delivers" names each store and counts the readers, and names none of them, since a reader's name can hold that of a project.
  `envoy-infra census readers` names them, and [Census readers](../README.md#census-readers) says what to do with each.
  The error also says how many of them only the deploy's subjects take.
- "Look for readers that a store takes" says why the last look at the stores does not count: a server was silent, not ready, or had started anew since it answered about its accounts.
  A direct reader is known to one server alone, so a look without that server says nothing.
- "The comparison takes no file with" names each form of the file that the comparison does not take.
  Another run does not help: change the file.
  It takes what the component renders, and mappings:
  - In an account: `exports`, `imports`, `users`, `mappings` and `jetstream: enabled`.
    `$SYS` may have `users` alone.
    The name of another account is `$G`, or has only the letters `A` to `Z` and `a` to `z`, digits, `_` and `-`.
    NATS's own nats-server does not start with a file that declares `$G`, though the comparison takes it: see "The server's image" in [A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart).
  - In an export: one subject, and `accounts` with at least one name, each of an account in the file.
    An account exports a subject once as a service and once as a stream at the most.
    An export of a service may have a `response_type` of `singleton` or `stream`, and a `response_threshold`.
  - In an import: an account and exactly the subject of one of its exports, of the same kind.
    Where that subject has no wildcard, the import may have a `to` without one.
    An account may import one subject more than once only under different names.
  - In a subject: words between dots, `*` for one word, and `>` at the end.
    A word is `$` with capital letters, such as `$JS`, or plain text.
    In plain text, a `%` has two hex digits after it, as in `%2E`.
    Plain text has no byte that is not UTF-8, and no U+FFFD, since a server shows each such byte as that character.
    So the name of a machine cannot have `$`, `{`, `}`, `"`, U+FFFD or an invisible character here, though the component takes it.
  - In a mapping: one target, or a list of targets with a whole number as the `weight` of each.
    A target may have `$1` as a word, for what the first wildcard of its source took, and so on.
    No two mappings of one account overlap.
  - Beside the accounts: `leafnodes`, `mappings`, and the settings that the digest leaves out, such as `authorization`.
    A file with `mappings` there declares no account `$G`, since nats-server makes that account from them.
- No server reports an export's `response_threshold`, the `leafnodes` block, the users, or what it kept of an earlier file at a reload, such as a limit of `$SYS`.
  For these, only the entry `envoy-file` speaks.

### The comparison on another build of nats-server

**Before you give a hub's servers another build of nats-server,** show that the comparison holds on that build.
At a commit of this repository, on Linux, name the absolute path of the finished program in the shell and run the test with `bazel run`:

```bash
NATS_SERVER_PROGRAM=/path/to/nats-server bazel run //packages/envoy/infra/serversbuild:serversbuild_natslive
```

The test starts clusters of three servers of that program, on a file with the accounts of the newest layout, `accountLayout: native`.
It compares them with the file in both ways: signed in to the hub, and at the monitoring ports as `envoy-infra accounts-compare` does.
Each way has to pass servers that run the file, and to name each server that runs other accounts, both where one does and where all three do.

- The log holds the SHA-256 of the program, and the version and the commit that each server reports.
- `bazel run` gives the test the shell's environment and keeps no result, so each run compares the program that the path names at that time.
- The target is no test (`go_test_by_hand`, `bazel/go/by_hand.bzl`), so no test run selects it: a full run of `main` runs the manual test targets too, and it has no such program.
- The test fails where `NATS_SERVER_PROGRAM` is empty or not set.
- CI runs `serversbuild_test` of the same package, which compares the nats-server of `go.mod` in the same way and leaves this test out.
  It fails where the variable is set, so that it cannot pass in place of this one.

### The comparison in a deploy

`envoy-infra:index:AccountGate` fails an update in which a server of a clustered hub does not run the accounts of the hub's file.
So a deploy that compares opens no store in a new account, and gives no store a new subject, before every server is shown to run that file.
It fails that update too where a reader delivers to a subject that a store of its account takes, or will take once this deploy has made its stores.
A hub with accounts shares neither its namespace nor the namespace of `compareJob` with another hub, also not with one without accounts, since the ConfigMap of the proof and the Job of the comparison have one name each.

**The hub's own session listener does not run beside accounts.**
With `accountLayout` set, the preview refuses `listener`, and `tailnet`, which needs a listener.
The listener starts with the servers, so before the comparison.
It makes `ENVOY_NOTIFICATIONS`, the stream of all messages, or with `streamsOperatorMade` waits for it, and the deploy would wait for the listener.
This refusal ends with the change that moves that stream to the new servers.
`websocket` needs neither input and works beside accounts.
`streamsOperatorMade` stays allowed there, and then only narrows the static users.

|Input|Value|
|---|---|
|`kubeconfig`|The text of a kubeconfig of the hub's cluster. For a hub with `gkeCluster`, give one whose user runs `gke-gcloud-auth-plugin`. It is a secret.|
|`namespace`, `statefulSetName`|The hub's StatefulSet.|
|`serviceName`|A Service that selects the hub's pods. Its Endpoints say where each server is.|
|`accounts`|The output `accounts` of `gcp:ClusteredNatsHub`. It is `none` for a hub whose file declares no accounts, with a login level or without one, and else what `envoy-infra:index:declaredGraphDigest` gives of the file.|
|`fileConfigMapName`|The output `fileConfigMapName` of `gcp:ClusteredNatsHub`: the ConfigMap that this deploy gives the hub's servers.|
|`chartValuesHash`|The output `chartValuesHash` of `gcp:ClusteredNatsHub`: a hash of all that the component gives the NATS chart in this deploy. A hub without `accountLayout` does not set it. A preview refuses a hub with accounts without it.|
|`rollPartition`|The partition at which a setting of the stack holds the StatefulSet's roll. Leave it out where none does.|
|`compareJob`|Where and as whom the comparison runs: `namespace`, `serviceAccountName`, `image` with the `envoy-infra` of the plugin's release or a later one, pinned by digest, and `podLabels`.|
|`storesJob`|The Job that makes the stores: `namespace`, `name`, `image` and `hash`. The image is the one that this Job runs, pinned by digest, and holds `/bin/sh` and the `envoy-infra` of the plugin's release or a later one. Its type calls `image` optional, since a state of an earlier release has none, but a preview refuses a `storesJob` without it. The hash changes with everything that this Job is told to make, and is not empty. Leave `storesJob` out where the stack has no such Job: then no Job is a reason to compare, and each other reason stays. In the deploy that names one again, the comparison runs.|

**Place it between the hub and the stores.**
It depends on the hub component, and the Job that makes the stores depends on it, as does whatever gives a store a new subject.
Give the pod template of that Job the annotation `envoy-infra.sjawhar.dev/stores-hash` with the value of `storesJob.hash`.
Without it, each deploy compares.
A deploy that names its targets, such as `pulumi up --target` with the URN of that Job, leaves `AccountGate` out.

**The stack makes the ConfigMap `envoy-deny-proofs` in the hub's namespace, empty, and `AccountGate` depends on it.**
The hub component does not make it, and an update that has to compare fails without it and names it.
The stack's declaration of it never changes the live data: else a later deploy takes the key `layout` away, or brings an old one back.

**The first deploy of a new hub with accounts needs no second one.**
One deploy can make the hub, this ConfigMap and the stores.
It waits for the servers, compares them, and only then starts the Job that makes the stores.
Where a later deploy brings that Job, the first one compares too, and the later one compares once more before the Job starts.
No login service has to run for the comparison.

**It asks in each update,** and in a preview it reads and starts nothing.
It compares where one of these holds, and else reads some objects and changes none:

- `envoy-deny-proofs` has no key `layout`, or the key is not `accounts`.

- The StatefulSet is not the one of the last pass: its generation or its UID is another.

- The key is not from the last comparison that passed in a deploy.
  Another deploy can have written it, such as one that ended before Pulumi recorded it, and [`Prove`](#the-file-that-each-server-runs) by hand too.

- The Job that makes the stores is not there, has not succeeded or shows another hash.

- `storesJob` names another Job than at the last pass, or names one again after a deploy without it.
  A deploy that was killed can leave the Job of before, and the way back to it is a change.

Without `storesJob`, the last two are no reason to compare, and the others stay.

Where none of these holds, a server that has no pod for a moment and comes back with the same template changes nothing: the update passes and leaves the key.
A server that came back with an older template, or has no pod and would come back with one, counts as one that lacks the template (below).
Where one of them holds, so does a server that has the template and would lose it in a restart, as one below a `partition` does until the roll has ended.

The comparison is one Job, `envoy-accounts-compare`, that runs `envoy-infra accounts-compare`.
It reads each server's monitoring port, 8222, and signs in to no server.
A server that still runs and that the StatefulSet does not declare fails it.
So does a second server under the name of a declared one, such as one that still runs on a lost node after its pod was deleted by force.
The Job finds them at the addresses of `serviceName` and among the peers that each declared server names.

**It judges only a complete reading,** and reads again, for five minutes at most, until it has one:

- Each declared server answers, and `/healthz?js-enabled-only=true` gives 200 before its accounts are read and again after them.
  nats-server answers on this port before it has restored its stores, and an account lacks JetStream until then.

- Each server is of one start and on one file from its first answer to its last.

- The status of the StatefulSet is of its last change, and counts no more pods than it declares servers.

**It looks for a reader that delivers to a subject that a store of its account takes,** since that store then stores each message again without end.
It takes the stores that are there, and their readers, from the servers.
A server's answer counts only if `/healthz?js-meta-only=true` gives 200 before it and after it.
Until a server has the newest list of the JetStream leader, its answer can lack a reader that it keeps in memory.
A server that comes back with an empty disk can give 200 for a moment before it has made its readers, so the look can miss a reader that stands on that server alone.
It takes the stores to come from the image of `storesJob`: the container `stores` runs `envoy-infra topology list --json --set one --webhook-intake` there before the comparison starts.
So the list also names stores that this hub does not make: that of the webhook intake, and with two sets of servers those of the other set.
So give `storesJob.image` the image that this deploy gives the Job, and not the one of before.
That list names no account.
So the look counts the subjects of a store in each account that has a store of that name, and in every account where none has one.
A store that the deploy makes in another account while the old one still stands is not looked at in its new account.
The notification stream is not in that list.
In each account that has this stream, the look adds the subjects that the release of `compareJob.image` gives it.
The list also leaves out the buckets that only the operator makes, such as `envoy_interests`, and those that a listener makes, such as `legion_agents`.
The look counts such a store only in an account that has it already, so a deploy passes with a reader that delivers to one that is still to come.
A change of `compareJob.image` alone starts no comparison, so give both images from one release.
Move the plugin to that release first, or in the same deploy.
A plugin of the release that first had `AccountGate` does not know the line in which a later image gives its result, so its update fails though the comparison passed.

A server stays unseen that the StatefulSet does not count, that the Service leaves out and to which no declared server has a route.
Only a list of the hub's pods would show it, and no account of the comparison has that right.
For about a second after all servers of a hub have started at one time, `AccountGate` can also miss a server that nobody declares and that the Service leaves out.

After a pass, the deploy writes the key `layout`.
A failed run leaves no key and no state, so the next deploy compares again.

**It fails where the StatefulSet is not as this deploy gave it,** also where nothing is due.
A deploy that did not end can have written another one, and Pulumi's record does not show it, so a deploy back to the configuration before changes no server.
The resource compares two things:

- The name of the ConfigMap with `auth.conf`.

- The StatefulSet's annotation `envoy-infra.sjawhar.dev/chart-values`, which holds `chartValuesHash` of the deploy that wrote it.
  So another `nats.conf` shows, another image, and each other value that the component gives the chart.
  The annotation does not stand in the pod template, so no server restarts for it.

The error names the refresh that comes first ("After a deploy that was cancelled or killed" in [A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)).
A deploy that did not end and changed only a Pulumi transform of your stack gives no error here, since the hash does not hold what a transform changes.
The same refresh comes first there.

**It waits for the servers that start.**
While the StatefulSet still gives its pod template to a server, the update waits for that server, 100 minutes at most, as a deploy of the StatefulSet itself does, and names it in one line.
It waits as long for the end of a pod that the StatefulSet still counts and no longer declares.
A lost connection to the Kubernetes API does not end the wait, and the update prints the first look that failed.
Then it compares, and the comparison asks a server that does not answer yet, or still restores its stores, again, for five minutes.
If the 100 minutes end first, the update fails, the key `layout` is gone, and the next deploy compares.
So a hub whose StatefulSet has the annotation `pulumi.com/skipAwait` still gets its comparison in the same deploy.
`AccountGate` waits there until each server has the template, and not until it is ready.
So a server that still loads its stores when the five minutes end fails the update, and the next deploy compares.

**The component of a hub with accounts takes the key `layout` away before it writes the StatefulSet.**
So it does not stand from the first server that a change can reach until a comparison has passed, also where a deploy is cut off.
The component does this with a Pulumi resource hook.
The hook asks the cluster with the kubeconfig of the component's own providers.
So where such a hub gives `kubeconfig`, that input has to hold the text of the file, and not its path.
Where it gives `gkeCluster`, the hook runs `gke-gcloud-auth-plugin`, as they do.
The update fails before the write where the account may not `get` the ConfigMap, and where it may not `update` it while the key stands or once a comparison has begun on that hub, which leaves the key `layout-run`.

**A transform of your stack that touches the StatefulSet or `<name>-config` passes `args.Opts` on.**
It may change properties, and options in a copy of `args.Opts`.
One that returns options of its own drops each hook of the component on that object.
Without the hooks on the StatefulSet, the key stands while the servers change.
In its next update, `AccountGate` says that the key still stood beside a changed StatefulSet.
A change from outside the deploy, such as a restart by hand, gives the same line.
It compares in both cases.

**While a setting holds the roll half way,** some servers lack the pod template of now.
The update first waits for each that the StatefulSet still gives the template, also for one that has no pod for a moment.
It does not wait for a server below the `partition` that still runs, since Kubernetes does not restart it.
After a deploy back to the file before, such a server can still run the file that the hub left.
Where `rollPartition` or an entry in `envoy-lacking-servers` holds each of the others, the update passes, compares nothing and names them in one line.
The key `layout` is gone then.
`AccountGate` does not stop the Job that makes the stores in such a roll, so that Job has to ask for the key itself before it makes a store or gives one a new subject.
`envoy-infra topology apply` does not ask for it yet.
So before a set of servers starts with accounts, its Job runs a release that does.
A server that nothing holds and that the StatefulSet does not give the template, such as one below a `partition` that `rollPartition` does not name, fails the update.
Once each server has the template, the next update compares.

**On a hub whose file declares no accounts,** with a login level or without one, `AccountGate` asks the cluster nothing and touches no proof.
`envoy-infra accounts-compare` itself still compares such a hub, for a repair.

|Who|Needs|
|---|---|
|The deploy's account, in the hub's namespace|`get` on the StatefulSet, its pods and the ConfigMap `envoy-lacking-servers`; `get` and `update` on the ConfigMap `envoy-deny-proofs`. In the namespace of `storesJob`, `get` on that Job.|
|The deploy's account, in the namespace of `compareJob`|`create`, `get` and `delete` on Jobs; `list` on pods; `get` on `pods/log`.|
|The ServiceAccount of `compareJob`, in the hub's namespace|`get` on the StatefulSet, on the Endpoints of `serviceName` and on the ConfigMaps of the volume that holds the hub's file. Name no ConfigMap in that right, since a name can change with the file.|
|The pods of `compareJob`|A way to port 8222 of the hub's pods. `podLabels` gives them the labels that your network policy selects.|

**When it fails,** its error names each server with what is wrong there, and each store with the number of its readers, as [the comparison](#the-file-that-each-server-runs) does, and no subject and no client.
Repair the server, and deploy again.
For a reader, `envoy-infra census readers` of the release that you deploy names it, and [Census readers](../README.md#census-readers) says what to do.
That command gives no result while JetStream still counts a server that has gone for good, though the comparison does not wait for such a server.
So first take that server out of JetStream's group: `nats server cluster peer-remove <server>`.

Two errors are about the list of the stores to come:

- "Gave no list of them": the image of `storesJob` has no `envoy-infra`, or one that is older than `--set`, or its `topology list` failed.
  Run it in that image to see why: the deploy removes the comparison's Job, and the log with it.

- "Gave a list without the subjects of each store": the `envoy-infra` in that image is older than the field `subjects` of that list.
  Give the Job that makes the stores a later release.

### A file with accounts comes by a restart

A server that takes a new account in at a reload does not learn what clients on the other servers follow in it, and then loses messages that no store keeps.
So on a hub with a layout step (`accountLayout`) no server reloads a changed file: each change of `auth.conf` or `nats.conf` restarts the servers one after another.
Start a planned change only while every server is ready: Kubernetes 1.36 restarts the server with the highest number first, also where another one is down.

- `auth.conf` stands alone in an immutable ConfigMap, `<name>-config-<hash>`.
  The hash is the SHA-256 of the file without its entry `envoy-file`, so one text always has one name.
- `nats.conf` is the pod template's annotation `envoy-infra.sjawhar.dev/nats-conf`.
- Each pod mounts both in its volume `hub-file`, so a server never starts with one file of a deploy and the other file of another.
- The config reloader stays beside each server and acts on a renewed WebSocket certificate alone.
- A change that this page describes as a reload, such as a user or a stage of `routeAuthorization`, restarts the servers too.
  So `envoy-infra routes record` and `routes check` refuse this hub, and it takes the routes' password in its first deploy ([Route authorization](#route-authorization)).

Find the file with `infra/hubfile`, or by hand in the StatefulSet's volume `hub-file`, which is `config` on a hub with no layout step.
On a hub that started with its layout step under release 22.2.0 or later, `<name>-config` never holds `auth.conf`.

**A hub has its accounts from its first start, or never.**
No deploy gives `accountLayout` to a hub that runs without it, and none takes it from a hub that runs with it.
To have accounts, make a new hub with a layout step.
The component refuses both changes in the preview and in the update, and the error names the one that it found.
Where it says that the hub has none, unset `accountLayout` only if the servers run without them: a hub that got its accounts while it ran can look the same there (below).
A running server without accounts reads `auth.conf` in `<name>-config`, and could not start again once the deploy had taken the text away.
The component reads which of the two a hub is in Pulumi's record of `<name>-config` and of the StatefulSet, so this needs no right in the cluster.

**Each clustered hub needs version 3.217.0 or later of the Pulumi CLI,** and refuses an older one before it writes an object of the hub.
An older version does not know the call with which the component asks for it, and those before 3.183.0 do not run the hook that compares the two forms.

A preview that does not know the `kubeconfig`, or a value of `gkeCluster`, yet shows nothing of the chart's objects and runs no hook, so only the update refuses then.
An update that no preview came before can write the new `<name>-config-<hash>` before it is refused.
No server reads that object.

A transform of your stack that returns options of its own for the StatefulSet or for `<name>-config` drops the refusal there ("A transform of your stack" in [The comparison in a deploy](#the-comparison-in-a-deploy)).
On `<name>-config` that is worse: the deploy then takes `auth.conf` out of it before the StatefulSet's hook can refuse.

**A hub with accounts whose `<name>-config` still holds `auth.conf`** counts as one without accounts there, so the component refuses each deploy of it with `accountLayout`.
Such a hub got its accounts while it ran, or had them under a release from before 22.2.0.

Do not unset `accountLayout` there.
On a hub that a release from 22.2.0 on has deployed, the StatefulSet's own hook refuses that deploy.
On any other one the component finds no sign of the accounts, and the deploy takes them away.

Take the text out with release 24.25.0 of the plugin, the last one that has the input `dropSharedAuthConf`:

1. Where no release from 22.2.0 on has deployed the hub yet, deploy it with release 24.25.0 and without that input.
   Its servers restart one after another.

2. Once every server has the StatefulSet's pod template of now, have the servers' accounts compared with the file.
   A deploy with release 24.25.0 waits for the servers and compares where the stack has [`AccountGate`](#the-comparison-in-a-deploy).
   Without it, run a program that calls `natsproof.Prove` ([The file that each server runs](#the-file-that-each-server-runs)).
   `Prove` does not make the ConfigMap `envoy-deny-proofs`: where the hub's namespace has none, make an empty one first.
   Both write the key `layout` into `envoy-deny-proofs` when the comparison passes.

3. Deploy the hub with release 24.25.0 and `dropSharedAuthConf: true`.
   That release refuses the input while the key is missing or the roll has not ended.

4. Take the input out of your program, and deploy with this release.

The first start counts from the moment that Pulumi has recorded `<name>-config`, also where the first deploy was cut off after that and no server ran.
Finish such a deploy in the same form, or destroy the hub and begin again in the other one.

**Where Pulumi's record of `<name>-config` is wrong,** the component refuses the form that the hub has.
The error then names that ConfigMap.
Somebody can have taken `auth.conf` out of it by hand, for example, and a refresh then recorded that.
Or the ConfigMap was deleted and refreshed, and an update that no preview came before was to give the hub accounts: it makes `<name>-config` again without `auth.conf`, and is refused only after that.
Do not put the text back by hand, because a refresh takes only the keys that the record already has.
Do these steps, the last three right after one another:

1. Look up the URN of that ConfigMap with `pulumi stack --show-urns`.

2. Delete the ConfigMap `<name>-config`.

3. Run `pulumi refresh --target '<URN>'`.
   Without the single quotes, the shell takes a part of the URN for a variable.

4. Deploy the hub in the form that it has.
   The deploy makes the ConfigMap again, with the text.

The servers that run go on meanwhile.
One that restarts between the second step and the fourth waits for the ConfigMap, and starts once it is there.
Leave the StatefulSet alone: its servers run from it.

**A slow roll.** Pulumi waits 100 minutes for all servers together, and each server alone may take 90 minutes to load its stores.
So a roll can go on after its deploy has failed: wait for the end of `kubectl -n <namespace> rollout status statefulset/<name>`, then deploy the same configuration again for the rest of the stack.

**A held roll.** The component sets no `partition` on the StatefulSet, and keeps one that a stack sets with a Pulumi transform.
On a hub with a layout step, a server below the partition keeps its file, also when it restarts, because its pod template names that file.
On a hub without a layout step, the partition holds back the pod template alone.
There every server reads the one `auth.conf` in `<name>-config`: each running server reloads the new file or refuses it, and a server below the partition that restarts by itself starts with it.
The transform that sets `partition` also sets the annotation `pulumi.com/skipAwait: "true"` on the StatefulSet.
Without it, Pulumi waits until every server has the new pod template, and the deploy fails after 100 minutes.
With it, a deploy passes before the servers have restarted, so take both out together when the hold ends.
[`AccountGate`](#the-comparison-in-a-deploy) still makes the deploy wait for each server that nothing holds, 100 minutes at most.

**Taking a roll back while a server is not ready.** After a finished roll, first get that server ready on the file that it has, and then go back.
While a roll has not finished, `status.currentRevision` and `status.updateRevision` of the StatefulSet differ, so read them before the apply.

The rest of this is for a roll that has not finished, where one server is not ready and another one already has the new file or login level.
Kubernetes 1.36 restarts the server with the highest number first, also where that one is healthy and another is not.
Then two of three servers can be down.
So in the apply that takes the roll back, set the partition to the number of servers, with `pulumi.com/skipAwait` beside it, and the StatefulSet restarts none by itself.
Where the hub has [`AccountGate`](#the-comparison-in-a-deploy), give its `rollPartition` the same number.
Then restart the servers by hand:

1. Delete the pod of the server that is not ready.
   Go on once it is ready and has the earlier file or level.
   On a hub with a layout step, it gets them only because the roll has not finished: after a finished roll, a pod below the partition comes back with the new ones.

2. Delete the pod of each other server that still has the new file or level, one at a time, and each once the others are ready.

3. Take the partition, `rollPartition` and `pulumi.com/skipAwait` out together.

Where every server is ready, or no other server has the new file or level, the StatefulSet may restart the servers by itself.

**Going back.** Apply the earlier configuration.
Where a server is not ready, first read "Taking a roll back while a server is not ready", above.
The earlier text has the earlier name, and the component takes over the ConfigMap that still has it, or makes it again.
A server that still runs that file does not restart.

**After a deploy that was cancelled or killed** while the servers restarted, Pulumi's record still holds the earlier file.
Without [`AccountGate`](#the-comparison-in-a-deploy), a deploy of the earlier file then passes and leaves the servers on the later one.
With it, that deploy fails and names the refresh.
It does not see a cut-off deploy that changed only a Pulumi transform of your stack.
So always go back in three steps:

1. Run `pulumi cancel` if the stack is still locked.
   A killed process leaves a state in a bucket locked.
2. Run `pulumi refresh --target '<URN of the StatefulSet>'`; `pulumi stack --show-urns` lists it.
   Without the single quotes, the shell takes a part of the URN for a variable.
   A refresh of the whole stack also takes in every other difference, in the middle of a repair.
3. Where a server is not ready and another one has the later file, deploy the earlier file by "Taking a roll back while a server is not ready", above.
   Otherwise deploy the earlier file.

A deploy that timed out needs neither: Pulumi has recorded what it wrote.
A deploy whose `partition` differs from the one in Pulumi's record needs no refresh either, because it writes the whole StatefulSet.

A server that never got ready on the later file goes back the same way.
In a held roll it stays on that file, also when its container restarts, while its number is below the partition.
Where no server with a higher number has the later file, lower the partition to its number, and the StatefulSet replaces its pod.
If Kubernetes leaves that pod in place, delete it: the next one starts with the earlier file.

**Old ConfigMaps stay.** Nothing deletes a `<name>-config-<hash>`, because a server that needs it could not start.
Delete one by hand when no pod and no ControllerRevision of the StatefulSet names it.
Pulumi makes one that is needed again.
If one that is still in use was deleted, run `pulumi refresh` and then deploy.
A deploy alone does not bring it back, and a server that restarts before that cannot start.
The two bring back only the file of the configuration that you deploy.
In a held roll, a server below the partition still needs the earlier file, and only a deploy of the earlier configuration brings that one back.

**After a destroy,** each `<name>-config-<hash>` stays too.
A new hub of the same name in that namespace takes over the one that holds its text.

`<name>-config` goes with the hub, unless a release that has the input `dropSharedAuthConf`, 22.2.0 or later, made the last deploy, on a hub without accounts too.
Pulumi then keeps that ConfigMap, and a new hub of the same name in that namespace fails on it.
So deploy once with a release without that input before you destroy such a hub, or delete `<name>-config` by hand after the destroy.

**A file by hand,** in a repair: use `kubectl apply --server-side`.
Without `--server-side`, `kubectl` writes the whole text into an annotation too, and Kubernetes refuses more than 256 KiB of annotations.

**The size.** Kubernetes takes at most 1 MiB in one ConfigMap.
The component refuses a larger file in the preview, with its size.
On a hub without a layout step, `nats.conf`, `auth.conf` and `recovery.conf` count together.

**The server's image.** NATS's own nats-server does not start with a file whose `accounts` block names `$G`.
With such a file, the component refuses a `natsImage` unless one of these says that its build takes the file:

- The tag beside the digest, `<version>-legion.<n>` or `<version>-legion.<n>.<m>`, is `2.15.4-legion.5` or a later one.
  A tag without `<m>` counts as `<m>` 0, so `2.15.4-legion.6.1` comes after `2.15.4-legion.6` and before `2.15.4-legion.7`.
  A repaired image needs only this tag, and no release of this module.
- `natsversion` lists the digest, for a build whose mark names `global-account-in-accounts`.
  This is for an image that the stack names by its digest alone.
  It can list only a build whose record says that it carries the LoadLastSeq fix ([Moving the hub's nats-server](#moving-the-hubs-nats-server)).
  For each other build, use the tag.

Kubernetes pulls by the digest, and nothing compares the tag with it.
So change both together.

### The login level

`loginLevel` sets which auth services may answer the hub's sign-ins: only a service that offers this
level. A level is a list of subjects, with the grants that are exempt from each. No client that signs
in at that level can publish on a subject of the list, except one with an exempt grant.
`packages/envoy/natslevel/records` holds the list of each level. Level 0 promises nothing. Without
`loginLevel` the hub's file names no level, and every auth service that has the login key answers, unless
[the judge's queue](#the-judges-queue) is on.

The `delivery-pull-requests` durable needs the current Dispatch grant.
Login level 5 guarantees that the other login grants cannot operate that durable.
To raise the hub to level 5, deploy the `envoy-infra` release that holds its record and each auth service that offers level 5 before applying the new hub setting.
A hub below level 5 can run the intake with the current Dispatch grant.
Its login policy can still admit an older auth service whose grants lack the durable's protections.

Login level 9 guarantees that only the listener grants and Dispatch's can publish on the controller subjects: the delivery service, the delivery permits and duplicates on the kept lane, and the marked expiries.
Each answer has only its responders as writers: only Dispatch's grant answers the delivery service and the cutover operator, only the grants of the listeners that relay a session answer an edge's claim, and only the listener grants that are not a host's answer a feed's intake and a question about a mailbox's floor.
Only the grants of the listeners that relay a session can publish a feed receipt: the listener beside Dispatch relays none.
An edge's grant may also publish its own claim and intake.
Only the cutover operator's grant may publish a request for a projection install to a Dispatch worker.
To raise the hub to level 9, deploy the `envoy-infra` release that holds its record and each auth service that offers level 9 before applying the new hub setting.

An auth service says which levels it offers in two places: in the name of its connection, as in `envoy-broker-callout levels=0-9`, and in its image's label `org.cybermonklabs.envoy.login-levels`.
The label also names the broker setting that a level needs.
An image without the label offers level 0 alone.
An auth service follows the hub without a restart of its own.
On each new connection it asks for the queue of each level that it offers, and keeps the one that the hub accepts.

The session watch's level is the first whose record denies `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.theorem-session-watch-wake`.
It is the level before it with the calls of the session watch's durable consumer added,
`theorem-session-watch-wake` on ENVOY_NOTIFICATIONS: its create, pull and acknowledgements are exempt for the `SessionWatch` grant alone,
and its delete, pause and reset for no grant.
An auth service that offers the session watch's level takes those calls from every other grant that it signs.
A hub at a lower level can still sign in an auth service that offers only lower levels, which does not take them,
so raise the hub to the session watch's level once every auth service that answers it offers that level.
The order in which the session watch goes live, this raise included, is in [the auth service's README](../../cmd/cipherd/README.md).

The watch's grant, `natsgrant.SessionWatch()`, is: create and read one named durable that filters `notifications.legion.wake`, plus a lookup of the private-projects list (STREAM.INFO and STREAM.MSG.GET on KV_envoy_private_projects), and nothing else.
The lookup is there because a session whose token lists a private project is not suspended until the watch can read that project's private wakes.
How the watch reads a key, and when its list is complete, is in [the auth service's README](../../cmd/cipherd/README.md).

**Before you raise the level,** check these:

- The pin of `envoy-infra` holds the record of the new level.
  The component refuses a level that its own release has no record of.

- `envoy-infra barrier-read` and the census parser read the level in that release, and the deployed census prints `census-files-v1`.
  A stack without the census or that line cannot pass the deployed-grant check.

- You can stay at the new level.
  **On a hub that has the stream ENVOY_NOTIFICATIONS, most steps down are closed for good.**
  That stream already captures subject families whose deny the lower level does not promise.
  "To lower the level", below, names the steps that stay open.
  A hub's first raise alone can be taken out of the file again, and only for a short time ("To take a first raise back", below).

**To raise the level:**

1. Roll out an auth service that offers the new level, on each deployment that answers this hub's sign-ins.
   Read `/connz?auth=1` on each server, and check the name of each of its connections.
   Any client can take such a name, so count only a connection whose `authorized_user` is the public NKey of the auth service.

   Where you hold the roll before its last server, as on each first raise, check also that at least one copy of the auth service is connected to that server.
   It stays connected there until that server restarts.
   If there is none, and the copies reach the hub at one Service address, restart one copy after another until one connects there.
   A copy with a list of addresses connects to the first that answers, so put that server first in the list of one copy.
   Otherwise all copies can end up on servers with the level, and a fault at that level then locks out every new sign-in.

2. Go on only while every server is ready, since a raise restarts the servers ([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)).
   On a first raise, hold the roll before its last server in the apply that sets the level ("A held roll" in [A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)), and follow the steps below.
   Once the last server has restarted, a first raise cannot be taken back.
   Set `loginLevel` to the new level and apply.
   The servers restart one after another.
   A sign-in that is under way on a server when it stops can fail, and succeeds when the client tries again.

3. Check that each server reports the new level at `/varz`, as `metadata."envoy-login-level"`.
   An auth service that does not offer the level answers nobody once the last server has restarted.

**When you hold the roll before its last server,** look at the auth service before you let that server restart.
The servers restart from the highest number down, so on a hub of three, the partition 1 holds before the last server, and 2 after the first.
A sign-in at a raised server does not show that the auth service works at the new level.
While another server has no level, an auth service that is connected to that other server signs the raised server's clients in too.
You can look after the first server or after the second.
After the second, a fault costs the restart of two servers.

The hold does not hold the file.
On a hub without a layout step, a held server that restarts by itself comes up with the level.
So keep the time between the servers short.

1. After the apply, read `metadata."envoy-login-level"` at `/varz` on each server.
   With `pulumi.com/skipAwait`, the deploy ends before any server has restarted.
   Go on once each server from the partition on is ready and reports the new level.

2. Find a copy that is connected to a raised server, at that server's `/connz?auth=1`.
   If you restarted a copy for this, read `/connz?auth=1` of the last server again.
   Go on only when a copy is still connected there.
   The copy at the raised server has to show all of these:

   - `broker_nats_callout_login_level` is the new level.

   - `broker_nats_callout_login_refused` is 0.

   - `broker_nats_callout_decisions_total` with `outcome="admitted"` rises.

   - Its log does not show `natscallout: answers that could not be sent`, since that metric also counts an answer whose sending failed.

3. Sign in at the raised server with each kind of login that the auth service gives.

4. Only then let the last server restart.
   From then on, a first raise cannot be taken back.

**To lower the level,** first check that nothing needs it. All of these must hold for each subject family
whose deny the lower level does not promise:

- No stored stream captures the family.
- The listener's own list of the subjects of ENVOY_NOTIFICATIONS does not hold it.
- No layout step of the hub needs the level.

For a level below the session watch's level, level 7, this must hold too: no auth service that answers the hub lists a `session-watch` entry in `BROKER_NATS_SERVICES`.
Below that level the hub can sign in an auth service without the kind, a release before legion-envoy 89.0.0, and the watch's durable loses its protection only where such an auth service answers; the checks of subject families do not see that.

On a hub that has ENVOY_NOTIFICATIONS, the check always fails for a step from level 4 or higher to a level below 4, for a step from level 9 to a level below 9 and for a step from any level to 0.
A step from level 9 to a level below it fails because the stream captures the kept lane's delivery permits and duplicates, whose denies no level below 9 promises.
Never take one there.
A step over several levels has the conditions and the costs of each step between them.
From level 8 to 7 it passes, since both deny the same subjects.
Below level 8 an auth service of an earlier release can answer a sign-in again.
It refuses the topology step the consumer `catchup-old-mail`, and the read service each of its consumers.
From level 7 to 6 it passes where no auth service lists a `session-watch` entry and no stored stream captures the subjects of the session watch's durable: level 6 lacks only the denies of that durable.
From level 6 to 5 it passes: level 5 lacks only the denies of fan-out's 24 readers.
From level 6 or 5 to 4 it passes too: level 4 also lacks the denies of Dispatch's consumer `delivery-pull-requests`.
Take a step from level 6 or higher to a level below 6 only while no fan-out service runs, since a client that signs in at a lower level may pull a reader's messages.
From level 3 to 2 it passes, since both deny the same subjects.
From level 3 or 2 to 1 it fails once the hub holds `envoy_role_leases`, `envoy_role_succession`, `envoy_role_outcomes` or `envoy_role_groups`, the four stores whose keys level 2 denies and level 1 does not.
Where the check passes, look at the servers before you apply.
Where a server is not ready and another one has the higher level, lower the level by "Taking a roll back while a server is not ready" in [A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart).
Otherwise set `loginLevel` to the lower level, `0` at the lowest, and apply.
In that apply, where a roll is held, take the partition and `pulumi.com/skipAwait` out too.
Do not end the hold before it: that restarts the last server at the higher level, and a fault of the auth service at that level then locks out every new sign-in.
Wait until each server from the old partition on is ready and reports the lower level.
A server below it still reports the higher level if it restarted by itself during the hold.
Restart each such server by hand after that wait, one at a time, and each once the others are ready.
Each server must report the lower level before you move an auth service to a release that does not offer the higher one.
Never unset it, except to take a first raise back.
A file with no level lets in every auth service, those from before the levels included, and the component cannot see that the hub had a level.

**To take a first raise back,** take `loginLevel` out of the configuration again.
A first raise is one from a file without a level.
This way is open once the raise's deploy has ended, and only while at least one server still reports no level.
By then, no check that asks for the level can have passed.
It needs the operator's word, and it is open on a hub that has ENVOY_NOTIFICATIONS too.
If the raise also turned `loginJudge` on, take both out: a server that has neither refuses a file with one of them until it restarts.

Until no server reports the level, move no auth service to a release that does not offer it.

1. Read `metadata."envoy-login-level"` at `/varz` on each server.
   The partition of a held roll is no evidence, since a server below it that restarted by itself can have the level ("A held roll" in [A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)).
   Where every server reports the level, this way is closed.

2. Take `loginLevel` out of the configuration, and do not set it to 0: a server without a level refuses that file until it restarts.
   If you did set it to 0, take the line out now: such a server accepts the file without it at once.
   Where a server is not ready and another one has the level, apply by "Taking a roll back while a server is not ready" in [A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart), in place of the rest of this step and the steps below.
   Otherwise leave the partition as it is, and apply.

3. Wait until that apply has restarted its servers.
   It changes the pod template, so the StatefulSet restarts each server from the partition on by itself, one after another.
   With `pulumi.com/skipAwait`, the deploy ends before that, and all servers can be ready although the first restart has not begun.
   `kubectl rollout status` is no help here: the held servers already have this pod template, so it can end before the first restart.
   Wait until each server from the partition on is ready and reports no level at `/varz`.
   Restart no server by hand before that: it can stop beside one that the StatefulSet restarts, and then two of three servers are down.

4. Read each server again.
   Restart each server that still reports the level, one at a time, and each once the others are ready.
   A reload does not take the level away.

There are two ways to restart such a server:

- Delete its pod, where your account may do that.

- Deploy once more with a change of the pod template, and with the partition at that server's number.
  This also restarts each server with a higher number.

Once no server reports the level, take the partition and `pulumi.com/skipAwait` out together.
After the second way, this restarts the servers below the partition too, one after another.

**What is normal in the servers' logs.** Neither of these lines is a fault:

- A permissions violation for a subscription to `$SYS.REQ.USER.AUTH` with the queue `envoy-auth-none`, or
  with the queue of another level, at each new connection of an auth service. The service asks for
  every queue at once, and a hub that has a level accepts one of them. So does a hub without a level
  whose `users` declare the service's entry with the queue `envoy-auth`, or that has the judge's queue. So such a line does not show
  that the hub has a level.
- `Authorization callout user "envoy-login-level-<n>" not valid`, at each accepted reload. The hub's file
  carries the level as a name in `auth_users`, so that nats-server refuses a reload that changes the
  level. The name admits nobody. A hub with the judge's queue writes the same line for `envoy-login-judge`.

A server takes a new level only when it starts. While a change of the level rolls out, a server that
has not restarted refuses the new file with `config reload not supported for AuthCallout`. It keeps the old
level, and every other old value of the file, until it restarts.

**If the auth service cannot answer after a raise,** new sign-ins fail, and a client that is signed in stays so for 15 minutes at most.
`broker_nats_callout_login_refused` is 1 on each broker pod that the hub refuses.
While a server still reports no level after the hub's first raise, you can take that raise back, as above.
Otherwise take the first of these ways that applies:

1. Take the auth service back to a release that still offers the level.
   This is one apply, and the hub does not change.

2. Where no such release exists, and "To lower the level" above leaves the step open, lower the level.
   This way begins with the hub alone, since an auth service that offers the lower level too follows the hub.
   Take the auth service back after that only if its release does not offer the lower level.
   Sign-ins then fail until this second apply.
   Below the session watch's level the check needs no `session-watch` entry, so stop the watch and remove its entry first.
   A release from before the kind also refuses the whole of `BROKER_NATS_SERVICES` and does not start while the entry is there.

3. Otherwise repair the fault in a new release of the auth service, and deploy that release.

**Which release may be restored.** On a hub that has a level above 0, restore no auth service whose
image lacks the label `org.cybermonklabs.envoy.login-levels`, or whose label does not name the level. A release
from before the label turns ready on such a hub and answers nobody. A release with the label that the
hub refuses does not turn ready, so its rollout stops at the first pod.

**A new login key,** the `nkey` of the entry that `authCallout.serviceUser` names, goes into the hub's
file first, in a deploy of its own. The auth service presents it in the next deploy. The hub refuses a
key that its file lacks, and a new broker pod whose key the hub refuses does not turn ready. A
hub with a `loginLevel` or the judge's queue takes one login key at a time. So once the last server has restarted with the
new key, new sign-ins fail until the auth service presents it. To change the login user, change the
`nkey` of its entry, and do not move `serviceUser` to another entry: a running server takes that change
from its file at once, and the other servers do not hear that it left the auth service's queue, so some of
their sign-ins fail until they restart.

### The judge's queue

`loginJudge` lets a second program see each sign-in while the auth service goes on answering.
So a new way to decide who gets in can be compared with the one in use before it answers anybody.
It is off by default.

The second program, the judge, signs in with the login user's key and listens on `$SYS.REQ.USER.AUTH` in the queue `envoy-auth-judge`.
For each new connection, the servers ask one member of the auth service's queue and one of the judge's.
They ask neither about a client whose key stands in `auth_users`.
**The hub does not keep the judge from answering.**
It has every right of the login user, so its own program must never answer.

With `loginJudge`, the hub's file says two more things:

- The login user may listen in the auth service's queue and in the judge's, and in no other.
  On a hub without a level, the auth service's queue is `envoy-auth`.

- `auth_users` ends with the name `envoy-login-judge`.
  The name admits nobody.
  It makes nats-server refuse a reload that turns the judge's queue on or off.

**Before you turn it on,** check these:

- On a hub without a level, every auth service that answers the hub listens in the queue `envoy-auth`.
  `/connz?subs=detail` on each server shows the queue as `qgroup`.
  Without the judge's queue such a hub may let an auth service listen in any queue, or in none.
  With it, that service hears nothing, and no client can sign in.

- Each tool that reads the hub's file is of a release that knows the judge's queue.
  On a hub with a level, an older `envoy-infra barrier-read` or `envoy-infra step-read` refuses the file.
  An older `legacy-subjects-gate.sh` answers `UNKNOWN`, and its gate stays shut.

**To turn it on or off,** set `loginJudge` and apply.
The servers restart one after another, as they do for a level.
A server that has not restarted refuses the new file with `config reload not supported for AuthCallout` and keeps the old one.
A judge at a server with the queue also hears of the clients of the other servers.
On a hub with a level, a judge can listen only at a server that has restarted with the queue.
On a hub without one, it may also be able to listen while `loginJudge` is off, so stop the judge itself to be rid of it.

**To see it on a running server,** find out which file the server runs:

- On a hub with a level or an account layout, `metadata."envoy-file"` at `/varz` names the ConfigMap and the hash of that file.
- On any other hub, each pod whose annotation `envoy-infra.sjawhar.dev/auth-callout` has the new value runs the new file.

The log does not show it after a start: nats-server writes `Authorization callout user "envoy-login-judge" not valid` only when it accepts a reload.
`/connz?auth=1&subs=detail` shows each judge that is connected, by the login user's public key and the queue.

Before you go back to a release of `envoy-infra` without `loginJudge`, turn it off and let the servers restart.

### Closing the servers while lost stores are copied back

An administrator can close a hub's three servers for everybody else, copy stores back, and open them again.
No deploy is needed, and the number of servers stays 3.

- **The recovery file** stands beside the normal one and has its cluster, its JetStream settings and the names of its accounts.
  Clients use port 4322, and the administrator alone signs in: as `administrator` on a hub without accounts, and as `administrator-<ACCOUNT>` in each account that holds a store.
  The administrator has every right there.
  The auth callout and the WebSocket are off, and no account reaches another one.

- **The switch** is the ConfigMap `<name>-recovery`.
  A deploy makes it empty and never changes what stands in it.
  While its entry `administrator` is there, no pod starts NATS with the normal file.
  A server starts with the recovery file where the entry holds the bcrypt hash of a secret.
  Where it is empty, plain text or unreadable, the server does not start NATS, and looks again every 5 seconds.
  A server that the entry `wait` names does the same, and so does each server while that entry cannot be read.

A pod reads the switch when it starts, in its container `recovery-switch`, and the log of that container says what it does.
It takes the normal file only where the entry `administrator` or the whole ConfigMap is absent.
A change of the switch alone restarts nothing, and a server that waits sees it within about two minutes.
Where only the container `nats` of a pod restarts, it starts with the file that the pod chose when it started, so closing and opening the servers takes new pods.
No Service names port 4322, so each address of the hub refuses its clients during a recovery.

While the servers run the recovery file, no session can ask for its mail.
With the listener's defaults, the servers remove the sessions' consumers 2 hours and 21 minutes after they started with that file (`InactiveThresholdFor` in `internal/bus/session_consumers.go`), and each session then goes on from the place that it names when it registers again.

Set the names, and make a secret for this recovery alone.
The last command prints the hash, which begins with `$2y$`:

```sh
namespace=<namespace>
hub=<name>
secret="$(openssl rand -hex 32)"
hash="$(htpasswd -niBC 11 administrator <<<"${secret:?}" | sed -n 's/^administrator://p')"
echo "${hash:?}"
```

Define `stores`, which prints what each server holds.
A line gives the account, the store, its messages, its first and last number, and the server:

```sh
stores() {
  for pod in "${hub:?}"-{0,1,2}; do
    kubectl -n "${namespace:?}" exec "$pod" -c reloader -- wget -qO- 'http://127.0.0.1:8222/jsz?accounts=true&streams=true' |
      jq -r --arg pod "$pod" '.account_details[]? | .name as $account | .stream_detail[]?
        | [$account, .name, .state.messages, .state.first_seq, .state.last_seq, $pod] | @tsv'
  done | sort
}
```

In a new terminal, set `namespace` and `hub`, and define `stores` again.
Where the secret is gone, make another one, and begin again with step 1.

#### Before step 1: save what each server holds

Step 1 stops all three servers, so do this while one still answers:

```sh
stores | tee stores-before.txt
```

A server that gives no answer has no line there, and neither has a store that is lost already.
The metrics have what each server held last: `nats_stream_total_messages`, `nats_stream_first_seq` and `nats_stream_last_seq` ([Metrics and alerts](#metrics-and-alerts)).
Read them at the last time when all three servers still reported every store, and save them beside the list.

#### Before step 1: check that each pod comes back with the switch

The partition has to be 0, the StatefulSet's two revisions equal, and the container in each of the three pods.
Go on only if both commands print `true`:

```sh
kubectl -n "${namespace:?}" get statefulset "${hub:?}" -o json | jq '
  (.spec.updateStrategy.rollingUpdate.partition // 0) == 0
  and .status.observedGeneration == .metadata.generation
  and .status.currentRevision == .status.updateRevision'
kubectl -n "${namespace:?}" get pod "${hub:?}"-{0,1,2} -o json | jq '
  [.items[] | select(any(.spec.initContainers[]?; .name == "recovery-switch"))] | length == 3'
```

Until step 5 is done, deploy no release of `envoy-infra` whose pods lack that container, since they start with the normal file.

#### Step 1: stop all three servers

Write both entries in one command, then delete the pods:

```sh
kubectl -n "${namespace:?}" patch configmap "${hub:?}-recovery" --type merge \
  -p "{\"data\": {\"administrator\": \"${hash:?}\", \"wait\": \"${hub:?}-0 ${hub:?}-1 ${hub:?}-2\"}}" &&
  kubectl -n "${namespace:?}" delete pod "${hub:?}"-{0,1,2}
```

Then read what each server says:

```sh
for pod in "${hub:?}"-{0,1,2}; do kubectl -n "${namespace:?}" logs "$pod" -c recovery-switch --tail=1; done
```

Go on when each server whose disk still mounts says that `wait` names it.
Where one says that it starts with the normal file, delete its pod again.
Where one says that its entry `administrator` is no bcrypt hash, make the hash again, and repeat this step.

A server whose disk is gone writes no line here, and has no snapshot in step 2.
Kubernetes mounts every volume of a pod before it starts the pod's first container, so `recovery-switch` cannot run without the disk.
That server lacks messages, and gets a new disk before it starts in step 3.

#### Step 2: take a snapshot of each disk

```sh
taken="$(date -u +%Y%m%d-%H%M)"
for pod in "${hub:?}"-{0,1,2}; do
  volume="$(kubectl -n "${namespace:?}" get pvc "${hub:?}-js-$pod" -o jsonpath='{.spec.volumeName}')"
  [ -n "$volume" ] && disk="$(kubectl get pv "$volume" -o jsonpath='{.spec.csi.volumeHandle}')" && [ -n "$disk" ] ||
    { echo "$pod: NO SNAPSHOT, its claim names no disk"; continue; }
  gcloud compute snapshots create "$pod-${taken:?}" --source-disk="https://www.googleapis.com/compute/v1/$disk"
done
```

Then look at them:

```sh
for pod in "${hub:?}"-{0,1,2}; do gcloud compute snapshots describe "$pod-${taken:?}" --format='value(name, status)'; done
```

Go on only when it prints a snapshot for each server whose disk still mounts, each of them `READY`.

#### Step 3: start the servers with the recovery file

First find out which servers lack messages, from what you saved before step 1.
A server lacks messages where another server still has some of a store that it does not have.

- For a server that was killed or got a new disk, equal numbers prove nothing.
  `envoy-cluster/docs/hub-fault/hub-fault.md` in the deployment repository says when to believe its disk, under "When a server counts as trusted".

- If nobody can tell, the server counts as one that lacks messages.

- A store that is lost on all three servers is the case that this guide is for.
  No server has more of it than another one, so it holds nothing up: go on, and step 4 copies it back.

- Where two servers lack messages that the third one still has, change nothing in `wait`, and leave the hub closed until the person whom `hub-fault.md` calls the approver says yes.
  Neither of the two may start with its old disk, also where the copy has those messages.
  On that yes, bring them back one after the other, as [below](#where-two-servers-lack-messages).

Where no server lacks messages, empty `wait`:

```sh
kubectl -n "${namespace:?}" patch configmap "${hub:?}-recovery" --type merge -p '{"data": {"wait": ""}}'
```

Where one server does, leave its name in `wait`:

```sh
lacking=<name>-<number>
kubectl -n "${namespace:?}" patch configmap "${hub:?}-recovery" --type merge -p "{\"data\": {\"wait\": \"${lacking:?}\"}}"
```

Then give that server a new disk, as `hub-fault.md` says under "Give one server a new disk".
It gives no answer while it waits, so the check `hub-copies` before the delete needs its form with `-gone`.
Empty `wait` as soon as it has the disk: it starts then, and fills the disk from the other two.

Where two do, go through the next part.

Read the three logs again as in step 1.
Go on when each of the three says that it starts with the recovery file, and each pod is ready.

<a id="where-two-servers-lack-messages"></a>

##### Where two servers lack messages

The order decides here.
The full server must have written its list of stores to its disk before the second empty one starts.
Until then an empty server can become the leader of a store, and the store begins again without its messages.

Get the yes for both disks before the full server starts.
It is a yes against the ban in `hub-fault.md`, which allows no new disk while another server is not whole, so the person whom its part "Before you say yes to a new disk" names gives it.
Tell that person first what goes with each of the two disks:

- Compare the server's lines in `stores-before.txt` with those of the full one.
  Name each store that only this server has, and each store in which its last number is higher.

- For a server without lines there, say that nobody can tell.

Name the three servers, and define `ask`, which reads a server's own port:

```sh
full=<name>-<number>
first=<name>-<number>
second=<name>-<number>
ask() { kubectl -n "${namespace:?}" exec "${1:?}" -c reloader -- wget -qO- "http://127.0.0.1:8222/$2"; }
```

1. Leave the names of the two in `wait`.
   The full server then starts alone, with the recovery file:

   ```sh
   kubectl -n "${namespace:?}" patch configmap "${hub:?}-recovery" --type merge -p "{\"data\": {\"wait\": \"${first:?} ${second:?}\"}}"
   ```

   When the first command below prints `"status":"ok"`, save what it holds:

   ```sh
   ask "${full:?}" 'healthz?js-enabled-only=true'
   ask "${full:?}" 'jsz?accounts=true&streams=true&consumers=true' >stores-full.json
   stores | tee stores-full.txt
   ```

   The two that wait give `stores` no answer.

2. Give the first one a new disk.
   Of the procedure "Give one server a new disk" in `hub-fault.md`, do only this, because the rest needs servers that run:

   - Its step 2, which keeps the old volume.
     Stop where the line that it prints does not begin with `Retain`.

   - The two deletes of its step 3, without the check `hub-copies` before them, which cannot pass here.

   - Its step 4, which shows the new volume and gives it its size.

   Delete only when the yes names this server, and the snapshot of its disk that you took in step 2 of this page is `READY`.
   A disk that no longer mounts has no snapshot, and then the record of the yes says so.

   When the server has its new disk, take its name alone out of `wait`:

   ```sh
   kubectl -n "${namespace:?}" patch configmap "${hub:?}-recovery" --type merge -p "{\"data\": {\"wait\": \"${second:?}\"}}"
   ```

3. Wait until the log of the first one says that it starts with the recovery file.
   Then read the full server:

   ```sh
   ask "${full:?}" 'healthz?js-enabled-only=true'
   ask "${full:?}" jsz | jq -c '.meta_cluster.snapshot | {pending_entries, pending_size}'
   ```

   `pending_entries` counts the records in its log that its last snapshot of the servers' own group does not hold, and `pending_size` is their size in bytes.
   Go on when it answers `"status":"ok"` and one of these is true:

   - `pending_entries` is 0.

   - `pending_entries` is 1 and has not changed for two minutes, and the `pending_size` beside it is under 200.
     Such a record is the handover of the lead, which the leading server wrote when the three stopped.

   The more stores the hub has, the longer this takes.
   In every other case, do not start the second one, leave the hub closed, and ask the approver.
   Ask the approver too, whatever the numbers are, where the full server crashed or was killed before step 1 or in it.
   Tell them both numbers, and how long they have not changed.
   A larger record can be a change that the servers never confirmed, and the hub carries it out once all three run.
   In tests, stores were lost with 15, 19 and 21 records.

   Kubernetes restarts the full server when 90 minutes have passed since its start and the second one has not started yet.
   After such a restart, do this step again.

4. Give the second one a new disk in the same way, under the same conditions, and then empty `wait`.

5. Wait until each of the three answers `"status":"ok"` without the parameter, which a server does not while it still copies:

   ```sh
   for pod in "${hub:?}"-{0,1,2}; do ask "$pod" healthz; done
   ```

   Then compare them with what the full server held:

   ```sh
   stores
   ```

   For each store, each line must have the numbers of `stores-full.txt`.

If the full server dies while the other two still copy from it, messages can be lost.
This comparison shows it, and the snapshot of the full server's disk from step 2 still has them.

#### Step 4: copy the stores back

First check that no server has a connection (`num_connections` is 0):

```sh
for pod in "${hub:?}"-{0,1,2}; do
  kubectl -n "${namespace:?}" exec "$pod" -c reloader -- wget -qO- 'http://127.0.0.1:8222/connz?auth=true'
done
```

Make the secret that the copy signs in with:

```sh
kubectl create secret generic "${hub:?}-recovery-login" --from-literal=secret="${secret:?}" --dry-run=client -o yaml |
  kubectl -n "${namespace:?}" apply -f -
```

The command replaces the secret of an earlier attempt.

Then run one Job for each account that holds a store, one after another.
Its command copies the account's stores back.
Then it compares the messages, the first and the last number of each store on all three servers with those of the copy, and ends with an error until they are equal.
No release has this command yet.

Name the account's user, which is `administrator` on a hub without accounts:

```sh
user=administrator-<ACCOUNT>
```

Start the Job, and wait until it prints `Complete` or `Failed`.
Each attempt gets a Job with a name of its own.
The NetworkPolicy lets only a pod of the hub's namespace with this label reach port 4322:

```sh
job="$(kubectl create -o name -f - <<EOF
apiVersion: batch/v1
kind: Job
metadata: {generateName: ${hub:?}-recovery-, namespace: ${namespace:?}}
spec:
  backoffLimit: 0
  template:
    metadata:
      labels: {envoy-infra.sjawhar.dev/recovery: ${hub:?}}
    spec:
      restartPolicy: Never
      containers:
        - name: recovery
          image: <image>
          command: [<command>]
          env:
            - {name: NATS_URL, value: "nats://${hub:?}-0.${hub:?}-headless.${namespace:?}.svc.cluster.local.:4322"}
            - {name: NATS_USER, value: ${user:?}}
            - name: NATS_PASSWORD
              valueFrom: {secretKeyRef: {name: ${hub:?}-recovery-login, key: secret}}
EOF
)"
echo "${job:?}" && until kubectl -n "${namespace:?}" get "$job" -o jsonpath='{.status.conditions[*].type}' | grep -oE 'Complete|Failed'; do sleep 10; done
```

The address is a full name with a dot at its end, so that no search of the cluster's DNS can lead to a Service of the same name in another namespace, whose owner would get the secret.

While it runs, the lists of connections show no `authorized_user` but the administrator's.

After `Failed`, read why, delete that Job, and start the copy for this account again:

```sh
kubectl -n "${namespace:?}" logs "${job:?}"
kubectl -n "${namespace:?}" delete "${job:?}"
```

When the Job of every account is complete, count the servers that hold the same:

```sh
stores | cut -f1-5 | sort | uniq -c
```

Until each of these is true, the hub stays closed:

- Every store has exactly one line, those from before step 1 and those that were copied back.

- Each line begins with the number of copies that the store keeps, which is 3 for most stores.

- The numbers of a store that was copied back are those of the copy.

- The numbers of every other store are those in `stores-before.txt` of a server that lacked no messages.
  The last number may be higher, because clients could write until step 1.
  In a store that removes old messages, the first number may be higher and the messages fewer.

That the servers agree with each other proves nothing alone: three empty servers agree too.

NATS calls a restore done as soon as one server has the messages.
If the servers restart before the other two have them, for example in a deploy, an empty one can become the leader, and the hub loses the restored messages again.
The copy still has them, and the comparison with its numbers shows it: start the copy for that account again.

#### Step 5: open the hub

Empty the switch, delete the pods, and delete the secret:

```sh
kubectl -n "${namespace:?}" patch configmap "${hub:?}-recovery" --type merge -p '{"data": null}' &&
  kubectl -n "${namespace:?}" delete pod "${hub:?}"-{0,1,2}
kubectl -n "${namespace:?}" delete secret "${hub:?}-recovery-login"
```

Read the three logs again as in step 1.
The hub is open when each of the three says that it starts with the normal file.
Where one says that it starts with the recovery file, or that it waits, delete its pod again.
A server tells its client port at `/varz`, which the metrics give as `nats_varz_port`.
4322 there is a server that still runs the recovery file.

Right after the opening, run the Job of `envoy-infra topology apply` once more, with the `--set` that it has on this hub.
A store that was copied back can lack its consumers, and the Job makes each declared one that is missing.
Without `catchup-old-mail`, the reader of `ENVOY_MAILBOXES`, a session can wait for its old mail without an end, though no mail is lost, and the read service logs an ERROR with the case `reader_silent`.
The Job makes that reader only with `--set native` or `--set one`.
It cannot run before the opening, since the closed servers refuse its login, and it must not run at the same time as a recovery.

#### To give up after step 1 or 2

Giving up starts the servers with the normal file.
So it is allowed only while at most one server lacks messages, and step 3 says how to find that out.
Where two do, leave the hub closed, and bring both back as [step 3 says for that case](#where-two-servers-lack-messages).
Then no server lacks messages, and step 5 opens the hub.

Where no server lacks messages, empty the switch:

```sh
kubectl -n "${namespace:?}" patch configmap "${hub:?}-recovery" --type merge -p '{"data": null}'
```

The servers that wait then start with the normal file by themselves, and say so.

Where one server lacks messages, do not empty the switch yet: that server would start with its old disk, and could become the leader of a store whose messages it lacks.
Take out `administrator` alone, and leave that server's name in `wait`, in one command:

```sh
lacking=<name>-<number>
kubectl -n "${namespace:?}" patch configmap "${hub:?}-recovery" --type merge -p "{\"data\": {\"administrator\": null, \"wait\": \"${lacking:?}\"}}"
```

The other two then start with the normal file, and the hub is open.
Give the third one a new disk in the same way as in step 3.
Empty the switch as soon as it has the disk, with the command above: it starts then, and fills the disk from the other two.
A server whose name is left in `wait` waits for ever when it restarts later.

<a id="two-ports-guarded-by-the-networkpolicy-alone"></a>

### Two ports, guarded by the NetworkPolicy alone unless `routeAuthorization` has reached `authorization`

Without `routeAuthorization`, the servers' routes carry no credential: any process that reaches a
hub pod's port 6222 can join the cluster as a server. The NetworkPolicy `<n>` admits 6222 from the
hub pods alone, and that is then the routes' only guard. A NetworkPolicy cannot fence a pod's own
node, so [Route authorization](#route-authorization) adds a credential, which fences a process that
can connect to 6222 and not one with access to a node's network namespace or its traffic, nor one
that joined as a route before `authorization` applied (see that section).

Beside a callout, the routes keep their own ping. The top-level `ping_interval` of 20 s the callout
adds to `auth.conf` would also govern the routes, since a route reads `cluster.ping_interval` and
falls back to the top-level value (`client.go:5957-5964`, `:6042-6049`, `:7124`). A route is pinged
on every tick whether or not it carries traffic (`:5968-5970`), and a PING queues behind pending
data. So a route whose queue takes longer than 2 to 3 intervals to drain is closed as stale and
loses what is in transit. At a 3 s interval the measured route lost 30 of 40 MB. The AWS cluster
writes `ping_interval: "30s"` and `ping_max: 2` in the NATS `cluster` block. GKE writes the same fields
through `config.cluster.merge` when a callout is configured. Without a callout, these are the
effective defaults: the 2-minute interval capped at `routeMaxPingInterval`, 30 s (`server/route.go:144`,
`:152`; `client.go:6005-6010`), and the default `ping_max` of 2 (`const.go:123`;
`client.go:5983-5986`). Client
connections use the callout's 20 s ping. `gcp:NatsHub` and an AWS standalone member have no routes.
`gcp/clusteredhub_ping_live_test.go` connects two servers through a proxy limited to 0.4 MB/s. The
sending server uses a top-level ping of 1 s and `ping_max` of 3. With the route settings, a 4 MiB
burst crosses before the server closes the route as stale. Without them, a server closes the route
during a 32 MiB burst that needs 84 s to cross.

The session listener's `/v1` on 9020 is the second port a policy guards. Declared as
`tailnet.listener` with no `clientNamespaces`, that listener carries
`ENVOY_API_ALLOW_UNAUTHENTICATED=1` and no `ENVOY_API_TOKEN`, and the component takes no token
input for it, so its `/v1` answers with no credential at all. The NetworkPolicy `<n>-listener`
then admits TCP 9020 from the tailnet hosts' pods alone, and that is what keeps every other pod of
the cluster off `/v1`. A listener declared as the hub's own `listener`, or given
`clientNamespaces`, is admitted to by the pods of those namespaces as well, and requires each
caller's projected ServiceAccount token instead of the flag, so the policy is not its only guard
([The session listener](#the-session-listener)).

The policy `<n>` also admits port 4322, where a server listens only during a recovery, from the pods that carry the recovery's label ([Closing the servers while lost stores are copied back](#closing-the-servers-while-lost-stores-are-copied-back)).

Both guards need a cluster that enforces NetworkPolicy, as GKE Autopilot does with GKE Dataplane
V2. A cluster whose network plugin does not enforce it accepts both objects and admits every
caller, and the deployment looks healthy either way. The two policies' rules are pinned by the
unit tests (`TestClusteredNatsHubNetworkPolicy` and `TestClusteredNatsHubListenerNetworkPolicy`);
the local cluster test runs its three servers on loopback with no policy at all, so it proves the
routes and the rendered configuration, never the policy's enforcement, which is the cluster's.

### Route authorization

`routeAuthorization` gives the routes a credential: the user `route` and a password the component
names by reference and never reads, the key `secretKey` of the existing Secret `secretName` in
`namespace`. The nats container takes it as `NATS_ROUTE_PASSWORD`, from a `secretKeyRef`, and
`NATS_ROUTE_URLS`, the three pods' route URLs with `$(NATS_ROUTE_PASSWORD)` as each URL's
password, which Kubernetes expands since the password's variable comes first in the container's
env. `nats.conf` names only the variables, as `$NATS_ROUTE_URLS` and `$NATS_ROUTE_PASSWORD`, so
the ConfigMap never holds the credential. The chart's own `config.cluster.routeURLs.user` and
`password` are not used: the chart writes them into `nats.conf` as literals.

`stage` is how far the rollout has gone, and each stage is one apply after the one before it has
finished:

| Stage | What the chart renders | What the apply does |
| --- | --- | --- |
| `env` | The two variables in the nats container. `nats.conf` is as without `routeAuthorization`. | Rolls the pods, one at a time; no route changes. |
| `routes` | Also `routes: $NATS_ROUTE_URLS` in the `cluster` block. | The reloader applies it: each server presents the credential on the routes it opens. |
| `authorization` | Also `authorization { user: "route", password: $NATS_ROUTE_PASSWORD }` in the `cluster` block. | The reloader applies it: each server refuses a route that does not present the credential. |

**On a hub with a layout step, no stage is a reload.** Each stage restarts the servers one after
another, which drops each server's clients
([A file with accounts comes by a restart](#a-file-with-accounts-comes-by-a-restart)). Each server's
log then begins after `env`, so `routes record` and `routes check`, below, refuse such a hub, and no
other command judges a password there. So give such a hub the stage `authorization` in its first
deploy: each server then starts with the password and refuses a route without it from its first
start, so no earlier stage has to come before it. What this section says of a reload holds on a hub
without a layout step.

The component renders no TLS for the cluster, so NATS sends each route URL's password unencrypted,
on every route a server opens. The route URLs name the pods by their headless Service, by the
absolute name `<n>-<i>.<n>-headless.<namespace>.svc.cluster.local.:6222` with the trailing dot,
which resolves to the pods' internal IPs and nothing else: a relative name that failed while a
pod is re-created would go down the resolver's search list to `<n>-<i>.<n>-headless.svc.cluster.local`,
Service `<n>-<i>` of a namespace named `<n>-headless`, and a route sends its credential before it
reads its peer's INFO (`server/route.go:2087-2094`). The address a server
gossips to its peers for another server is the one it saw on that server's connection, its pod IP
(nats-server 2.15.1 `server/route.go:859-871`), so the hub's own servers never send the password
outside the cluster's VPC. `noAdvertise` is no part of that: it only keeps the cluster's addresses
from clients (`opts.go:6338`, `route.go:737`, `:2794`). The one exception is a process that joined
as a route before `authorization` applied, below: it can name any address, and a server dials it
with the password. Between nodes, the route traffic has only Google's default VPC encryption, with
Google-held keys, and neither NATS nor GKE adds any: VM-to-VM connections inside Google's
production network are integrity-protected and encrypted
([Encryption in transit](https://cloud.google.com/docs/security/encryption-in-transit), "Google
Cloud virtual network authentication and encryption"). On each node the password is in clear, so
the residual is node-level: a process with access to a node's network namespace or its traffic,
which can read the password and then join as a route, and the infrastructure provider. The
credential fences a process that can connect to port 6222, and not that one. Route TLS fences
both, and it is this residual's fix. Its cost is a CA and per-server
certificates, new component inputs, the `tls://` switch and a staged rollout: the chart has the
switch (`config.cluster.tls`, a `secretName` holding `tls.crt` and `tls.key`, and `tlsCA` for the
CA that verifies a peer), but the component exposes none of it and mints no certificate, and a
route URL of `tls://` replaces `nats://` in `NATS_ROUTE_URLS` when it is on.

The order holds because nats-server reads a variable of `nats.conf` from its own environment at
each load. A `nats.conf` that names `$NATS_ROUTE_URLS` before the container holds it fails every
reload (`variable reference for 'NATS_ROUTE_URLS' on line … can not be found`), a later users
change's included, and a pod that restarts on it exits 1. So `env` is complete on every pod before
`routes`, and every server opens its routes with the credential before `authorization` refuses a
route without one. Measured on three local servers of nats-server 2.15.1, a three-copy stream
written every 20 ms throughout, the `routes` reloads and then the `authorization` reloads, one
server at a time 20 s apart, split no mesh and lost no acknowledged write.

On a hub that also runs an `authCallout`, the `routes` and `authorization` reloads keep every
connection the auth service admitted. They change only `nats.conf`'s `cluster` block, which holds
no callout input, and nats-server 2.15.4 closes a callout connection on a reload only when its
account is gone, or when the reload changes a callout input (`server/reload.go:2702-2704`,
`:3192-3199`, `:3228-3266`); every other callout connection keeps the grant it was given, and every
static user whose entry is unchanged keeps its connection
([A reload, not a replacement](#a-reload-not-a-replacement) lists the callout inputs). A reload
that changes the `auth_callout` block itself is refused instead
(`config reload not supported for AuthCallout`).

So of the three stages only `env` reconnects clients: it rolls the pods one at a time, which drops
each pod's clients as it restarts it, and each callout client reconnects through the auth service.
`routes` and `authorization` are each one reload per server, when that server's reloader sees the
new file, and reconnect no client. The auth service must be answering before `env`'s roll: a
reconnecting client is admitted again only if the callout answers within the hub's budget (the
authorization timeout, explicitly 2 s, within which the service answers in 1.5 s, above), so if the
service is down when `env` restarts a pod, every callout session of that pod stays closed until it
answers. The stage order does not change. A rollout that runs before the callout is turned on still
reconnects every client at `env`, as any roll does. A reload that does close callout connections,
such as one that changes the server tags alone, closes only that server's own
(`server/reload.go:3058-3068`), so on the three-server hub such a client can reconnect through the
hub's client Service to a server that has not reloaded yet and be closed there too: up to one
reconnect per server for each such change. This count is read from the nats-server source and the
hub's three-server layout, not measured on three servers.

A reload closes only the routes the server accepted that now fail the credential check, never one
it opened itself (nats-server 2.15.4 `server/reload.go:3148-3157`, `route.go:2490-2560`). So a
process that joined as a route during `env` or `routes` keeps the routes the hub's servers opened
to it, and once `authorization` applies it can read the password: it sends one INFO naming another
server with `auth_required: true`, and the server that reads it dials that address as an implicit
route with the user `route` and the route password (`route.go:706-717`, `:1102-1104`). Measured on local
servers of nats-server 2.15.1 in this change's review: after the `authorization` reload, the hub's
server dialed the address such a process named with the user and the password; without the reload
it sent no credential. So `authorization` fences a process that tries to join after it, and not one
that joined before.

So the rollout runs two commands of `envoy-infra`, each as an identity that may `get` the
StatefulSet and each of its pods, and `create` `pods/portforward` and `get` `pods/log` on each pod,
all of which a Role grants by name. `routes record`, during `env`, runs as the person who deploys,
through their own kubeconfig context: the operator is granted the port-forward to the hub's pods
only once the hub runs `authorization`. `routes check`, after `authorization`, runs as the
operator's Job, in a pod with no kubeconfig, as the pod's ServiceAccount, which kubectl then reads
the cluster through:

```sh
# once env has rolled every pod:
envoy-infra routes record --namespace envoy --statefulset envoy-nats --out routes-record.json
# once authorization has reached every pod:
envoy-infra routes check --namespace envoy --statefulset envoy-nats --record routes-record.json
```

Both exit 2, before they read a pod, on a hub whose StatefulSet has the volume `hub-file`, as each
hub with a layout step has. That refusal says nothing of the password.

`routes record` saves each pod's `uid`, its nats container's `restartCount` and `startedAt`, the
time, and the cluster it read: the kubeconfig context it read through, its cluster's API server,
read as kubectl reads it (a value with no scheme or no host as `https://` and that value, which
then holds no path), and refused, exit 2 and before any other kubectl call, naming the context and
not the value, when it carries user information, which kubectl sends as Basic auth and its errors
can print whole, or is no URL or `host:port`;
and the SHA-256 of each of that cluster's CA certificates, from the context's `certificate-authority-data`
(`kubectl config view --minify --flatten --allow-missing-template-keys=true` with a jsonpath of
that field alone, so no credential of the kubeconfig's user is in its output, and whose error
output the commands never show, since kubectl's jsonpath printer can write the whole flattened
kubeconfig there); or, in a pod with no kubeconfig and no `--context`
given, the context `in-cluster`, the server
`https://$KUBERNETES_SERVICE_HOST:$KUBERNETES_SERVICE_PORT` and the SHA-256 of each certificate of
the pod's ServiceAccount CA, `/var/run/secrets/kubernetes.io/serviceaccount/ca.crt`. Each digest is
of a certificate's DER, so the bundle's order and blank lines do not matter. A client that holds no
CA records none. The record and the commands' messages keep the server's path and query as the
kubeconfig holds them, so do not use a kubeconfig whose server URL carries a secret in its path or
query, as a proxy that takes a token there would. `routes check` requires the record to be of its
own cluster, exit 2 otherwise, since a hub of the same names on another cluster has other pods,
which the check would read as a new container on every pod. When the record and the check each hold
a CA certificate, the cluster is told by them: they match when they share one, so the person's
context at `env` and the Job's `in-cluster` at `authorization`, whose contexts and servers differ,
match; a bundle in a CA rotation, which holds the old certificate and the new, matches a record of
either; and two clusters at one address, as two GKE Autopilot clusters' `kubernetes` Services can
be, share none, exit 2, since GKE gives each cluster a root CA of its own. Outside GKE, two
clusters that share a root CA would match, and the check would read the other cluster's record
as a new container on every pod, exit 1, never a clean result. A rotation that has dropped the
record's certificate from the bundle exits 2 the same way: record again at `env`. When either
holds no CA, the context and the server must both match: a context renamed since the record then
fails the safe way, and the remedy is to check through a context of the name the record holds,
for the same cluster, or record again at `env`. So the person who deploys records through a
context that holds the cluster's CA, as `gcloud container clusters get-credentials` writes one
without `--dns-endpoint`: a context with no CA (GKE's DNS-based endpoint, one that trusts the
system's roots, or one that skips verification) records none, and the Job's check, whose context
is `in-cluster`, then exits 2.
Every kubectl the two commands start runs with `KUBERC=off`, so
no default of a `~/.kube/kuberc` changes a flag they rely on, such as the log's length. Their
errors carry kubectl's own error output, with the context's `proxy-url` replaced by `[redacted]`
when it carries user information, since client-go prints a `proxy-url` it refuses whole, password
and all, and with the user information of any other URL in it replaced the same way, as of an
`HTTPS_PROXY` Go cannot parse; an exec credential plugin's own error output passes through as
kubectl prints it. `routes
record` refuses until the `env` roll has finished: while any pod is not Ready with a running
nats container, is not on the update revision of a finished roll of the StatefulSet (its
`controller-revision-hash`, and the StatefulSet's `observedGeneration`, `updatedReplicas`, `currentRevision`
and `updateRevision`), or names no route variables in its nats container, since between two pods of a
roll every pod can be Ready while one still runs the revision before, and a pod the roll replaces
after the record has a log the record does not cover. It refuses as well while any pod's route
port already requires authorization: the record vouches that each log reaches back
to `env`, and one taken later can follow a restart whose log holds none of the routes opened at
`env` or `routes`. `routes check` reads, in one pass over the pods, each pod's IP from the API
server, each server's `server_id` from its `/varz` and its routes from its `/routez` through a
port-forward to 8222, its route port through a port-forward to 6222, and its nats container's
log as `kubectl logs --timestamps` gives it, then reads the pods again. It exits 0 when every
rule below holds; 1 when one shows the password may be read; and 2 when it could not read all it
needs, when the log carries no time of the container runtime's, when authorization is not yet in
force, left no line of the reload that loaded it, or loaded within 10 s of a pod's start, when the
mesh is not whole or the servers do not hold one password, when a pod's `/routez` still lists a
closing route, with no address, to another hub server after the check's reads, when a route
connection from another address named no server or was still open when the log was read, when the
log holds no hangup that began the reload that loaded authorization, when the log holds a line the
server did not write, or when a pod changed during the check. It refuses, exit 2, a record whose namespace,
StatefulSet or pod name is not a DNS label, whose pod uid is not a UUID, or whose CA entry is not a
64-hex SHA-256, naming the field and not its value, since a record file can be edited and the
check prints those fields unquoted. It prints no password,
since it never has one, and quotes what a peer chose, a route's `remote_id` and `remote_name` and
an address from a log line, so no peer can write a line of its own on the operator's terminal. So
anything that can reach a pod's port 6222 can keep the check from reaching 0, though not make it
pass. If stdout cannot write the output, the command reports the failure on stderr without
changing its exit code: `record` still exits 0 once it writes the record, and `check` keeps its
verdict's exit code and names that verdict in the error. If a command cannot stop a port-forward
as it ends, it reports the failure on stderr because that forward may still run.

Exit 0 says two things, and no more. Of the routes held when the check read them: each joins two
of the hub's servers. Of the password: from the hangup that began the reload that loaded
authorization, every route connection the pods' logs name came from a pod, so no other process was
handed the password in that time. It says nothing of a process that held a route before that
reload and left: such a peer is exit 0 by design, since before `authorization` the hub's servers
send the password only on the routes they open to the hub's own pod names (the `routes` stage's
URLs), and an implicit route to any other address carries none (`route.go:1092-1094`). And it says
nothing of any time before the record. So a record is valid only for a `secretKey` that has never
been under `authorization`: a record of a hub whose current `secretKey` was under `authorization`
before, taken at `env` after a rollback below `authorization` and a restart of every pod, vouches
for logs that lost the connections made under that first `authorization`, and the check against it
can exit 0 of a hub whose password a peer read. (A record taken at `routes` after such a restart is
exit 2 at the check instead: the restarted logs hold no `routes` stage's reload, so the window has
no hangup to open at.) After a rollback below `authorization`, or any exit 1, rotate to a new
`secretKey` first (below), and record at its `env`. `routes record` prints this condition with each
record; it cannot check it, since a pod that restarted keeps no log of the reload before, and
nothing else in the cluster records which keys were under `authorization`.

Every log rule reads only lines in the form nats-server's logger writes (`logger/log.go`: the
process id, the date and time to the microsecond, the level), at one level, and matches their
message: whole for the start line, the hangup, `Reloaded: cluster routes` and `Reloaded: cluster`;
whole, or by the prefix before its digest, for `Reloaded server configuration`; by prefix for a
failed reload; by a
pattern from the message's start for a route connection's lines; and by substring for a
credentialed URL, in the server's lines of itself alone. Never does a rule match the end of a line
or text anywhere in a connection's line: a connection's lines carry text its peer chose, a
client's `-ERR` text whole at the end of a `Client Error` line (`server/client.go:2268`), so such
a rule could be met or tripped by any client. Measured in this change's review: a client's line
ending in `[INF] Starting nats-server` passed a rotated log as whole, and one ending in a `Route
connection created` line forced exit 1.

A whole line in that form can still be another process's: nats-server prints a route peer's
server name unquoted when the route closes (`Router connection closed: <reason> - Remote: %s`,
`server/client.go:2125`), so a name that holds a newline writes the lines after it, and the auth
callout prints its service's error text the same way (`server/auth_callout.go:460`). Measured in
this change's review: before `authorization`, a route peer with no credential forged a `Removed
route` line with a password in it, which forced exit 1; after it, a reader forged a start line
timed at the container's start, and with the log cut at it the check said clean. So the check
reads the time the container runtime read each line at, which no process in the pod sets, and a
line in the logger's form is the server's only when it carries the start line's process id and
its logger time is within 2 s of the runtime's. Any other is exit 2, and no rule reads it. A peer
that writes the server's process id and the current time passes that test, and the process id is
no secret: the chart runs each pod with `shareProcessNamespace: true` beside its config reloader
(the chart's `files/stateful-set/pod-template.yaml`), so nats-server's process id is a small
number, and one route name can hold a forged line for each likely id. The auth service's error
text is the same path, for any client that reaches the client port, at any stage: so the auth
service must put no newline a client chose into its error text, and one that does lets a client
force exit 1 as a route peer can during `env` and `routes` (below). A forged line of either kind
can make the check stricter, and can turn exit 1 for that peer's own connections into exit 2, but,
apart from the two exit 2s it can clear (below), cannot make it pass, on one condition:
authorization loads more than 10 s after each pod's container started, which the `env` roll and
the two applies after it give, each one after the one before has finished. Within those 10 s a
reader with the password could forge a start line the start rule takes, so the check holds to it:
when the runtime read the `Reloaded: cluster` line of the reload that loaded authorization within
10 s of the container's `startedAt`, it is exit 2. Measured in this change's review: env, the
record, routes, authorization and the reader within 4 s of the start let a forged start line
pass; the same line written more than 11 s after the start gave exit 1. Forged lines can clear
two exit 2s: a `Reloaded server configuration` line a peer writes after the `Reloaded: cluster`
marker silences the finding that the reload logged no end, and a `Trapped "hangup" signal` line a
peer writes between the routes stage's reload and that marker silences the finding that the log
holds no hangup, and opens the window at its own line. Neither finding is the verdict on
authorization, which the route port's INFO read gives. A log with any line that carries no time of
the runtime's is judged by no rule, since which of its lines the server wrote cannot be told, and
is exit 2; `routes check` always reads with `--timestamps`.

- **Every route is the hub's own.** Every route's `ip` is one of the pod IPs and every `remote_id`
  another pod's `server_id`, from that pod's own IP, and each pod has a route to each of its
  peers. The `ip` is the TCP peer's address, which the peer does not choose; the `remote_id` is
  the id the peer sends (`server/route.go:820`), and every route port's INFO shows its server's
  id, so a `remote_id` counts only from the IP of the pod whose server answers it. A route's
  `remote_name` proves nothing: a peer chooses its own name, and nats-server refuses an accepted
  route's name only when it equals the accepting server's own (`server/route.go:745-751`;
  `isDuplicateServerName` runs for gateways alone, `gateway.go:1090`, `:1166`), so the process
  this check looks for can join as `<n>-1` and pass a check of names. Nor is the route's `port`
  6222: `/routez` gives the TCP peer's port, and a route a peer opened comes from an ephemeral
  one, so one server's four routes to another showed four ports. A route with no `ip` is one the
  server is closing: `/routez` gives the address from the route's socket as it is read
  (`server/monitor.go:916-921`), and closing a route clears its socket
  (`server/client.go:6153-6165`) while the server goes on to remove the route
  (`server/client.go:6335`, `server/server.go:3795-3796`). Such a route had passed the route
  login, since `/routez` lists a route only after `addRoute` (`server/route.go:894`). When the
  check knows every server's id, it judges such a route's `remote_id` in each read that lists it:
  one that is none of the hub's other servers' is exit 1. One that is another hub server's, or any
  when an id is unknown, needs its address, so the check reads that `/routez` again, up to six
  reads with waits of 20 to 320 ms between them. It judges every read's routes by the rules above,
  so a later read never drops what an earlier one showed, takes the routes to the pod's peers from
  the last read, and gives exit 2 for a route with no `ip` still in it. Run 45052294482 of
  cybermonklabs/legion#4049 read envoy-nats-1's own route to an impostor, which the impostor was
  refusing for its duplicate name, and named it a route "from an address that is no pod of the
  hub: ip ".
- **No peer that left had the password.** `/routez` shows only who still holds a route, so a
  process that read the password and then left passes it. The log keeps it: every
  `Route connection created` line (`server/route.go:2104`) names the connection's peer. The rule's
  window opens at the `Trapped "hangup" signal` line that began the reload that loaded
  authorization: nats-server logs it when it traps the reloader's hangup, before it reads the new
  configuration (nats-server 2.15.4 `server/signal.go:58-86`), then publishes the new options
  (`server/reload.go:2163`), from which moment a route the hub dials carries the password
  (`server/route.go:1074`, `:1102-1104`), and only then logs `Reloaded: cluster`
  (`server/reload.go:522`), at a delay nothing bounds; the chart's config reloader sends that
  hangup (nats-server-config-reloader 0.24.0 signals SIGHUP unless told otherwise, and the chart
  tells it nothing). That hangup is the first one after the routes stage's reload,
  `Reloaded: cluster routes` (`server/reload.go:605`), which began with a hangup of its own; a
  peer can write any of these lines, and taking the first of each moves the window only earlier.
  So the check needs the `routes` stage applied on its own, between `env` and `authorization`:
  a hub taken from `env` straight to `authorization` has no `Reloaded: cluster routes` in its logs
  and is exit 2, as is a log whose pod restarted after the `routes` apply. A log with no hangup
  between the routes stage's reload and `Reloaded: cluster` has no window, exit 2. A reload by
  system request (`$SYS.REQ.SERVER.<id>.RELOAD`, `server/events.go:3219-3227`) logs no hangup, so
  authorization loaded that way is exit 2, unless a hangup of another reload falls between the
  routes stage's reload and the marker, which can open the window after the publication; the
  window therefore assumes no process holds `$SYS` reload rights on the hub, and the component
  renders no system account and no `$SYS` user. Any reload between the `routes` and
  `authorization` applies, such as a change of the users, opens the window at its own hangup,
  earlier: a foreign route that joined during `routes` and left before `authorization`, and so was
  sent no password, is then exit 1, an error toward a needless rotation. In the window,
  the peer of each such line is a pod IP, by IP alone, or the pod's own loopback. Lines before
  the window are not judged: an implicit route carries the password only once authorization
  applies (`route.go:1092-1094`), and the `env` roll gives each new pod a new IP, so the logs of
  the pods it rolled first name the old IPs of the ones it rolled after. A log with no
  `Reloaded: cluster` line among the server's own lines has no window either. When the route
  port shows authorization in force, or cannot be read, that is exit 2: the record vouches that
  the container had no authorization when it was recorded, so it loaded authorization by a
  reload, and that reload's line was lost or has not reached the pod; judging the whole log would
  read the `env` roll's old pod IPs as after authorization. A connection from another address is
  exit 1 when it formed a route by the log, its close line naming a server, wherever in the
  window it was logged, since the log does not show when the reload published the password;
  every other one is exit 2.
  One still open when the log was read, with no login refused and no close line, may be an
  accepted connection still waiting for its login: nats-server logs the connection as it
  accepts it, before any CONNECT, and closes one that logs in to no route at the cluster's auth
  timeout (`server/route.go:2070-2073`, 2 s by default), so any process that reaches 6222 can hold
  one open while the log is read, and one that held a route when `/routez` was read is named
  there. And one whose peer named no server: one whose login the credential refused
  (`authentication error` on its `rid`), or one whose close line names no server, with no
  `- Remote:` (it closed at once, waited out the auth timeout, sent only part of a CONNECT, or
  named itself with an empty name, which the close line does not show, `server/client.go:2124`).
  Such a connection can still have carried the password: on one the hub opens it sends the
  password before the peer names itself (`server/route.go:2087-2094`), and a peer that names
  itself with an empty name holds a route like any other; measured in this change's review, such
  a peer the hub dialed got the password 4 times. The log does not say which side opened a
  connection, so the check neither condemns nor clears any of these. Find what ran at that
  address, and treat the password as read unless it is accounted for. Exit 1 there would let any
  process that reaches 6222 force a rotation, whose `env` and `routes` applies open the routes to
  it again. The exceptions. During `env` and `routes`, a process that reaches 6222 can still force
  exit 1 by a forged line in the server's form, in three ways: a `Removed route` line with a
  password in it; a `Failed to reload server configuration` line at ERR, which the failed-reload
  rule (below) counts whatever it says; or a `Trapped "hangup" signal` line, or a `Reloaded:
  cluster routes` line before the real one, which opens the window before that process's own route
  connections. A forged `Reloaded: cluster` line written alone, after the routes stage's reload,
  gives exit 2 instead: no hangup falls between that reload and it. A process times the line now
  and writes it once for each likely process id of the server's, within one route name, so that one of them carries the id the check
  reads as the server's (above); a client can do the same at any stage through an auth service
  that puts a newline it chose into its error text (above). And at any stage, a process that can
  make the server log enough, such as with failed logins on its client or route port, can rotate
  the log past its start line, which is exit 1 by the next rule, since a rotated log can hide a
  process that read the password.
- **The log reaches back to the `env` roll.** Each pod's `uid`, `restartCount` and `startedAt`
  are the ones `routes record` saved, its log begins with `Starting nats-server`
  (`server/server.go:2295`) in the logger's form, and the container runtime read that line from
  1 s before to 10 s after the container's `startedAt`. `kubectl logs` returns only the
  latest log file, which the kubelet rotates at 10 MiB by default
  ([Logging architecture](https://kubernetes.io/docs/concepts/cluster-administration/logging/)),
  and the process this check looks for can rotate the earlier lines away, for example with failed
  client logins. A pod restarted since the record, or a log that does not begin at its start
  line, keeps no log of the routes before it, so neither can be ruled out. A pod whose identity
  or container differs when the check reads the pods again after the pass is exit 2: what the
  pass read of it may be of two containers, its log may be of a container that started during
  the pass, and the next check finds the restart. So its start line finding is exit 2 too, though
  the new container's start line was read after the start the pass first read.
- **Authorization is in force with a password.** `/varz` shows no route authorization
  (`ClusterOptsVarz` has no field for it), so the check reads the INFO each route port sends a new
  connection first, and requires `"auth_required":true`, and a `Reloaded server configuration`
  line after the reload that loaded authorization. Without either, the apply may have succeeded
  while every server still takes a route with no credential: a reload that fails leaves the
  server on its old configuration. `auth_required` holds whenever the user is set, an empty
  password too, which nats-server takes, so the check also sends each route port a route login
  with no user and one with the user `route` and no password, each named as a gateway's so a
  login the credential took is refused next and joins nothing (`server/route.go:3065-3073`), and
  requires `-ERR 'Authorization Violation'` for both.
- **No reload failed, and no line holds a credentialed URL.** A `Failed to reload server
  configuration` line can hold the route password whole: a password outside the minter's rule
  below is printed in it (`integer … is out of the range` with the value, or `error parsing route
  url` with the URL), and so is a start on that file, which exits 1. The check cannot tell which
  failure printed it, so any failed reload counts. So does any INF line the server wrote of
  itself, not of a connection, that holds a URL with a user and a password, anywhere in the log:
  a rollback's `Removed route` lines (below) are such lines. The auth callout's WRN lines, which
  carry its service's error text, are not read for it.
- **The hub holds one password.** A pod that started with a password its peers do not hold has
  routes to none of them, and their logs name its failed route logins (`authentication error -
  User "route"`). When a pod's routes do not reach all its peers and its log names such logins
  from pod IPs since authorization, the check says the servers do not hold one password; the
  pods are brought to one password from `env`, below.

Exit 1 means: treat the password as read, cut the reach of any process the check names, and
change the password, below. One process neither read can see: one in a hub pod's own network
namespace, such as the reloader or the exporter, has that pod's IP, so the log check passes it,
and `remote_id` catches it only while it holds a route under an id other than its own pod's
server's, which it can send as its own. Nor does the credential fence it: the chart runs each pod
with `shareProcessNamespace: true`, so a process of the pod that runs as the nats container's user,
or with the capability to trace it, can read the password from that container's environment in
`/proc`, and, with the capability to capture packets, its traffic. The credential fences a process that can only connect to 6222.
A change of the password goes back to
`env`, which drops `authorization` from `nats.conf`, so the routes are open again during its `env`
and `routes` applies, and its rollout runs `routes record` and `routes check` again. The component
cannot make that check, since it runs at an apply and reads no pod; the rollout that applies the
stages runs it.

Lowering `stage` below `routes`, or removing `routeAuthorization` from a hub at `routes` or
`authorization`, makes each server log every route URL it removes with the route password in it
(nats-server 2.15.4 `server/reload.go:595`). So after such a rollback, or a failed reload, treat
the old password as read by whoever can read the hub's logs, and change it. A new value under the
same Secret key reaches no running pod: a container reads a `secretKeyRef` only when it starts, so
the `env` apply would do nothing. A second sync entry for the same Secret Manager secret does not
help either: the sync names its source by the secret's ID, so both entries would read the same
version. Mint the new password into a new Secret Manager secret, sync it under a new `secretKey`,
check by its hash, never by its value, that the key holds the new password, set
`routeAuthorization` to that key at `env` so the apply rolls the pods, then apply `routes` and
`authorization` again.

A new `secretKey` at `authorization`, without `stage: env` in the same apply, splits the mesh: the
change rolls the pods at any stage, and a pod that starts with the new password at
`authorization` is refused by every peer still on the old one. Measured in this change's review:
three servers at `authorization`, one restarted with a new value, had no route to either peer 15 s
later. A new value under the same key does the same at the next pod start, an eviction or a node
upgrade, with no apply at all, so never add a version to the route password's Secret Manager
secret, and pin its sync to a version number.

Measured on two local servers: lowering `routes` to `env` logged 4 `Removed route` lines carrying
the password. The forward step from `env` to `routes` logs one `Removed route` line for each route
connection the server opened to a URL it replaces, the URL as `nats.conf` named it before, with no
user and no password: the new URLs, `$NATS_ROUTE_URLS`, carry the user and the password and name
each pod by its absolute name, where the chart's named it `<n>-<i>.<n>-headless:6222`, and a reload
compares route URLs whole (`urlsAreEqual`, `reflect.DeepEqual`, nats-server 2.15.4
`server/util.go:187-189`; `reload.go:582-596`, `:3670-3694`), so it removes every old URL.
Measured on three local servers: 8, 4 and 0 such lines. No forward stage logs the password.

The password holds letters and digits only, a letter first, and at least 32 characters. It is
written into the route URLs whole, and nats-server types a variable's value as it types a literal
of `nats.conf`: a password of digits alone is an integer it refuses (`could not be parsed: integer
… is out of the range`, with the value), one such as `1k` is a size, and `yes`, `on`, `true` or
`False` is a boolean, which nats-server refuses with an error that does not print it; the length
rules those words out, and an empty password, which nats-server takes, the route port check above
refuses. The component never sees the password, so its minter holds it to that.

`gcp/clusteredhub_route_test.go` pins each stage's chart values, and
`gcp/clusteredhub_route_live_test.go` renders each stage with helm: the variables in the rendered
StatefulSet, in order; `nats.conf` at `env` byte for byte as without the input; no literal
credential in any stage, where the chart's own `routeURLs` credential, its control, writes four;
`nats-server -t` accepting the `authorization` render with the variables set and refusing it
without them and with a password of digits alone; and three servers on that render forming their
mesh while a server with no credential, and one with a wrong password, are refused, where the
same server with no credential joins a server on the `env` render.

`routes/` tests the check's rules on a hub held in memory, one row per rule with a clean hub as
its control, and its kubectl reads through a fake kubectl. `gcp/clusteredhub_routecheck_live_test.go`
runs `routes record` and `routes check`'s functions over three local servers that move through
the stages: the servers alone pass, and fail at `routes` alone; an impostor named `<n>-1` that
joined during `env` fails by `ip` and `remote_id`, and one at a pod's own address by
`remote_id` alone; a peer that read the password after `authorization` and left fails by the log;
a peer that left before `authorization` passes, though the logs name it before that reload; a
password of digits fails every server's `authorization` reload, which logs it, and the check; a
refused route login from another address is exit 2; a client's lines meet no rule and trip none,
and a log rotated to begin at one fails; a rollback's `Removed route` lines fail; a record taken
after `authorization` is refused; an empty password fails, and a stranger with the user `route`
and no password joins that hub; a restart during the check fails; and a refused `/varz`, a
rotated log and a restart since the record each fail. A route peer's lines written through its
server name before `authorization` are exit 2, not 1; a reader's start line written through its
name and first in a cut log fails, whether it is timed at the container's start or now; three
connections from other addresses whose peer named no server (closed at once, silent until the
auth timeout, a partial CONNECT) are exit 2, and so is a route peer with the password that names
itself with an empty name, though a hub server held its route; a client's line naming a refusal
of a held route with the password leaves exit 1; and a route peer whose name ends as a route
connection's line passes. The staged hub, the stamping of its servers' log lines with the time the
test first saw each, as a container runtime stamps them, and the route peers and clients the
scenarios speak as are in `gcp/clusteredhub_routecheck_fixture_live_test.go`.

### The tailnet hosts

With `tailnet`, each of `tailnet.replicas` host pods is a tailnet node of its own, named after its
pod, and a host of the Tailscale Service `svc:<tailnet.serviceName>`. A Tailscale Service sends a
client to a host, not to a host per port, so every host serves both of the Service's ports: 4222,
forwarded as TCP to the hub's client Service, and 9020, forwarded to the session listener's own
cluster Service. Clients reach them as the hub's `tailnetNatsUrl`,
`nats://<tailnet.serviceName>.<tailnetDnsName>:4222`, and `tailnetEnvoyUrl`, the same name on
9020. A `tailnet.listener` with no `clientNamespaces` takes no bearer there, as on the VM, so
[The hub's listener](#the-hubs-listener) holds for port 9020 of the Service as written. A
listener declared as the hub's own `listener`, or given `clientNamespaces`, requires each tailnet
caller's token too, as it requires every other caller's ([The session
listener](#the-session-listener)).

Each host's advertiser advertises the Service as soon as its node may. So a listener fault leaves
the hub's 4222 on the tailnet, and every host keeps serving both ports while the listener's own
pod is unready. Nothing drains a host when NATS or the listener is out of reach: the split gives
that signal up on purpose, and an alert reads the listener's own pod instead (see [Metrics and
alerts](#metrics-and-alerts)). In-cluster clients, which reach the client Service directly, are
unaffected by any of it.

A host pod is ready only while its node hosts the Service, approved, so the Deployment's rollout
(`maxUnavailable: 0`, `maxSurge: 1`) and its budget (`maxUnavailable: 1`) count only hosts that
serve: a new host serves before an old one stops. A stopping host drains the Service, waits 20
seconds for its clients to move to another host and logs its node out. The advertiser exits on
its SIGTERM at once, and the pod's grace period of 60 seconds holds the tailscale side alone, 55
seconds of it.

### The session listener

The session listener runs in a workload of its own, the Deployment `<n>-listener`, and in no host
pod. The Deployment has one replica, which runs as its `machineId`, and no input changes that
count. A rolling update runs a second pod beside it for a short time.
The count stays at one until the listener's image meets every condition for more than one pod
([Replicas and graceful shutdown](gcp-dispatch-inputs.md#replicas-and-graceful-shutdown)), and no
released build meets them yet: cybermonklabs/legion#17741, #17818, #17842 and #17887 are open.
Without #17842, with a second pod, the next message of an idle session can come about 60
seconds late, and behind later ones, after the active pod loses its node or its network.
Two copies share the one durable `listener-<machine id>`: the second stands by and
takes the durable over within seconds of the first pod's stop (the delivery lease,
`cmd/listener/README.md`). With a listener build without the delivery lease, whose `/healthz`
carries no `role`, the second instead waits 135 seconds to bind the durable, then exits, and is
restarted again and again.
The durable sets no limit on the deliveries of a message (`MaxDeliver` is -1). The listener makes the
20th delivery, or a later one, the last try once its receive term is five minutes old
(`cmd/listener/README.md`, "The delivery lease").
Five objects carry the listener's name `<n>-listener`: its ServiceAccount, Deployment, Service,
NetworkPolicy and PodDisruptionBudget (`gcp/clusteredhub_listener.go`).

How it is reached. Each host forwards the Tailscale Service's port 9020 to the Service
`<n>-listener` in the hub's namespace, and the pods of `clientNamespaces` dial that Service at
`<n>-listener.<namespace>.svc.cluster.local:9020`. The NetworkPolicy `<n>-listener` admits TCP
9020 from the tailnet hosts' pods with `tailnet`, then from the pods of each `clientNamespaces`
namespace, and every other port of the listener's pod is admitted to nobody. The listener binds
`0.0.0.0` and carries no `ENVOY_API_TOKEN`. What lets its `/v1` answer off loopback depends on who
reaches it:

- A `tailnet.listener` with no `clientNamespaces` is reached by the tailnet hosts alone and
  carries `ENVOY_API_ALLOW_UNAUTHENTICATED=1`, so its `/v1` answers with no credential. The
  NetworkPolicy is what keeps `/v1` to the hosts, and it keeps it only where the cluster enforces
  NetworkPolicy. The listener answers 421 to every `Host` that is neither a loopback name or
  address nor one of `ENVOY_ALLOWED_HOSTS`, which stops a page that rebinds its own name rather
  than a caller the NetworkPolicy admits, since such a caller reaches `/v1` with `Host:
  localhost`.
- A listener declared as the hub's own `listener`, with or without `tailnet`, or a
  `tailnet.listener` with `clientNamespaces`, carries the token check instead:
  `ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE` and `ENVOY_OIDC_ACCOUNTS`, from its `oidcIssuer`,
  `oidcAudience` and `oidcAccounts`. Every caller, a tailnet host's included, presents a
  projected ServiceAccount token that issuer signed for that audience, of a subject the list
  names; any other request gets 401, whatever the NetworkPolicy admits. It renders no
  `ENVOY_ALLOWED_HOSTS`, since a listener that requires a bearer serves `/v1` to any `Host`.
  Its image must be `legion-envoy-v30.32.0` or later, the first release whose listener reads
  `ENVOY_OIDC_ACCOUNTS`. An older listener reads the issuer and audience, so it still requires a
  bearer, but takes no account list and admits every subject that issuer signs a token for the
  audience, so any pod the NetworkPolicy admits could call `/v1` as any session. The component
  reads the image only as a digest, which says nothing of its release, so it cannot refuse an
  older one: the deployment pins a digest of that release or later.

The hub's own NetworkPolicy `<n>` admits this pod to NATS's 4222 beside the hosts.

How it is updated. With the listener's `replaceUnderHold` unset or false, a change of the
listener's image, size or environment rolls the one pod with `maxUnavailable: 0` and
`maxSurge: 1`, so the new pod starts before the old one stops. The new pod is Ready only once its
readiness probe passes: its `/v1` serves, its interest and session copies have each completed a
first read, and it has held the delivery lease once or seen the record of the old pod's lease
advance (below). `/v1` opens without waiting for the delivery lease or the durable, which the old
pod holds until it stops, so the new pod's `/v1` cannot wait on the old pod: the new pod is ready
as a standby while the old pod holds the lease, and the rolling update never waits for the old pod
to give the lease up. The old pod is sent
SIGTERM only once the new pod is Ready, and its stop then takes 33 seconds in all: it keeps
answering for 5 seconds, the time its removal from the Service's endpoints takes to reach every
node's proxy, and then stops in 28 seconds, inside its grace period of 40. That is a margin of 7
seconds (`listenerGraceMargin`), which covers the kubelet's own latency between the preStop hook's
return and SIGTERM, the container's teardown and a late tick on a loaded node. It does not cover a
listener that runs over its own deadlines. No deadline of the new pod's own bounds that stop: it
stands by for the machine's delivery lease for as long as it runs
(`packages/envoy/cmd/listener/lease.go`), so a hung old pod that holds its durable for all 40
seconds delays the new pod's take-over and fails nothing, and what bounds the grace is the old
pod's stop alone. The listener's 135-second `durableTakeoverAlarmAfter` (`cmd/listener/receive.go`)
bounds no stop either: it times how long a listener has waited on a binding that a listener from
before the lease holds, during the first roll onto the lease, and how long its reads, creations,
policy corrections or subscribes of the durable have failed, after which a lease holder gives the
lease up, unless the NATS grant refuses the call: then it keeps the lease and tries again, and only
a repaired grant ends it. A new pod that never becomes Ready leaves the old one serving: nothing stops it, and the
new one stays up and not ready for as long as what holds its start lasts (below). The Tailscale
Service's port 9020 refuses connections while no listener pod is ready, and its port 4222 serves
through it. Setting, changing or removing the listener's `senderMessagesPerMinute` or
`senderMessageBurst` is a change of the listener's environment, so it rolls the pod the same way.
The new pod's listener starts with every sender's count full (the docs site's Envoy page, "The
sender limit").

With the listener's `replaceUnderHold: true` the Deployment is recreated instead, with no
`rollingUpdate` block: the old pod stops before the new one starts, and the apply does not wait for
the new pod, which the hold keeps from connecting to NATS
(The consumer-name mode and the writer hold's update rule).

What is watched.
The startup and liveness probes read `/livez` with `curl -sS`, which the listener answers 204 from
its first answer without reading the bus, and which exits 0 whatever the HTTP status, so a NATS
outage or a cache warm-up restarts nothing.
The listener gets two minutes for its first answer, and a minute of no answer at all restarts the container.
A listener whose NATS does not answer, answers from its cluster's state or refuses a grant at its
start stays up and not ready for as long as that lasts (the start rule, `cmd/listener/README.md`),
and no probe restarts it, so no restart backoff delays it once its NATS lets it start.
Only the readiness probe reads `/healthz`, whose HTTP status is what tells a starting pod from a serving one.
While the start waits for a required copied bucket, it answers 503 `waiting`, naming the bucket
in `missing_buckets` (`waitingForBuckets` in `cmd/listener`).
Otherwise it answers 503 `starting` until its routes are open, its receive loop has started, its
interest and session copies have each completed a first read, and it has held the delivery lease
once or seen another holder's record advance (`firstReadiness` in `cmd/listener`).
`/v1` does not wait for those reads once the start's 30-second wait for each has run out.
With `ENVOY_CONSUMER_NAMES=fresh` the pod also waits for an admitted selection, and answers 503
`not_ready` in place of `starting` while the selection bucket refuses every session consumer call.
It answers 200 to the active pod and to a standby; and 503 while its NATS is down, which takes the
pod out of the Service. No probe restarts it then, and it does not end itself: it reconnects without
a limit and keeps its own reports meanwhile (`cmd/listener/kept_reports.go`).
A pod that has been ready also answers 503 while its role lane has no valid subscription, while a
watcher of a copied bucket has stopped, and while the NATS grant refuses its durable. The active pod
answers 503 too while its subscription is not valid, or the durable is gone or not bound to it
(`cmd/listener/README.md`, "Readiness: `/healthz`").
Only the first reads gate: a later read of a copy, after a reconnect, keeps a pod that has been
ready in the Service while `GET /v1/sessions` and `GET /v1/interests/` answer their own 503
`refilling`.
A listener build without the delivery lease answers `/healthz` 200 `starting`, with no `role`, from
its first answer, before its `/v1` opens, so its pod is Ready before it serves.
So put out the listener's image before, or together with, the envoy-infra version that has these
probes, and take them back together.
The PodDisruptionBudget `<n>-listener` allows no eviction of the pod, so emptying its node
waits for it. The pod-down alert below names this pod
and its container.

### Metrics and alerts

Each hub pod's `prom-exporter` container runs prometheus-nats-exporter 0.20.2 with the chart's
arguments (`-connz -routez -subz -varz -prefix=nats -use_internal_server_id -jsz=all` and the
server's monitoring URL), and Google Managed Prometheus scrapes it through the PodMonitoring `<n>`
every 30 seconds. The PodMonitoring's metric relabeling drops each series whose name matches
`nats_consumer_.+` before Managed Prometheus stores it, since each carries a consumer's
`consumer_name` and `consumer_desc`, which every holder of `monitoring.timeSeries.list` in the
project could read, with one exception: it keeps each series whose `consumer_name` is
`ossv-find-builder` (`natsgrant.OSSVFindDurable`), the durable consumer of `ENVOY_NOTIFICATIONS`
that the OSS Verify find-index runner reads, whose name carries no project's text, so that an
alert can read its `nats_consumer_num_pending` and `nats_consumer_num_ack_pending`.
Relabeling's regular expressions have no negative lookahead, so it is three rules. A `replace`
writes the label `__tmp_kept_consumer` on each series whose name and `consumer_name`, joined by
`;`, match `nats_consumer_[^;]+;ossv-find-builder`: a metric name holds no `;`, and a consumer
name may, so the match is of the whole `consumer_name`, and a consumer whose name only starts or
ends with `ossv-find-builder`, or holds it beside a `;`, is not marked; a `drop` removes each series
whose name and `__tmp_kept_consumer` match `nats_consumer_.+;`, every unmarked consumer series;
and a `labeldrop` removes `__tmp_kept_consumer` and `consumer_desc`, the description a consumer's
creator chooses, so no kept series carries text its name does not. `-jsz=streams` would have the
exporter serve no consumer series, but it reads
`/jsz?streams=true`, which carries no stream configuration, so the exporter would serve no
`nats_stream_limit_bytes` or `nats_stream_limit_messages` either. Its stream metrics, as the
local cluster test logged them, are:

- `nats_stream_consumer_count`
- `nats_stream_first_seq`
- `nats_stream_last_seq`
- `nats_stream_limit_bytes`
- `nats_stream_limit_messages`
- `nats_stream_subject_count`
- `nats_stream_total_bytes`
- `nats_stream_total_messages`

Each series is one server's copy of one stream: every server holding a copy serves one series of
each metric for it, so a stream of three copies has three `nats_stream_last_seq` series at rest,
two while one of its servers is down, and a stream of one copy has one. Every series carries the
exporter's stream labels (prometheus-nats-exporter 0.20.2, `collector/jsz.go`): `server_id`,
`server_name`, `cluster`, `domain`, `meta_leader`, `is_meta_leader`, `account`, `account_name`,
`account_id`, `stream_name`, `stream_leader`, `is_stream_leader` and `stream_raft_group`.
`server_name` is the pod's name, `<n>-0` to `<n>-2`, and `stream_name` the stream's: the
listener's notification stream is `ENVOY_NOTIFICATIONS`, and a KV bucket is the stream
`KV_<bucket>`. Google Managed Prometheus adds its own target labels beside these.

No metric says whether a copy is current, so a copy counts as current when its `last_seq` equals
the highest any copy of that stream reports. The streams with fewer than three current copies are:

```promql
count by (stream_name) (
  nats_stream_last_seq
    == on (stream_name) group_left ()
  max by (stream_name) (nats_stream_last_seq)
) < 3
```

A stream matches when a server holding a copy is down, when a copy is behind, or when the stream
keeps fewer than three copies. With `natsReplicas: 3` the stream the listener creates keeps three,
and so does every bucket `envoy-infra buckets` creates at `ENVOY_NATS_REPLICAS=3`; a stream
another client creates with fewer always matches, so scope the query with a
`stream_name` matcher, such as `{stream_name=~"ENVOY_NOTIFICATIONS|KV_.+"}` on both selectors,
when the hub holds any. Each exporter scrapes its own server at its own moment, so under steady
writes one copy can trail another by a few messages in a single scrape: give the alert a `for`
duration longer than a few scrapes. A stream whose every server is down has no series at all,
which the pod-down alert covers.

A missing operator-managed key-value bucket has no series while the pods serve.
Writes that need a missing required bucket answer 503 until the operator creates it ([`envoy-infra buckets`](../README.md#envoy-infra-buckets)).
Use `--break-glass` until the auth service's cutover, as that runbook describes.
Alert on each bucket's absence, with a `for` of a few scrapes and the pod-down alert's silence
while a pod is down:

```promql
absent(nats_stream_last_seq{stream_name="KV_envoy_interests"})
  or absent(nats_stream_last_seq{stream_name="KV_envoy_roles"})
  or absent(nats_stream_last_seq{stream_name="KV_envoy_sessions"})
  or absent(nats_stream_last_seq{stream_name="KV_envoy_known_sessions"})
  or absent(nats_stream_last_seq{stream_name="KV_envoy_ci_state"})
```

The listener says the same in its own log, the ERROR `listener KV bucket is missing` naming the
bucket every 30 seconds until a read confirms it is back (for `envoy_known_sessions`, which a
listener serves without, one WARN instead), and in its `envoy_kv_buckets_missing`
gauge; the AWS listener's `bucket-missing` alarm pages on that line
([the module README](../README.md#the-aws-components)). This module renders no alerting policy for
Google Cloud: the deployment repository's companion change installs this query for its hubs.

The deployment that scrapes the session listener's `/metrics` (9020, no credential; this module
renders no scrape of it) reads there the mail the listener held rather than drop, the lines the
AWS listener's `interest-row-held` and `handover-pending` alarms page on.
`envoy_listener_interest_rows_held` is the number of sessions the listener holds now: sessions
whose consumer filter a rebuild left as it was because the session's interest row is missing
while the session is not gone. Such a consumer starts no pull and skips no followed-topic
message. The hold ends once a check, one each minute, finds the row stored or the session gone, or
once a restart of the session's relay reads the row; for a held session, read the session's registration errors and the interest bucket's health.
`envoy_listener_interest_row_held_total`, labelled `writer` and `cause`, counts the held rebuilds.
Many sessions held at once can mean `envoy_interests` lost rows (a restore, an expiry, damage). During
a rolling release a listener of the earlier build still deletes a session's row at a
deregistration (an unsubscribe of every topic, or `DELETE /v1/interests/<session_id>`), so a
session such a listener deregistered holds its rebuilds on a listener of this build until its next
registration writes the row, or, for a session that stopped with no clean stop, until it is gone.
`envoy_listener_handovers_pending_total` counts the handover passes that copied nothing because the
replaced session has no known-session record while its subject holds unread messages, or while the
check for them times out or returns `bus.ErrUnreadableSubject` while the parent context remains active.
Those messages wait until the handover record ends after the stream's retention or the replaced session registers again as the successor's principal, and the successor was told once.
Each five-minute pass counts it again on unread mail or either check failure while its parent remains active, whether or not the subject holds mail; other immediate read errors return without that alert.
On a rise, read the lines "listener held a handover" in Cloud Logging: a pod's own log can reach back only minutes.
The waiting messages do not reach the successor while the handover waits, so its agent looks up in Dispatch what was sent to the replaced session.
An empty result there does not mean that nothing waits: messages that an agent sent straight through Envoy, and wakes from the secrets broker, are not in Dispatch.
An agent that expects a message from another agent asks for it again.
A record in `envoy_known_sessions` also ends by age, 30 days after the session was last seen, and that is no fault.
Take the record for lost only where the replaced session was last seen within the last 30 days, or where many handovers wait at once.
`GET /v1/interests/<previous_session_id>` gives about that time: as `last_seen`, or as `updated_at` where it has no `last_seen`.
Where it answers `404`, or an `updated_at` of `0`, which means that the caller may not see the time, take the time of the newest line "listener subscribe" that names the session.
Write no known-session record by hand: nothing verifies that a written copy is the session's last registration.
The listener logs an ERROR at each held rebuild, each minute for each session it still holds and at each pending pass, naming the session and the hold (`session_id`, `writer`, `cause`) or the handover (`role`, `previous_session_id`, `session_id`, `record_ends_at`, when the handover record ends, and `mail_check`, `found mail` or `did not finish`).
Alert, with no hold, while any session is held, and on each rise of the pending count over three passes:

```promql
sum(envoy_listener_interest_rows_held) > 0
```

```promql
sum(increase(envoy_listener_handovers_pending_total[15m])) > 0
```

The deployment that scrapes the listener installs these two rules in its own alerting
configuration; this module renders neither.

A pod that is down, a hub pod (`<n>-0` to `<n>-2`, container `nats`), a tailnet host
(`<n>-tailnet-…`, container `tailscale`) or the session listener (`<n>-listener-…`, container
`listener`), is read from Cloud Monitoring's GKE system metrics for containers,
`kubernetes.io/container/*` on the `k8s_container` resource, by `namespace_name`, `pod_name` and
`container_name`: for example `kubernetes.io/container/uptime` absent, or
`kubernetes.io/container/restart_count` rising. GKE reports them itself, so they hold for a pod
whose exporter is gone with it.

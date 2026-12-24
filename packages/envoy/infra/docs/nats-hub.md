# `envoy-infra:gcp:NatsHub`

NATS with JetStream on one Google Cloud VM that joins a tailnet, where its clients reach it, as
the NATS server `envoy-infra:host:Listener` connects to. How to install the plugin, give a
component its providers, and write a host's NATS seed is in [the module's README](../README.md).

`envoy-infra:gcp:ClusteredNatsHub` serves the same users from three NATS servers on a GKE cluster
instead of one VM: [The clustered hub](#the-clustered-hub-gcpclusterednatshub), at the end of this
document, says how it differs in running, updating and watching it.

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
| `tailnetAuthKey` | required | A secret: the Tailscale auth key the VM joins the tailnet with. Use a single-use, pre-approved key: the hub's service account can read it for as long as the hub exists, and so can root on the VM, the NATS container included, until the node has joined, so a reusable key would let either add devices with the hub's tags. The tailnet must let it advertise `tags`. May come from another resource or stack. |
| `hostname` | required | The VM's name on the tailnet and `natsUrl`'s host: 2 to 26 lowercase letters, digits and hyphens, starting with a letter and not ending with a hyphen (`^[a-z][a-z0-9-]{0,24}[a-z0-9]$`). It also names every child. |
| `tags` | required | The tailnet tags the VM advertises when it joins, each `tag:<name>`. At least one. |
| `zone` | required | The zone of the VM and its data disk, such as `us-central1-a`. Changing it makes a new group, with a new data disk: see [Updating a hub](#updating-a-hub). |
| `machineType` | `e2-small` | The VM's machine type. |
| `diskType` | `pd-balanced` | The type of the data disk the group creates for the hub's first VM: `pd-balanced` or `pd-ssd`, the types whose documented read rates the first boot's read of the disk is timed by (see [The first boot's read](#the-first-boots-read)). |
| `diskSizeGb` | `20` | The size, in GB, of that disk: at most 252 for `pd-balanced` and 506 for `pd-ssd`, the largest whose first-boot read fits the group's initial delay. |
| `natsImage` | required | The NATS server image, pinned by digest: `<name>@sha256:<64 lowercase hex digits>`. Its entrypoint takes nats-server's arguments, as the official `nats` image's does. |
| `tailscaleImage` | required | Tailscale's image, pinned the same way. The unit configures it through containerboot's `TS_*` variables, as Tailscale's own image reads them. |
| `tailnetDnsName` | unset | The tailnet's DNS name, one label under `ts.net` (`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.ts\.net$`), such as `example-tailnet.ts.net`. Required for a hub with a `listener`, since the hub renders the address that listener answers on, `<h>.<tailnetDnsName>`, from it into the listener's `ENVOY_ALLOWED_HOSTS`; a hub without a listener may leave it unset. A plain value the program knows when it runs, never another resource's output. |
| `network` | created | The name or self link of the VPC network the VM and the firewall rule are in. Unset, the hub creates one, which has no firewall rule but the hub's. The VM has an external address and takes the network's rules for all its instances, so on a network whose firewall admits SSH from anywhere, as the default network's `default-allow-ssh` does, its sshd is reachable from the internet: see [The VM's external address](#the-vms-external-address). May come from another resource or stack. |
| `subnetwork` | unset | The VM's subnetwork, for a network with custom subnetworks: one in `zone`'s region. Only with `network`. May come from another resource or stack. |
| `listener` | unset | The hub's own Envoy listener: `image`, the listener's image pinned as the images above are; `seedSecret`, the id of a Secret Manager secret in the hub's project holding its NATS user's seed; `nkey`, that seed's public key; `allowedHosts`, any further address a client dials this hub by, beyond the hub's own `<h>.<tailnetDnsName>`, which it always serves; and the listener's broker check, `agentSecretsUrl`, `agentSecretsAudience` and `publicUrl`, set together or not at all. Each `allowedHosts` entry is a plain host name or IP address, rendered as written into the listener's `ENVOY_ALLOWED_HOSTS`. Two more inputs are optional: `senderMessagesPerMinute`, from 1 to 60000, and `senderMessageBurst`, at least 1 and only with a rate, the listener's limit on the messages each agent session sends. See [The hub's listener](#the-hubs-listener), [The listener's broker check](#the-listeners-broker-check) and [The listener's sender limit](#the-listeners-sender-limit). |
| `sessionUser` | unset | `name` and `nkey`, the NATS user a client presenting no credential becomes, granted `SessionPermissions`. See [The hub's users](#the-hubs-users). |
| `authCallout` | unset | The auth service's callout, a `nats:AuthCallout`, each of whose fields is required: `issuer`, the account public key whose seed signs the service's answers; `xkey`, the curve public key the server seals each request to, without which nats-server sends each connecting client's token to the service unsealed; and `serviceUser`, the `name` of the entry of `users` the service connects as. See [The auth service](#the-auth-service). Unset, the hub renders exactly what it rendered before callouts existed. |
| `privateProjects` | `false` | The deployment may make a Dispatch project private, as its own requirement for private projects asks. Refused without `authCallout`, beside a `sessionUser`, beside any entry of `users` but `authCallout.serviceUser`, beside the hub's own `listener`, whose user connects by a stored seed, and when `authCallout.serviceUser` is not a `permissions` entry or is granted more than the auth service's grant. See [The auth service](#the-auth-service). |

Only `tailnetAuthKey`, `network` and `subnetwork` may come from another resource's output. Every
other input takes a value the program knows when it runs, and the plugin refuses an output there,
naming the input. So the cloud-config is known at preview.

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
  `listener.senderMessageBurst is given without listener.senderMessagesPerMinute, and the listener
  refuses a burst with no rate when it boots`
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
- a missing provider (see [Providers](../README.md#providers)).

## The hub's users

`users` holds the NATS server's nkey users, and `listener` and `sessionUser` add one each. Each of
`users` is `name`, `nkey` and exactly one of:

- `machineId`: the user of one host, whose listener and sessions all connect as it, granted
  `HostPermissions(machineId)` (see [Permission sets](../README.md#permission-sets)). Give it the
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
  set denies GitHub's lane, and every other set
  but `DispatchPermissions` the CI lane, so the server refuses every GitHub event a webhook
  listener publishes as a user without the flag, its webhook deliveries, its CI settlements and
  its CI-lane publishes alike.
- `dispatchMachineId`: the user shared by `envoy-dispatch` and the listener beside it, granted
  `DispatchPermissions(dispatchMachineId)`. Give it that listener's `machineId`, since the set
  names its durable consumer and queue group. A `gcp:Dispatch` given `natsAudience` needs no such
  user: its two pods connect through the auth service instead, each as a `dispatch` entry of the
  broker's `BROKER_NATS_SERVICES` for machine id `<hostname>`, with the same grant
  ([`gcp:Dispatch`'s inputs](../README.md#inputs-1)).
- `daemon: true`: the dedicated user of one Legion daemon, granted `DaemonPermissions()` (see
  [Permission sets](../README.md#permission-sets)). Its seed belongs only to that daemon. The set
  holds no consumer delete, so the server refuses the delete each daemon start sends for the
  consumer its earlier releases made,
  `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-<project>-dispatch-server`: the server
  logs a `Publish Violation` naming it, which an `aws:NatsService`'s `auth-error` filter counts
  into `AuthErrors`; the daemon logs `NATS refused the daemon a permission` at error and
  `intake: an earlier release's durable consumer's delete was not answered in time` at warn, and
  starts. A daemon user that should delete that consumer takes `permissions` instead: the set's
  entries and that delete, for its project.

  The set holds nothing of the task bucket `legion_tasks`.
- `permissions`: `{publish, subscribe}`, each a `nats:Rules`, an `allow` list and an optional
  `deny` list of subject patterns, for any other client.

`daemon: false` and `githubWebhook: false` select no permission set. `nats:Rules` is the one
rules type every NATS component takes, whatever its cloud, and `nkey` is named as
`aws:NatsService`'s users name it, so the two components spell a user's key and rules alike.

The topology identity, which runs `envoy-infra topology apply` and `check` to make and check the
stores of the public `topology` table, is no kind of `users`. On a hub with `authCallout` it is a
service of the auth service ([The auth service](#the-auth-service)), so the hub renders no user
for it, and once the broker's `BROKER_NATS_STREAMS_OPERATOR_MADE` is true the service answers it
with no stream create, update or restore, so it then makes and changes no stream. On a hub with
no auth callout it is a `permissions` user whose rules are a copy of `natsgrant.Topology()`, from
a seed only the provisioning Job holds: the grant makes and updates the declared streams and their
declared consumers by name, and a create or update carries a configuration of its holder's
choosing ([Permission sets](../README.md#permission-sets) says what that reaches). It is the one
identity outside a hold that makes a stream or a bucket.

`ListenerPermissions`, and through it `ListenerHostPermissions`, `WebhookListenerHostPermissions`,
`EdgePermissions`, `HostPermissions` and `DispatchPermissions`, holds the notification stream's
stored-message get, `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS` (a read-only read of one stored
message at a time; it can create, change or delete nothing), and `$JS.API.STREAM.NAMES` (read from
the meta leader after a stream-not-found answer to `STREAM.INFO` on a bucket write or stored
publish so a lagging assigned member is distinguished from a deleted stream). `SessionPermissions`
holds neither, so a session holding that set alone reads no stored message itself and takes its
own from the consumer its listener relays. `DaemonPermissions` holds the stored-message get, for
`legion state`'s read of each durable consumer's lag, and not `$JS.API.STREAM.NAMES`.
`ListenerPermissions` and every set built on it hold, for each key-value bucket they open, the
bucket's stream's info and no create or update of it, nor of the notification stream: the
topology makes each of them, so apply it (`envoy-infra topology apply`) before a program on this
hub starts.
This hub is one standalone server, so the apply makes every store at one copy.
The programs read existing stores and never create them or raise their copies.
They log `ENVOY_NATS_REPLICAS` as retired and ignore it.

The topology table chooses retention by declared lists: interest retention for the interest list,
work-queue retention for the work-queue list, and limits retention for every other store.
A work-queue row declares exactly one durable and its owner states its age; no production row
currently declares work-queue retention.
A bucket's `bucketStream` rendering normally allows roll-ups (`allow_rollup_hdrs: true`).
`topology.Store.NoRollup` instead declares `allow_rollup_hdrs: false`, which `topology apply`,
`streams update` and `streamset.Ensure` create with one `STREAM.CREATE` of the rendered stream
configuration rather than `CreateKeyValue`, which always enables roll-ups.
Such a bucket still supports KV puts and gets but refuses `Nats-Rollup` publishes.
No production row currently sets `NoRollup`, and copied buckets (`bus.CopiedBuckets()`) declare
neither it nor `AllowAtomic`: their `envoy-infra buckets create` route uses `CreateKeyValue`,
which cannot express either setting.

The buckets those sets grant are each one `bus.ListenerBuckets()` names, `envoy_interests`,
`envoy_roles`, `envoy_sessions`, `envoy_known_sessions`, `legion_agents`, `envoy_ci_state`,
`envoy_merge_state` and `envoy_dpop_proofs`, with `envoy_webhook_redelivery` for
`DispatchPermissions` alone.
`ListenerPermissions`, and the sets built on it, also hold `$JS.API.STREAM.PURGE.KV_envoy_merge_state`,
which retires one merge-state key's old generation.
Each is granted to every one of these users, and
[Permission sets](../README.md#permission-sets) says what that lets a session on a host write.
A listener whose user's grant does not yet carry `envoy_known_sessions` runs without that bucket
until the grant reaches it ([Permission sets](../README.md#permission-sets)).

The listener's send route asks whether a session's plugin still holds a NATS connection with one
core request on the session's relay subject, `notifications.envoy.deliver.<session id>`, answered
on a reply subject that names the session, `<reply inbox>.<session id>.<random token>`
(`bus.SessionReplySubject`: a new reply inbox of the listener's, the session's id, and 128 random
bits). Each relay frame's reply subject has the same shape under the relay's one reply inbox. The
probe waits only on the subject it made for that session, and the relay moves a frame only on a
reply whose subject names the session the frame was sent to.
It needs no rule of its own; [Permission sets](../README.md#permission-sets) names the entries
that carry it.

The listener, listener-host, webhook-listener, host, Dispatch, session and edge grants hold no
subject of the task bucket `legion_tasks`.
The topology service keeps its declared store's provisioning calls
([Permission sets](../README.md#permission-sets)).

`nkey` is the public key `envoy-infra seed generate` prints, and the seed stays in the secret
store it wrote (see [NATS seeds](../README.md#nats-seeds)): a host's listener reads it from there
into its `seed` with the hub's `natsUrl` as its `natsUrls`, and a Legion daemon reads its own. In the authorization `core`
renders (see [NATS authorization](../README.md#nats-authorization)), each of `users` is a keyed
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
`dispatchMachineId`, `daemon: true` and `permissions`, or none, or when its `nkey` is empty, named
by its index alone, as `users[1]: nkey is required`, since these come before the authorization has
checked the names. `githubWebhook: true` beside any kind but `listenerMachineId` is refused,
naming it, as
`users[0].githubWebhook is set beside machineId; it names the listener that receives GitHub's webhook, so only a listenerMachineId user takes it`.
A `machineId`, `listenerMachineId` or `dispatchMachineId` names the durable consumer
`listener-<id>` and queue group `envoy-listener-<id>`, spelled as the listener spells them: an
ordinary space, accepted only inside the id, becomes a hyphen, and each `.`, `*`, `>`, `/` or `\`
becomes `%` and two hex digits, so `host.example.internal` names
`listener-host%2Eexample%2Einternal`. The shared machine-ID rule refuses an empty id; leading or
trailing whitespace; a control character; any whitespace other than an ordinary space; an id
holding `%`, which starts every escape and so could give another id's names; and an id whose
durable is over NATS's 255-byte consumer-name limit, each escape counted as three bytes. The
listener refuses the same `%` and length at start. The refusal names the field itself, as
`users[1].dispatchMachineId holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names`. Two ids that give one durable name, of any kind
(`a b` and `a-b` collide), or one giving the hub's own listener's (the `hostname`'s), would put
two listeners on one durable and queue group, so the later one is refused, as
`users[2]: dispatchMachineId gives the same durable name as users[0].machineId` or
`… as the hub's own listener`. Every `dispatchMachineId` user also binds Dispatch's fixed durables
`delivery-events`, `delivery-jobs` and `legion-state-events`, so a second one is refused the same
way, as `users[3]: dispatchMachineId gives the same durable name as users[2].dispatchMachineId`.
So a machine's credential is rotated in its single entry, never beside it: the consumer declares
a new secret, empty (see [Making a seed](../README.md#making-a-seed)); `envoy-infra seed generate`
writes the new seed into it (it refuses a secret that does not exist or already holds a version);
the entry's `nkey` becomes the key it printed; and the client is pointed at the new secret and
restarted. A change to the hub's users rewrites its user data, which replaces the VM, and from the
`nkey` change until its own restart the client is refused. A user is refused too for each of the
authorization's own refusals under [NATS authorization](../README.md#nats-authorization), named as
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

### The auth service

With `authCallout`, the server admits every client that is not one of its users through the auth
service, which reads the client's token and answers with that connection's
grant, as [NATS authorization](../README.md#nats-authorization) renders it: one `auth_callout`
block inside the authorization block, whose `auth_users` is the key of every user above, the
hub's own seeded listener's and the session user's included; a `gcp:ClusteredNatsHub` listener
given `natsAudience` has no key there (below). After the
authorization block come the ping lines, `ping_interval: "20s"` and `ping_max: 2`, so a hung
replica of the auth service leaves the callout's queue group within 80 s. A static user
connects by its seed and the session user's client with no credential, and neither reaches the
callout. The authorization block sets no `timeout`, so nats-server's
default authorization timeout of 2 s stands, and the auth service must answer within 1.5 s:
whatever the timeout, a Go client (nats.go) fails at about 2 s, since the server sends it its first
PING after 2 s plus up to 20% (nats-server's server/client.go `setFirstPingTimer`) even while its
CONNECT still waits for the callout, and nats.go reads that PING as an error (the README's
[NATS authorization](../README.md#nats-authorization) gives the measurement). `authCallout.xkey`
is required: without it nats-server sends each connecting client's token to the auth service
unsealed, on `$SYS.REQ.USER.AUTH`. The service connects as `authCallout.serviceUser`, an entry of
`users` granted, as `permissions`, publish `$SYS._INBOX.>` and subscribe `$SYS.REQ.USER.AUTH`;
with `privateProjects` the hub enforces it, refusing a service user of any other kind and one
granted more (below). There is no `accounts` block: the service places each client in the global
account, beside the static users, so turning the callout on moves no stream.

A hub with `authCallout` keeps its own session listener (`listener`, or `gcp:ClusteredNatsHub`'s
`tailnet.listener`). With a seed, the listener connects as a user whose seed the hub stores, so its
key is in `auth_users` beside every other static user's, and it is admitted by its nkey with its
listener grant and never reaches the auth service (`gcp/clusteredhub_callout_live_test.go`,
`TestAClusteredHubsSeededListenerSkipsTheCallout`). `privateProjects` refuses that seeded
listener, as it refuses every user but the service's (below). `gcp:ClusteredNatsHub`'s listener
may connect through the auth service by its service identity instead: given `natsAudience`, it
presents a projected token of its own ServiceAccount, `<n>-listener`, for that audience, the hub
renders no user for it and `auth_users` holds no key of it, and the auth service admits it by the
broker's `BROKER_NATS_SERVICES` entry
`listener/<machine id>/*=system:serviceaccount:<namespace>:<n>-listener` as
`listener/<machine id>`, with the listener grant of that machine id (the same file,
`TestAClusteredHubsTokenListenerIsAdmittedThroughTheCallout`, against a stand-in auth service).
[The session listener](../README.md#the-session-listener) says what that mode needs: the entry,
the audience, the broker's issuer, the image and the order of the switch.

The provisioning Job that runs `envoy-infra topology apply` is admitted the same way, by its
service identity: the broker's entry `topology/-/*=system:serviceaccount:<namespace>:<name>`
answers its projected token as `topology/<account>` with `natsgrant.Topology()`, and the commands
connect with the inbox prefix `_INBOX_envoy._topology` (`natsgrant.TopologyInbox`), the grant's one
subscribe.

**What the callout alone does not change.** While the hub has a `sessionUser`, a TCP client presenting
no credential still becomes it without reaching the auth service, with the session user's grant:
publish to every `_INBOX.` subject and subscribe to every session's relay subject
(`core.SessionPermissions`). nats-server gives a client that presents no user name, password,
token or nkey the `no_auth_user`'s key, and skips the callout for a key in `auth_users`
(nats-server v2.15.1 `server/auth.go:919-922` and `:756`); the same test measures it. So turning
the callout on gives a client that presents a token its own grant, and narrows no TCP client that
presents none. That needs the `sessionUser` removed, which refuses every client that presents no
credential: do it only once every client presents one. On a clustered hub with `websocket`, the
server refuses the anonymous fallback and every static NKey user on that listener; authenticated
WebSocket clients go through the same callout as other clients.

`privateProjects` says the deployment may make a Dispatch project private, which the deployment's
requirement for private projects allows only while every client connects through the auth service. So it is
refused, as a `core.InputError` naming `privateProjects`, without `authCallout`
(`privateProjects: a project can be private only while the server admits each client through the
auth service, and the authorization has no callout`); beside a `sessionUser`
(`privateProjects: sessionUser "<name>" is noAuthUser: a client presenting no credential would
become it while a project is private`); beside any entry of `users` but the service's
(`privateProjects: users[<i>] "<name>": a stored client seed while a project is private`); beside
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
<machineId|listenerMachineId|dispatchMachineId|daemon> user, whose seed its client stores; the auth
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
[NATS authorization](../README.md#nats-authorization)). nats-server copies it into every
authorization request. The auth service does not read it yet: its private-hub admission, later
work, is to admit Dispatch's hub-admission proof only on a request that carries it, and there to
admit a listener only in required privacy mode. A change that brings
the hub to what `privateProjects` demands (the callout, no session user, no client user beside the
auth service's) reaches a running server only when that server restarts: it changes `auth_callout`,
its `auth_users` or `no_auth_user`, and nats-server 2.15.1 refuses that whole reload, the tag that
comes with it included. On `gcp:ClusteredNatsHub` each pod takes such a change as the pod roll
restarts that pod (below), and until then it keeps its old `no_auth_user`, seeded users and tags.
The tag alone arrives sooner. When it is the only change in `auth.conf`, as when `privateProjects`
is set or removed on a hub that already has the callout and the auth service's user alone, the
reloader's reload adds it to (or removes it from) a pod before the roll restarts that pod, and that
reload closes each client the auth service named, which reconnects through the callout
([A reload, not a replacement](#a-reload-not-a-replacement)). Beside `privateProjects` the chart
waits on the hub pods' NetworkPolicy, so no pod takes the tag, by reload or by restart, before the
policy that closes 8222 is applied. On `gcp:NatsHub` the VM takes the demands and the tag when the
group replaces the VM. Turn on Dispatch's `DISPATCH_PRIVATE_PROJECTS` only after the hub's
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
secret and writes the seed with `envoy-infra seed generate`, whose printed key is `listener.nkey`
(see [Making a seed](../README.md#making-a-seed)). The seed reaches the listener's environment as
`NATS_NKEY_SEED` through `docker run --env-file`, which Docker reads as root, since the listener's
image runs as an unprivileged user.

The listener's user holds a grant on the `envoy_listener` bucket (`ListenerPermissions`),
which is for a machine's delivery lease, the hand-back marks of its stopping pods
and its delivery ledger.
No listener opens the bucket yet:
the listener of dispatch://INFRA-557 and dispatch://INFRA-6344 will.
By a key write, each user may write only its own machine's keys there:
`lease.listener-<machine id>` (the lease),
`handback.listener-<machine id>.*` (the lease's hand-back marks)
and `delivery.listener-<machine id>.*.*` (the delivery ledger)
(`natsgrant.ListenerState`),
with the machine id spelled as in the bucket's keys (`bus.ListenerLeaseKey`).
[Updating a hub](#updating-a-hub) says what the release that adds this grant does to each hub.

The listener's user also holds a grant on the `envoy_last_seen` bucket,
which is for every session's last-seen record, `seen.*`.
No listener opens this bucket yet either; the same later listener will.
Each user may write and read every session's record there (`natsgrant.LastSeen`),
because a role claim names its holder session and no machine,
so that listener will read a record across machines.
A grant acts on subjects alone, so every listener user can still purge either bucket
with a `Nats-Rollup: all` write to a key it may write
(see [Permission sets](../README.md#permission-sets)).
No listener user can change either bucket's configuration: its grant holds no
`$JS.API.STREAM.UPDATE` of either.
The same release adds this grant ([Updating a hub](#updating-a-hub)).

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
one message every 60 seconds divided by the rate, up to the burst. The counts are the listener
process's own, so a restart of the listener, or a new VM, fills each count again. The sender is
the session that a secrets-broker token proves, else the request's `source_session`. A message
with another `source`, such as `dispatch` or `envoy`, is not counted, with a secrets-broker token
or without one. Neither is a message with no sender, which is how the Legion daemon sends its
notices.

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
landed. Otherwise it stores the first copy and costs one. A role
send's `504` costs one whether or not a forward went out, also when the window ended before the
first forward. The listener does not tell a `504` that forwarded nothing from one whose forward
the stream may hold. A refusal before any store or wake report, such as a `400`, `403`, `413` or
a `503` before the listener sent anything (one while it waits for NATS to reconnect), costs
nothing. A repeat the listener recognises costs nothing too: the stream's `duplicate` answer, a
repeat of a role message kept for the role's next holder, and a repeat of a role forward the route
made in the last 10 minutes. So does an echo, a role message from the session that holds the role.
A `duplicate` that answers the listener's own second send, the bus's resend after the connection's
loss took the first send's answer or a publish made again after an unanswered send was refused as
still in process, costs one, since the first may have stored the message. A role send's
echo, repeat or `403` costs nothing only while the send has made no forward, since an earlier
forward may have stored the message. A repeat that finds the count at 0 is refused as a new
message is. The clients show the sentence and do not send the message again by themselves, except
the Legion stall notice, whose sender waits the seconds and sends it again at most 3 times
([The listener's sender limit](../README.md#the-listeners-sender-limit)).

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
`listener` and its `allowedHosts`, `sessionUser`, `authCallout`, `tags`, `tailnetDnsName`,
`natsImage`, `tailscaleImage`) or to `machineType`, `diskType`, `diskSizeGb`, `network` or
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
hub reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that limits Dispatch's lane and GitHub's lane adds a publish deny to every set built
on the listener grant: `notifications.dispatch.>` and `notifications.github.>` to
`ListenerPermissions`, `ListenerHostPermissions` and `HostPermissions`, and
`notifications.github.>` with the listener's resume lane, `notifications.envoy.resume.>`, to
`DispatchPermissions` (see [Permission sets](../README.md#permission-sets)). That changes the
rendered users of every hub with a `listener`, a `machineId`, a `listenerMachineId` or a
`dispatchMachineId` user: upgrading such a hub to it replaces its VM once, with the outage below,
and a hub with none of them keeps its VM. A clustered hub reloads its users instead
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
`WebhookListenerHostPermissions`; `DispatchPermissions` keeps the lane open (see
[Permission sets](../README.md#permission-sets)). That changes the rendered users of every hub with
a `listener`, a `machineId` or a `listenerMachineId` user: upgrading such a hub to it replaces its
VM once, with the outage below, and a hub with none of them keeps its VM. A clustered hub reloads
its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that declares ClickHouse's durable `clickhouse-ci` on `ENVOY_CI_EVENTS` adds its info
and creates to `WebhookListenerHostPermissions`, which changes the rendered user of every hub with
a `githubWebhook` user: upgrading such a hub to it replaces its VM once, with the outage below, and
a hub with none keeps its VM. A clustered hub reloads its users instead
([A reload, not a replacement](#a-reload-not-a-replacement)). The same calls join
`natsgrant.Topology()`, so a topology `permissions` user that holds a copy of the earlier grant is
refused the durable's info and create until its copy is taken again.
The release that adds the fresh consumer names (`ENVOY_CONSUMER_NAMES`) adds the selection bucket
`envoy_session_consumers`'s calls, with no create or update of its stream, to `ListenerPermissions`,
and so to `ListenerHostPermissions` and `WebhookListenerHostPermissions`, which changes the
rendered users of every hub with a `listener` or a `listenerMachineId` user: upgrading such a hub
to it replaces its VM once, with the outage below, and a hub with neither keeps its VM. A
clustered hub reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that adds `listener.senderMessagesPerMinute` and `listener.senderMessageBurst` renders
neither variable for a hub that sets neither input, so such a hub keeps its VM. Setting, changing
or removing either input changes the listener's `docker run` command in the cloud-config, so it
replaces the VM once, with the outage below, and the new VM's listener starts with every sender's
count full.
The release that removes the task bucket's reads from `ListenerPermissions` also removes them
from `ListenerHostPermissions` and `WebhookListenerHostPermissions`.
This changes the rendered users of every hub with a `listener` or a `listenerMachineId` user.
Upgrading such a hub replaces its VM once, with the outage below.
A hub with neither keeps its VM.
A clustered hub reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release that adds `$JS.API.STREAM.NAMES` to the listener grant adds that subject to
`ListenerPermissions`, `ListenerHostPermissions`, `WebhookListenerHostPermissions`,
`HostPermissions`, `DispatchPermissions` and `EdgePermissions`, while `SessionPermissions` and
`DaemonPermissions` gain nothing of it; that changes the rendered users of every hub with a
`listener`, a `machineId`, a `listenerMachineId` or a `dispatchMachineId` user: upgrading such a
hub to it replaces its VM once, with the outage below, and a hub with none of them keeps its VM. A
clustered hub reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
The release that takes every stream's create and update out of `HostPermissions`, and adds a
subscribe deny of `notifications.ci.>` to every set built on the listener grant but the edge
listener's and Dispatch's (`ListenerPermissions`, `ListenerHostPermissions`,
`WebhookListenerHostPermissions`; `HostPermissions` had it), changes the rendered users of every
hub with a `listener`, a `machineId` or a `listenerMachineId` user:
upgrading such a hub to it replaces its VM once, with the outage below, and a hub with none of them
keeps its VM. A clustered hub reloads its users instead
([A reload, not a replacement](#a-reload-not-a-replacement)). Its host listener then starts only
where the notification stream and the buckets it opens already exist.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
The release that takes every stream create and update out of the sets built on the listener grant
(the notification stream's and each bucket's, and in `DispatchPermissions` the webhook redelivery
bucket's) changes the rendered users of every hub with a `listener`, a `machineId`, a
`listenerMachineId` or a `dispatchMachineId` user: upgrading such a hub to it replaces its VM
once, with the outage below, and a hub with none of them keeps its VM. A clustered hub reloads
its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
Apply the topology to the hub (`envoy-infra topology apply`) before the upgrade.
The release that reserves `notifications.envoy.fanout.owner.>`, `notifications.envoy.context.>`,
`notifications.envoy.authority.>`, `notifications.envoy.deadletter.>`, `notifications.envoy.writer.>`
and the literal `notifications.envoy.agentinput.cut` adds them to the publish deny of every set
built on the listener grant: `ListenerPermissions`, `ListenerHostPermissions`,
`WebhookListenerHostPermissions`, `HostPermissions` and `DispatchPermissions`.
That changes the rendered users of every hub with a `listener`, a `machineId`, a
`listenerMachineId` or a `dispatchMachineId` user: upgrading such a hub replaces its VM once,
with the outage below, and a hub with none of them keeps its VM.
A clustered hub reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release also moves the topology to version 3, so apply the topology to the hub (`envoy-infra topology apply`) before the upgrade.
Each program then opens the stores the apply made.
A required store missing at the start prevents serving; the program sends no create or raise.

The release that adds `notifications.ci.>` to the publish deny of every set built on the listener grant changes `ListenerPermissions`, `ListenerHostPermissions`, `WebhookListenerHostPermissions`, `HostPermissions`, `DispatchPermissions` and `EdgePermissions`.
The auth service's `listener`, `webhook-listener` and `edge-listener` answers keep the same deny.
That changes the rendered users of every hub with a `listener`, a `machineId`, a `listenerMachineId`, a `dispatchMachineId` or an edge-listener permissions user.
Upgrading such a VM hub replaces its VM once, with the outage below, and a hub with none of them keeps its VM.
A clustered hub reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
Update the broker first, then the hub's users, with that release.
On a clustered hub, wait until every server has loaded the new `auth.conf` and the callout clients have connected again through the updated broker.
On a VM hub, the users update is the VM replacement, and the new VM starts its listener at boot.
That listener does not serve until the apply makes each store it requires, and its unit `envoy-listener.service` (`Restart=always`) starts it again if it exits.
Run the `envoy-infra topology apply` that first creates `ENVOY_CI_EVENTS` only after every server serves the new users.
No repository program publishes directly under `notifications.ci.`, so the deny removes no working path.

The release that adds the delete of the catch-up service's durable, `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.catchup-retirements`, to the publish deny of every grant, and `notifications.envoy.retire.*` to the store-service lanes the sets built on the listener grant deny, changes every set: `ListenerPermissions`, `ListenerHostPermissions`, `WebhookListenerHostPermissions`, `HostPermissions`, `DispatchPermissions`, `EdgePermissions`, `SessionPermissions` and `DaemonPermissions`.
Every answer of the auth service carries the same deny, the operator's in each phase included.
That changes the rendered users of every hub with a `listener`, a `machineId`, a `listenerMachineId`, a `dispatchMachineId`, a `daemon`, an edge-listener permissions user or a `sessionUser`.
Upgrading such a VM hub replaces its VM once, with the outage below, and a hub with none of them keeps its VM.
A clustered hub reloads its users instead ([A reload, not a replacement](#a-reload-not-a-replacement)).
The release also adds `notifications.envoy.retire.*` to `ENVOY_NOTIFICATIONS`' subjects and declares the catch-up service's pull durable `catchup-retirements` on it, which the topology service's grant creates by its exact name.
Update the broker first, so the auth service answers the topology service with that create, then apply the topology to the hub (`envoy-infra topology apply`), which adds the subject and makes the durable.

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

A hub that comes up on a new, empty data disk (a new `hostname` or `zone` above) holds no key-value
bucket, and no listener creates one ([the module README](../README.md#envoy-infra-buckets)).
Every listener that reaches it answers 503 to each write and names the missing buckets on
`/healthz` until the operator creates them: a running one as 200 `degraded`, and one that starts
meanwhile as 503 `waiting`, since its start serves no route, so its health check fails.

The steps below are for a `gcp:NatsHub` that its clients still use. A deployment that has moved
its clients to [the clustered hub](#the-clustered-hub-gcpclusterednatshub) creates a missing bucket
on that hub, as [the module README](../README.md#envoy-infra-buckets) says, and runs none of these
steps against its former VM.

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
operator an identity the auth service admits
([the module README](../README.md#until-the-cutover-create---break-glass) has the command). It
runs as the NATS user of a listener of the same hub, with one `--bucket` for each bucket. Read that
user's seed for that run alone, through a pipe, and never write it to disk. It is the same create:
it makes only an absent bucket, leaves a bucket that is there as it is, and needs no listener
stopped. The pull request that
removes the listener users' create grant at the cutover deletes the flag and this paragraph.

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
request, or its tag holds the closing pull request's merge commit". The merge group's judge reads
no release notes and checks the records below only against each other, so each statement that
this test decides is checked by a reviewer.

- The order: each service's release whose rule passes the new image is deployed first, and the
  hub moves after, so no service is refused by its hub mid-move.
- The module move, for every pin move to another NATS release, a rollback included. Envoy's tests
  run the nats-server release that production runs, a listed patched build counting as its base
  release, so a cybermonklabs/legion pull request moves the module to that release first, back as
  well as forward. It edits `packages/envoy/go.mod`'s and `packages/envoy/infra/go.mod`'s
  nats-server and the `go.mod` and `go.sum` files that `go work sync` changes;
  `testnats.HubImage` and its row in `.github/ci-images.yaml`, which `server_version_test.go`
  finds by the constant's digest; the `services:` NATS image of `ci.yaml`'s test legs;
  `testnats.Image` and its row, whose version the same test holds to the module's; and the release
  `lastseqfault.Run` requires of the server it links. It also ports the hooks to the release
  (`packages/envoy/internal/testnats/testdata/hooked/v<release>/`) and updates the fault cases'
  expected outcomes, dropping the earlier declarations on the run that links the release, while
  build (2)'s run (below) keeps them until its window ends. Where `go.mod` names a NATS release with
  no `replace`, the moving pull request's reviewer also checks that release by the go-live read's
  test. The one exception to the module going first is an incident rollback to the hub's previous
  pin, whose release's fault cases already ran: it may go first, with the module pull request
  following, and the gap between the two is a residual risk. Where the rule holds a service on a
  list of patched builds that names only the patched build, a rollback to a stock release fails
  closed for that service, which refuses the hub until a release it passes runs again.
- The regression run: the module pull request's merge-group run of `lastseqfault_test` and
  `lastseqfault_listener_test`. The pin pull request is approved only once that pull request
  merged with a clean run. Where the run's linked nats-server is at or above the rule's minimum,
  or, with no minimum set, at or above a release that a shipped-fix record in
  `packages/envoy/internal/lastseqfault/asks` names, the judge fails every harm, a declared one
  and a varying trial's included, since a fixed release has none to declare. On harm there, the
  pin does not move: the release goes on the rule's refused list instead, and that refused version
  reaches each service's release from `main` before any later pin move, so a running check
  refuses it before the hub can run it. Below the minimum, or with none set and no shipped-fix
  record naming a release at or below the run's, every release still has the fault, so the
  regression judge does not apply and the person's answer governs: on "decline a patch" a pin move
  passes, and on "patch" only a move to a listed patched build passes.
- A move to a later cut of the same base release. The release line's pull request that moves the
  module's `replace` to the cut moves with it the stamp's value (the one value the repository's Go
  build stamps as the linked nats-server's `gitCommit`), `testnats.HubImage` and its row, and the
  `services:` NATS image. While the rule has a value, a hold or `General`, and no minimum is set,
  that pull request also lists the cut by its `version` and `git_commit`; only while the rule is
  unset may it go without a listing. Each pull request that makes the `replace` name a cut of the
  release line writes that cut's record,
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
  The hold stays until `General` or the minimum is set, and no release drops it before then; a
  service whose rows land on `main` later declares its harm on build (2), and its declaring pull
  request adds that service to the record and to the hold.
- Build (2), from each pull request that makes `go.mod` name a release that carries the fix, a cut
  carrying the fix's member or a NATS release at or above the first fixed release that the
  shipped-fix record of that release's line names in its `FirstFixed`, until `General` or the
  minimum is set. In that window the merge group runs the fault cases on two hooked builds: the
  linked release, where no trial of Envoy's own code may show harm, and build (2), the build without
  the fix, where the declarations apply. Each such pull request makes its release's build (2): for a
  cut on a release without the fix, the cut with the fix's member reverted by the fix's own diff,
  kept beside the hooks as `v<base>/loadlastseq-fix.patch`, with its hooks; for a fixed NATS release
  or a cut on one, NATS's last release without the fix. The pull request that first moves Envoy's
  nats-server, or its `replace`, to a release of a line that NATS says carries the fix, or to a cut
  on such a release's base, writes that line's shipped-fix record in `asks` where the line has none:
  `asks.AnswerMinimum`, `Build` (the release's `version` and `git_commit`), the line (its major and
  minor version) and `FirstFixed`, the first published release of the line that carries the fix,
  which the record's reviewer checks by the go-live read's test.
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
The VM hub runs no writer hold, and until the auth service's cutover admits an operator
identity, the clustered hub runs no hold either.
After `pulumi up`, create each missing copied bucket with `envoy-infra buckets create
--break-glass`, as a listener's NATS user of that same hub, with one `--bucket` for each missing
bucket ([the module README](../README.md#until-the-cutover-create---break-glass) has the command).
Read that user's seed for that run alone, through a pipe, and never write it to disk.
It creates only buckets the hub reports missing, leaves each existing bucket as it is, takes no
writer proof and needs no listener or Dispatch stopped.
A replacement that keeps the disk (`recreate-instances`, a new template) keeps every bucket,
and needs none of this.
=======
The VM hub runs no writer hold.
After `pulumi up`, make each missing store, every missing copied bucket among them, with
`envoy-infra topology apply --seed-file <path>` as the hub's static topology user, a `permissions`
user whose rules copy `natsgrant.Topology()`
([the module README](../README.md#a-missing-bucket-on-each-hub-kind) has the command).
Read that user's seed for that run alone, through a pipe, and never write it to disk.
The hub runs one server, in no cluster, so the apply makes every store at one copy. It makes only
what the hub lacks or holds below its row, deletes nothing, takes no writer proof and needs no
listener or Dispatch stopped.
A replacement that keeps the disk (`recreate-instances`, a new template) keeps every bucket,
and needs none of this.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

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
  lines under [What `check` and `verify` print](../README.md#what-check-and-verify-print) rest on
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
`example-host-a`, the host whose listener [the module's YAML example](../README.md#yaml)
runs; `example-operator`, a client with permissions of its own; and `example-dispatch`, the user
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
      users:
        - name: example-host-a
          nkey: UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO
          machineId: example-host-a
        - name: example-operator
          nkey: UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG
          permissions:
            publish:
              allow: [">"]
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
`core`'s `Render` under the same header, so the same `users`, seeded listener and `sessionUser`
give the same authorization byte for byte (`TestClusteredNatsHubRendersTheVMHubsAuthorization`).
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
6. Start them.

Nothing holds the state `check` found through the restores: a writer that starts between steps 2
and 6 gets past it, the "unheld restore" the command warns of on every `check` run, until
the coming server-side hold lands, which leaves no writer but the operator a connection.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
A move from the VM hub to the clustered hub carries no key-value bucket in this build.
`envoy-infra buckets backup` runs only inside the writer hold, and the VM hub runs none, so no
bucket can be backed up there; and `envoy-infra buckets restore --from <dir>` takes only a
directory whose `manifest.json` a `buckets backup` wrote (the module README's
[`envoy-infra buckets`](../README.md#envoy-infra-buckets)).
So the clustered hub's buckets are made new and empty, with three copies: inside its writer
hold with `envoy-infra buckets create --reason <why> --replicas 3`, or, before the hold runs
there, with `create --break-glass --replicas 3` as
[the module README](../README.md#until-the-cutover-create---break-glass) gives.
With no `--replicas`, a bucket gets `ENVOY_NATS_REPLICAS` copies, or 1 where that is unset.
Never restore a bucket with `nats stream restore`, which nothing holds.
=======
A move from the VM hub to the clustered hub carries no key-value bucket in this build.
`envoy-infra buckets backup` runs only inside the writer hold, and the VM hub runs none, so no
bucket can be backed up there; and `envoy-infra buckets restore --from <dir>` takes only a
directory whose `manifest.json` a `buckets backup` wrote (the module README's
[`envoy-infra buckets`](../README.md#envoy-infra-buckets)).
So the clustered hub's stores are made new and empty, with three copies: by `envoy-infra topology
apply`, which takes the table's three copies on any server in a cluster, as the topology service
through the auth service, or, inside its writer hold once the hold runs there, with
`envoy-infra buckets create --reason <why> --replicas 3`
([the module README](../README.md#a-missing-bucket-on-each-hub-kind) gives each route).
With no `--replicas`, `buckets create` gives a bucket `ENVOY_NATS_REPLICAS` copies, or 1 where that
is unset.
Never restore a bucket with `nats stream restore`, which nothing holds.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

The rendered `auth.conf` is a key of the chart's ConfigMap `<n>-config`, beside `nats.conf`, which
includes it; like the VM's metadata, the ConfigMap holds it in the clear, public keys only.

### A reload, not a replacement

A users change replaces the VM of a `gcp:NatsHub` (see [Updating a hub](#updating-a-hub)). On the
clustered hub it rewrites `auth.conf` in place, since the hub's own provider updates ConfigMaps
rather than replacing them, and the chart's config reloader beside each server, which watches
`nats.conf` and `auth.conf`, signals nats-server to reload once the kubelet has updated the mounted
file. No server restarts: on three local nats-server 2.15.1 processes with the real reloader
0.24.0, a client kept its connection id with zero reconnects while a user was added (it could then
connect) and removed (it was then refused), and every server's PID stayed the same. That client
was a static user. Beside a callout, every reload, whatever it changes, also decides each callout
connection again (`server/reload.go:1651-1654`, `:1706-1707`, `:2091-2093`): a client the auth
service named, which Envoy's auth service does for every client it admits, names no configured
user, so the reload closes it and it reconnects through the callout
(`server/auth_callout.go:326-333`; `server/reload.go:2291-2299`, `:2349-2352`, `:2398-2432`), and
an unnamed client that presented no user name or nkey goes through the callout again on its live
connection (`server/reload.go:2354-2358`). Static users, the auth service's own among them, keep
their connections. The chart's own checksum annotation, which would restart the pods on any change
to the ConfigMap, is off.

The session user is the exception. nats-server 2.15.1 refuses a whole reload that changes
`no_auth_user`, logging `config reload not supported for NoAuthUser`, and keeps the users it had,
so a new session user takes effect only when a server restarts. The hub therefore writes the
session user's public key into the hub pods' annotation `envoy-infra.sjawhar.dev/no-auth-user`
(absent without a session user): adding, removing or changing the session user changes the pod
template, and the StatefulSet replaces its pods one at a time, each server restarting on its own
claim while the other two serve. Without `authCallout`, any other users change leaves the pod
template as it was; while `authCallout` is set, a users change that adds, removes or rekeys a user
rolls the pods too (the callout, below), and only a change of a grant, or of a name, which is only
a comment beside its key, leaves the template as it was. A users change made in the same update as
a session-user change applies, with it, as each pod restarts. The roll must start from the new
`auth.conf`: a pod restarted on the old file keeps the old session user, and the reload that later
brings the new file is refused. The same holds for the store's roll below, from the new
`nats.conf`, and for the callout's, from the new `auth.conf`. So the StatefulSet's annotation
`config.kubernetes.io/depends-on: /namespaces/<namespace>/ConfigMap/<n>-config` makes pulumi-kubernetes
apply the StatefulSet only after the ConfigMap, with or without a session user, and a ConfigMap
update that fails stops the update before any pod rolls.

The file store's limit is the second exception. nats-server 2.15.1 refuses a reload that lowers
`max_file_store`, logging `config reload not supported for decreasing jetstream max memory and
store`, and a reload is all or nothing against the options the server runs with: once `nats.conf`
holds a lower limit, every later reload is refused too, a users change in `auth.conf` among them,
until the server restarts. The local cluster test shows it: with a lower `max_file_store` written
beside a new user, the reload was refused and the user was refused too, and the restarted server
admitted it. The hub therefore also writes the limit into the hub pods' annotation
`envoy-infra.sjawhar.dev/max-file-store`, so any change of `maxFileStoreGb`, given or derived from
the topology table's byte limits, rolls the pods onto the new `nats.conf`; a raise, which
nats-server could reload, rolls them as well. Each pod the roll restarts starts on the new
`nats.conf`, by the same depends-on order as the session user's roll: a pod restarted on the old
file would keep the old limit, and the reload that later lowers it would be refused, with every
reload after it. A plugin release whose table changes the derived limit therefore rolls the pods
too, unless `maxFileStoreGb` holds the limit the hub runs with (the README's disk-growth steps).

The callout is the third exception. nats-server 2.15.1 refuses a whole reload that adds, removes or
changes `auth_callout`, logging `config reload not supported for AuthCallout`
(`gcp/clusteredhub_callout_live_test.go` measures it, with a grant change on the same server as the
control that reloads), and `auth_users` lists every user's key, so adding or removing a user changes
it too, as does a clustered listener's move between a seed and `natsAudience`, which adds or removes
its key. The ping lines that follow the authorization block beside a callout (the README's
[NATS authorization](../README.md#nats-authorization)) come and go only with that block, so the one
reload of them the server would take is an edit of their value (`server/reload.go:1751-1754`).
`pingIntervalOption.Apply` only logs (`server/reload.go:670-672`), and `setPingTimer` reads the
interval when it re-arms (`client.go:6037-6050`), so each connection would take such an edit at
its timer's next re-arm, within one interval of 20 s. The hub writes the SHA-256 of `auth.conf`'s
callout lines, `core.Authorization.CalloutLines()` (the `auth_callout` block, which has no
`timeout` line, the ping lines and, beside `privateProjects`, the server tag), into the hub pods'
annotation `envoy-infra.sjawhar.dev/auth-callout` (absent without `authCallout`), which rolls the
pods, by the same depends-on order as the session user's roll, on a change of any of them: a pod
restarted on the old `auth.conf` would keep the old callout, and the reload that later brings the
new one would be refused. nats-server also reloads `server_tags` (`server/reload.go:360-366`,
`:1698-1699`), so a change of the tag alone reaches a pod by its reloader before the roll restarts
it, and that reload, like every reload, decides each callout connection again (above). The roll
is there so that every server takes a change of these lines at one known moment, its pod's restart,
after the ConfigMap is applied; a reload comes when the kubelet updates the mounted file, which
nothing orders. The ping lines are in the digest so that every server applies an edit of them at
that moment, with every connection's timer started fresh. The routes' own ping in
`nats.conf`'s `cluster` block
([below](#two-ports-guarded-by-the-networkpolicy-alone)) appears and goes with the callout, so it
always arrives with a roll. A change of a user's grant or name alone leaves the lines and the pods
as they were, and the reloader applies it. A
`gcp:NatsHub` needs none of this: its configuration is the instance template's `user-data`
(`gcp/natshub.go:807`), and the group replaces its VM on a new template (`PROACTIVE`, `REPLACE`,
`RECREATE`: `gcp/natshub.go:834-840`), so any configuration change restarts its server already.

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
loses what is in transit: a measurement with a 3 s interval lost 30 of 40 MB. Beside a callout
only, the hub's chart values therefore merge `ping_interval: "30s"` and `ping_max: 2` into
`nats.conf`'s `cluster` block (`config.cluster.merge`). These are the routes' effective values
without a callout: the 2-minute default capped at `routeMaxPingInterval`, 30 s
(`server/route.go:144`, `:152`; `client.go:6005-6010`), and the default `ping_max` of 2
(`const.go:123`; a route falls back to the top-level value, `client.go:5983-5986`). Only client
connections get the 20 s ping. Without a callout the cluster block is as it was. `gcp:NatsHub` and
the AWS service run one server each, with no routes. `gcp/clusteredhub_ping_live_test.go` runs two
servers on the rendered configuration, the route through a proxy limited to 0.4 MB/s: with the pin,
a 40 MB burst does not close the route as stale within 60 s of the burst's start, and without it
the top-level 20 s ping does, within 60.5 s of the moment the sending server has queued the burst.

The session listener's `/v1` on 9020 is the second port a policy guards. Declared as
`tailnet.listener` with no `clientNamespaces`, that listener carries
`ENVOY_API_ALLOW_UNAUTHENTICATED=1` and no `ENVOY_API_TOKEN`, and the component takes no token
input for it, so its `/v1` answers with no credential at all. The NetworkPolicy `<n>-listener`
then admits TCP 9020 from the tailnet hosts' pods alone, and that is what keeps every other pod of
the cluster off `/v1`. A listener declared as the hub's own `listener`, or given
`clientNamespaces`, is admitted to by the pods of those namespaces as well, and requires each
caller's projected ServiceAccount token instead of the flag, so the policy is not its only guard
([The session listener](#the-session-listener)).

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

On a hub that also runs an `authCallout`, each server's accepted reload closes every connection the
auth service admitted to that server, and each such client reconnects through the auth service. The
auth service names each user in its answer, which nats-server keeps as the connection's username
(nats-server 2.15.1 `server/auth_callout.go:325-334`). Every reload counts the `users` option as
changed, whatever the file holds (`server/reload.go:1651-1654`, `:1706-1707`), and that option is
an authorization change (`usersOption` embeds `authOption`, `server/reload.go:387-389`, `:308-310`),
so each of the `routes` and `authorization` reloads runs `reloadAuthorization`
(`server/reload.go:2067-2068`, `:2091-2092`), which finds no configured user of that name and
closes the client (`server/reload.go:2413-2431`, closed at `:2350-2352`), with no log line at the
hub's default level, since nats-server logs a client's close at debug (`server/client.go:2133`).
The client then reconnects and the callout runs again. This closes every callout client, not
only one the service would now refuse, and it happens on every accepted reload of a hub with a
callout, a reload of an unchanged file and any account layout included (measured on nats-server
2.15.1 with the hub's own render; a reload whose answer names no user keeps its clients, the
control). A reload that changes the `auth_callout` block itself is refused instead (`config reload
not supported for AuthCallout`). A reload reconnects a callout client even though it reconnects no
static user whose configured entry is unchanged, because the callout, not the configuration, names
the callout client's user.

So each of the three stages costs every callout client on the hub at least one reconnect, and up to
one for each of the three servers. Each server's reload closes only its own clients (nats-server
2.15.1 `server/reload.go:2291-2299`), so on the three-server hub a client a reload closes can
reconnect through the hub's client Service to a server that has not reloaded yet and be closed there
too: up to one reconnect per server per reload, for any reload, not only these stages. This count is
read from the nats-server source and the hub's three-server layout, not measured on three servers.
`env` rolls the pods one at a time, which drops each pod's clients as it restarts it; `routes` and
`authorization` are each one reload per server, when that server's reloader sees the new file. The
auth service must be answering before each stage's reload or roll: a reconnecting client is admitted
again only if the callout answers within the hub's budget (the authorization timeout, 2 s by
default, within which the service answers in 1.5 s, above), so if the service is down when a stage
lands, every callout session on the hub stays closed until it answers. The stage order does not
change. A rollout that runs before the callout is turned on avoids the reloads' reconnects, since no
callout connection exists yet; its `env` roll still reconnects every client, as any roll does.

A reload closes only the routes the server accepted that now fail the credential check, never one
it opened itself (`server/reload.go:2367-2376`, `route.go:2484-2530`). So a process that joined as
a route during `env` or `routes` keeps the routes the hub's servers opened to it, and once
`authorization` applies it can read the password: it sends one INFO naming another server with
`auth_required: true`, and the server that reads it dials that address as an implicit route with
the user `route` and the route password (`route.go:702-713`, `:1092-1094`). Measured on local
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
pass.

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
`server/client.go:2125` in 2.15.1 and `:2146-2153` in 2.15.3).
Version 2.15.3 appends `, Host: <host>:<port>` when the route's URL is known; neither tag authenticates the peer's name.
A name that holds a newline writes the lines after it, and the auth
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
can make the check stricter, and can turn exit 1 for that peer's own connections into exit 2, but
cannot make it pass, on one condition: authorization loads more than 10 s after each pod's
container started, which the `env` roll and the two applies after it give, each one after the one
before has finished. Within those 10 s a reader with the password could forge a start line the
start rule takes, so the check holds to it: when the runtime read the `Reloaded: cluster` line of
the reload that loaded authorization within 10 s of the container's `startedAt`, it is exit 2.
Measured in this change's review: env, the record, routes, authorization and the reader within
4 s of the start let a forged start line pass; the same line written more than 11 s after the
start gave exit 1. A log with any line that carries no time of the runtime's is judged by no rule,
since which of its lines the server wrote cannot be told, and is exit 2; `routes check` always
reads with `--timestamps`.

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
  `Route connection created` line (`server/route.go:2104` in nats-server 2.15.1) names the connection's
  peer. On nats-server 2.15.3, a solicited connection's line ends with ` (<host>:<port>)`
  (`server/route.go:2110-2113`). The check accepts both forms and reads the peer address before
  `rid`, not the configured host in parentheses.
  The rule's window opens at the `Trapped "hangup" signal` line that began the reload that loaded
  authorization: nats-server logs it when it traps the reloader's hangup, before it reads the new
  configuration (`server/signal.go:58-82`), then publishes the new options
  (`server/reload.go:1561`), from which moment a route the hub dials carries the password
  (`server/route.go:1064`, `:1092-1093`), and only then logs `Reloaded: cluster`
  (`server/reload.go:470`), at a delay nothing bounds; the chart's config reloader sends that
  hangup (nats-server-config-reloader 0.24.0 signals SIGHUP unless told otherwise, and the chart
  tells it nothing). That hangup is the first one after the routes stage's reload,
  `Reloaded: cluster routes` (`server/reload.go:553`), which began with a hangup of its own; a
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
  a peer the hub dialed got the password 4 times. Older server logs do not say which side opened a
  connection. The 2.15.3 suffix identifies a solicited connection, but its creation line alone does
  not confirm what the peer received. The check neither condemns nor clears these connections.
  Find what ran at that address, and treat the password as read unless it is accounted for.
  Exit 1 there would let any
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
(nats-server 2.15.1 `server/reload.go:543`). So after such a rollback, or a failed reload, treat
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
compares route URLs whole (`urlsAreEqual`, `reflect.DeepEqual`, `server/util.go:178-180`;
`reload.go:530-543`), so it removes every old URL.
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
pod. One pod runs it, as its `machineId`, and no input changes that count.
Two copies would contend for the one durable `listener-<machine id>`: the second waits 135
seconds for it (`cmd/listener/durable.go`, `durableBindDeadline`), then exits, and is restarted
again and again. That holds until cybermonklabs/legion#2404 gives the listener a delivery lease.
The module's README lists the five objects the listener's name carries
([The session listener](../README.md#the-session-listener)).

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
`/v1` serves, since its startup probe passes only then (below), and `/v1`
opens without waiting for the durable, which the old pod holds until it stops, so the new pod's
`/v1` cannot wait on the old pod. The new pod's listener starts its bind of the durable right
after its `/v1` opens, and the old pod is sent SIGTERM only once the new pod is Ready, at most one
10-second period of the startup probe after that open. The old pod's stop then takes 33 seconds
in all: it keeps answering for 5 seconds, the time its removal from the Service's endpoints takes
to reach every node's proxy, and then stops in 28 seconds, inside its grace period of 40. That is
a margin of 7 seconds (`listenerGraceMargin`), which covers the kubelet's own latency between the
preStop hook's return and SIGTERM, the container's teardown and a late tick on a loaded node. It
does not cover a listener that runs over its own deadlines. What has to fit under the new pod's
135-second bind deadline (`durableBindDeadline`), counted from its `/v1` open, is the startup
probe's lag behind that open plus the old pod's stop. A hung old pod holds its durable for all 40
seconds, so that lag may be up to 95 seconds, and the probe's period keeps it at most 10. A new
pod that never becomes Ready leaves the old one serving: nothing stops it, and the new one restarts
on its bind deadline, or on its startup probe when its `/v1` never opens. The Tailscale Service's
port 9020 refuses connections while no listener pod is ready, and its port 4222 serves through
it. Setting, changing or removing the listener's `senderMessagesPerMinute` or `senderMessageBurst`
is a change of the listener's environment, so it rolls the pod the same way. The new pod's listener
starts with every sender's count full, as any restart of the listener does.

With the listener's `replaceUnderHold: true` the Deployment is recreated instead, with no
`rollingUpdate` block: the old pod stops before the new one starts, and the apply does not wait for
the new pod, which the hold keeps from connecting to NATS
([The consumer-name mode and the writer hold's update rule](../README.md#the-consumer-name-mode-and-the-writer-holds-update-rule)).

What is watched. The startup probe runs `/bin/sh -c` of
`curl -fsS --max-time 5 http://127.0.0.1:9020/metrics | grep -q '^envoy_active_interests '` every
10 seconds, with a 6-second timeout and 60 failures allowed: ten minutes for `/v1` to open, after
which the kubelet restarts the container. `/metrics` takes no credential, and the listener writes
the sample line `envoy_active_interests <n>` there only once its `/v1` gate is open and its
interest list can be served; the pattern never matches the gauge's `# HELP` or `# TYPE` line,
which every scrape carries. The kubelet runs neither of the other two probes, and the pod is not
Ready, until this one has passed. A listener older than `legion-envoy-v29.15.0` writes the sample
from its first answer, so there the probe passes at that answer. Readiness and liveness read
`/livez` with `curl -sS`, which the listener answers 204 without reading the bus, and which exits
0 whatever the HTTP status, so both are status-blind: a NATS outage or any other fault of the
hub, which every pod shares, neither takes the one pod out of the Service nor restarts it. Only
30 seconds of no answer at all takes the pod out of the Service (readiness, every 10 seconds, 3
failures allowed), and a minute of it restarts the container (liveness, every 10 seconds, 6
failures allowed). No probe reads `/healthz`, whose status does not say whether `/v1` serves: the
listener answers it `503` `waiting`, naming the bucket in `missing_buckets`, while its start waits
for a required copied bucket; otherwise 200 `starting` from its first answer, before its `/v1`
opens, or, with `ENVOY_CONSUMER_NAMES=fresh`, `503` `not_ready` while the selection bucket refuses
every consumer call (`startingSelectionHealth` in `cmd/listener`).
The PodDisruptionBudget `<n>-listener` allows one unavailable pod, so a node drain or an
Autopilot upgrade moves the pod rather than stalling on it. The pod-down alert below names this
pod and its container.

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
keeps fewer than three copies.
On a clustered hub, the topology table declares three copies for every store, and the provisioning
step makes them at that count.
A stream outside that table can keep fewer, so scope the query with a `stream_name` matcher, such
as `{stream_name=~"ENVOY_NOTIFICATIONS|KV_.+"}` on both selectors, when the hub holds any.
Each exporter scrapes its own server at its own moment, so under steady
writes one copy can trail another by a few messages in a single scrape: give the alert a `for`
duration longer than a few scrapes. A stream whose every server is down has no series at all,
which the pod-down alert covers.

A key-value bucket a listener copies that is missing has no series either, while the pods serve:
no listener creates one, so every write that needs it answers 503 until
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
the operator creates it ([`envoy-infra buckets`](../README.md#envoy-infra-buckets), with
`--break-glass` until the auth service's cutover, as
[its runbook line](../README.md#until-the-cutover-create---break-glass) says).
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
the operator recreates it ([`envoy-infra buckets`](../README.md#envoy-infra-buckets), with
`--break-glass` until the auth service's cutover, as
[its runbook line](../README.md#until-the-cutover-create---break-glass) says).
=======
the operator makes it again by the route of the hub's kind
([the module README](../README.md#a-missing-bucket-on-each-hub-kind): `envoy-infra topology apply`
as the topology service before the auth service's cutover, `envoy-infra buckets create` inside a
buckets-create hold after it).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

A pod that is down, a hub pod (`<n>-0` to `<n>-2`, container `nats`), a tailnet host
(`<n>-tailnet-…`, container `tailscale`) or the session listener (`<n>-listener-…`, container
`listener`), is read from Cloud Monitoring's GKE system metrics for containers,
`kubernetes.io/container/*` on the `k8s_container` resource, by `namespace_name`, `pod_name` and
`container_name`: for example `kubernetes.io/container/uptime` absent, or
`kubernetes.io/container/restart_count` rising. GKE reports them itself, so they hold for a pod
whose exporter is gone with it.

### The start gate

Each hub pod runs the start gate, the init container `start-gate`, before nats-server, and the kubelet starts nats-server only once the gate has ended.
The gate is `startgate.Script` (the Envoy module's package `startgate`, whose header says what the script reads and when it passes), run by the nats image's own `/bin/sh`, so it adds no image pin and an Envoy release does not roll the hub.
Its arguments are the store directory, `/data`, the `store_dir` the chart writes into `nats.conf` from the same value; the server's name, its pod's, as nats-server's `SERVER_NAME` is; and its two release files.
It mounts the pod's claim read-only at `/data`, and writes nothing.

- A store that holds JetStream data, a regular file under `/data/jetstream`, passes at once: a pod that a roll, a restart or a node's loss brings back on its own claim starts as it did before the gate.

- A store that holds none waits, logging `nats-server waits at the start gate server=<pod> store_dir=/data` at once and every 60 seconds, until a release file holds a recovery id, and then logs the id and the file that gave it.
  So a server whose store is lost stays out of the cluster, and votes no lagging copy into the lead, until the operator decides how the cluster recovers.
  The chart's StatefulSet starts its pods in parallel (`podManagementPolicy: Parallel`), so a server waiting at the gate holds back no other.

While it waits, the gate reads its two release files every second, the pod's first:

| File | Volume | Written from |
| --- | --- | --- |
| `/etc/start-gate/pod/envoy-start-gate-release` | `start-gate-pod-release`, a downward API volume of `metadata.annotations['envoy-start-gate-release']` | the pod's annotation `envoy-start-gate-release`; the file is empty while the pod has none |
| `/etc/start-gate/bootstrap/bootstrap-release` | `start-gate-bootstrap-release`, the ConfigMap `<n>-config`'s key `bootstrap-release`, optional | `startGateBootstrapRelease`; the file is absent while the input is empty |

Each volume is mounted whole, never by `subPath`, so the kubelet rewrites its file on a running pod when the annotation or the key changes, at its periodic sync (Kubernetes, "Expose Pod Information to Containers Through Files" and "ConfigMaps").
The pod template's `patch` adds both at the end of the chart's volumes: the chart merges `podTemplate.merge` with `mergeOverwrite`, which replaces a list whole and would drop the chart's `config` and `pid` volumes.

**Releasing one server.**
`kubectl -n <namespace> annotate pod <n>-<ordinal> envoy-start-gate-release=<recovery id> --overwrite` releases the server of that pod alone.
The annotation is the pod's, not the StatefulSet's: a pod the StatefulSet makes again, after a delete, an eviction or a roll, carries no release, so a recreated pod whose store is empty waits again.
[Recovering the clustered hub](#recovering-the-clustered-hub) says which recovery id each fault uses and when its servers are released.

**A new hub's first apply.**
A new hub's three servers all start with empty stores, so without a release all three would wait and the apply's wait on the StatefulSet would fail.
Its first apply therefore sets `startGateBootstrapRelease` to `bootstrap-<UTC time, RFC 3339>`, which the ConfigMap holds as `bootstrap-release`: every gate passes on it, and the three servers form the cluster.
Once they have formed, remove the input and apply again, since while it is set every server that comes back without its store passes the gate too.
Setting or removing it changes the ConfigMap alone and rolls no pod.

**The startup probe.**
A server restarted on its store while the other two wait at the gate passes the gate, but has no JetStream meta leader until they are released, and nats-server 2.15.3's `/healthz` fails without one (`server/monitor.go:3936-3960`).
The chart's startup probe GETs `/healthz` every 10 seconds and would restart nats-server after 90 failures, 15 minutes into the wait.
The hub keeps that probe, its path, period, delay and timeout, but lets it fail 360 times, an hour: the recovery from the loss of two servers' stores accepts writes again within an hour of the fault, and the survivor restarts after the fault, so a release made within that bound comes before the probe gives up.
A server waiting at the gate runs no probe, and once the startup probe has passed, the chart's liveness and readiness probes run as they did.

**Its size.**
The gate runs at a fixed `50m` and `64Mi`, each its request and its limit, as every container of the pod has, so the pod stays in the Guaranteed QoS class.
An init container counts in a pod's effective request only where it is larger than the sum of the pod's other containers, and the gate is smaller than the reloader's and the exporter's sizes alone, so it adds nothing to the hub pod's request or to the capacity a node needs for it.

### The selection bucket's records without a TTL

Every record of `envoy_session_consumers`, a session's or a listener durable's, carries a
`Nats-TTL` of 30 days in the build that writes one (`consumernames.RecordTTL`), and the bucket's
30-day bound stands only once no record without one is left: a record an older build wrote never
leaves, and an older build writes more until the writer cutoff. So the bound comes in this order,
each step after the one before:

1. The writer cutoff, as `packages/envoy/cmd/cipherd/README.md`, "The writer cutoff of
   `envoy_session_consumers`", orders it: the TTL build everywhere, the pre-switch read, the static
   writers' disposition, 7 days of zero counts, `BROKER_NATS_REQUIRE_SELECTION_TTL` on, an hour,
   and the final read `packages/envoy/scripts/selection-ttl-cutoff.sh final`, which must pass. Save
   its standard output whole, for example `selection-ttl-cutoff.sh final … --switched-at T >
   cutoff-final.txt`.
2. The audit, as the operator, outside any hold, with the operator's token file and the hub's
   client URLs as `envoy-infra hold` takes them:

   ```sh
   envoy-infra hold selection-ttl-audit --token-file <operator token file> --nats "$HUB_NATS_URL"
   ```

   It reads every key of `KV_envoy_session_consumers` under the operator's released grant, which
   holds the bucket's `STREAM.MSG.GET`; `envoy-infra topology check` cannot make it, since the
   topology's grant reads no stored message. It exits 0 (`selection-ttl-audit: CLEAN`) when the
   bucket is absent or holds no session's or durable's record without a `Nats-TTL`, and the bound
   then stands; 1 (`UNTIMED`), naming each such record by its key and revision; and 2 when it
   cannot read. An audit made before step 1's final read passed admits no bound, whatever it
   reads: an older build may write such a record after it.
3. Where the audit names any, the held rewrite, in a `selection-ttl` hold of its own (it prepares
   and sets one, so it takes `hold set`'s flags but the serving broker's), given step 1's output
   and switch time:

   ```sh
   envoy-infra hold selection-ttl-rewrite --reason "records written before the TTL build" \
     --cutoff-read cutoff-final.txt --cutoff-switched-at T \
     --broker-url "$BROKER_URL" --token-file <operator token file> \
     --verify-keys "$BROKER_NATS_HOLD_SIGNING_KEYS" \
     --signing-key-secret projects/<project>/secrets/operator-only-envoy-hold-signing \
     --nats "$HUB_NATS_URL" --probe-token-file <probe token file>
   envoy-infra hold release --hold ID --reason "the TTL rewrite is done" …
   ```

   It refuses a cutoff read that is not a passing final read after the switch at `T`, made at
   least an hour after it, before anything connects. Inside the hold it writes each such record
   again, as it is, with the TTL, conditional on the revision it read, leaves the sentinel
   `envoy.bucket` and the barrier `hold.barrier` as they are, and never deletes or makes the bucket
   again. The broker that serves the hold routes must carry the `selection-ttl` workflow.
4. The audit again, after the release: the bound stands once it reads CLEAN.

`packages/envoy/infra/writerhold/README.md`, "The selection bucket's TTL audit", says what each
command reads, prints and records.

## Recovering the clustered hub

These runbooks recover the clustered hub after the loss of one server, of quorum, of the store or of the region.
Production's hub runs in `us-central1`, since its move (dispatch://INFRA-4465), in namespace `envoy`, as the StatefulSet `envoy-nats` with the pods `envoy-nats-0` to `envoy-nats-2`.
Each runbook gives its commands, what each prints, and the recovery point and recovery time it must meet.
The recovery point is the count of acknowledged messages lost.
The recovery time runs from the fault to the first delivery and to three current copies of every stream; for a restore, it runs to the last first full read the fresh watcher processes log.

| Loss | Recovery point | Recovery time | Writer hold | Holder-generation advance | New stream id |
| --- | --- | --- | --- | --- | --- |
| One server | none lost | accepting again within 2 minutes | no | no | no |
| Quorum, two servers keeping their disks | none lost | accepting again within 1 hour | no | no | no |
| Quorum, two servers losing their stores | at most 5 minutes | accepting again within 1 hour | recovery mode | yes | `store new-epoch` |
| The store | at most 1 hour | serving again within 2 hours | recovery mode | yes | `store restore` |
| The region | at most 1 hour, from the copy outside the region | serving again within 2 hours | recovery mode, on a new hub | yes | `store restore` |

No step of these runbooks copies a stream by a source or a mirror: the role service's read positions need each kept message at its own sequence.

### What every recovery uses

**The recovery id.**
A recovery that takes a hold, a start-gate release or an advance names itself with one recovery id, `storage-<fault>-<UTC start time in ISO 8601's basic form>`, such as `storage-store-20261208T004612Z`.
The fault slug is at most 21 characters, so the id is at most 46.
The id is chosen when the recovery starts and used again whenever a step runs again, so a repeated step changes nothing.
It never starts `lease-marker:` or `lease-bucket:`, the role service's own prefixes.
The same id is the start gate's release.

**The start gate.**
Each hub pod runs the start gate before nats-server ([The start gate](#the-start-gate)).
A server whose store is empty waits there, logging `nats-server waits at the start gate`, until its pod carries the release annotation, so an empty server never votes a lagging copy into the lead.
A pod the StatefulSet makes again carries no release, so a server whose recreated pod finds its store empty waits again.
A server is released with:

```sh
kubectl -n envoy annotate pod envoy-nats-<n> envoy-start-gate-release=<recovery id> --overwrite
```

The kubelet writes the annotation into the pod's downward API file within a minute, and nats-server starts.
Under the writer hold's recovery mode, `envoy-infra hold set --recovery <recovery id>` sets the same annotation on each server it recorded `gated`, and only once the connection list of every running server holds no connection but the auth service's; the runbooks for a lost quorum, a lost store and a region release no server by hand.

**The stack config's holds.**
Each is false by default and unset outside a recovery, which `storage-v-production` reads.

| Setting | Program | While it is true |
| --- | --- | --- |
| `servingHold` | `envoy-cluster`, Dispatch's program (`dispatch/`), intake's (dispatch://INFRA-8422) and the role service's (dispatch://INFRA-8539) | each serving Deployment the program renders has 0 replicas; `listener-pods-down` fires, which is expected until the hold is cleared |
| `storeBackupSuspend` | `envoy-cluster` | the backup CronJob is suspended (`spec.suspend`), so no archive of an empty or partly restored hub is written |
| `topologyJobHold` | `envoy-cluster` | no provisioning Job is rendered, for a new hub's first apply in a region's restore |
| `startGateBootstrapRelease` | `envoy-cluster` | every server's start gate is released with this value, `bootstrap-<UTC time, RFC 3339>`, for a new hub's first start |

Each is set in the program's stack config of the deployment repository, theorem-labs/agent-infra, and takes effect when that program applies.

**Three current copies.**
A stream has its three copies again when the query of [Metrics and alerts](#metrics-and-alerts) for the streams with fewer than three current copies, scoped with `{stream_name=~"ENVOY_.+|KV_.+|OBJ_.+"}` on both selectors, returns no series.

**The archive and complete-run receipts.**
The backup CronJob runs `envoy-infra store backup` as the backup service (`natsgrant.Backup()`, the auth service's kind `backup`).
It snapshots every store the topology table marks for backup and writes each store's archive to both destination buckets, one in the hub's region and its copy outside it.
Each archive is one create under a new name, with `ifGenerationMatch=0`, so it never overwrites an existing object.
For each archive Cloud Storage accepted it prints one JSON line, the archive upload receipt:

```json
{"event":"envoy_store_backup_upload","store":"ENVOY_NOTIFICATIONS","bucket":"<bucket>","object":"<prefix>/<UTC time>-<run id>/ENVOY_NOTIFICATIONS.tar.gz","generation":"1796886923481029012"}
```

That receipt proves only that archive's upload, not a complete run.
Once every snapshot and archive upload has ended, each destination that accepted every marked store from this run gets one complete-run manifest, uploaded last with the same create-only precondition.
Its object is `<prefix>/manifests/<UTC time>-<run id>.json`, separate from the archive paths, so an operator can list only the explicit `<prefix>/manifests/` prefix when selecting a run.
The backup itself lists, reads, composes and deletes no object.
The manifest's schema is `envoy_store_backup_run_v1`; it records the run id and, for each archive, its store, exact bucket, object and generation, full-archive SHA-256 (`archive_sha256`), conservative UTC cutoff (`captured_at`) and exact snapshot `last_seq`.
Each archive's own metadata records the same run id and cutoff.
The cutoff is taken immediately before requesting that store's snapshot, not at backup completion.
The metadata keeps snapshot end as `backed_up_at` and the snapshot data file's hash as `sha256`, distinct from the manifest's hash of the entire `.tar.gz`.
The facts allow a restore to check run binding, complete inventory and full-archive hashes without listing archives or overwriting an object.

An accepted manifest prints a distinct complete-run receipt:

```json
{"event":"envoy_store_backup_manifest","run_id":"<run id>","bucket":"<bucket>","object":"<prefix>/manifests/<UTC time>-<run id>.json","generation":"1796886923481029013","earliest_captured_at":"2026-12-10T06:55:23Z"}
```

Keep bucket, object and generation as exact strings; generations can exceed 2^53.
The complete-run receipt names the immutable manifest, and its `earliest_captured_at` is the earliest cutoff among that run's archives.
A refused archive prints no archive receipt and prevents a complete manifest at that destination, but does not prevent the other destination from completing.
A failed snapshot stops the run before later stores and writes no complete manifest anywhere.
Previously accepted archives and their receipts remain facts of a partial run, not a complete run.
A refused manifest prints no complete-run receipt.
Any failure makes the Job exit 1, even if the other destination completed.

Read both receipt types from Cloud Logging, which keeps them after the Job's pods are gone:

```sh
gcloud logging read 'resource.type="k8s_container" AND resource.labels.namespace_name="<namespace>" AND (jsonPayload.event="envoy_store_backup_upload" OR jsonPayload.event="envoy_store_backup_manifest")' \
  --project <project> --freshness 2h --format json
```

Restore takes `--bucket`, explicit `--manifest-prefix <prefix>/manifests/` and `--lost-at <fault time, RFC3339 with optional nanoseconds>`.
It lists only that prefix, follows every page and reads candidate manifests at their listed exact generations.
It selects the newest run whose every archive was captured at or before the fault, using the earliest cutoff as the run's recovery point, never object generation order or upload completion.
It refuses a future fault time and a chosen run whose earliest cutoff lies more than one hour before the fault; that refusal means the one-hour guarantee is broken, and there is no stale override.
A newer archive-only directory is not a complete run.
Before setting a hold or changing a target, restore checks the selected schema, complete backed-up inventory, bucket, exact archive references, whole-archive SHA-256 and each archive's run/capture/last-sequence binding.
A mixed, partial or corrupt selected run is refused, never replaced silently with an older run.

Both `store restore` (including `--as rehearsal`) and `buckets restore` verify the restored physical records against the original compressed DATA, not the archive's snapshot-start message count.
Each restore verifies immediately after its data restore returns; a held restore's postcheck runs the same verifier again.
Every comparison re-hashes the entire original DATA against the authenticated archive hash.
The restore answer, verification archive and postcheck must keep the archive's exact last sequence, including trailing sequence holes.
Every present record must match its sequence, subject, raw headers, body and timestamp exactly.
No unexpected record or server deletion marker is permitted.

Verification fixes `T_r` from the first serving `STREAM.INFO` after the restore returns and before its verification snapshot.
It takes `T_c` from another serving `STREAM.INFO` after the last snapshot chunk, so the entire lazy transfer lies inside that bracket.
Every read must keep the same leader, `leader_since` and `raft_group`, stream identity and configuration, with no backward server timestamp.
A named one-copy member keeps the existing serving exception for a stream with no Raft tenure.
Neither the stream's `created` nor the operator's local clock supplies an expiry bound.
Only individual expiry permits absence: a record due at or before `T_r` must be absent, one due after `T_c` must be present, and one due inside the bracket may be absent or exact.
Expiry uses the authenticated archive configuration's `max_age`; `Nats-TTL: never` exempts a record from both MaxAge and message TTL.

Only an otherwise-valid comparison that finds already-expired records still present may repeat, within the original monotonic 60-second settle limit beginning when that data restore returns.
The callback postcheck does not restart that limit, and the limit is not a timeout for transferring a whole snapshot.
Every other error fails immediately and remains sticky in that verifier instance.
Immediate verification failure preserves the restored stream and records it as restored but unverified; it neither deletes it nor takes the cut-restore rerun path.
No success line is printed for that store, and no later archive starts.
An unresolved restore failure is cleared only by a verified `envoy-infra store restore-restart` in the same hold, or ended without certifying recovery by `envoy-infra hold abort` after a stop.

A 30-minute schedule alone does not prove the one-hour recovery point.
The deployment must measure the maximum complete-run duration `D` at ten times the load and choose an interval no greater than `(60m-D)/2`, allowing one failed run.
Alert when the newest complete run's earliest cutoff is older than `60m-D`.
Record the measured duration, selected interval and alert threshold in the rehearsal; the deployment owns those settings.

**The connection to the hub.**
In production `envoy-infra store restore`, `envoy-infra store restore-restart`, and `envoy-infra store new-epoch` run `--as operator`, as held commands of the writer hold's `store-recovery` workflow.
They take the hold's flags, `--hold <hold id>`, and `--reason`, reach the hub as `envoy-infra hold` does, and connect as the hold's operator (inbox prefix `_INBOX_envoy._operator`, named `envoy-infra hold legion@<commit> selection-ttl` so the auth service admits the held grant with `BROKER_NATS_REQUIRE_SELECTION_TTL` on).
Before any hub mutation, every `store restore` and `store restore-restart` intent records the selected manifest, exact archive references, `lost_at`, every `captured_at`, the recovery-point age, and a fresh `planned_stream_id.<store>` distinct from each archive's previous ID.
A fresh `store restore` preflight also records every present empty target's readable live ID as `preflight_empty_stream_id.<store>` in that same intent.
It records an identity only when the target has zero messages and zero consumers.
Preflight IDs are separate from planned restoration IDs and archive IDs.
The restore uses those exact planned IDs, and its `done` entry names every restored store and both stream IDs.
Per-store output is not whole-run completion.
A failure stops before any later store starts and journals every restored ID, any planned ID a lost restore answer may have created, and every unstarted store.
The hold stays set, and the journal fences `hold release`, `store new-epoch`, verification-only attempts, and ordinary `store restore` until a verified `store restore-restart` discharges the failure.
To restart in the same hold, run `envoy-infra store restore-restart --as operator --hold <hold id> --reason "<why>" <the hold's flags> --bucket <bucket> --manifest-prefix <prefix>/manifests/ --lost-at <fault time, RFC3339>`.
Before deleting any target, `store restore-restart` stages and hash-verifies the complete backup run once for that invocation.
It reuses those verified local archives and the intent's planned IDs.
Restart accepts only planned restoration IDs and exact preflight IDs already recorded in this journal's restore-family intents.
Immediately before deleting a preflight-owned target, restart reads its identity, message count, and consumer count again.
The identity must match, and both counts must remain zero.
An unrecorded, changed, or unreadable identity, unreadable state, or a gained message or consumer refuses deletion.
An older journal without preflight IDs owns none of those empty targets.
A later restart read validates existing authority and never acquires it.
Planned restoration IDs retain their existing authority over data restored by this journal.
Restart restores all stores from empty under fresh planned IDs and runs immediate and postcheck record verification.
Every restart attempt remains in the same journal and counts in the recovery time.
After a stop, `envoy-infra hold abort` can release the row without certifying recovery.
Its intent retains every stop account, planned stream ID, and preflight identity, and `complete` stays false.
Keep serving stopped if recovery is aborted or unresolved.
Never use `store new-epoch`, a verification-only retry, a raw stream deletion, or a manual journal edit to clear a failed restore.
`envoy-infra hold status --hold <hold id>` prints the journal.
Release the prerequisite writer-hold support before this coupled broker/operator change.
Deploy the broker and operator binary together with the `store-recovery` workflow table (`internal/holdrecord`) before using any `store-recovery` hold.
The archive's read uses the operator's own Google sign-in (Application Default Credentials).
For a direct synthetic rehearsal only, `restore --as rehearsal --servers <urls> --seed-file <synthetic held-operator seed>` uses the HELD-operator grant, operator inbox and canonical operator client name.
It does not combine topology and backup grants.
Restore no longer takes `--as topology`; the separate `new-epoch --as topology` mode is unchanged.
The hub's client port is reached through a port-forward, as `envoy-infra hold` reaches it, `--nats nats://127.0.0.1:4222` among the hold's flags:

```sh
kubectl -n envoy port-forward pod/envoy-nats-0 4222:4222
```

**The provisioning step's apply and check.**
Pulumi runs the hub's provisioning Job once and does not run it again while its inputs stay the same.
Before the auth service's cut, `BROKER_NATS_STREAMS_OPERATOR_MADE=false` and all three cutover settings are off.
`envoy-infra topology apply` then creates and updates both declared stores and declared consumers outside a writer hold.
After the cut (`BROKER_NATS_STREAMS_OPERATOR_MADE=true`), `natsgrant.Topology()` keeps only its declared reads and consumer calls.
It permits no stream create or update.
Run post-cut stream provisioning in a separate `streams-update` writer hold.
Use the released topology table and the provisioning Job's `--session-max-age` and other topology settings for both stream commands.
Keep these settings and the hold flags unchanged between `streams lower` and `streams update`.

1. When lowering byte or message-count limits, run `envoy-infra streams lower --reason "<reason>" <the hold's flags>`.
   The new limits must fit stored data and the hold's barrier reserve.
   Never lower age.
   This command starts a `streams-update` hold and prints its id.

2. After a lower, run `envoy-infra streams update --hold <provisioning hold id> --reason "<reason>" <the hold's flags>`.
   When only creating stores or raising limits, omit the lower.
   Instead, run `envoy-infra streams update --reason "<reason>" <the hold's flags>` without `--hold` to start its own `streams-update` hold.
   Record the printed hold id.

3. End the provisioning hold with `envoy-infra hold release --hold <provisioning hold id> --reason "<reason>" <the hold's flags>`.

A `store-recovery` hold admits neither `streams lower` nor `streams update`.
End that recovery hold first with `envoy-infra hold release --hold <recovery hold id> --reason "<reason>" <the hold's flags>`.
For store and region restores, keep every serving process stopped between and during both holds.
Keep `servingHold` set and each VM and edge listener stopped by its supervisor.

Only after the provisioning hold ends, run the one-off `topology apply` Job to create or update declared consumers in fixed mode.
In fresh mode, Dispatch creates its own durable after that hold ends and before the check.
Then run the one-off `topology check` Job.
Copy both Jobs from the rendered provisioning Job, as the script below does.
`envoy-operator@` creates them in `envoy` after the writer hold has ended, and they run as the topology service, since the hold refuses every client but the operator:

```sh
id=<recovery id>
lower=$(printf '%s' "$id" | tr '[:upper:]' '[:lower:]')
for action in apply check; do
  kubectl -n envoy get job <provisioning job> -o json | jq --arg name "topology-$action-$lower" --arg action "$action" '
    del(.status, .metadata.uid, .metadata.resourceVersion, .metadata.creationTimestamp, .metadata.managedFields, .spec.selector)
    | del(.metadata.labels["controller-uid", "batch.kubernetes.io/controller-uid", "job-name", "batch.kubernetes.io/job-name"])
    | del(.spec.template.metadata.labels["controller-uid", "batch.kubernetes.io/controller-uid", "job-name", "batch.kubernetes.io/job-name"])
    | .metadata.name = $name
    | .spec.template.spec.containers[0].args |= map(if . == "apply" then $action else . end)' >"topology-$action-$lower.json"
done
kubectl create --dry-run=server -f "topology-apply-$lower.json"
kubectl create -f "topology-apply-$lower.json"
kubectl -n envoy wait --for=condition=complete "job/topology-apply-$lower" --timeout=15m
kubectl -n envoy logs "job/topology-apply-$lower"
kubectl create --dry-run=server -f "topology-check-$lower.json"
kubectl create -f "topology-check-$lower.json"
kubectl -n envoy wait --for=condition=complete "job/topology-check-$lower" --timeout=15m
kubectl -n envoy logs "job/topology-check-$lower"
```

The four labels come off the pod template too, since the API server would validate a kept one against the new Job's own uid and name.
The copy keeps the image, the ServiceAccount and every other argument, `--session-max-age` among them.
The apply prints one line for each consumer change, `made consumer <durable> on stream <name>`.
Before the cut, it also reports stream changes: `made stream <name>` or `stream <name>: set <field> from <old> to <new>`.
The check prints nothing and exits 0 when the hub holds the table.
A rerun with the same recovery id meets `AlreadyExists`: read that Job's log instead.

**The holder-generation advance.**
A recovery that may roll back an acknowledged write raises the role service's holder generation, so no role holder acts on a lease the recovery went back past.
Production's object is `gs://theorem-agent-infra-envoy-role-generation/role-generation.json`.
Each read and the advance run as one-off Jobs that `envoy-operator@` creates in the role service's namespace from dispatch://INFRA-8539's templates, running as the role service's ServiceAccount, so nobody's own Google credential writes the object:

```sh
envoy-infra roles generation show --object gs://theorem-agent-infra-envoy-role-generation/role-generation.json
envoy-infra roles generation advance --object gs://theorem-agent-infra-envoy-role-generation/role-generation.json --recovery-id <recovery id>
envoy-infra roles generation show --object gs://theorem-agent-infra-envoy-role-generation/role-generation.json
```

Read each Job's output with `kubectl -n <role service namespace> logs job/<name>`.
`show` prints a body whose `generation` and `recovery_id` the runbook records: the generation before, the one `advance` prints, and the body after, whose `generation` is higher and whose `recovery_id` is the recovery's.
An advance repeated with the same recovery id leaves the generation as it is.
When the first `show` finds no object, the role service has not deployed and holds no lease: record that output and take no advance, since an advance on a missing object is refused and these runbooks never create it.

**The processes that watch a restored store.**
A restore can bring a key-value bucket back under its old identity, so a watcher cannot tell that the bucket went back.
Before a restore the runbook lists every process that watches a restored store: the listener Deployments and Dispatch's of `envoy-cluster` and Dispatch's program, intake's Deployments, the role service's, and each VM or edge listener.
It stops each, the Deployments by `servingHold` and each VM or edge listener by its supervisor, and waits until each old process has exited.
It keeps them stopped until the restored state is confirmed, then starts fresh ones.
The recovery is complete only once each new process has a new process identity and has logged its first full read of each bucket it watches.

### The loss of one server

A hub pod that stops is started again by the StatefulSet on its own disk, and its server catches up from the other two: nothing is run, no hold is set and no advance is taken.
While it is down, every stream keeps a quorum of two and accepts writes.

1. Watch the pod come back: `kubectl -n envoy get pod envoy-nats-<n> -w` shows it `Running` and `2/2` ready.
2. When the pod's store was lost with its disk, its start gate holds it, logging `nats-server waits at the start gate`.
   Release it at once, with the role service running and no hold, with a recovery id of its own: `kubectl -n envoy annotate pod envoy-nats-<n> envoy-start-gate-release=storage-server-<UTC time> --overwrite`.
   Its copies come back from the other two servers, and it takes no advance, since a quorum of two that kept its stores rolled back no acknowledged write.
3. Wait for three current copies.

The recovery point is zero, and the stream accepts writes again within 2 minutes of the fault.

### The loss of quorum, two servers keeping their disks

With two hub pods down, every stream has lost its quorum and refuses writes: a listener answers a send 503, and no message is lost, since each acknowledged write is on at least two stores.
The two servers come back on their disks and their groups elect again: no hold is set and no advance is taken.

1. Find why the pods are down: `kubectl -n envoy get pods -o wide` and `kubectl -n envoy describe pod envoy-nats-<n>`.
2. Bring them back on their own claims: a pod whose node is gone is scheduled again with its claim; a claim that is still bound to a lost node is not deleted, since that would lose the store.
3. Wait for three current copies.

The recovery point is zero, and the stream accepts writes again within 1 hour of the fault.

### The loss of quorum, two servers losing their stores

When two servers come back with empty stores, the copy that leads afterwards is the survivor's, which may lack the last acknowledged writes.
The start gate holds both empty servers, so neither votes the survivor's copy in before the operator decides.
New writes after a lossy recovery take the lost sequence numbers again, so a resume whose cursor they pass would read no gap from its sequence alone: `envoy-infra store new-epoch` stamps a new stream id on `ENVOY_NOTIFICATIONS`, and every listener answers a resume naming the old id as a gap.

1. Choose the recovery id, such as `storage-quorum-20261208T004612Z`.
2. Stop every role-service replica: set `servingHold` in the role service's program and apply it.
   The other serving processes keep running: no store goes missing, and they reconnect when the hold ends.
3. Set the writer hold's recovery mode:

   ```sh
   envoy-infra hold set --recovery <recovery id> --reason "two servers lost their stores" <the hold's flags>
   ```

   It prepares a `store-recovery` hold and prints `prepared hold <hold id> (store-recovery)`, refuses every client but the operator, restarts each running server by a pod delete, records each server that waits at the start gate as `gated`, and reads the connection list of each running server until no connection but the auth service's remains (the mode holds none of its own).
   Only then does it release each gated server itself, with the recovery id: it sets the pod's `envoy-start-gate-release` annotation, as `kubectl annotate` does, and its done entry in the hold's journal names each restarted server's new id and each gated server's gate and release.
   It refuses a hub that has a meta leader and a leader for every protected stream, which takes `hold set` without `--recovery`; and while another client stays connected it refuses, naming the connection, and releases no server: stop that client, then run the same command again with `--hold <hold id>`.
4. Wait for three current copies: each released server starts once the kubelet writes the annotation into its gate's file, within a minute.
5. Through the port-forward, stamp the new stream id in the recovery mode's hold:

   ```sh
   envoy-infra store new-epoch --as operator --hold <hold id> --reason "two servers lost their stores" <the hold's flags>
   ```

   It prints one line, `{"event":"envoy_store_new_epoch","store":"ENVOY_NOTIFICATIONS","previous_stream_id":"<old id>","stream_id":"<new id>"}`, keeping every other setting of the stream, and its done entry in the hold's journal names both ids; record them.
6. Take the holder-generation advance with the recovery id, and record `show` before and after.
7. End the hold: `envoy-infra hold release --hold <hold id> --reason "quorum recovered"`.
   The serving processes reconnect.

8. After the cut, run the provisioning step's `envoy-infra topology check` Job to confirm the table.
   No store is missing.
   If any stream setting differs, complete a separate `streams-update` hold before that check:

   a. Run `envoy-infra streams lower` if lowering byte or message-count limits that fit stored data and the barrier reserve.
      Never lower age.

   b. After a lower, run `envoy-infra streams update --hold <provisioning hold id>`.
      Without a lower, run `envoy-infra streams update` to start its own hold.

   c. Run `envoy-infra hold release --hold <provisioning hold id>`.

   Use the provisioning step's `--reason`, hold flags and topology settings, including `--session-max-age`.
   Then run the `topology check` Job.
   Before the cut (`streamsOperatorMade` false), run the provisioning step's `topology apply` and then `topology check` outside a hold.

9. Start the role service: clear `servingHold` in its program and apply it.

The recovery loses at most 5 minutes of acknowledged messages, the stream accepts writes again within 1 hour of the fault, and every recipient whose resume names the old stream id is answered `gap: true`.

### The loss of the store

When every server's store is lost, the stores marked for backup come back from the last backup, and every other declared store and consumer from the provisioning step.

1. Choose the recovery id, such as `storage-store-20261208T004612Z`.
2. Suspend the backup: set `storeBackupSuspend` in `envoy-cluster`'s stack config and apply it.
3. Stop every process that watches a restored store, as [What every recovery uses](#what-every-recovery-uses) lists them: set `servingHold` in `envoy-cluster`, Dispatch's program, intake's and the role service's, and apply each; stop each VM and edge listener by its supervisor; and wait until `kubectl get pods` in each namespace shows none of the old pods and each supervisor reports its process stopped.
4. Set the writer hold's recovery mode, `envoy-infra hold set --recovery <recovery id> --reason "the store is lost" <the hold's flags>`.
   The servers start empty, wait at the start gate, and the recovery mode releases them.
5. Record the fault time and read the complete-run receipts in the selected backup bucket.
6. Through the port-forward, restore the newest eligible complete run in the recovery mode's hold:

   ```sh
   envoy-infra store restore --as operator --hold <hold id> --reason "the store is lost" <the hold's flags> \
     --bucket <backup bucket> --manifest-prefix <prefix>/manifests/ --lost-at <fault time, RFC3339>
   ```

   Each store prints `{"event":"envoy_store_restore","store":"<store>","bucket":…,"object":…,"generation":…,"previous_stream_id":"<archive's id>","stream_id":"<new id>","messages":<n>,"last_seq":<n>}` only after its immediate record verification passes.
   `messages` is the data restore's reported count; it need not equal the snapshot-start count when records expire.
   Only after the whole held operation completes does it print `envoy_store_restore_run`, naming the run, exact manifest, recovery point and every restored store.
   All targets are preflighted before the first is cleared or restored.
   Without `--replace-empty` all must be absent; with it each existing target must hold zero messages and consumers.
   A restore JetStream cannot place yet, as for a while after the hold's restart, is sent again for up to 10 minutes, printing `restore <store>: JetStream could not place it yet (attempt <n>)` before each try.
   A restore that stops part way records every restored or planned ID and every unstarted store, stays held, and fences `hold release`, `store new-epoch`, and ordinary `store restore`.
   Keep serving stopped after failure, and do not continue from the next archive or run verification alone.
   To recover in the same hold, run `envoy-infra store restore-restart --as operator --hold <hold id> --reason "<why>" <the hold's flags> --bucket <backup bucket> --manifest-prefix <prefix>/manifests/ --lost-at <fault time, RFC3339>`.
   If recovery cannot succeed after a stop, end the hold with `envoy-infra hold abort --hold <hold id> --reason "<why>" <the hold's flags>` while keeping every serving process stopped.
   Abort releases the row without marking recovery complete.
7. Take the holder-generation advance with the recovery id, and record `show` before and after.
8. End the hold: `envoy-infra hold release --hold <hold id> --reason "the store is restored"`.

9. Keep every serving process stopped after ending the `store-recovery` hold in step 8.
   Keep `servingHold` set and each VM and edge listener stopped by its supervisor.
   After the cut, use a separate `streams-update` hold to create every declared store absent from the backups and align restored settings:

   a. Run `envoy-infra streams lower` if lowering byte or message-count limits that fit stored data and the barrier reserve.
      Never lower age.

   b. After a lower, run `envoy-infra streams update --hold <provisioning hold id>`.
      Without a lower, run `envoy-infra streams update` to start its own hold.
      The update creates missing stores and raises or aligns restored stream settings to the table.

   c. Run `envoy-infra hold release --hold <provisioning hold id>`.

   Use the provisioning step's `--reason`, hold flags and topology settings, including `--session-max-age`.
   Keep serving processes stopped between and during both holds.
   Only after the provisioning hold ends, run the fixed-mode consumer `topology apply` Job, or Dispatch's fresh-mode create.
   Then run the `topology check` Job.
   Before the cut (`streamsOperatorMade` false), `topology apply` then `topology check` provision both stores and consumers outside a hold.

10. Only after `topology check` passes, start fresh processes.
    Clear `servingHold` in each program and apply it.
    Start each VM and edge listener by its supervisor.
    The recovery is complete once each fresh process has a new process identity and has logged its first full read of each bucket it watches.

11. Resume the backup: clear `storeBackupSuspend` and apply `envoy-cluster`; the next backup runs on the restored hub.

The selected run's earliest cutoff must be at most one hour before the stated fault, and the hub must serve again within two hours of the fault.
Every recipient whose resume names the stream id from before the restore is answered `gap: true`.

### The loss of the region

When `us-central1` is lost, a new hub in another region takes the stores from the backup's copy outside the lost region alone, and restores them before the provisioning step makes any store.
The order is fixed: the provisioning step makes every declared store, and a restore refuses a store that exists, so every store it made first is refused (`TestARegionRestoreRestoresBeforeTheProvisioningApply`'s control).

1. Choose the recovery id, such as `storage-region-20261208T004612Z`, record the fault time and identify the complete-run manifest prefix in the copy outside the lost region.
2. Apply the new hub with `startGateBootstrapRelease` set to `bootstrap-<UTC time, RFC 3339>`, and `storeBackupSuspend`, `servingHold` and `topologyJobHold` set.
   Set `servingHold` in the stack config of every other program that renders a serving Deployment before that program's first apply there, `dispatch/` among them, since it declares the cluster `envoy-cluster` runs in.
   So the first apply renders no provisioning Job and each serving Deployment at 0 replicas, and waits on no Deployment that cannot become ready; each VM and edge listener stays stopped by its supervisor.
3. Once the three servers have formed, remove `startGateBootstrapRelease` and apply, then set the writer hold's recovery mode, `envoy-infra hold set --recovery <recovery id> --reason "the region is lost" <the hold's flags>`, which takes a formed hub whose protected streams are all absent.
4. Through the port-forward to the new hub, restore one complete run from the copy outside the lost region, as step 6 of [The loss of the store](#the-loss-of-the-store) runs `envoy-infra store restore`.
5. Take the holder-generation advance with the recovery id, and record `show` before and after.

6. End the `store-recovery` hold: `envoy-infra hold release --hold <recovery hold id> --reason "the region is restored" <the hold's flags>`.
   Keep `servingHold` and `topologyJobHold` set, and keep each VM and edge listener stopped.
   After the cut, provision streams in a separate `streams-update` hold:

   a. Run `envoy-infra streams lower` if lowering byte or message-count limits that fit stored data and the barrier reserve.
      Never lower age.

   b. After a lower, run `envoy-infra streams update --hold <provisioning hold id>`.
      Without a lower, run `envoy-infra streams update` to start its own hold.
      The update creates every declared store absent from the backups and raises or aligns restored stream settings to the table.

   c. Run `envoy-infra hold release --hold <provisioning hold id>`.

   Use the provisioning step's `--reason`, hold flags and topology settings, including `--session-max-age`.
   Keep serving processes stopped between and during both holds.
   Before the cut (`streamsOperatorMade` false), omit the separate provisioning hold.
   Only after all writer holds have ended, clear `topologyJobHold` and apply `envoy-cluster`.
   Before the cut, the provisioning Job's `topology apply` creates and updates both stores and consumers outside a hold.
   After the cut, that Job creates or updates fixed-mode consumers, including `catchup-retirements`, `dispatch-ci-revisions` and intake's durables.
   In fresh mode, Dispatch creates its own durable instead.
   Then run the provisioning step's `topology check` Job.

7. Only after `topology check` passes, clear `servingHold` in each program and apply it.
   This starts a fresh pod of each serving Deployment.
   Start each VM and edge listener by its supervisor.
   The recovery is complete once each fresh process has a new process identity and has logged its first full read of each bucket it watches.

8. Only then clear `storeBackupSuspend`, so the next backup runs on the restored hub.

The recovery loses at most 1 hour of acknowledged messages and the hub serves again within 2 hours of the fault, with every recipient whose resume names a stream id from before the restore answered `gap: true`.

### A full store

A store at its byte limit refuses each new write and keeps every stored message: a listener answers the sender that the store is full and when to try again, and each refusal is counted by store (`envoy_listener_store_full_refusals_total{store}` and its kin).
A full bucket refuses a delete too.
Free room by raising the store's byte limit:

1. Raise the row's byte limit in the topology table (`packages/envoy/topology/rows_<owner>.go`) and the table's `topology.Version`, in one change, with the row's source naming why.

2. Read the file store each hub member then needs, `envoy-infra topology list --json`'s `fileStore`.
   Raise `maxFileStoreGb` and `diskSizeGb` first where needed to fit it.

3. Release the change.
   After the cut, `topology apply` cannot raise a stream's byte limit.
   Run `envoy-infra streams update --reason "raise the store byte limit" <the hold's flags>` with that release.
   Use the provisioning Job's `--session-max-age` and other topology settings.
   The command starts a `streams-update` hold and prints its id.
   Then run `envoy-infra hold release --hold <provisioning hold id> --reason "the byte limit is raised" <the hold's flags>`.
   Before the cut (`streamsOperatorMade` false), `envoy-infra topology apply` applies the raise outside a hold instead.

4. Run `envoy-infra topology check`, which prints nothing and exits 0 once the hub holds the table.

`streams update` never lowers a limit.
Inside a `streams-update` hold, run `streams lower` before `streams update` to lower byte or message-count limits.
The lower limits must fit stored data and the hold's barrier reserve.
`streams lower` never lowers age.
Raising the byte limit frees room without deleting any message.

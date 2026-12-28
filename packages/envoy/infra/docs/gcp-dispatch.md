# gcp:Dispatch

[Envoy infrastructure](../README.md) · [Configuration inputs](gcp-dispatch-inputs.md) · [Deployment and operations](gcp-dispatch-operations.md)

`envoy-infra:gcp:Dispatch` deploys one private Autopilot cluster, its VPC and Cloud NAT, a
private-IP Cloud SQL for PostgreSQL instance, and the app Deployment `<hostname>`, which
runs `envoy-dispatch` beside the Cloud SQL Auth Proxy native sidecar.
The front door Deployment `<hostname>-tailnet` uses Tailscale to host `svc:<hostname>`.
The listener Deployment `<hostname>-listener` runs `envoy-listener` alone.
With `mergeWindowImage`, a separate Deployment runs the conflict worker.
`mergeWindowRepos` names the repositories whose merge window Dispatch runs.
It defaults to an empty list, which leaves the window off even if the worker runs.
`mergeWindowQueueCaps` gives each of those repositories its merge queue cap, and no repository has one by default.
`mergeWindowCIGateRepos` selects the repositories where Dispatch writes the `merge-window:held` label. It defaults to empty.
`mergeBotModes` gives each of those repositories its merge bot mode, and every repository's bot is off by default.
`mergeBotGroupSizes` gives each print, stage, drain or land repository its fixed maximum group size N.
`mergeBotStacks` names the repositories whose stack route is proven; until a repository is in it, land mode leaves every layer of a GitHub stack out of its groups.
Tailscale Serve on the front door is the tailnet ingress on port 443, and proxies to the app's
ClusterIP Service on port 8766, which also serves Dispatch's API in-cluster to the namespaces
`allowedNamespaces` names; a NetworkPolicy refuses every other namespace. The front door's SOCKS5
Service on port 1055, which only a deployment without `natsInCluster` has, and the listener's
Service on port 9020 are reachable only from the workloads their own policies name: the app and
the listener may dial the proxy, and the app alone may dial the listener. The front door is built
only where the tailnet inputs are set: with that whole group unset the component builds none, and
Dispatch is then reached at `publicOrigin`, whose entrance is the deployment's own (the public
origin, below), or, without it, at the app's own Service inside the cluster, by the namespaces
`allowedNamespaces` names alone (the sandbox, below).
Beside the front door, `publicOrigin` is a load balancer's address that Dispatch serves as its canonical address, and the tailnet name stays served ([Moving from the tailnet address to a load balancer's address](gcp-dispatch-operations.md#moving-from-the-tailnet-address-to-a-load-balancers-address)).
With `clusterOnly` it deploys the cluster,
its VPC and Cloud NAT alone and none of the rest. The cluster and the Cloud SQL instance are the
component's own unless `existingCluster` or `existingDatabaseInstance` names one that another
program makes ([A cluster and a database instance the component does not
make](#a-cluster-and-a-database-instance-the-component-does-not-make)). The table below says which
resources each of those is, the sandbox and the public origin in the paragraph under it.
The table shows the workload layout when `roles` is omitted.
See [Dispatch role Deployments](#dispatch-role-deployments) for split workloads.

| Resource | Purpose | With `clusterOnly` |
| --- | --- | --- |
| VPC, subnetwork, router and Cloud NAT | Private Autopilot nodes can pull images and reach the tailnet control plane without public node addresses. The Cloud NAT gives each node 1,024 ports at least and more on demand, up to 65,536 (dynamic port allocation, with endpoint-independent mapping off). | Built |
| Private services access range and connection | Cloud SQL receives a private IP on the component's VPC. | Not built |
| Autopilot cluster | Enables the Secret Manager add-on, Secret Sync with rotation (GKE 1.33 or later; a new Secret Manager version reaches a synced Kubernetes Secret whose SecretProviderClass reads `versions/latest` without an apply), and Workload Identity. With `rbacSecurityGroup`, it names that security group for Google Groups for RBAC. | Built |
| Cloud SQL instance, database, user and generated password | PostgreSQL 18 by default (`databaseVersion`), private IP only, automated backups and point-in-time recovery. The instance carries the database flag `cloudsql.enable_pg_textsearch` set to `on`, which preloads the extension `pg_textsearch` that Dispatch ranks keyword search with ([A cluster and a database instance the component does not make](#a-cluster-and-a-database-instance-the-component-does-not-make)). | Not built |
| Random bytes `<hostname>-push-vapid-key` | The private key that authenticates Web Push sends, stored as `DISPATCH_PUSH_VAPID_KEY` in the Secret `<hostname>-dispatch`. | Not built |
| Kubernetes namespace (not with `existingNamespace`), ServiceAccounts `<hostname>` and `<hostname>-listener`, Secrets, ConfigMap and SecretProviderClass | The app's account, `<hostname>`, which Workload Identity lets mount the NATS seed, or whose projected token for `natsAudience` the NATS auth service admits, and whose projected token the app presents to the listener, and the listener's own, `<hostname>-listener`, which Workload Identity lets mount the seed, or whose projected token for `natsAudience` the NATS auth service admits, and which holds nothing else, so no listener pod carries the app's account; the generated application secrets (`<hostname>-dispatch`), the listener's generated bearer in a Secret of its own (`<hostname>-listener`, one key `ENVOY_API_TOKEN`), the Serve configuration (ConfigMap `<hostname>-serve`, rendered from the component's own names and registered after the Tailscale Service), and the NATS seed mount, SecretProviderClass `<hostname>-nats-seed`, which is not registered with `natsAudience` (and, with `azureEmbedKeySecret`, a second SecretProviderClass, `<hostname>-azure-embed-key`, for the Azure embedder's key, and with `legionStateTokens` a third, `<hostname>-legion-state-tokens`, for the Legion state intake's read-only bearers). | Not built |
| Tailscale Service `svc:<hostname>` | The name every reader reaches Dispatch at, which the component declares itself through the `tailscale` provider it is given: one port, `tcp:443`, no tags, and a comment naming `<hostname>.<tailnetDnsName>`, the tailnet name it serves. It requests no tags because the OAuth client that creates it may not be allowed to set any, and Tailscale refuses a Service whose requested tags that client may not set; the hosts' own `tags` are what auto-approve them as the Service's hosts, and a tailnet policy grants the Service by its name. It is a tailnet resource and no child of the cluster, so it is parented on the component alone, its `protect` follows `deletionProtection` rather than being fixed (a child's explicit `Protect` overrides what it would inherit, so a fixed one could be changed only by a resource transform on the component, `transforms` or `register_resource_transform` in Python, or a state edit), and it is registered after the Cloud SQL instance. The provider's create is an upsert, so one that already exists under that name is adopted, its comment and ports overwritten; the request carries no tags, and Tailscale's API reference does not say whether the live Service keeps its own ([Moving a stack that declares the Service itself](gcp-dispatch-operations.md#moving-a-stack-that-declares-the-service-itself)). | Not built |
| ServiceAccount `<hostname>-tailnet`, Role and RoleBinding `<hostname>-tailnet-tls` | The front door's pods run as an account of their own, which the Role lets `get` and `patch` the one Secret `<hostname>-tailnet-tls` and nothing else (no `create`, since the component creates it, and no `update`, since the pods send merge patches), so neither the app nor the listener, nor the account `serviceAccountSubject` names, can write the certificate. With `tailnetIdentity` the ServiceAccount carries `iam.gke.io/gcp-service-account: <googleServiceAccount>`. The pod does not automount the account's token: only `cert-publish`, which calls the API server, mounts it, so the tailnet-facing `tailscale` and `advertiser` containers hold no credential for the Secret. The RoleBinding names the Role by an output that waits on the Role's ID, so a preview that creates the Role leaves the name unknown and pulumi-kubernetes sends no server-side dry run of the binding, which an account without the `bind` verb would see refused as "not found" while the Role does not exist. | Not built |
| Secret `<hostname>-tailnet-auth-key` (only with `tailnetAuthKey`) | The front door's Tailscale auth key, under `TS_AUTHKEY`. | Not built |
| Secret `<hostname>-tailnet-tls` | The Tailscale Service's certificate, its key and the ACME account key (keys `tls.crt`, `tls.key` and `acme-account.key.pem`), which the [front-door pods](gcp-dispatch-operations.md#the-front-door) publish and seed from. The component declares it with no data and ignores its contents, so a later preview never plans to undo what the pods wrote, and no pod template carries its checksum, so a renewed certificate rolls no pod. | Not built |
| Three ClusterIP Services and three NetworkPolicies (two Services with `natsInCluster`) | Dispatch's API on port 8766, to the `allowedNamespaces` and the front door; the front door's SOCKS5 proxy on port 1055, to the app and the listener, neither the Service nor that rule rendered with `natsInCluster`, which leaves the front door's policy admitting nothing; the listener's API on port 9020, to the app. Each policy admits those sources alone among pods (Kubernetes still admits each pod's own node). | Not built |
| Three Deployments | The app at `replicas` pods, the front door at `frontDoorReplicas` (2 by default) and the listener at `listenerReplicas` (1 by default), each `Recreate` at one pod and `RollingUpdate` (`maxUnavailable: 0`, `maxSurge: 1`) above one, by its own count. An apply waits up to 2,735 seconds for the app Deployment's create or update with the default grace period, and up to 995 seconds with `migrateStep`, through the Deployment's Create and Update timeouts; its delete and every other Deployment keep the provider's default ([The pods](gcp-dispatch-operations.md#the-pods)). With `replaceUnderHold: true`, the app and the listener are `Recreate` at any count, with no `rollingUpdate` block, and carry `pulumi.com/skipAwait: "true"`; the front door keeps its strategy ([writer hold update rule](writer-hold.md#the-consumer-name-mode-and-the-writer-holds-update-rule)). Every pod carries required pod anti-affinity on `kubernetes.io/hostname` and a `topology.kubernetes.io/zone` spread with `minDomains: 2`, both over its own Deployment's pods, and every serving container a startup and a liveness probe. The app's pre-stop wait and termination grace period are `preStopSeconds` and `terminationGracePeriodSeconds`, 5 and 35 seconds by default, around the stop it is built for; the listener has a five-second pre-stop wait and a 40-second grace period for its own. The front door has 60 seconds, for its drain ([The front door](gcp-dispatch-operations.md#the-front-door)). Every container has equal requests and limits. A pod template whose Deployment has no PodDisruptionBudget carries `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`; one whose Deployment has a budget does not. | Not built |
| With `migrateStep` only: one `batch/v1` Job and its NetworkPolicy | An auto-named `migrate-<hostname>` Job runs the app image's `envoy-dispatch migrate` before the app Deployment rolls, or with `roles` before any Deployment of the component does. It uses the app's Cloud SQL Proxy sidecar, receives no Service traffic, and its NetworkPolicy admits no ingress from other pods. Its `activeDeadlineSeconds`, and the apply's Create and Update wait on it, are `migrateDeadlineSeconds`, 1,800 seconds by default. | Not built |
| Up to three PodDisruptionBudgets | `<hostname>` with `appPdbMinAvailable`, `<hostname>-tailnet` with `frontDoorPdbMinAvailable` and `<hostname>-listener` with `listenerPdbMinAvailable`, each over its own Deployment's pods (`app=<name>`) alone, with that `minAvailable` and Kubernetes' default `unhealthyPodEvictionPolicy`, so a drain cannot take that workload below that many ready pods. | Not built |
| With `mergeWindowImage` only: Deployment, ClusterIP Service and NetworkPolicy `<hostname>-merge-window` | The merge window's conflict worker, `envoy-merge-window` from the image `mergeWindowImage` pins by digest: one pod (16 CPU, 32Gi of memory and 1Gi of ephemeral storage, `Recreate`, probes on `/livez`; at 16 CPU the worker answered one base of cybermonklabs/legion, 14,960 questions, and one of the deployment repository, 8,871 questions, within the evaluator's 5-minute ask bound in each of four runs of each repository, as it did in three more runs on legion bases of 22,318 and 23,079 questions (eleven runs in all), each with a maintenance pass inside the base: `dispatchMergeWindowPod`) that runs as the image's non-root user with a read-only root filesystem, mounts no account token, and holds no Dispatch secret, since each request carries the token it needs, which for a staging push or a ref delete can write contents. Like the pods of the three Deployments above, it names `priorityClassName` when that input is set, carries the required anti-affinity on `kubernetes.io/hostname` and the `topology.kubernetes.io/zone` spread over its own Deployment's pods, and, with no PodDisruptionBudget, `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`. Its clones live on a generic ephemeral volume of 20Gi at `/var/lib/merge-window`, made and deleted with the pod by the cluster's default StorageClass, because Autopilot rejects a pod with more than 10Gi of ephemeral storage, an `emptyDir` included. The Service serves port 8780 and the policy admits the app's pods alone, since the worker's API has no authentication of its own. The app's `DISPATCH_MERGE_WINDOW_WORKER_URL` is `http://<hostname>-merge-window.<namespace>.svc.cluster.local:8780`. A non-empty `mergeWindowRepos` also renders `DISPATCH_MERGE_WINDOW_REPOS` in the app pod, with the entries joined by commas in input order, and a non-empty `mergeWindowQueueCaps` renders `DISPATCH_MERGE_WINDOW_QUEUE_CAPS` there, its `owner/name=<cap>` entries in the order of the names. The component renders no image pull secret, and the release's first push creates the GHCR package `ghcr.io/cybermonklabs/legion/envoy-merge-window` private, so an organization owner sets that package public after that first push; until then the pod's pull fails and so does the update that renders it. Without `mergeWindowImage`, the worker and the settings are absent. `clusterOnly` refuses `mergeWindowImage`, a non-empty `mergeWindowRepos` and a non-empty `mergeWindowQueueCaps`. | Not built |
| ServiceAccount `merge-bot-runner` | The merge bot runner's account, rendered with no runner so that the deployment can grant it a Google account of its own, outside this repository, before any runner runs. Its name is fixed, not `<hostname>-merge-bot-runner`, because that grant names it. No pod of the component runs as it, and it automounts no token. With `mergeBotRunnerGoogleServiceAccount` it carries `iam.gke.io/gcp-service-account: <mergeBotRunnerGoogleServiceAccount>`. | Not built |

Five inputs change what the first four rows register:

- With `existingCluster`, the component registers no Autopilot cluster.
- With `existingDatabaseInstance`, it registers no Cloud SQL instance, database or user. It keeps
  the generated passwords.
- With `existingNetwork`, which only `existingCluster` and `existingDatabaseInstance` together
  allow, it registers no VPC, subnetwork, router, Cloud NAT, private services access range or
  connection.
- With `regionalNetwork: false`, which only `existingCluster` allows, it registers no subnetwork,
  router or Cloud NAT.
- With `callerOwnsNetworkAdmissionAndSeedIam`, it registers no router, Cloud NAT or private
  services connection ([Network admission and the NATS seed's IAM that another program
  owns](#network-admission-and-the-nats-seeds-iam-that-another-program-owns)).

The VPC is registered in every mode but `existingNetwork`. The private services access range is
registered in every mode but `clusterOnly`, which never had it, and `existingNetwork`, and so is
its connection, but with `callerOwnsNetworkAdmissionAndSeedIam`. So the network stays when the
component's own cluster goes, and the Cloud SQL instance keeps its private IP.

The ordering among them is the component's own. The Tailscale Service and the front door's
Deployment are registered after the Cloud SQL instance the component makes, since switching
`databaseAvailabilityType` updates that instance in place and restarts it and the tailnet name
must come back only once the database it fronts is back. With `existingDatabaseInstance` neither
waits for an instance: the component never changes that instance, so nothing of the component
restarts it. The Serve ConfigMap and the front door's Deployment are registered
after the Tailscale Service, since a node that advertises a Service before it exists is not
approved when the Service appears. With `tailnetIdentity`, the front door's Deployment also waits
on ServiceAccount `<hostname>-tailnet` for its Google service account annotation. Without
`natsInCluster` the listener's Deployment waits for the front door's pods and its SOCKS5 Service,
because `envoy-listener` exits when its first bus connection fails
(`packages/envoy/cmd/listener/main.go`). If a listener pod starts before the proxy exists, it
never goes ready and the rollout waits it out. The app's Deployment does not wait for
the front door: `envoy-dispatch` serves without the bus, and its bus clients connect in the
background once the proxy answers. During a cutover the front door is deliberately away while
the database availability type changes, so the server must come back inside that stop rather
than behind the front door. It
still waits for the Cloud SQL instance the component makes, whose connection name is an argument
of the `cloud-sql-proxy` sidecar on its own pod. With `existingDatabaseInstance` it waits only for
the resources that input's value comes from.

The sandbox builds every resource of that table except the front door's: no Tailscale Service
`svc:<hostname>`, no `<hostname>-tailnet` Deployment, Service, NetworkPolicy or ServiceAccount,
no `<hostname>-tailnet-auth-key` or `<hostname>-tailnet-tls` Secret, neither the Role nor the
RoleBinding `<hostname>-tailnet-tls`, and no `<hostname>-serve` ConfigMap. With `roles` omitted,
two Deployments remain, the app and the listener, each with its Service, NetworkPolicy and optional budget.
The app's policy admits the `allowedNamespaces` alone. The Secret
`<hostname>-dispatch` holds `DATABASE_URL`, `DISPATCH_SIGNING_KEY` and `DISPATCH_PUSH_VAPID_KEY`.
It also holds `DISPATCH_AGENT_TOKEN` unless `sharedAgentToken` is `false`,
`DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD` with `eventStore`, and `DISPATCH_CLICKHOUSE_READ_PASSWORD` with
its read login.
It holds no sign-in client secret because the mode takes no sign-in input.
A Dispatch at `publicOrigin` with the tailnet group unset builds what the sandbox builds but for its entrance's two inputs: with `networkEndpointGroupName` the app's Service carries
the `cloud.google.com/neg` annotation, and with `loadBalancerSourceRanges` the app's policy carries
a rule that admits those ranges to port 8766 ([Inputs](gcp-dispatch-inputs.md#inputs)). Its Secret adds
`DISPATCH_SIGNIN_CLIENT_SECRET` with the sign-in inputs.

## Dispatch role Deployments

Omit `roles` to keep the single app Deployment and the server's default roles and pool sizes.
Set `roles` to run one `envoy-dispatch` Deployment per entry, all using ServiceAccount `<hostname>`.
The Deployment of the entry that runs `api` waits for each other entry's Deployment, so an apply makes the other entries' pods ready before it rolls the `api` entry's pods; under `replaceUnderHold` each entry's Deployment keeps the writer hold's `Recreate` strategy and `pulumi.com/skipAwait: "true"`, so the apply still updates the other entries' Deployments first but waits for no pod to become ready, and the operator's check of the running pods shows the replacement ([The consumer-name mode and the writer hold's update rule](writer-hold.md#the-consumer-name-mode-and-the-writer-holds-update-rule)).
Each entry's pod is the app's pod with the entry's `cpu`, `memory`, `DISPATCH_ROLES` and pool sizes, and each entry's Deployment takes the app Deployment's Create and Update timeouts ([The pods](gcp-dispatch-operations.md#the-pods)).
With `migrateStep`, the one migrate Job runs the pod of the entry that runs `api`, its `cpu`, `memory`, `DISPATCH_ROLES`, pool sizes and connection budget included, with `envoy-dispatch migrate` as its command; every Deployment of the component depends on the Job, and every entry's `envoy-dispatch` container takes the migrate step's probes and apply wait ([The pods](gcp-dispatch-operations.md#the-pods)).
With `eventStore`, each entry receives the [ClickHouse settings for its roles](gcp-dispatch-inputs.md#migration-jobs-and-the-event-store).
The migrate Job keeps the API entry's environment, validates it and sends ClickHouse no request.
Before applying split-role entries with the read login, pin `envoyImage` to a server image that accepts `DISPATCH_CLICKHOUSE_URL` and read credentials without schema credentials on a process without `worker`.
The component plugin and server image release independently; a server image that requires schema credentials whenever the URL is set refuses the API entry's environment.
Set neither top-level `replicas` nor `appPdbMinAvailable` with `roles`.
`clusterOnly` refuses `roles`.
The first apply that adds `roles` starts the other entries' pods while the old app pods still run every role, and the connection budget counts only the new entries' pods.
Keep room in the instance's `max_connections` for the old pods' demand until they stop.

Each entry takes:

- `name`: a unique DNS label, at most 63 characters, used for the Deployment and its `app` label.
  Do not use the listener, tailnet front door or merge window Deployment's name, or the migrate Job's, `migrate-<hostname>`.
- `roles`: a nonempty list of distinct words `api`, `rooms` and `worker`, or `all` by itself.
  Run `api` and `rooms` together in exactly one entry, named `<hostname>`.
  At least one entry must run `worker`.
  The component writes the canonical list to `DISPATCH_ROLES`.
- Exactly one of `replicas` and `autoscaler`.
  A fixed count must be from one through 2147483647, the most Kubernetes takes.
  An autoscaler takes `minReplicas` of at least one, `maxReplicas` from that minimum through 2147483647, and `targetCpuUtilization` from 1 to 100 percent of the pod's CPU request.
  An autoscaled Deployment omits `spec.replicas`.
  So a release that moves an entry from `replicas` to `autoscaler` drops its Deployment to one pod, until the autoscaler raises the count again.
  Do not move an app that runs to an autoscaler.
  The fixed count or the minimum determines the update strategy, unless `replaceUnderHold` applies.
- Optional `cpu` and `memory`, which inherit `appCpu` and `appMemory` when omitted.
  Autopilot's pod resource checks include the shared `proxyCpu` and `proxyMemory` settings.
- Optional `pdbMinAvailable`, from one through `replicas` or `autoscaler.minReplicas`, which creates a PodDisruptionBudget for that entry.
  Pods of entries without a budget keep the `safe-to-evict: "false"` annotation.
- Optional `maxSurge`, from one through 2147483647, one by default: how many new pods a rolling update starts beside the old ones, with `maxUnavailable: 0`.
  An entry rolls only above one replica, or above an autoscaler minimum of one, and outside `replaceUnderHold`.
  A recreated entry starts no surge pod, but a `maxSurge` below one is refused on it too.
  The connection budget and `DISPATCH_CONNECTION_PROCESSES` count the same surge pods.
- Optional `poolSizes`: set any of `shared`, `rooms`, `roomAppends`, `compaction`, `eventHorizon`, `outbox`, `textTrees` and `leases`.
  The component renders only the `DISPATCH_POOL_SIZE_*` settings that the entry supplies.
  It refuses a size for a pool the entry's roles do not open or a size below that pool's floor.
  The lease pool's floor is the number of lease callers for the entry's roles.

The Service and NetworkPolicy `<hostname>` still select only the API pods.
Each non-API entry has its own NetworkPolicy with no ingress rules.

The listener, SOCKS5 proxy and merge window admit pods from every role entry whenever those services are enabled.

## A cluster and a database instance the component does not make

Two inputs let the component run in a GKE cluster and on a Cloud SQL instance that another
program makes, and a third, `existingNetwork`, on the VPC network both of them run on. A fourth,
`regionalNetwork`, removes the regional part of the component's network once nothing uses it.
With the four unset, the component registers what it registered before they existed.

`existingCluster` names a GKE cluster by its name and its location, a region or a zone:
`existingCluster: {name: example-cluster, location: us-central1}`. With it, the component
registers no Cluster and creates every Kubernetes object in the named cluster. It still registers
the Network `<hostname>-network`, the GlobalAddress and Connection `<hostname>-services`, and,
while `regionalNetwork` is true, the Subnetwork, Router and RouterNat `<hostname>`, unless
`existingNetwork` is set. Unset, the component makes the Autopilot cluster `<hostname>`.

`existingDatabaseInstance` is the connection name, `<project>:<region>:<instance>`, of a Cloud SQL
instance. That is the form of the `databaseInstance` output, so a consumer can pass the
`connectionName` of its own replica. With it, the component registers no DatabaseInstance,
Database or User, and the app pod's `cloud-sql-proxy` sidecar connects to the named instance. It
still registers the network, unless `existingNetwork` is set, every RandomPassword under the name
it always had, the principal's Secret Manager grants and every Kubernetes object. Unset, the
component makes the Cloud SQL
instance `<hostname>`.

`existingNetwork` is a VPC network that another program makes and owns, the one the cluster
`existingCluster` names runs on: its name (`example-network`), or its self link
(`projects/<project>/global/networks/<name>`, which `https://www.googleapis.com/compute/v1/` may
start). With it, the component registers no Network, Subnetwork, Router, RouterNat, GlobalAddress
or Connection. A Connection of the component's on that network would replace the peering ranges
of the network's own private services connection. The component takes it only beside both
`existingCluster` and `existingDatabaseInstance`: its own cluster takes a subnetwork of the
network the component makes, and its own Cloud SQL instance takes its private IP through that
network's Connection. Unset, the component makes the Network `<hostname>-network`.

`regionalNetwork`, `true` when unset, controls the regional part of the network: the Subnetwork,
Router and RouterNat `<hostname>` in `region`. The component's own cluster takes its addresses
from that subnetwork, and its private nodes reach the internet through that router and Cloud NAT.
`false` registers none of the three. The Network, the GlobalAddress and the Connection stay as
they are, so the Cloud SQL instance keeps its private IP. Set it to `false`, beside
`existingCluster`, once nothing uses the subnetwork. Beside `existingNetwork` the component makes
no network, and refuses `regionalNetwork` set at all.

`existingCluster` and `existingDatabaseInstance` are independent: a stack can set one of them,
both or neither. `existingNetwork` needs both.

`existingCluster` is a plain object, because the component reads it before it registers anything
(below). The schema cannot mark an object input plain: pulumi-go-provider v1.7.0 serves an object
reference with no plain flag. So a generated SDK shows `name` and `location` as inputs. Pass both
as strings that the program knows. Construct refuses another resource's output there, naming
`existingCluster`, as it does for every plain input. `existingNetwork` is a plain string for the
same reason. `existingDatabaseInstance` is a Pulumi input, since a consumer takes it from another
resource or stack.

**The lookup.** After its providers check and before it registers anything, the component looks
the named cluster up. It calls `getCluster` as a plain invoke, through the consumer's `gcp`
provider, with the name and the location. It renders the kubeconfig from the endpoint and the CA
certificate that the lookup reports. It builds the issuer from the project, the location that the
lookup reports and the name. These are plain values, so the kubeconfig is known in each preview
of a stack whose Network exists, and in every preview with `existingNetwork`.

**The grant.** Every identity that previews or applies the stack needs `container.clusters.get`
on the named cluster, since the lookup runs in each preview and each update.

**What the lookup refuses.** The component refuses a cluster that Dispatch cannot run in. Each
refusal is a `core.InputError` naming `existingCluster`, after the prefix
`envoy-infra:gcp:Dispatch <name>:`, and nothing registers:

- The lookup fails: `existingCluster: look up cluster <name> in <location>: <error>`.
- No endpoint: `existingCluster: cluster <name> in <location> has no endpoint, which the
  component's Kubernetes provider reaches it at`.
- No CA certificate: `existingCluster: cluster <name> in <location> has no CA certificate, which
  the component's Kubernetes provider trusts its endpoint by`.
- No Workload Identity pool: `existingCluster: cluster <name> in <location> has no Workload
  Identity pool: the pods' principal, and the NATS seed's grant to it, live in that pool`. With
  `natsAudience`, which grants no seed, the message ends `has no Workload Identity pool: the pods'
  principal lives in that pool`.
- The Secret Manager add-on off, while a pod mounts a Secret Manager secret through the add-on's
  CSI driver: `existingCluster: cluster <name> in <location> has the Secret Manager add-on off:
  every pod mounts the NATS seed through it`. With `natsAudience` no pod mounts the seed, and only
  the app's pod mounts a secret through the add-on: `azureEmbedKeySecret` when it is set, and
  `legionStateTokens` when it names any. The message then ends `has the Secret Manager add-on off:
  the app's pod mounts <inputs> through it`, where `<inputs>` is each of the two that is set, joined
  by `and`. With `natsAudience` and neither of the two, the lookup takes a cluster with the add-on
  off.
- No NetworkPolicy enforcement, which is neither Dataplane V2 (`datapathProvider`
  `ADVANCED_DATAPATH`) nor network policy on: `existingCluster: cluster <name> in <location>
  enforces no NetworkPolicy: its datapathProvider is "<provider>", not ADVANCED_DATAPATH, and its
  network policy is off; the component's NetworkPolicies are its only fence`.
- With `existingNetwork`, a cluster on another network: `existingCluster: cluster <name> in
  <location> runs on network <network>, not on the network existingNetwork names, <network>: the
  Cloud SQL proxy reaches the instance's private address on that network`. A name is compared with
  the last element of the cluster's `network` path, and a self link with the whole relative path,
  so a network of that name in another project is refused too.

**The network check.** Without `existingNetwork`, the cluster must run on the component's own
Network, the VPC that the component registers as `<hostname>-network`. The proxy sidecar runs with
`--private-ip`, and it reaches the instance's private address on that network. Once the Network's
name resolves, the component compares it with the last element of the cluster's `network` path. A
cluster on another network fails the preview or the update with `existingCluster: cluster <name>
in <location> runs on network <network>, not on the component's own network <network>: the Cloud
SQL proxy reaches the instance's private address on the component's network`. Pulumi names the
Network with a random suffix when it creates it, so only a stack whose Network exists can name a
cluster on it. With `existingNetwork`, the lookup makes this check before anything registers
(above).

**The Kubernetes provider.** With `existingCluster`, the component's Kubernetes provider carries
`clusterIdentifier`, set to the cluster's issuer. pulumi-kubernetes v4.35.0 then replaces the
provider, and so every Kubernetes object on it, only when the identifier changes. It does not
replace the provider when the cluster's CA or endpoint rotates, or when the kubeconfig is unknown
in a preview. pulumi-kubernetes does not use this rule when the identifier is added or removed. So
on the apply that first sets `existingCluster`, the change of the cluster that the kubeconfig names
replaces the provider ([Moving a running stack onto a cluster and a database instance it does not
make](gcp-dispatch-operations.md#moving-a-running-stack-onto-a-cluster-and-a-database-instance-it-does-not-make)). The
component's own cluster gives no `clusterIdentifier`, so the provider of a stack without
`existingCluster` keeps the inputs it always had.

The identifier names the cluster by its project, location and name alone. So when another program
deletes the cluster and makes it again with the same name and location, the identifier does not
change: pulumi-kubernetes updates the provider and does not replace it, and Pulumi's state still
holds the Kubernetes objects that the new cluster does not have. An update does not make those
objects again while the state holds them.

**The database.** The component makes neither the database nor the login on an instance that
`existingDatabaseInstance` names. That instance must hold the database `databaseName` and the
login `databaseUser`, each `dispatch` when unset, whose password is `databasePassword`, or the
component's generated one when `databasePassword` is unset. The RandomPassword
`<hostname>-password` keeps the generated password whatever `existingDatabaseInstance` says, and
`DATABASE_URL` carries it unless `databasePassword` is set. No output carries either password. A
promoted replica of the component's own instance holds the database and the login with the
generated password. A second Dispatch on an instance that another program owns gets a database
and a login of its own from that program, and names them with the three inputs.

When `databaseUser` on an `existingDatabaseInstance` lacks `CREATEROLE`, a database administrator must provision `dispatch_app`, `dispatch_open`, `dispatch_row_limited` and the read role `dispatch_reader`, and grant `SET` membership of the first two, before the migration Job or first server startup (connected to `databaseName` with psql variable `dispatch_service` set to `databaseUser`):

```sql
BEGIN;
SELECT format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS %s', role_name, inheritance)
FROM (VALUES ('dispatch_app', 'NOINHERIT'), ('dispatch_open', 'NOINHERIT'), ('dispatch_row_limited', 'INHERIT'), ('dispatch_reader', 'INHERIT')) AS roles (role_name, inheritance)
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = role_name) \gexec
SELECT format('REVOKE dispatch_app FROM dispatch_open GRANTED BY %I', pg_get_userbyid(grantor))
FROM pg_auth_members WHERE roleid = 'dispatch_app'::regrole AND member = 'dispatch_open'::regrole \gexec
SELECT format('GRANT dispatch_app, dispatch_open TO %I WITH SET TRUE, INHERIT FALSE', :'dispatch_service') \gexec
COMMIT;
```

Before running that SQL on a server that already has `dispatch_app`, `dispatch_open` or `dispatch_row_limited`, inspect its attributes, memberships, `public` schema ownership and `CREATE` grants (including any legacy `PUBLIC` `CREATE` grant on `public`), and `TRUNCATE`, `TRIGGER` or `REFERENCES` grants on row-secured tables: row security does not hold a role with any of those, and the migrations do not check for them.
A server that has `dispatch_app` and no `dispatch_open` needs the same SQL before the release that brings `dispatch_open`: the migration `20261225163006_open_role` changes nothing, stops the run and names the statements.
It stops there too while `dispatch_open` is a member of `dispatch_app`, unless `databaseUser` may end that membership itself.

**More than one Dispatch database on an instance.** `dispatch_app` belongs to the whole instance, and each Dispatch database grants it that database's tables.
PostgreSQL lets every login connect to every database until `PUBLIC` loses `CONNECT`.
So the login of one Dispatch could connect to another's database, take `dispatch_app` there and read and write its rows.
Before a second Dispatch database on an instance holds these roles, let only its own logins connect to each of them, the read login and the export login included:

```sql
REVOKE CONNECT, TEMPORARY ON DATABASE <database> FROM PUBLIC;
GRANT CONNECT ON DATABASE <database> TO <service login>, <read login>, <export login>;
```

`REVOKE` stops new connections only.
So end the ones that any other login already holds to each of these databases (`pg_stat_activity` lists them, `pg_terminate_backend` ends one) before a second database holds these roles.

**A dump by a login that does not own the tables.** The table `issues` has row security, whose policies admit every row to such a login.
`pg_dump` switches row security off by default and then fails with `query would be affected by row-level security policy for table "issues"`.
Pass `--enable-row-security`, and the dump holds every row.
A dump by the tables' owner needs no option.

That instance should also load the extension `pg_textsearch` in `shared_preload_libraries`, so that
Dispatch ranks keyword search with BM25. Dispatch creates the extension at its boot, where its login may. On a server
that does not load it, Dispatch ranks with PostgreSQL's built-in text search and logs why. A
database that already holds the extension needs the library: without it, Dispatch refuses to start.
On Cloud SQL that is the database flag `cloudsql.enable_pg_textsearch` set to `on`, which Cloud SQL offers
on `POSTGRES_17` and `POSTGRES_18` and which restarts the instance when it is set. The component
declares the flag on its own instance; on an instance that `existingDatabaseInstance` names, the
program that owns the instance sets it.
With `pg_textsearch` below 1.6.0, also set `pg_textsearch.compress_segments` to `off` before starting Dispatch.

The component declares its instance's whole list of database flags. The next apply that updates
the instance removes any flag set outside the program, such as a `max_connections` raised by
hand. A stack that needs another flag adds it to the instance's `settings.databaseFlags` with a
resource transform before it moves the pin ([Providers and
transformations](aws-nats-and-webhooks.md#providers-and-transformations)).

The proxy sidecar runs with `--private-ip`, so the instance must have a private IP that the
cluster's pods reach. The instance must take its private IP through the private services
Connection of the network the cluster runs on: the component's own network, or the one
`existingNetwork` names. A promoted replica of the component's own instance does, and so does an
instance that takes its private IP through the private services access of the network
`existingNetwork` names. Cloud SQL gives an instance its private IP through private services
access, which is a VPC Network Peering. VPC Network Peering is not transitive. So a peering with
another network does
not let the pods reach an instance that takes its private IP through that network's private
services access
([About private services access](https://docs.cloud.google.com/sql/docs/postgres/about-private-services-access)).

**Inputs refused beside them.** The component refuses each of these by name before it registers
anything:

- `databaseVersion`, `databaseTier`, `databaseAvailabilityType` and `databaseWaitsFor` beside
  `existingDatabaseInstance`, each as `<input> configures the Cloud SQL instance the component
  makes, which existingDatabaseInstance replaces: unset it, or unset existingDatabaseInstance`.
  Each would configure nothing, so the component refuses it instead of ignoring it.
- `regionalNetwork: false` without `existingCluster`, as `regionalNetwork false leaves the
  component's own cluster no subnetwork: set existingCluster, or unset regionalNetwork`.
- `rbacSecurityGroup` beside `existingCluster`, as `rbacSecurityGroup configures the cluster the
  component makes, which existingCluster replaces with a cluster the component does not make: set
  the security group in the program that makes that cluster, or unset rbacSecurityGroup`.
- `existingNetwork` without `existingCluster`, as `existingNetwork is the network the cluster
  existingCluster names runs on, and the component's own cluster runs on the network the component
  makes: set existingCluster, or unset existingNetwork`.
- `existingNetwork` without `existingDatabaseInstance`, as `existingNetwork leaves the component's
  own Cloud SQL instance no private services Connection of the component's to take its private
  address through: set existingDatabaseInstance, or unset existingNetwork`.
- `regionalNetwork` beside `existingNetwork`, `true` or `false`, as `regionalNetwork shapes the
  network the component makes, which existingNetwork replaces with a network the component does
  not make: unset regionalNetwork, or unset existingNetwork`.
- An `existingNetwork` that is neither a VPC network's name nor its self link, as
  `existingNetwork "<value>" must be a VPC network's name, or its self link,
  projects/<project>/global/networks/<name>, which https://www.googleapis.com/compute/v1/ may start:
  a name is a lowercase letter, then lowercase letters, digits and hyphens, ending in a letter or
  digit, at most 63 characters`.
- `databaseName` and `databaseUser` without `existingDatabaseInstance`, set at all, since another
  name on the component's own instance would move Dispatch onto an empty database or a login that
  owns no table ([Inputs](gcp-dispatch-inputs.md#inputs), `databaseName`).
- `databasePassword` without `existingDatabaseInstance`, as `databasePassword is the password of
  the login on the instance existingDatabaseInstance names, and the login on the instance the
  component makes holds the component's generated password: set existingDatabaseInstance, or unset
  databasePassword`.
- `existingCluster`, `existingDatabaseInstance` and `existingNetwork` under `clusterOnly`, which
  also refuses `regionalNetwork: false` ([Inputs](gcp-dispatch-inputs.md#inputs)).
- An `existingCluster.name` that is not a GKE cluster name, as `existingCluster.name "<name>" must
  be a GKE cluster name: a lowercase letter, then lowercase letters, digits and hyphens, ending in
  a letter or digit, at most 40 characters`.
- An `existingCluster.location` that is not a region or a zone, as `existingCluster.location
  "<location>" must be a region or a zone, such as us-central1 or us-central1-a`.
- An nkey seed in `existingCluster.name`, `existingCluster.location` or `existingNetwork`, as in
  every plain string input.

Once `existingDatabaseInstance` resolves, the component refuses a seed in it. Then it refuses a
value that is not a connection name, as `existingDatabaseInstance must be a Cloud SQL instance's
connection name, <project>:<region>:<instance>, as its connectionName gives it: a project id, or a
domain-scoped one as <domain>:<project>, a region, and the instance's name, each in lowercase (not
echoed)`. Neither refusal quotes the value, which can come from another stack as a secret.

**Where the pods run.** The lookup checks each cluster feature that the component relies on:
Workload Identity, the Secret Manager add-on where a pod mounts a secret through it, NetworkPolicy
enforcement and the network the cluster runs on. It does not check where the pods can run. A
Standard cluster with node auto-provisioning off needs a node pool or a compute class that fits
the pods. A namespace's
`cloud.google.com/default-compute-class` label gives the pods a compute class, with no input here.
The component still holds the app pod to Autopilot's size bounds (`appCpu`, [Inputs](gcp-dispatch-inputs.md#inputs)),
which an Autopilot-mode compute class applies too.

**Outputs.** With `existingCluster`, `clusterName` is the name it gives, `kubeconfig` is the one
rendered from the lookup, and `serviceAccountIssuer` is the cluster's issuer.
`DISPATCH_OIDC_ISSUER` defaults to that issuer. `principal` is built from the pool that the lookup
reports, so a cluster in the same project gives the same principal. With
`existingDatabaseInstance`, `databaseInstance` is that input's value once it resolves.

## Network admission and the NATS seed's IAM that another program owns

`callerOwnsNetworkAdmissionAndSeedIam`, `false` by default, is for a deployment whose other
program owns what admits the component's network to the internet and to Google's services, and
the NATS seed secret's IAM. With it the component registers none of these seven children, and
every other one as it does without it, less any dependency on the seven:

- the Router and the RouterNat `<hostname>`, the Cloud NAT that private nodes reach the internet
  through;
- the Connection `<hostname>-services`, the private services peering. The GlobalAddress
  `<hostname>-services`, the range the peering reserves, stays the component's;
- the NATS seed's grants by name, `<hostname>-nats-seed-accessor` and
  `<hostname>-listener-nats-seed-accessor`;
- the NATS seed's grants by uid, `<hostname>-nats-seed-uid-accessor` and
  `<hostname>-listener-nats-seed-uid-accessor`, whatever `natsSeedGrantsByUid` says.

Nothing the component registers then depends on any of the seven: its own Cloud SQL instance
waits for no peering, and neither the app's nor the listener's Deployment waits for a seed grant.
So the other program must hold them before the component needs them.

Without `existingNetwork`, the input is for a stack whose Network `<hostname>-network` exists
already. The Router, the RouterNat and the Connection sit on that Network, which Pulumi names with
a random suffix when it creates it and which no output gives, so the other program can put them
there only once it exists. A new deployment applies once without the input, then hands the seven
over as below. On a first apply with the input, nothing would give the component's own Cloud SQL
instance a private services connection or its private nodes a NAT. Beside `existingNetwork` the
component registers no Network, Router, RouterNat or Connection whatever this input says, so the
input then leaves out the NATS seed's four grants alone, and a first apply may set it.

The peering must exist before the component creates its own Cloud SQL instance, which takes its
private IP through it; an instance that exists already keeps that IP. Each grant by name must
exist before a pod mounts the seed; a pod that cannot mount restarts until it can. The two
accounts are two members, each under `<pool>`, the cluster's Workload Identity pool as the
`principal` output names it, which is that output without its `/subject/…` part:
`principal://iam.googleapis.com/projects/<project number>/locations/global/workloadIdentityPools/<project id>.svc.id.goog`
for the component's own cluster. By name, the app's is the `principal` output,
`<pool>/subject/ns/<namespace>/sa/<hostname>`, and the listener's is
`<pool>/subject/ns/<namespace>/sa/<hostname>-listener`, which no output gives, so build it from
that known form, and grant each its own member: the app's alone leaves the listener unable to
mount the seed. By uid, each is `<pool>/kubernetes.serviceaccount.uid/<uid>`, the app's with the
`serviceAccountUid` output and the listener's with `listenerServiceAccountUid`. Like every output
of the component, those two resolve only once every child has registered, the app's and the
listener's Deployments' readiness waits included, and those waits need the seed mounted already,
through the grants by name. So the other program holds both members' grants by name before the
apply that sets the input, and its grants by uid follow at its next apply, once the component's
apply has finished and the two outputs hold their uids. Grants that the other program keeps from
an earlier apply need neither step.

A stack that hands the seven to another program sets `retainOnDelete` on them first, through a
resource transform (`transforms` on the component, or `register_resource_transform` in Python), and
applies that. Then it sets the input. Its next update drops the seven from the
program and from its state and deletes none of them, and the other program imports each by its
cloud id. Without `retainOnDelete`, that update deletes each one.

`natsSeedGrantsByUid`, `true` by default, is the grants by uid alone. `false` registers neither,
and each Deployment that mounts the seed waits for its account's grant by name alone, as before
the grants by uid existed. Every other resource registers as it does with it `true`, less its
dependency on the grants by uid. It changes
nothing with `natsAudience`, where no seed is granted, or beside
`callerOwnsNetworkAdmissionAndSeedIam`. A consumer on a release before the grants by uid sets it
`false` to move to this release without creating them.

Both inputs are plain booleans, and `clusterOnly` refuses both by name.

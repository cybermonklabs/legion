# gcp:ClusteredNatsHub

[Envoy infrastructure](../README.md) · [Operating a clustered hub](nats-hub.md#the-clustered-hub-gcpclusterednatshub)

`envoy-infra:gcp:ClusteredNatsHub` runs NATS with JetStream as a cluster of three nats-server pods
on a GKE cluster you already have, one pod per zone, through the NATS project's `nats` Helm chart,
version 2.15.1. With `tailnet` it also serves the hub on a tailnet as the Tailscale Service
`svc:<tailnet.serviceName>`, whose hosts forward the Service's port 4222 to NATS and its port 9020
to Envoy's session listener, which the hub runs as a workload of its own. It holds the users
`gcp:NatsHub` holds, rendered by the same function, so a hub moves from the VM to the cluster with
its users and their grants unchanged;
[Operating a clustered hub](nats-hub.md#the-clustered-hub-gcpclusterednatshub)
says how running and updating it differ from the VM, and what its metrics are. The cluster, the
namespace, the priority class, the Tailscale Service, the listener's seed or, for a listener
with `natsAudience`, its entry in the broker's `BROKER_NATS_SERVICES`, and with `catchup` the
entries there of catch-up's two kinds, are the consumer's; the component creates none of them (see
[Before the first deployment](#before-the-first-deployment)).

A hub whose `name` is `<n>` registers these resources in `namespace`, each a child of the hub and
named after `<n>` rather than after the hub's own name:

| Resource | Purpose |
| --- | --- |
| Kubernetes provider `<n>-kubernetes` | The hub's own provider, built from `kubeconfig` with server-side apply and mutable ConfigMaps (see [Its own Kubernetes provider](#its-own-kubernetes-provider)). Every resource below runs on it. |
| PriorityClass read `<n>-priority-class` (only with `priorityClassName`) | Reads the class. The chart, the tailnet hosts, the session listener and the catch-up service wait on the read, so a missing class fails the preview rather than the rollout. |
| Helm chart `<n>` (`kubernetes:helm.sh/v4:Chart`) | The bundled NATS chart, release `<n>`. It renders the protected StatefulSet `<n>` (see [The protected StatefulSet](#the-protected-statefulset)); the client ClusterIP Service `serviceName` on port 4222 and, with `websocket`, port 8080; the headless Service `<n>-headless`; the ConfigMap `<n>-config` with `nats.conf` and `auth.conf`; and the PodDisruptionBudget `<n>` with `maxUnavailable: 1`. It renders no load balancer, nats-box Deployment or test Pod. |
| NetworkPolicy `<n>` | An Ingress policy on the hub pods: TCP 4222 from every pod of each `clientNamespaces` namespace, with `tailnet` from the tailnet hosts, with a session listener from the listener's pod, and with `catchup` from the catch-up pods; with `websocket`, TCP 8080 from any source; TCP 6222 from the hub pods alone; TCP 8222 from each `monitorNamespaces` namespace, and from none without one; TCP 7777 from each `metricsNamespaces` namespace. |
| PodMonitoring `<n>` (`monitoring.googleapis.com/v1`) | Google Managed Prometheus scrapes each hub pod's exporter on its port `prom-metrics` every 30 seconds, and keeps no `nats_consumer_*` series but those of the consumer `ossv-find-builder`, without their `consumer_desc` ([Metrics and alerts](#metrics-and-alerts)). |
| Secret `<n>-tailnet-authkey` (only with `tailnetAuthKey`) | `tailnetAuthKey`, under the key `TS_AUTHKEY`. |
| ConfigMap `<n>-tailnet` (only with `tailnet`) | The tailnet hosts' serve config, `serve.json`: the Service's port 4222 forwarded as TCP to `<serviceName>.<namespace>.svc.cluster.local:4222`, and its port 9020 to the session listener's own Service, `<n>-listener.<namespace>.svc.cluster.local:9020`. |
| ServiceAccount `<n>-tailnet` (only with `tailnet`) | The tailnet hosts' account. It mounts no token because no container calls the Kubernetes API. With `tailnetIdentity` it carries `iam.gke.io/gcp-service-account: <googleServiceAccount>`. |
| Deployment `<n>-tailnet` (only with `tailnet`) | `tailnet.replicas` tailnet hosts (see [The tailnet hosts](#the-tailnet-hosts)), rolled with `maxUnavailable: 0` and `maxSurge: 1`. It waits on the ConfigMap, the ServiceAccount and, if set, the priority class read. It waits on the auth-key Secret only with `tailnetAuthKey`. |
| PodDisruptionBudget `<n>-tailnet` (only with `tailnet`) | `maxUnavailable: 1` over the tailnet hosts. |
| ServiceAccount `<n>-listener` (only with a session listener: `listener` or `tailnet.listener`) | The session listener's account, which automounts no token: the listener calls no Kubernetes API. With `natsAudience` the listener pod projects one token of it, for that audience, as its NATS credential ([The session listener](#the-session-listener)). |
| Deployment `<n>-listener` (only with a session listener: `listener` or `tailnet.listener`) | One session listener pod (see [The session listener](#the-session-listener)), rolled with `maxUnavailable: 0` and `maxSurge: 1`; with `listener.replaceUnderHold: true` or `tailnet.listener.replaceUnderHold: true`, `Recreate` with no `rollingUpdate` block, and `pulumi.com/skipAwait: "true"` ([writer hold update rule](writer-hold.md#the-consumer-name-mode-and-the-writer-holds-update-rule)). It waits on the ServiceAccount and the priority class read. |
| Service `<n>-listener` (only with a session listener: `listener` or `tailnet.listener`) | Port 9020 to the listener pod's port 9020. Each tailnet host, with `tailnet`, forwards the Tailscale Service's port 9020 to it, and the pods of the listener's `clientNamespaces` dial it. |
| NetworkPolicy `<n>-listener` (only with a session listener: `listener` or `tailnet.listener`) | An Ingress policy on the listener's pods with one rule per source: TCP 9020 from the tailnet hosts' pods with `tailnet`, then TCP 9020 from every pod of each namespace the listener's `clientNamespaces` names, when it names one. A listener with neither is refused. Every other port of that pod is admitted to nobody. |
| PodDisruptionBudget `<n>-listener` (only with a session listener: `listener` or `tailnet.listener`) | `maxUnavailable: 1` over the one listener pod, so a node drain or an Autopilot upgrade moves it rather than stalling on it. |
| ServiceAccount `<n>-catchup` (only with `catchup`) | The catch-up pods' account, which automounts no token: the program calls no Kubernetes API. Each catch-up pod projects one token of it, for `catchup.natsAudience`, as its NATS credential ([The catch-up service](#the-catch-up-service)). |
| Deployment `<n>-catchup` (only with `catchup`) | `catchup.replicas` replicas of Envoy's catch-up service, `envoy-catchup` (see [The catch-up service](#the-catch-up-service)), spread one per node and one per zone, rolled with `maxUnavailable: 0` and `maxSurge: 1`. It waits on the ServiceAccount and the priority class read. |
| PodMonitoring `<n>-catchup` (only with `catchup`) | Google Managed Prometheus scrapes each catch-up pod's port `metrics`, 8080, every 30 seconds. |
| PodDisruptionBudget `<n>-catchup` (only with `catchup`) | `maxUnavailable: 1` over the catch-up pods, so a node drain or an Autopilot upgrade never stops every replica at once. |

Each hub pod runs nats-server at `natsCpu` and `natsMemory`, each its request and its limit, under
a `GOMEMLIMIT` (see [Sizing](#sizing)), beside the chart's config reloader at `50m` and `64Mi` and
its Prometheus exporter at `50m` and `128Mi`. The three servers form one cluster that advertises no
pod address to its clients (`no_advertise`), since every client reaches the hub through a Service.
JetStream keeps its file store on the pod's own claim, `<n>-js-<n>-<ordinal>`, of `diskSizeGb`, up
to `maxFileStoreGb`, with no memory store, and monitoring listens on 8222. The pods spread one per
zone, held hard (`topology.kubernetes.io/zone`, `maxSkew: 1`, `DoNotSchedule`, `minDomains: 3`), so
on a cluster with nodes in fewer than three zones a pod stays Pending rather than share a zone. A
change of `users` rewrites `auth.conf` alone, which the reloader applies without restarting a
server, unless it changes what an annotation below holds: a change of a user's allow only reloads,
and so does a change of the name of a user with no deny, since a name is only a comment in
`auth.conf` and keeps its key in `auth_users`, and, without `authCallout`, a user with no deny
added or removed. Six changes restart the hub pods one at a time instead, each through an annotation
on the pod template, since nats-server refuses to reload them or a reload does not show that every
server and connection took them: a change of `sessionUser` (a changed `no_auth_user`); a change of
the file store's limit, `maxFileStoreGb` given or derived (a lower `max_file_store` is refused, and
a refused reload blocks every later one, a `users` change's included, until the server restarts);
while `authCallout` is set, a change of the callout's lines (`core.Authorization.CalloutLines()`:
the `auth_callout` block, the ping lines and the server tags, `privateProjects`' and the layout
step's), which a change of `authCallout`, of `privateProjects`, of `accountLayout`, of the keys in
`users`, a user added or removed among them, or of the session listener's key, its move between a
seed and `natsAudience` included, makes (`auth_users` lists every user's key, and a listener with
`natsAudience` has none); a change of the deny digest (`envoy-infra.sjawhar.dev/deny-render`,
`core.DenyRenderDigestOf`), which holds each static user's name and nonempty deny set alone, so a
render that adds or drops any user's deny or renames a user that has one changes it, and a step or
the held marker alone leaves it unchanged, since a reload proves neither that every server took
the new deny nor that a callout connection took a new grant; entering or leaving the held render
(`envoy-infra.sjawhar.dev/held-render`, which only a render holding the held render's marker line
carries), since a reload proves neither that every server took the held grants nor that it gave
them back; and a change to any value of the rendered WebSocket block (its annotation is the
SHA-256 of that block).
[A reload, not a replacement](nats-hub.md#a-reload-not-a-replacement) says why a change of
the ping lines or the server tags, either of which nats-server can reload, rolls the pods too.
The StatefulSet carries `config.kubernetes.io/depends-on` naming the chart's ConfigMap
`<n>-config`, so Pulumi applies it only once the ConfigMap holding the new `nats.conf` and
`auth.conf` is applied, and every restarted pod starts on them.

The hub renders the settings that catch-up's margin M rests on, its bound on the time from a
sending connection's expiry to the server's last read of its socket, rather than take the chart's
defaults, which they equal: the nats container's liveness probe on `/healthz?js-enabled-only=true`
every 30 seconds with a timeout of 5 and a failure threshold of 3, the pods'
`terminationGracePeriodSeconds` of 60, nats-server's `write_deadline` of `10s`, and `debug` and
`trace` off. A server that stays stalled is stopped within 95 seconds and killed within 60 more,
a stall term of 155 seconds; a closing connection's flush takes at most two batches of the write
deadline; and at debug or trace a server logs in a connection's expiry callback before it closes
the connection. The component refuses a render whose stall term (period × failure threshold +
timeout + grace) is above 155 seconds, whose write deadline is not 10 seconds, or that turns debug
or trace on, as a `core.InputError` naming the chart setting.

With `websocket`, the existing Secret `websocket.tlsSecretName` in the hub namespace holds
`tls.crt` and `tls.key` for `websocket.hostname`, trusted by outside clients.
NATS terminates TLS on port 8080 at `/`; the deployment supplies a private DNS record and a
VPC-only TCP load balancer on port 443, selecting the hub's `podSelector` and targeting port 8080.
The component creates no load balancer. Its policy permits connections to 8080 from any source,
including other pods in the cluster, so the load balancer works whether GKE preserves or translates
the source. The callout authenticates those connections; the policy does not open port 4222.
NATS closes a connection on port 8080 that sends no complete HTTP request within two seconds, but
each request restarts that clock and a request that fails to upgrade leaves the connection open, so
a peer that sends a failed upgrade more often than every two seconds holds a connection open for as
long as it keeps sending. `max_connections` counts only upgraded clients, so it does not count those
connections either.
NATS is configured with `websocket.advertise` set to `<hostname>:443`, but
`cluster.no_advertise` suppresses peer URLs in client INFO.
Outside clients must reconnect to their configured `wss://<hostname>:443/` and ignore discovered
cluster URLs; they cannot rely on NATS advertising that name.
With `websocket`, every configured static NKey user is limited to the `STANDARD` connection
type, so it can use TCP but cannot authenticate over WebSocket. WebSocket clients authenticate
through the callout, which may admit service identities as well as sessions.
With `sessionUser`, NATS's WebSocket `no_auth_user` names that user but its allowed connection
types exclude WebSocket; anonymous TCP keeps the session fallback and anonymous WebSocket CONNECT
is refused. Without `sessionUser`, neither listener has that fallback.
Changing or removing `websocket` rolls the pods because nats-server cannot reload its listener
settings; certificate contents are watched by the chart's reloader.
While enabling WebSocket, a container that restarts after the ConfigMap changes but before its pod
is replaced can fail to start because the old pod has not mounted the certificate Secret yet.

### Inputs

| Input | Default | What it is |
| --- | --- | --- |
| `kubeconfig` | required | A secret: the kubeconfig of the cluster the hub runs on, from which the hub builds its Kubernetes provider. May come from another resource or stack. |
| `namespace` | required | The existing namespace every child is created in, a DNS label. The component never creates it. |
| `name` | required | The chart's release name and `fullnameOverride`, so the StatefulSet's name and every child's: a DNS-1035 label of at most 43 bytes, a letter first. The chart renders the Service `<n>-headless` and the component the Service `<n>-listener`, which Kubernetes holds to that shape, and `<n>-listener`, the longest name the hub derives, stays within the 52 bytes a StatefulSet's or Deployment's name may have. |
| `serviceName` | required | The in-cluster client Service's name, a DNS-1035 label (a letter first, at most 63 characters). Clients in `clientNamespaces` reach the hub at `nats://<serviceName>.<namespace>.svc.cluster.local:4222`. |
| `natsImage`, `reloaderImage`, `exporterImage` | required | nats-server, the chart's config reloader and its Prometheus exporter, each pinned by digest: `<name>@sha256:<64 lowercase hex digits>`. Chart 2.15.1 runs `nats:2.15.1-alpine`, `natsio/nats-server-config-reloader:0.24.0` and `natsio/prometheus-nats-exporter:0.20.2` by default. The `gcp` `natslive` tests run the chart's configuration on that reloader and exporter and on nats-server 2.15.4, and the `core` `natslive` tests run the rendered authorization on `nats:2.15.4-alpine` (`testnats.HubImage`); pin `natsImage` to a 2.15.4 or later release, since 2.15.1 to 2.15.3 can drop the answer to a JetStream request sent while a new server makes its reply subscription ([nats-io/nats-server#8823](https://github.com/nats-io/nats-server/issues/8823)). Pin each image's digest. |
| `natsReplicas` | unset | Only with a session listener (`listener` or `tailnet.listener`): its `ENVOY_NATS_REPLICAS`, the copies JetStream keeps of every stream and bucket the listener creates, 1 to 3, since the hub runs three servers and JetStream refuses a stream with more copies than it has servers. Unset, the variable is unset and the listener keeps one copy. |
| `streamMaxBytes` | unset | The byte limit of the listener's notification stream, at least 1, rendered as the session listener's `ENVOY_STREAM_MAX_BYTES`. With or without `tailnet` it sizes `maxFileStoreGb`, `diskSizeGb` and `natsMemory` (see [Sizing](#sizing)). Unset, the variable is unset and the listener sets no limit, so a deployed stream keeps the one it has. |
| `notificationsRetention` | unset | Only with a session listener (`listener` or `tailnet.listener`): its `ENVOY_NOTIFICATIONS_RETENTION`, the retention of the listener's notification stream, `limits` or `interest` exactly as written. `limits` leaves the stream's retention as deployed. `interest` makes the listener switch `ENVOY_NOTIFICATIONS` to interest retention once its retention durable exists. Set `interest` only after every consumer of the stream runs a build that supports it, and in production only once the hub runs, pinned by digest, a nats-server build in which a consumer delete on an interest stream checks only the deleted consumer's messages, and a server start, a leader change and the switch to interest each read the stream once for all consumers, and the production-shaped load test passes at that build against limits retention: with consumers deleted, interest retention keeps limits retention's publish rate, a server restart and a leader change recover within production's grace, and the switch itself completes. On nats-server 2.15.4 each consumer delete held every publish for up to 16 seconds; a server restart or leader change, which checks every stored message against every consumer, was not healthy 30 minutes after a clean stop; and the switch itself checks the stream against every consumer (see [`ENVOY_NOTIFICATIONS_RETENTION`](../../deploy/README.md#listener-settings)). Unset, the variable is unset and the listener keeps the deployed retention. |
| `maxFileStoreGb` | see [Sizing](#sizing) | JetStream's `max_file_store`, in whole GiB, below `diskSizeGb`. |
| `diskSizeGb` | see [Sizing](#sizing) | Each hub pod's claim, in whole GiB, above `maxFileStoreGb`. It is the StatefulSet's claim template: [The protected StatefulSet](#the-protected-statefulset) says how to grow it. |
| `storageClassName` | the cluster's default class | The claims' StorageClass, a DNS subdomain. |
| `natsCpu`, `natsMemory` | `1` and `2Gi`; with `streamMaxBytes`, `natsMemory` is larger (see [Sizing](#sizing)) | nats-server's container size, Kubernetes quantities, each rendered as both its request and its limit. |
| `priorityClassName` | none | The name, a DNS subdomain, of an existing PriorityClass that every pod of the component names, hub pods, tailnet hosts, the listener pod and the catch-up pods alike. The component reads the class and never creates it. |
| `clientNamespaces` | required | The namespaces admitted to NATS's client port, 4222: at least one, each a DNS label, none repeated. |
| `monitorNamespaces` | none | The namespaces admitted to NATS's monitoring port, 8222, with the same rules. Without one, no namespace is. Refused beside `privateProjects`: the port answers `/connz`, `/subsz` and `/jsz` with no authentication, naming every client's subjects, connections and consumers, a private project's among them. No reader needs it then: the kubelet probes from the pod's own node, which the NetworkPolicy does not fence; the exporter in each pod reads `localhost:8222`; `kubectl port-forward` and `exec` go through the API server; and Managed Prometheus reads the exporter's port. |
| `metricsNamespaces` | `gmp-system`, `gke-gmp-system` | The namespaces admitted to the exporter's port, 7777, with the same rules: by default Google Managed Prometheus's, whose collectors run in `gmp-system` on a Standard cluster and in `gke-gmp-system` on Autopilot. |
| `users` | none | The NATS server's nkey users, as [for `gcp:NatsHub`](nats-hub.md#the-hubs-users). At least one is required unless the hub runs a session listener, which with a seed is a user of its own. A listener with `natsAudience` is no user, and the `authCallout` it needs names its `serviceUser` among `users`. |
| `sessionUser` | unset | `name` and `nkey`, the user a TCP client presenting no credential becomes, granted `SessionPermissions()`, as for `gcp:NatsHub`. With `websocket`, it cannot connect over WebSocket. |
| `authCallout` | unset | The auth service's callout, a `nats:AuthCallout` (`issuer`, `xkey`, `serviceUser`, each required), as for `gcp:NatsHub` (see [The auth service](nats-hub.md#the-auth-service)). The session listener, `listener` or `tailnet.listener`, stays beside it. With a seed the listener connects as a user with a stored seed, whose key is in `auth_users`, so it never reaches the auth service, and `privateProjects` refuses it; with `natsAudience` it connects through the auth service by a projected token of its own ServiceAccount, and the hub renders no user for it ([The session listener](#the-session-listener)). While `sessionUser` is set, a TCP client presenting no credential still becomes the session user past the auth service. Set, `auth.conf` ends with the ping lines, followed beside `privateProjects` or `accountLayout` by the server tags ([NATS authorization](nats-authorization.md)), and `nats.conf`'s `cluster` block keeps the routes' ping at `ping_interval: "30s"` and `ping_max: 2` ([routes](nats-hub.md#two-ports-guarded-by-the-networkpolicy-alone-unless-routeauthorization-has-reached-authorization)). The hub pods' annotation `envoy-infra.sjawhar.dev/auth-callout` is the SHA-256 of `core.Authorization.CalloutLines()`, the `auth_callout` block, the ping lines and the server tags, `privateProjects`' and the layout step's, so a change to `authCallout`, to the keys of `users` or the listener's key while it is set, the listener's move between a seed and `natsAudience` among them, to `privateProjects`, to `accountLayout`, or to the ping lines rolls the hub pods ([why](nats-hub.md#a-reload-not-a-replacement)). A change of a user's grant alone leaves this annotation as it was; one that adds or drops a deny rolls the pods through the deny digest instead (above). Unset, the hub renders exactly what it rendered before callouts existed. |
| `websocket` | unset | Enables TLS WebSocket beside TCP. Required fields: `hostname`, a DNS name such as `nats.internal.example`, and `tlsSecretName`, the existing TLS Secret's name in the hub namespace. Requires `authCallout`; the component configures `hostname:443` as NATS's WebSocket advertise address. |
| `privateProjects` | `false` | The deployment may make a Dispatch project private, as for `gcp:NatsHub`: refused without `authCallout`, beside `sessionUser`, beside any entry of `users` but `authCallout.serviceUser`, beside the session listener (`listener` or `tailnet.listener`) with a seed, whose user connects by a stored seed, beside a `tailnet.listener` with `natsAudience` and no `clientNamespaces`, naming `tailnet.listener`, since that listener serves `/v1` with no credential and answers every project's sessions and messages to every caller the tailnet hosts forward, when `authCallout.serviceUser` is not a `permissions` entry or is granted more than the auth service's grant, and beside `monitorNamespaces`. A listener with `natsAudience` that requires every caller's token, the hub's own `listener` or a `tailnet.listener` with `clientNamespaces`, is taken. Set, the chart waits on the hub pods' NetworkPolicy, so no pod takes the server tag, by reload or by restart, before the policy that closes the monitoring port, 8222, is applied. Nothing orders its removal, so turn it off only after every project is public again, and give `monitorNamespaces` back only in a later apply, after the removal has restarted every hub pod on the untagged lines (see [The auth service](nats-hub.md#the-auth-service)). |
| `accountLayout` | unset | The account layout step the hub's `auth.conf` declares ([The account layout](nats-hub.md#the-account-layout)). Unset or `""`, the one-account render with no step tag, and the auth service places every client in the account `BROKER_NATS_ACCOUNT` names. `first-hold` or `containment`, that step's accounts block, written from `packages/envoy/natslayout`'s declaration once the layout's verifier passes it, with the callout's account `CLIENTS` and the server tag `envoy-layout-<step>`; it needs `authCallout`. At the containment step the verifier judges `natslayout/reviewed`'s cut writer sets, not the rendered listener grants. Any other value is refused, naming the steps. A change rolls the hub's pods, since the tag is one of the callout's lines, and leaves the deny digest unchanged. |
| `accountLayoutEdgeMachines` | none | The machine ids of the edge listeners whose inbox prefixes the step's delivery exports name. Set it from the same edge-listener list as the broker's `BROKER_NATS_SERVICES` (its `edge-listener` entries), so every edge listener the auth service admits has its exports. At the containment step a push consumer's deliveries reach `CLIENTS` only under its connection's per-account prefix, such as `_INBOX.notifications.<nuid>` for a stream `JETSTREAM` holds, so a deployment's clients must use their per-account prefixes before the cut is applied; the listener and an edge listener each name their inboxes under one prefix, neither per account. There each store account that holds a stream an edge listener creates consumers on exports that listener's inbox prefix under its account word, `_INBOX_envoy_edge_<machine id>.<word>.>`: `JETSTREAM` for the notification stream, and `LEGACY`, `ROLECLAIMS` and `CISTATE` for the buckets it watches ([The account layout](nats-hub.md#the-account-layout)). Refused without `accountLayout`. |
| `heldRender` | `false` | The held render, which the writer hold applies for a hold's length: each static writer with no stop path of its own, the session user, each `daemon` user and each `permissions` user whose publish allow overlaps the JetStream API or the acknowledgements, holds its held grant ([The held render](nats-hub.md#the-held-render)). Unset or `false`, the release render, which gives each such grant back. Either change rolls the hub's pods through the annotation `envoy-infra.sjawhar.dev/held-render`, which only the held render carries; the deny digest changes too only where a held grant adds a deny. |
| `routeAuthorization` | unset | The routes' credential: `secretName` and `secretKey`, an existing Kubernetes Secret in `namespace` and its key, holding the route password, which the component names by reference and never reads; and `stage`, `env`, `routes` or `authorization`, each one apply after the one before it has finished. `env` gives the nats container `NATS_ROUTE_PASSWORD` and `NATS_ROUTE_URLS` and rolls the pods, `routes` names `$NATS_ROUTE_URLS` as `nats.conf`'s cluster routes, and `authorization` names the user `route` and `$NATS_ROUTE_PASSWORD` as its authorization, each applied by the reloader. The password holds letters and digits only, a letter first, and at least 32 characters. Change `secretKey` only together with `stage: env`. Unset, routes carry no credential. See [Route authorization](nats-hub.md#route-authorization). |
| `listener` | unset | The session listener the hub runs as a workload of its own, declared beside the tailnet entry rather than inside it (see [The session listener](#the-session-listener)): the fields `tailnet.listener` takes, below. It always requires a credential of its callers: `oidcIssuer`, `oidcAudience` and `oidcAccounts` are required and `allowedHosts` is refused, and its `image` must be `legion-envoy-v30.32.0` or later, the first listener that reads `ENVOY_OIDC_ACCOUNTS`: an older one admits every subject the issuer signs for the audience. With `tailnet` the hosts forward the Service's port 9020 to it, and the hub renders what the same listener renders as `tailnet.listener` but for the listener container's token check; without `tailnet` it is reached inside the cluster alone, so `machineId` and at least one `clientNamespaces` entry are required. Refused beside `tailnet.listener`, since the hub runs one listener. Beside `authCallout` it connects by its seed and skips the callout, or, with `natsAudience`, by its projected token through the auth service, as `tailnet.listener` does. |
| `tailnet` | unset | The tailnet entry: `serviceName`, the Tailscale Service's name without `svc:`, under `gcp:NatsHub`'s `hostname` rule (2 to 26 lowercase letters, digits and hyphens, starting with a letter and not ending with a hyphen); `tailnetDnsName`, the tailnet's DNS name, such as `example-tailnet.ts.net`; `tags`, at least one `tag:<name>`, which every host joins with; `replicas`, the number of hosts, 2 by default and at least 2, so a drained host leaves another serving; `tailscaleImage`, pinned by digest; and `listener`, the session listener the hosts forward the Service's port 9020 to, unless the hub's own `listener` declares it. |
| `tailnet.listener` | required with `tailnet`, unless `listener` is set | The session listener the hub runs as a workload of its own, which the tailnet hosts forward the Service's port 9020 to (see [The session listener](#the-session-listener)): `image`, pinned by digest, and `legion-envoy-v30.32.0` or later wherever the listener requires a credential (with `clientNamespaces`), the first listener that reads `ENVOY_OIDC_ACCOUNTS`; `machineId`, `tailnet.serviceName` by default, which with a seed also names the listener's NATS user, so it must then be a valid NATS user name too: 1 to 48 lower-case letters, digits and hyphens, with no hyphen first or last, and so no dot or space, while with `natsAudience` it names no user, so a dotted one is taken and one holding a space, `*`, `>`, `/`, `=` or a control character, or the id `-`, which no `BROKER_NATS_SERVICES` entry can name, is refused; the listener's NATS credential, one of two: a seed, as `nkey`, the public key of the listener user's seed, and `seedSecretName` and `seedSecretKey`, an existing Kubernetes Secret in `namespace` and its key, which hold that seed and which the component mounts by reference and never reads, each required without `natsAudience`; or `natsAudience`, the audience of the projected token of the listener's own ServiceAccount, `<n>-listener`, that it presents to the auth service instead, which needs `authCallout`, is refused beside `nkey`, `seedSecretName` or `seedSecretKey`, and must equal the broker's `BROKER_NATS_K8S_AUDIENCE`, on a broker whose `BROKER_K8S_OIDC_ISSUER` is the issuer of the hub's cluster ([The session listener](#the-session-listener)); `clientNamespaces`, the namespaces whose pods reach the listener at its cluster Service, `<n>-listener.<namespace>.svc.cluster.local:9020`, beside the tailnet hosts, none by default, each a DNS label, none repeated; `oidcIssuer`, `oidcAudience` and `oidcAccounts`, the credential the listener requires of every caller, a projected ServiceAccount token `oidcIssuer` (an https URL with no user, query or fragment, an empty one included, such as the cluster's own `https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>`) signed for `oidcAudience`, of a subject `oidcAccounts` lists as `system:serviceaccount:<namespace>:<name>`, none repeated, all three required with `clientNamespaces` or as the hub's own `listener` and refused otherwise; `allowedHosts`, any further address a client dials a listener with no credential by, beyond `<tailnet.serviceName>.<tailnetDnsName>`, which it always serves, refused where the listener requires a credential, since it then serves any `Host`; and `cpu` and `memory`, the listener container's size, each its request and its limit, `500m` and `1Gi` by default. Two more inputs are optional: `senderMessagesPerMinute`, from 1 to 60000, and `senderMessageBurst`, at least 1 and only with a rate, the [listener's sender limit](listener-tuning.md). Two more prepare a replacement under the writer hold: `consumerNames`, `fixed` or `fresh`, and `replaceUnderHold`, `false` by default ([writer hold update rule](writer-hold.md#the-consumer-name-mode-and-the-writer-holds-update-rule)). |
| `catchup` | unset | Envoy's catch-up service, which the hub runs as a workload of its own (see [The catch-up service](#the-catch-up-service)): `image`, a release's Envoy image carrying `envoy-catchup`, pinned by digest; `builds`, the catch-up builds the deployment lists beside `image`, at least one, each a `digest`, `sha256:<64 lowercase hex digits>`, and the `commit` it was built from, of which one must name `image`'s digest; `replicas`, at least 2; `natsAudience`, the audience of the projected token of the ServiceAccount `<n>-catchup` that each replica presents to the auth service, the broker's `BROKER_NATS_K8S_AUDIENCE`, which needs `authCallout`; `identity`, the catch-up identity that the deployed grant of `catchup-answer` names, one NATS subject token of at most 1,973 bytes with no white space or control character, which the role chain's builder takes, and that holds no `/` or `=` and is not `-`, so that a `BROKER_NATS_SERVICES` entry can name it; `contextCap`, from 2 to 64 (`listenerwire.CatchupSlotsMax`, the cap at which the slot record's largest case is asserted); and the optional `readBound`, `maxQueueAge`, `responseThreshold` and `landingWait`, Go durations, `pageBytes`, `senderMessagesPerMinute` and `senderMessageBurst`, and `dispatchHealthUrl`, the `/healthz` of the stack's Dispatch, an absolute http or https URL with a host and no user. An empty sender budget must refill to the burst in at most 1,000,000,000 seconds, `burst × 60 ÷ rate`; the burst is the rate when none is given. |
| `tailnetAuthKey` | with `tailnet`, exactly one of `tailnetAuthKey` and `tailnetIdentity` | A secret: the Tailscale auth key the tailnet hosts join with, which [Before the first deployment](#before-the-first-deployment) says how to make. Refused without `tailnet`. May come from another resource or stack. |
| `tailnetIdentity` | with `tailnet`, exactly one of `tailnetAuthKey` and `tailnetIdentity` | The federated identity the tailnet hosts join with: `clientId`, the bare Tailscale federated identity's client ID, `audience`, the audience that identity trusts, and `googleServiceAccount`, the Google IAM service account's email. Each field is a required plain string and none is secret. Refused without `tailnet`. |

Only `kubeconfig` and `tailnetAuthKey` may come from another resource's output. Every other input
takes a value the program knows when it runs, and the plugin refuses an output there, naming the
input, so the chart's values, the users' `auth.conf` and the listener's environment are known at
preview.

The component refuses these before it registers anything, each a `core.InputError` naming the
input:

- an nkey seed (`bus.HoldsSeed`) in the hub's own name, first, then in any plain string input:
  `namespace`, `name`, `serviceName`, the images, `storageClassName`, `natsCpu`, `natsMemory`,
  `priorityClassName`, `notificationsRetention`, an entry of any of the three namespace lists,
  `accountLayout`, an `accountLayoutEdgeMachines` entry, a user's `machineId`,
  `listenerMachineId` or `dispatchMachineId`, `routeAuthorization`'s `secretName`, `secretKey` and
  `stage`, and, of `tailnet`, `serviceName`, `tailnetDnsName`, `tailscaleImage`, a tag,
  and, of `listener` or `tailnet.listener`, `image`, `seedSecretName`, `seedSecretKey`, `natsAudience`, `machineId`,
  `cpu`, `memory`, `oidcIssuer`, `oidcAudience`, `consumerNames`, and `clientNamespaces`,
  `allowedHosts` and `oidcAccounts` entries, `authCallout`'s `issuer`, `xkey` and
  `serviceUser`, and, of `catchup`, `image`, an entry's `digest` and `commit` in `builds`
  (`catchup.builds[0].digest`), `natsAudience`, `identity`, the optional durations and
  `dispatchHealthUrl`. The refusal's message names the input by its path and never its value;
  its `core.InputError` names an entry of a list by the list's own name (`clientNamespaces` for
  `clientNamespaces[1]`), as `gcp:NatsHub` and `gcp:Dispatch` do. A seed in
  a user's name, a rule entry or an `nkey` is refused by the authorization, as for `gcp:NatsHub`;
- an nkey seed in any of `tailnetIdentity`'s fields: `tailnetIdentity.clientId holds an nkey seed
  (not echoed)`, `tailnetIdentity.audience holds an nkey seed (not echoed)`, or
  `tailnetIdentity.googleServiceAccount holds an nkey seed (not echoed)`;
- no `kubeconfig`;
- a `name` that is not a DNS-1035 label or is over 43 bytes, a `namespace` that is not a DNS
  label, and a `serviceName` that is not a DNS-1035 label;
- an image that is not pinned by digest, the listener's and `tailscaleImage` included;
- a `natsReplicas` outside 1 to 3, and a `natsReplicas` without a session listener (`listener` or
  `tailnet.listener`), which alone takes it;
- a `streamMaxBytes` below 1;
- a `notificationsRetention` other than `limits` or `interest`, the empty string included, and a
  `notificationsRetention` without a session listener (`listener` or `tailnet.listener`), which
  alone takes it;
- a `maxFileStoreGb` below 1, at or above `diskSizeGb`, or, with `streamMaxBytes`, below the store
  that limit needs (see [Sizing](#sizing)), naming both inputs; a `diskSizeGb` at or below the
  `maxFileStoreGb` it gives by default;
- a `natsCpu` or `natsMemory` that is empty or not a quantity, and a size at which Autopilot would
  not run the hub pod as rendered, and, with `streamMaxBytes`, a `natsMemory` below the memory that
  limit needs, naming both inputs (see [Sizing](#sizing));
- a `storageClassName` that is not a DNS subdomain, the empty string included;
- a `priorityClassName` that is empty, not a DNS subdomain, or in the `system-` prefix Kubernetes
  reserves for its own `system-cluster-critical` and `system-node-critical`;
- no `clientNamespaces`, and an entry of any namespace list that is not a DNS label or repeats an
  earlier one, named by its index;
- either credential without `tailnet`: `tailnetAuthKey is given without tailnet, the only part of
  the hub that joins the tailnet` or `tailnetIdentity is given without tailnet, the only part of
  the hub that joins the tailnet`;
- neither credential with `tailnet`: `tailnet requires exactly one of tailnetAuthKey and
  tailnetIdentity`;
- both credentials with `tailnet`: `tailnetAuthKey and tailnetIdentity cannot both be given with
  tailnet`;
- an invalid `tailnetIdentity` field: `tailnetIdentity.clientId must be nonempty and contain no
  whitespace, control characters, '?' or '&'`, `tailnetIdentity.audience must be nonempty and
  contain no whitespace or control characters`, or `tailnetIdentity.googleServiceAccount must be
  <account>@<project>.iam.gserviceaccount.com with valid Google IAM account and project ids`.
  Each ID has 6 to 30 characters: a lowercase letter first, a lowercase letter or digit last,
  and only lowercase letters, digits and hyphens between them;
- of `tailnet`: a `serviceName` or `tailnetDnsName` outside its rule, no `tags` or a tag outside
  Tailscale's rule, `replicas` below 2, and no listener in either place; a listener in both places
  (`listener` and `tailnet.listener`); of the listener, each refusal naming the path it is declared
  at: no `machineId` without `tailnet`, a `machineId` the shared machine-id rule refuses (with
  `consumerNames` `fresh`, also one whose fresh durable, `listener-<machineId>~` and 22 characters,
  is over 255 bytes, a plain id over 223 bytes), an empty
  `nkey`, a `seedSecretName` that is not a DNS subdomain, a `seedSecretKey` that is no Secret's
  key (letters, digits, `-`, `_` and `.`, at most 253 characters, and neither `.` nor `..` nor
  one that begins with `..`), these three only without `natsAudience`, no `clientNamespaces` without `tailnet` and an entry that is not a DNS label
  or repeats an earlier one, an `allowedHosts` entry refused as `gcp:NatsHub`'s
  `listener.allowedHosts` entries are, a `senderMessagesPerMinute` outside 1 to 60000, a
  `senderMessageBurst` below 1 or without `senderMessagesPerMinute`, a `consumerNames` other than
  `fixed` or `fresh`, and a `cpu` or `memory` at which Autopilot would not run the listener pod as
  rendered (see [Sizing](#sizing)); of a listener with `natsAudience`, each naming
  `<l>.natsAudience`: no `authCallout`, a non-empty `nkey`, `seedSecretName` or `seedSecretKey`
  beside it, an audience holding whitespace or a control character anywhere, as an `oidcAudience`
  may not (the broker trims its own `BROKER_NATS_K8S_AUDIENCE`, so a token for an audience with
  leading or trailing whitespace would never verify), and one equal to the listener's own
  `oidcAudience` (the listener receives its callers' tokens for that audience, and the auth service
  admits a token by its account alone) or to its `oidcIssuer` (on GKE the cluster's API server
  takes its issuer's URL as an audience, so the NATS token would be spendable there and a token
  minted for the API server a bearer the auth service admits), and then a `machineId` holding a
  space, `*`, `>`, `/`, `=` or a control character, or the id `-`, naming `<l>.machineId`; of a listener
  that requires a credential (the hub's own `listener`, or a `tailnet.listener` with
  `clientNamespaces`): no `oidcIssuer`, `oidcAudience` or `oidcAccounts`, an `oidcIssuer` that is
  not an https URL with a host and no user, query or fragment, an `oidcAudience` holding whitespace
  or a control character, an `oidcAccounts` entry that is not `system:serviceaccount:<namespace>:<name>`
  or repeats an earlier one, and any `allowedHosts`; of a `tailnet.listener` with no
  `clientNamespaces`, any of `oidcIssuer`, `oidcAudience` and `oidcAccounts`;
- of `catchup`, each naming its path, as `catchup.replicas`: an empty or absent `builds`, naming
  `catchup.builds`, an image not pinned by digest, an image whose digest no entry of `builds`
  names (`catchup.image "<image>" names no build that catchup.builds lists`), fewer
  than 2 `replicas`, an empty `natsAudience`, a `natsAudience` without `authCallout`, whose auth
  service alone admits a token, or holding whitespace or a control character anywhere, as the
  listener's is refused, an empty `identity`, one that the role chain's builder refuses, as `envoy-catchup` does at its start, or one that no `BROKER_NATS_SERVICES` entry can name, since it holds `/` or `=` or is `-`, a `contextCap` below 2 or above 64, a
  `readBound` that is not a Go duration above `20s`, a `maxQueueAge` or `responseThreshold` that is not a Go duration of at least
  `1s`, a `responseThreshold` above `ENVOY_CATCHUP_REQUESTS`'s one-hour `MaxAge`, a `pageBytes` below 1, a `landingWait` below `1ms`, above `10s` (the component renders no request time, and the program refuses a landing wait that, beside the stored read's 30-second wait, passes the request time's 40-second default) or not a Go duration, a sender limit refused as the listener's is, a `senderMessageBurst` that refills in more than 1,000,000,000 seconds,
  and a `dispatchHealthUrl` that is not an absolute http or https URL with a nonempty hostname and no user,
  or whose port is outside 1 to 65535, which the refusal does not quote;
- no `users` without a session listener, and a user refused as
  [The hub's users](nats-hub.md#the-hubs-users) lists, a user whose machine id gives the
  session listener's durable among them, with a seed or with `natsAudience`; a listener with a seed
  has a user named after its machine id, so its `machineId` that is no valid NATS user name, such
  as a dotted one, is refused naming the input that declares the listener, `listener` or
  `tailnet.listener`, as `listener "envoy.hub": name must match ^[a-z0-9](?:[a-z0-9-]{0,46}[a-z0-9])?$`,
  though the shared machine-id rule takes it. A listener with `natsAudience` has no user, so a
  dotted `machineId` is taken there, as the auth service takes it.
- an `accountLayout` that names no step (`accountLayout: natslayout: "<value>" is no layout step;
  the steps are "first-hold" and "containment"`); a step without `authCallout`; a step beside `catchup`, naming both `accountLayout` and `catchup`; a step beside a
  `clickHouse` user, naming the user by its index alone, since no step places a static reader; an
  `accountLayoutEdgeMachines` without `accountLayout`; with a step, an `accountLayoutEdgeMachines`
  entry that is empty, holds a wildcard, a space, a control character or `%`, makes the edge
  listener's durable longer than 255 bytes, or repeats an earlier entry, naming
  `accountLayoutEdgeMachines[<i>]`; and a step whose declaration, for these
  edge machines, the layout's verifier refuses with the grants of the hub's static users, or whose
  rendered text the render's own check of its imports refuses, each naming `accountLayout`
  and every rule and subject it refuses;
- with `heldRender`, a user whose kind the held render does not know, naming `heldRender` and the
  user; every user the hub builds carries its kind;
- a user whose publish rules admit either stream barrier or either flow-control form of the context
  records without an explicit deny of each, as
  `users[1]: its publish rules admit notifications.envoy.hold.barrier, …, which every static user of the hub must be refused: deny each explicitly in publish.deny`,
  naming the listener's input or `sessionUser` for those two users
  ([The hub's users](nats-hub.md#the-hubs-users)).

Once each Pulumi input resolves, before any child takes it, it refuses a blank or
whitespace-only `kubeconfig` or `tailnetAuthKey`, or one holding an nkey seed, naming the input and
never echoing it.

Before the chart registers, its values pass the JetStream domain rule
(`core.ChartJetStreamDomainRefusal`): a value that could give the servers a JetStream domain, a
domain in `config.jetstream.merge` or in `config.merge`'s `jetstream`, a `patch` of either block,
a `$tpl…` template key anywhere in the values, which the chart runs before it reads `config`, or
a value the rule cannot read, is refused, naming its path, and no chart registers. The
flow-control deny names the domain token `_` that nats-server 2.15.4 writes for a server with no
domain, so a server with a domain would answer flow control on a subject no deny names.

### Its own Kubernetes provider

pulumi-kubernetes replaces a ConfigMap whose `data` changes unless its provider sets
`enableConfigMapMutable`, and it replaces a named object by deleting it before it creates the new
one. A users change rewrites the chart's ConfigMap, so under a provider without that setting it
would delete the ConfigMap under three running servers, and a hub pod scheduled in that window
could not mount its configuration. Only a provider the component builds can promise the setting,
so the hub takes `kubeconfig` and builds `<n>-kubernetes` from it, with `enableConfigMapMutable`,
`enableSecretMutable`, and `enableServerSideApply` on, as `gcp:Dispatch` builds its own.
Changing the tailnet auth key updates its Secret in place, so new pods can still read it.
Pass the hub no provider: it requires none, and it creates every resource, the chart's included,
through the one it builds.

The kubeconfig's identity is the one the deployment acts as in the cluster, so it needs the grants
[Before the first deployment](#before-the-first-deployment) lists. A kubeconfig that runs an exec
plugin, such as GKE's `gke-gcloud-auth-plugin`, needs that plugin on the machine that runs Pulumi.
The Kubernetes provider reads the chart from the local file the envoy-infra plugin supplies.
Rendering needs no access to the chart repository.

The hub and `gcp:Dispatch` add no rollout wait of their own: each leaves that wait to its
Kubernetes provider. Without `pulumi.com/skipAwait`, an apply waits for the provider's readiness
checks of each Deployment that it creates or updates. Passing them does not prove that old
`Terminating` pods or their processes have exited. The provider's default readiness timeout is
600 seconds (10 minutes); only `gcp:Dispatch`'s app Deployment sets longer Create and Update
timeouts (see [Dispatch's pods](gcp-dispatch-operations.md#the-pods)). Under the
[writer hold's update rule](writer-hold.md#the-consumer-name-mode-and-the-writer-holds-update-rule), the Deployments that create
consumers carry `pulumi.com/skipAwait: "true"`, so the provider does not wait for them.

### The tailnet hosts

Each host pod of the Deployment `<n>-tailnet` runs every container as uid 999, the listener
image's own user, with no privilege escalation and every Linux capability dropped:

- `tailscale-state`, an init container that creates tailscaled's state directory on the pod's
  `emptyDir`;
- `tailscale`, Tailscale's containerboot in userspace, which logs in once with `tailnetAuthKey` or
  by the federated identity with `tailnetIdentity`. The node takes its pod's name and `tags`.
  It keeps its state on the `emptyDir`, so every new pod is a new node, and serves `serve.json`.
  It never advertises the Service by itself (`TS_EXPERIMENTAL_SERVICE_AUTO_ADVERTISEMENT=false`).
  Its readiness probe passes only while the advertiser's ready file exists, so the rollout and
  the budget count only hosts that serve the tailnet. Its preStop hook drains the Service from
  the node (bounded at 5 seconds), waits 20 seconds for clients to move to another host, and
  logs the node out (bounded at 5 seconds);
- `advertiser`, a script on the Tailscale image, which advertises `svc:<tailnet.serviceName>` as
  soon as the pod's node may advertise it. It writes the ready file once the node's
  `service-host` capability lists the Service, which is the tailnet's approval. A node
  advertised and not approved for 120 seconds is drained and, 15 seconds later, advertised again,
  the bound doubling up to 960 seconds: a node that advertised before the Service existed is never
  approved until it advertises anew. It exits at once on its SIGTERM, so it never holds the pod to
  the grace period.

With `tailnetIdentity`, containerboot reads `TS_CLIENT_ID` and `TS_AUDIENCE`, not `TS_AUTHKEY`.
The component sets `TS_CLIENT_ID` to `<clientId>?ephemeral=true&preauthorized=true`, adding both
attributes itself, and `TS_AUDIENCE` to `audience`. Containerboot gets the pod's Google identity
token from the GKE metadata server as the account named in the ServiceAccount's
`iam.gke.io/gcp-service-account` annotation. There is no stored auth key to expire or re-mint.

Nothing drains a host when NATS or the session listener is out of reach. A listener fault leaves
the hub's port 4222 on the tailnet, which is what the split is for. A listener that is down is
read from its own pod instead (see [Metrics and alerts](#metrics-and-alerts)).

The pod's termination grace period, 60 seconds, holds the tailscale side alone: the preStop hook's
30 seconds and then containerboot's own 25, 55 seconds together. The hosts spread one per node and
one per zone, held hard, with `minDomains` the lesser of `replicas` and 3. With
`priorityClassName`, every host names the class.

### The session listener

The Deployment `<n>-listener` runs Envoy's session listener as a workload of its own, in one pod,
rolled with `maxUnavailable: 0` and `maxSurge: 1`, or recreated with `pulumi.com/skipAwait: "true"`
under `<l>.replaceUnderHold: true` (below). The listener is declared once, as `listener`
or as `tailnet.listener`, and the hub renders the same objects either way but for the listener
container's token check, which a listener declared as `listener` always carries (below); `<l>`
stands for the path it is declared at. The pod runs under the ServiceAccount
`<n>-listener`, which automounts no token, since the listener calls no Kubernetes API. It runs as uid
999, the listener image's own user, with no privilege escalation and every Linux capability
dropped, and with `priorityClassName` it names the class. Its one container, `listener`, runs
`<l>.image` at `<l>.cpu` and `<l>.memory` (`500m` and `1Gi`
by default). With a seed, the NATS seed is mounted read-only at `/var/run/secrets/envoy/nats-seed`,
from the consumer's Secret by reference, with `defaultMode: 0440`, and the pod's `fsGroup` is 999,
the group the listener runs as: the kubelet gives the Secret's file to root and to group 999, so
the file is root's with mode `0440`, the listener reads it through its group, others cannot, and
nobody can write it. That is the mount a seed reader that checks the file's mode accepts for a
non-root reader of a root-owned file: readable by its group, closed to group write and to others.
The pod then also runs `seed-stat`, an init container that prints the file's type, owner, group
and mode before the listener starts ([What a mounted seed shows](nats-seeds.md#what-a-mounted-seed-shows)).
With `<l>.natsAudience` the pod mounts no Secret and runs no `seed-stat`: its one volume,
`nats-token`, projects one token of `<n>-listener` for `<l>.natsAudience`, with
`expirationSeconds: 3600`, read-only at `/var/run/secrets/envoy/nats-token`, and the kubelet
rewrites it before it lapses (below), and its pod sets no `fsGroup`.

A listener that requires a credential, one declared as `listener` or given `clientNamespaces`, must
run `legion-envoy-v30.32.0` or later. That release is the first whose listener reads
`ENVOY_OIDC_ACCOUNTS`; an older listener reads `ENVOY_OIDC_ISSUER` and `ENVOY_OIDC_AUDIENCE`, so it
requires a bearer, but takes no account list, and admits every subject the issuer signs a token
for the audience: any pod of a client namespace could then call `/v1` as any session. The
component cannot refuse an older image itself: `<l>.image` is a digest, and no input, label or
version it reads says which release built it, so this line is the guard. A listener with no
credential, a `tailnet.listener` with no `clientNamespaces`, runs on any release, unless it connects
to NATS with `<l>.natsAudience` (below).

The listener connects to NATS in one of two modes. With a seed, `<l>.nkey`, `<l>.seedSecretName`
and `<l>.seedSecretKey`, it connects as the user the hub renders for it, named after
`<l>.machineId` and granted `core.ListenerPermissions` for it, whose key is in `auth_users`, so beside
`authCallout` it never reaches the auth service. With `<l>.natsAudience`, which needs
`authCallout`, it presents the projected token above to the auth service as user `service`, and
the hub renders no user for it: `auth.conf` holds no `listener "<l.machineId>"` user and
`auth_users` no key of it. Its durable `listener-<l.machineId>` stays reserved all the same, so a
user of `users` whose machine id gives that durable is still refused. Its machine id names no NATS
user, so a dotted one is taken, as the auth service takes it, while one holding a space, `*`,
`>`, `/`, `=` or a control character, or the id `-`, is refused, since no `BROKER_NATS_SERVICES`
entry can name it: the broker cuts an entry at its first `=` and splits the part before it into
three parts at `/`, and reads a machine id of `-` as none. The auth service admits the listener as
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
restarts them one at a time as well ([Inputs](#inputs), `authCallout`). With `privateProjects` a
listener with `<l>.natsAudience` is taken only where it requires a credential on `/v1`, the hub's
own `listener` or a `tailnet.listener` with `clientNamespaces`; a `tailnet.listener` with no
`clientNamespaces` is refused, naming `tailnet.listener`, since its `/v1` would answer every
project's sessions and messages, a private project's among them, to every caller the tailnet hosts
forward.

The component writes the pod count, one, and no input changes it. Two copies would contend for the
one durable `listener-<l.machineId>`: until cybermonklabs/legion#2404 gives the
listener a delivery lease, the second copy waits the listener's bind deadline
(`durableBindDeadline`, 135 seconds) for the durable the first copy holds, then exits, and is
restarted over and over. The rolling update's surge is the one window where two copies exist, and
with `maxUnavailable: 0` and `maxSurge: 1` it is longer than the old pod's stop: the new pod's
listener contends for the durable from the moment its `/v1` opens, right after which it starts
its bind, and the old pod is sent SIGTERM only once the new pod is Ready. The contention therefore
lasts the startup probe's lag behind that open, at most one 10-second period (below), plus the old
pod's 33 seconds, its 5-second preStop wait and its 28-second stop, and what has to hold it is the
new pod's own 135-second bind deadline, counted from its `/v1` open. A new pod that never becomes
Ready leaves the old one serving while the new one restarts on its bind deadline.

With `<l>.replaceUnderHold` the Deployment is recreated instead, so the old pod stops before the
new one starts, and the apply does not wait for the new pod
([writer hold update rule](writer-hold.md#the-consumer-name-mode-and-the-writer-holds-update-rule)).

Three more objects carry that pod:

- the Service `<n>-listener`, port 9020 to the pod's port 9020, which each tailnet host's serve
  config forwards the Tailscale Service's port 9020 to and the pods of `<l>.clientNamespaces`
  dial, at `http://<n>-listener.<namespace>.svc.cluster.local:9020`;
- the NetworkPolicy `<n>-listener`, an Ingress policy on the listener's pods with one rule per
  source: TCP 9020 from the tailnet entry's pods with `tailnet`, then TCP 9020 from the pods of
  each `<l>.clientNamespaces` namespace when it names one. A hub with neither is refused. Every
  other port of that pod is admitted to nobody;
- the PodDisruptionBudget `<n>-listener`, `maxUnavailable: 1`, so a node drain or an Autopilot
  upgrade moves the one pod rather than stalling on it.

The listener runs as machine `<l>.machineId`, `tailnet.serviceName` by default with `tailnet` and
required without it, and binds `0.0.0.0`, the address its own Service reaches it at. It connects
to NATS at `serviceUrl` with `ENVOY_ALLOW_REMOTE_NATS=1`.
`ENVOY_NATS_REPLICAS`, `ENVOY_STREAM_MAX_BYTES` and `ENVOY_NOTIFICATIONS_RETENTION` are set exactly
when `natsReplicas`, `streamMaxBytes` and `notificationsRetention` are.
`ENVOY_SENDER_MESSAGES_PER_MINUTE` and `ENVOY_SENDER_MESSAGE_BURST` are set exactly when
`<l>.senderMessagesPerMinute` and `<l>.senderMessageBurst` are
([The listener's sender limit](listener-tuning.md)). Setting, changing or removing
either changes the pod's environment, so the update rolls the pod as above. `ENVOY_CONSUMER_NAMES`
is set exactly when `<l>.consumerNames` is, and a change to it rolls the pod the same way
([writer hold update rule](writer-hold.md#the-consumer-name-mode-and-the-writer-holds-update-rule)).
`NATS_NKEY_SEED_FILE` names the mounted seed, or, with `<l>.natsAudience`, `NATS_SERVICE_TOKEN_FILE`
names the projected token, `/var/run/secrets/envoy/nats-token`, in the same place among the
variables. There is no `ENVOY_API_TOKEN`.

How `/v1` admits a caller depends on who reaches the listener:

- **A `tailnet.listener` with no `clientNamespaces`**, which the tailnet hosts alone reach, carries
  `ENVOY_API_ALLOW_UNAUTHENTICATED=1`, which lets the API serve `/v1` off loopback with no
  credential, as it always has. The NetworkPolicy above is what decides who may call `/v1`, and it
  admits the tailnet entry's pods alone. `ENVOY_ALLOWED_HOSTS` is
  `<tailnet.serviceName>.<tailnetDnsName>`, then `<l>.allowedHosts`, and the listener's own `Host`
  check answers 421 to every name that is neither a loopback name or address nor one of them, as
  for `gcp:NatsHub`'s listener ([The hub's listener](nats-hub.md#the-hubs-listener)); it stops
  a page that rebinds its own name, not a caller the NetworkPolicy already admits, which reaches
  `/v1` with `Host: localhost`.
- **The hub's own `listener`, or a `tailnet.listener` with `clientNamespaces`**, which pods of the
  cluster reach, requires a credential of every caller, a tailnet host's included: it carries
  `ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE` and `ENVOY_OIDC_ACCOUNTS` (`<l>.oidcAccounts` joined
  by commas) in place of the flag, and admits a request only with a projected ServiceAccount token
  `<l>.oidcIssuer` signed for `<l>.oidcAudience`, of a subject `<l>.oidcAccounts` lists; anything
  else gets 401, except a token it cannot yet check (below). A calling pod mounts such a token with
  a projected volume of its own (`serviceAccountToken` with `audience: <l>.oidcAudience`) and sends
  it as `Authorization: Bearer <token>`. The NetworkPolicy then narrows who may try, and is not the
  only guard. The listener renders no `ENVOY_ALLOWED_HOSTS`, since a listener that requires a
  bearer serves `/v1` to any `Host`, so `<l>.allowedHosts` is refused. The listener does not read
  the issuer's discovery document before it starts: it starts, reads the document in the
  background, and answers every projected token 503 with `Retry-After: 1` until it has read it.
  Its pod still needs egress to the issuer, such as GKE's cluster issuer,
  `https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>`:
  without it, or with a wrong `<l>.oidcIssuer`, the pod becomes Ready, the update replaces
  the old pod, and every `/v1` caller then gets that 503. `/healthz`'s `oidc` field reads `false`
  and `envoy_listener_oidc_issuer_discovered{issuer="cluster"}` reads `0` while the listener has
  not read the issuer. None of the probes below reads either, and this component renders no scrape
  of the listener's `/metrics` (its one `PodMonitoring` scrapes the hub's NATS pods), so the
  deployment that runs the listener adds a scrape of the listener's `/metrics` on 9020, which takes
  no credential, and an alert on that gauge reading `0`: without them nothing shows this state.

Three probes read the pod's own loopback, two routes between them:

- startup, `/bin/sh -c` of
  `curl -fsS --max-time 5 http://127.0.0.1:9020/metrics | grep -q '^envoy_active_interests '`
  every 10 seconds, with a 6-second timeout and 60 failures allowed: ten minutes for `/v1` to
  open, after which the kubelet restarts the container. `/v1` answers 503 `service starting`
  until its gate opens, and a listener that requires a credential refuses it to the probe, which
  holds none, while `/metrics` takes none. The listener writes the sample line
  `envoy_active_interests <n>` there only once that gate is open and the interest list can be
  served; the pattern matches that line and never the gauge's `# HELP` or `# TYPE` line, which
  every scrape carries. The kubelet runs neither of the other two probes, and the pod is not
  Ready, until this one has passed, so a new pod stays out of the Service until its `/v1`
  serves, and the rolling update keeps the old pod serving until then (under
  `<l>.replaceUnderHold` the Deployment is recreated instead). `/v1` opens without
  waiting for the durable consumer, which the old pod holds until it stops, so the gate cannot
  wait on the old pod. The listener writes the sample this way since `legion-envoy-v29.15.0`; an
  older listener writes it from its first answer, so there the probe passes at that answer, as
  the `/livez` startup probe before it did;
- liveness, `curl -sS -o /dev/null --max-time 8` of `http://127.0.0.1:9020/livez` every 10
  seconds, 6 failures allowed. The listener answers `/livez` 204 and reads no bus for it, and
  without `-f` curl exits 0 whatever the HTTP status, so any answer keeps the container running
  and only a minute of no answer at all restarts it;
- readiness, the same `curl -sS` of `/livez` every 10 seconds, 3 failures allowed, so only 30
  seconds of no answer at all takes the pod out of the Service. Readiness and liveness are
  status-blind, so a fault of the hub, which every pod shares, neither takes the one pod out of
  the Service nor restarts it.

The pod's preStop waits 5 seconds, the time its removal from the Service's endpoints takes to
reach every node's proxy, so a connection a node still forwards is still answered. That wait and
the listener's own stop of 28 seconds are 33 seconds together, inside the pod's grace period of
40 seconds, which leaves a margin of 7 seconds (`listenerGraceMargin`). The margin covers the
kubelet's own latency between the preStop hook's return and SIGTERM, the container's teardown
and a late tick on a loaded node. It does not cover a listener that runs over its own deadlines.
A hung pod holds its durable for the whole grace. The replacement's 135-second bind deadline
(`durableBindDeadline` in `cmd/listener/durable.go`) counts from its `/v1` open, right after
which the listener starts the bind, so what has to stay under it is the startup probe's lag
behind that open plus the old pod's stop. At a grace of 40 seconds that lag may be up to 95
seconds, and the probe's 10-second period keeps it at most 10.

One pod has one cost: while that pod is unready or restarting, the listener's port 9020 refuses
connections, the Tailscale Service's included. Port 4222 stays up through it, which is what the
split is for.

### The catch-up service

With `catchup` the hub runs Envoy's catch-up service, `envoy-catchup`, as the Deployment
`<n>-catchup`, at `catchup.replicas` replicas and never fewer than two, so the requests a replica
that stops held are taken by another at once. The queue's durable takes 32 times this count as its
acknowledgement limit, so the deployment that provisions the queue gives it the same value. The
replicas spread one per node and one per zone, held hard, with `minDomains` the lesser of the
replicas and 3, roll with `maxUnavailable: 0` and `maxSurge: 1`, and a budget of one unavailable
keeps a drain or an Autopilot upgrade from stopping all of them. With `priorityClassName` every
catch-up pod names the class.

The component renders only a `catchup.image` whose digest, after its `@`, an entry of `catchup.builds` names.
The deployment commits that list beside the pin, each entry a build's image digest and the commit it was built from, starting at catch-up's first production build, and each later release adds its own entry, so no pin goes below that build.
A pin the list does not name is refused naming `catchup.image`, and an empty or absent list is refused naming `catchup.builds`, so the two refusals are told apart.

Each pod runs `/usr/local/bin/envoy-catchup` from `catchup.image`, the Envoy image of a release
that carries it, at `500m` and `1Gi`, as uid 999, the image's own user, with no privilege
escalation and every Linux capability dropped, as the ServiceAccount `<n>-catchup`, which
automounts no token, since the program calls no Kubernetes API. It connects to NATS at the hub's
client Service, `nats://<serviceName>.<namespace>.svc.cluster.local:4222`, which the hub pods'
NetworkPolicy admits it to, as two kinds: the answering kind, CONNECT user `catchup-answer`, which
takes the endpoints' requests and publishes only their answers, and the storage kind, CONNECT user
`catchup-store`, which reads and writes the stores and publishes the frames. Each connection
presents the same projected token of `<n>-catchup` for `catchup.natsAudience`, which the kubelet
mints into one read-only volume at `/var/run/secrets/envoy` as `nats-token`, living an hour and
rewritten before it lapses, and the auth service admits each kind on it with that kind's grant.
The users are the program's own, and neither their grants nor their entries in the broker's
`BROKER_NATS_SERVICES` are the hub's to render: the hub renders no user for catch-up and the pod
mounts no Secret, since while a project is private the hub refuses every static user.

The container's environment is the program's settings table: `ENVOY_CATCHUP_NATS_URLS`,
`ENVOY_CATCHUP_IDENTITY` from `identity`,
`ENVOY_CATCHUP_NATS_TOKEN_FILE` at `/var/run/secrets/envoy/nats-token`, `ENVOY_CATCHUP_HEALTH_PORT` 8080, `ENVOY_CATCHUP_CONTEXT_CAP` from `contextCap`,
then `ENVOY_CATCHUP_READ_BOUND`, `ENVOY_CATCHUP_MAX_QUEUE_AGE`, `ENVOY_CATCHUP_RESPONSE_THRESHOLD`
and `ENVOY_CATCHUP_PAGE_BYTES` exactly when `readBound`, `maxQueueAge`, `responseThreshold` and
`pageBytes` are given,
`ENVOY_CATCHUP_DRAIN_LIMIT` 45s, and `ENVOY_SENDER_MESSAGES_PER_MINUTE` and
`ENVOY_SENDER_MESSAGE_BURST` exactly when the sender limit is given.
`readBound` and the production program's `ENVOY_CATCHUP_READ_BOUND` must be Go durations above `20s`; `20s` is refused and `21s` is accepted.
The default stays `5m`.
`landingWait` renders `ENVOY_CATCHUP_LANDING_WAIT` only when supplied; otherwise the program uses its 10-second default.
`dispatchHealthUrl` renders `ENVOY_CATCHUP_DISPATCH_HEALTH_URL` only when supplied; unset, the program's start check takes Dispatch's native removal step as off and the replica serves nothing.
Dispatch's app Service `<hostname>` listens on port 8766 in Dispatch's namespace, `dispatch` by default, so the address is `http://<hostname>.dispatch.svc.cluster.local:8766/healthz`, and Dispatch's NetworkPolicy admits that port only from the namespaces its `allowedNamespaces` lists, which must hold `namespace`.
`responseThreshold` is the session export's response threshold, so it is the value the store account's export is rendered with.
The component and program refuse a value above `ENVOY_CATCHUP_REQUESTS`'s one-hour `MaxAge`, naming `catchup.responseThreshold` and `ENVOY_CATCHUP_RESPONSE_THRESHOLD`, respectively.
One hour is accepted with the defaults.
The program refuses to start, naming the setting, unless `maxQueueAge` + 2 × S + `readBound` + 1 minute is below `responseThreshold`, each at its default where it is unset, where S is the program's 5-minute clock-skew bound, a constant and no input, so a refused combination leaves the new pods unready and the old ones serving.
`identity` is the catch-up identity that the deployed grant of `catchup-answer` names: the answering connection takes the answers to its own requests, among them the ping through which the replicas share the rate slots, under `_INBOX_envoy.catchup.<identity>`, the one inbox family that grant lets it subscribe, and a replica whose identity the grant does not name serves nothing and logs the identity it tried, so the pull request that first deploys catch-up gives it the identity its deployed grant names.

The probes ask the program's own health port: liveness `GET /healthz` every 10 seconds, with a
5-second timeout and 6 failures allowed, which answers 503 only once the service refused to
start; readiness `GET /readyz` on the same schedule with 3 failures allowed, which answers 200
only while the service is healthy, so a starting, disconnected or draining replica is unready and
not restarted. The PodMonitoring `<n>-catchup` scrapes the same port, named `metrics`, every 30
seconds. The pod's grace is 55 seconds: the 45-second drain limit, at which the program's drain
ends and it exits, and a margin of 10 seconds for the kubelet, the exit and the teardown. The
program refuses a drain limit below its request time, `ENVOY_CATCHUP_REQUEST_TIME`, 40 seconds
by default, plus 5 seconds, so a stored read admitted before a stop is answered within the drain.
There is no preStop wait, since no Service sends the pods connections; `cmd/catchup`'s
`TestTheCatchupPodGraceCoversTheDrainLimit` holds this grace to the drain limit the program reads
from the pod's environment.

### The protected StatefulSet

A change to a StatefulSet's `volumeClaimTemplates`, `selector`, `serviceName` or
`podManagementPolicy` makes pulumi-kubernetes replace it, which stops all three servers at once. The
chart's one transform therefore protects the StatefulSet `<n>` with Pulumi's own `protect`, and
protects nothing else. A change of `diskSizeGb` or `storageClassName`, or a chart version that
changes one of those fields, makes the preview plan to replace the StatefulSet and fail, because it
is protected; nothing is applied. Pod-template changes (an image, a size, the session user, the
callout's lines, the priority class, the file store's limit) are updates, which roll the pods one
at a time, and are not affected.

The StatefulSet's claim template is fixed once Kubernetes has created the StatefulSet, and the
running claims, `<n>-js-<n>-0`, `-1` and `-2`, never follow a template change, so `diskSizeGb`
alone grows no disk. Grow the disks first, then bring the program's StatefulSet to the new size
without replacing the running pods, and raise the file store's limit after it, as an update of its
own that rolls them:

1. Check that the claims' StorageClass allows expansion:
   `kubectl get storageclass <class> -o jsonpath='{.allowVolumeExpansion}'` prints `true`
   (`kubectl -n <namespace> get pvc <n>-js-<n>-0 -o jsonpath='{.spec.storageClassName}'` names the
   class). Kubernetes never shrinks a claim, so a smaller `diskSizeGb` cannot be applied.
2. Expand each claim to the new size:

   ```sh
   for i in 0 1 2; do
     kubectl -n <namespace> patch pvc <n>-js-<n>-$i --type merge \
       -p '{"spec":{"resources":{"requests":{"storage":"<new>Gi"}}}}'
   done
   ```

   and wait until `kubectl -n <namespace> get pvc` shows `<new>Gi` as the capacity of all three.
   The pods keep running.
3. Delete the StatefulSet object alone, leaving its pods and claims running:
   `kubectl -n <namespace> delete statefulset <n> --cascade=orphan`. Until step 5, a hub pod that
   stops is not recreated, so run steps 3 to 5 together.
4. Take the deleted StatefulSet out of the stack's state. Its URN is the line of
   `pulumi stack --show-urns` whose type is `kubernetes:apps/v1:StatefulSet` and whose name ends in
   `<namespace>/<n>`; then `pulumi state unprotect '<urn>'` and `pulumi state delete '<urn>'`.
5. Set `diskSizeGb` to the new size. Without `streamMaxBytes` and `maxFileStoreGb`, the file
   store's limit follows `diskSizeGb` (⌊0.9 × `diskSizeGb`⌋), and the pods carry it in their
   annotation `envoy-infra.sjawhar.dev/max-file-store`: a new limit gives the new StatefulSet another
   pod template, whose controller then replaces the three running pods one at a time rather than
   adopt them. So, in the same update, set `maxFileStoreGb` to the limit the hub runs with now, the
   number in the pods' annotation
   (`kubectl -n <namespace> get pod <n>-0 -o jsonpath='{.metadata.annotations.envoy-infra\.sjawhar\.dev/max-file-store}'`).
   With `streamMaxBytes` set the limit does not follow `diskSizeGb` and nothing needs pinning. Run
   `pulumi preview`: it plans to create the StatefulSet `<n>` and nothing else. Change nothing else
   in the same update. `pulumi up` creates the StatefulSet, protected again, and Kubernetes'
   StatefulSet controller adopts the three running pods, which its selector matches and whose pod
   template it now has, with their claims, whose names its claim template gives.
6. To use the grown disks, raise the limit in an update of its own: set `maxFileStoreGb` to the new
   limit, or remove it to take the default for the new `diskSizeGb`. The preview updates the chart's
   ConfigMap (`max_file_store` in `nats.conf`) and the StatefulSet's pod annotation, and `pulumi up`
   rolls the pods one at a time, each starting on the new `nats.conf`. Every client of a restarted
   server reconnects, and a stream kept at one copy is unavailable while its server restarts.

A `storageClassName` change cannot be made this way, since a claim keeps its class: it takes new
claims, and so a new hub that the streams are moved to.

To delete the hub, a `pulumi destroy` or a program without it, first unprotect the StatefulSet:
`pulumi state unprotect '<urn>'`, with the URN found as in step 4; otherwise the destroy fails on
it. The claims outlive the StatefulSet (the chart sets no claim retention policy, so Kubernetes
keeps them), and with them the JetStream store, until
`kubectl -n <namespace> delete pvc <n>-js-<n>-0 <n>-js-<n>-1 <n>-js-<n>-2` deletes them.

### Before the first deployment

The component creates nothing outside `namespace` and reads only the PriorityClass. Before the
first `pulumi up`:

- The cluster enforces NetworkPolicy, as GKE Autopilot does with GKE Dataplane V2, and has nodes
  in three zones. The policy is what keeps a pod other than the hub's from joining the cluster on
  6222, since the routes carry no credential unless `routeAuthorization` has reached
  `authorization`. It is also what keeps every other pod of the cluster
  off the session listener's `/v1` on 9020 where that listener is a `tailnet.listener` with no
  `clientNamespaces`, which serves `/v1` with no credential at all
  (`ENVOY_API_ALLOW_UNAUTHENTICATED=1`, and the component takes no token input for it). A caller
  the policy admits reaches `/v1` with `Host: localhost`, so the listener's own `Host` check stops
  a page that rebinds its own name and not such a caller. A listener pods of the cluster reach
  requires their tokens as well ([The session listener](#the-session-listener)). A cluster whose
  network plugin does not
  enforce NetworkPolicy accepts both objects and admits every caller, and the deployment looks
  healthy either way. Google Managed Prometheus's managed collection is on, so the `PodMonitoring`
  kind exists.
- `namespace` exists, and so does the PriorityClass `priorityClassName` names, if any.
- The kubeconfig's identity may create, read (get, list, watch), update, patch and delete, in
  `namespace`: Deployments and StatefulSets (`apps`); Services, ConfigMaps, Secrets and
  ServiceAccounts; NetworkPolicies (`networking.k8s.io`); PodDisruptionBudgets (`policy`); and
  PodMonitorings (`monitoring.googleapis.com`). With `priorityClassName`, it may also get that
  PriorityClass (`scheduling.k8s.io`, a cluster-scoped grant). The disk-growth steps above also
  take patching the hub's PersistentVolumeClaims and deleting its StatefulSet with `kubectl`.
- With `catchup`, the broker that runs the hub's auth service is running with entries in its
  `BROKER_NATS_SERVICES` that list `system:serviceaccount:<namespace>:<n>-catchup` as catch-up's two
  kinds, `catchup-store` and `catchup-answer`, `catchup.natsAudience` as its
  `BROKER_NATS_K8S_AUDIENCE` and the issuer of the hub's cluster as its `BROKER_K8S_OIDC_ISSUER`;
  the stores and the queue's durable the service reads exist; and, with `catchup.dispatchHealthUrl`,
  the stack's Dispatch lists `namespace` in its `allowedNamespaces`
  ([The catch-up service](#the-catch-up-service)). The pods connect only once the entries are live,
  and are ready only once the stores exist; the component never reads, creates or waits on any of
  them.

With `tailnet`, also:

- With `tailnetAuthKey`, mint a reusable, ephemeral, preauthorized key for `tailnet.tags`. Each
  new pod needs to log in without approval. The tailnet removes the node of a pod that stops
  without its preStop logout.
- The Tailscale Service `svc:<tailnet.serviceName>` exists, with TCP ports 4222 and 9020, and the
  tailnet policy auto-approves the `tags` as its hosts, before `tailnet` is set. A host is ready
  only once approved. The same policy decides which devices reach the Service's 4222 and 9020:
  `gcp:NatsHub`'s [listener](nats-hub.md#the-hubs-listener) and
  [session user](nats-hub.md#the-hubs-users) cautions hold for them as written.
- For a session listener with a seed, declared as `listener` or `tailnet.listener`, the Secret
  `<l>.seedSecretName` in `namespace` holds the listener user's seed under `<l>.seedSecretKey`, its
  public key being `<l>.nkey`. The listener's pod starts only once the Secret exists; the component
  never reads, creates or waits on it.
- For a session listener with `<l>.natsAudience`, the broker that runs the hub's auth service is
  running with `listener/<l.machineId>/*=system:serviceaccount:<namespace>:<n>-listener` in its
  `BROKER_NATS_SERVICES`, `<l>.natsAudience` as its `BROKER_NATS_K8S_AUDIENCE` and the issuer of
  the hub's cluster as its `BROKER_K8S_OIDC_ISSUER`, and `<l>.image` is `legion-envoy-v32.9.0` or
  later ([The session listener](#the-session-listener)). The component reads none of the three
  settings.

With `tailnetIdentity`, the consumer provides the following before the first apply. The component
creates neither the Google IAM binding nor the Tailscale federated identity.

- The cluster runs Workload Identity Federation for GKE. Autopilot always runs it.
- The Google service account `googleServiceAccount` exists and grants
  `roles/iam.workloadIdentityUser` to
  `serviceAccount:<cluster project>.svc.id.goog[<namespace>/<n>-tailnet]`.
  GKE gives the account's tokens to every container in the pod: `tailscale`, `advertiser`, and
  the `tailscale-state` init container. Each container could mint auth keys for `tailnet.tags`
  and get an access token for any IAM role the account holds. Use an account made only for this
  federation, with no IAM roles.
- A Tailscale federated identity with client ID `clientId` and audience `audience` trusts the issuer
  `https://accounts.google.com` and uses the Google service account's unique ID as the subject.
  It holds the `auth_keys` scope and may mint an auth key for every tag in `tailnet.tags`.

To move a running stack from the key to the identity, meet those three prerequisites first.
Set `tailnetIdentity` and unset `tailnetAuthKey` in one update. The change to the tailscale
container's environment rolls the Deployment with `maxUnavailable: 0` and `maxSurge: 1`.
Each new pod is a new node because its state is on its own `emptyDir`, and each old pod's
preStop hook logs its node out. Pulumi deletes the now undeclared Secret `<n>-tailnet-authkey`
at the end of the update, after the Deployment's rollout. The key you minted remains in
Tailscale until you delete it.

A hub may run without `tailnet` first and take it in a later update. A listener declared as
`listener` stays where it is when `tailnet` arrives: the hosts forward to it, its NetworkPolicy
gains the tailnet hosts' rule, its machine id stays the one it was given, and it keeps requiring a
token of every caller, the tailnet's clients included.

### Sizing

Without `streamMaxBytes`, each claim is 10 GiB (`diskSizeGb`), JetStream's file store
`⌊0.9 × diskSizeGb⌋` GiB and at least 1 (`maxFileStoreGb`, so 9 by default), and nats-server's
memory `2Gi`.

With `streamMaxBytes` L, the sizes follow the measurements of the listener's notification stream
in sjawhar/legion#2362 ("Sizing of ENVOY_STREAM_MAX_BYTES"): a stored message's mean size,
1,682,300 / 809 bytes (16,823 bytes per second over 8.09 messages per second); 172.9 bytes of heap
per retained message id in the stream's duplicate map; 1 GiB for the KV buckets; and 10% of the
limit for the Raft log. nats-server's idle memory is 38,486,016 bytes, its resident memory once a
three-server JetStream cluster of nats-server 2.15.1 formed.

- `maxFileStoreGb` holds S = 1.1 × L + 1 GiB, in GiB: ⌈S⌉ by default, and a value below S is
  refused, since JetStream refuses to create a stream past `max_file_store`.
- `diskSizeGb` is ⌈`maxFileStoreGb` / 0.9⌉ by default, and at least `maxFileStoreGb` + 1, so the
  filesystem's own overhead never fills the claim before JetStream's limit holds.
- `natsMemory` holds F = (L / the mean message size × 172.9 bytes + the idle memory) / 0.8: ⌈F⌉
  in whole Gi by default, never below `2Gi`, and a value below F is refused.

For `streamMaxBytes: 44023414784` (41 GiB), S = 1.1 × 41 + 1 = 46.1 GiB, so `maxFileStoreGb` 47
and `diskSizeGb` ⌈47 / 0.9⌉ = 53; the stream holds about 21.17 million messages at that limit,
whose ids take about 3.41 GiB, and with the idle memory over 0.8 F is about 4.31 GiB, so
`natsMemory` is `5Gi`.

nats-server runs with `GOMEMLIMIT` at ⌊80%⌋ of `natsMemory`, in whole MiB, as the chart's README
recommends: `4096MiB` for `5Gi`, `1638MiB` for `2Gi`, `3686MiB` for `4.5Gi`. Without it the Go
runtime lets the heap grow to about twice its live size before it collects, so a live duplicate
map of 3.4 GiB could reach the container's limit and have it OOM-killed; with it the runtime
collects before the heap reaches the limit, which is why F divides by 0.8.

Autopilot sizes a pod by its containers' sum, so the component holds each pod to Autopilot's
general-purpose bounds for a pod with neither pod anti-affinity nor the safe-to-evict annotation,
which none of the hub's pods carries (they spread by topology spread constraints alone): at least
`250m` and `512Mi`, the minimum on a cluster without bursting (one with bursting runs pods from
`50m` and `52Mi`), between 1 and 6.5 GiB of memory per CPU, and at most 30 CPU and `110Gi`
([Autopilot resource requests](https://cloud.google.com/kubernetes-engine/docs/concepts/autopilot-resource-requests)).
`gcp:Dispatch`'s pods carry pod anti-affinity, so their floor is `500m` instead. The tailnet host
pod has no sized input at all: its two fixed containers, the tailscale container's `250m` and
`512Mi` and the advertiser's `50m` and `64Mi`, make `300m` and `576Mi`, which clears the floors,
the ratio and the ceilings. The hub pod counts nats-server with the reloader's `50m`
and `64Mi` and the exporter's `50m` and `128Mi`, so `5Gi` at the default `natsCpu` of 1 makes a
pod of `1100m` and `5312Mi`, about 4.7 GiB per CPU, and a larger `natsMemory` may need `natsCpu`
raised with it: the refusal names `natsCpu` then. The listener pod holds the listener container
alone, so `<l>.cpu` and `<l>.memory` are that pod's whole request and
meet the floors, the ratio and the ceilings on their own. Each of those two refusals names the
listener pod and the input: `<l>.cpu` or `<l>.memory`, with `<l>` the path the listener is
declared at, `listener` or `tailnet.listener`.

### Metrics and alerts

Each hub pod's exporter runs with the chart's arguments (`-jsz=all -prefix=nats` among them) and
serves one series per stream for each server holding a copy of it, labelled with the server's and
the stream's names; it has no metric of whether a copy is current. An alert on a stream with fewer
than three current copies therefore counts the servers whose copy's `nats_stream_last_seq` equals
the stream's highest; a KV bucket is the stream `KV_<bucket>`, so the same query covers it. The
PodMonitoring drops every series named `nats_consumer_*`, each of which names a JetStream consumer,
but those of the OSS Verify find-index runner's consumer, `ossv-find-builder`, whose name carries
no project's text and which it keeps without their `consumer_desc`, so no other consumer's series
reaches Managed Prometheus; `-jsz=streams` would serve none of them, but no
`nats_stream_limit_bytes` or `nats_stream_limit_messages` either.
[Metrics and alerts](nats-hub.md#metrics-and-alerts) gives the metric
names, their labels and the PromQL. A pod that is down, a hub pod (container `nats`), a tailnet
host (container `tailscale`) or the session listener's pod (container `listener`), is read from
Cloud Monitoring's `kubernetes.io/container/*` metrics, which GKE reports whether or not the pod's
exporter runs.

### Outputs

`serviceUrl` is `nats://<serviceName>.<namespace>.svc.cluster.local:4222`; `podSelector` the hub
pods' selector labels, `app.kubernetes.io/name: nats`, `app.kubernetes.io/instance: <n>` and
`app.kubernetes.io/component: nats`, so a Service the consumer owns can select them;
`statefulSetName` is `<n>`. With `tailnet`, `tailnetNatsUrl` is
`nats://<tailnet.serviceName>.<tailnetDnsName>:4222` and `tailnetEnvoyUrl`
`http://<tailnet.serviceName>.<tailnetDnsName>:9020`; without it, both are null.

### YAML example

```yaml
resources:
  hub:
    type: envoy-infra:gcp:ClusteredNatsHub
    properties:
      kubeconfig: ${kubeconfig}
      namespace: envoy
      name: envoy-nats
      serviceName: envoy-nats
      natsImage: example/nats@sha256:<digest>
      reloaderImage: example/nats-server-config-reloader@sha256:<digest>
      exporterImage: example/prometheus-nats-exporter@sha256:<digest>
      natsReplicas: 3
      streamMaxBytes: 44023414784
      priorityClassName: example-critical
      clientNamespaces: [envoy, dispatch]
      users:
        - name: example-host-a
          nkey: <public key>
          machineId: example-host-a
      sessionUser:
        name: example-sessions
        nkey: <public key whose seed nobody keeps>
      tailnet:
        serviceName: envoy-hub
        tailnetDnsName: example-tailnet.ts.net
        tags: [tag:example-hub-host]
        tailscaleImage: example/tailscale@sha256:<digest>
        listener:
          image: example/envoy@sha256:<digest>
          nkey: <public key>
          seedSecretName: envoy-hub-listener-seed
          seedSecretKey: nats-seed
      tailnetAuthKey: ${tailnetAuthKey}
```

For the identity mode, replace the `tailnetAuthKey` line with these properties:

```yaml
      tailnetIdentity:
        clientId: "<client-id>"
        audience: "<audience>"
        googleServiceAccount: example-hub@example-project.iam.gserviceaccount.com
```

The hub takes no `providers` option. Its listener runs as machine `envoy-hub`, the default from
`tailnet.serviceName`, and clients on the tailnet reach `nats://envoy-hub.example-tailnet.ts.net:4222`
and `http://envoy-hub.example-tailnet.ts.net:9020`.

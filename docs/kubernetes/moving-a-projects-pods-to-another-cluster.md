# Moving a project's pods to another cluster

A project's pods move to another Kubernetes cluster while its daemon stays where it runs, beside its database, on the same database: the issue pods, the controller's pod where the daemon runs one, and the repository caches.
The daemon stays because each boot writes Dispatch's listing of the whole project into that database in one transaction, within the admission reconcile's 5-minute bound (`admissionReconcileBound`, `packages/daemon/internal/daemon/daemon.go`).
The daemon's runtime reaches the other cluster through a kubeconfig, and a restart on the configuration that names it starts each claim there.
Before the release, the other cluster and the daemon need these:

- **A kubeconfig that stores no credential.**
  `runtime.kubernetes.kubeconfig` names a kubeconfig for the other cluster whose user is an `exec` command ([Configuration](configuration.md#configuration)).
  The command prints an `ExecCredential` that carries the daemon's own cloud identity token, so neither the file nor any Secret holds a token.
  That identity needs the grants of [RBAC the Go daemon needs](rbac-the-go-daemon-needs.md#rbac-the-go-daemon-needs) in the other cluster.

- **A namespace of the same name.**
  `runtime.kubernetes.namespace` stays the same, since the daemon refuses a claim whose recorded Sandbox is in another namespace (`checkLocator`, `packages/daemon/internal/runtime/sandbox/sandbox.go`).
  The other cluster runs Agent Sandbox, and its namespace holds what the pods mount: the providers Secret (`runtime.kubernetes.providers_secret`, default `legion-<project>-providers`), the ServiceAccount `runtime.kubernetes.pod.service_account` names (and `runtime.kubernetes.pod.controller_service_account` and `runtime.kubernetes.repository_cache.service_account` where set), and each ConfigMap, Secret and share the pod block names.

- **A broker that trusts the other cluster's issuer.**
  The pods of the other cluster enroll with the secrets broker by that cluster's tokens.
  The daemon still logs in to the broker with its own cluster's token.
  The broker trusts each issuer that `BROKER_K8S_OIDC_ISSUER` names: comma-separated `<name>=<issuer URL>` entries, or one bare issuer URL.
  So before the pods move, `BROKER_K8S_OIDC_ISSUER` names the other cluster's issuer beside the issuer of the daemon's cluster, each as a named entry.
  Where `runtime.kubernetes.agent_secrets.exchange_audience` is set, the exchange takes a pod's token only from the issuers that `BROKER_EXCHANGE_K8S_ISSUER` names, and of those only from the issuers the pods' account's own exchange entry names, or the first issuer of `BROKER_K8S_OIDC_ISSUER` alone where the entry names none; so `BROKER_EXCHANGE_K8S_ISSUER` and that entry name the other cluster's issuer too.
  Keep the account the daemon logs in as: the broker holds a pod's grants to the pair of the pod's account and the account its daemon logs in as, so a role's session enrolled in the other cluster takes what the same session held in the first only while both accounts keep their names ([Operator configuration](operator-configuration.md#operator-configuration)).
  Keep the pods' account too: the broker holds a session name for the account a pod's token proves, by the account's name alone, which names no cluster, so each role's pod in the other cluster enrolls and trades under the session name its pod held in the first, with no `BROKER_SESSION_ACCOUNT_PAIRS`.
  A move that also changes `runtime.kubernetes.pod.service_account` needs that setting first, which pairs accounts and names no cluster (the item on moving the daemon's pods to another ServiceAccount in [Operator configuration](operator-configuration.md#operator-configuration)).

- **Every service that checks a pod's token accepts the other cluster's tokens.**
  A pod's projected ServiceAccount token is signed by its own cluster's issuer, so each service that checks one must accept the other cluster's issuer before the pods move.
  The secrets broker checks the enrollment token the runtime projects under `runtime.kubernetes.agent_secrets`, and a second projected token when `runtime.kubernetes.agent_secrets.exchange_audience` is set, so it must trust the other cluster's issuer (above).
  A service that a token of the operator's own projected volume (`runtime.kubernetes.pod.volumes`) is for, such as a model route keyed by a projected token (`deploy/kubernetes/operator-route/`), must accept the other cluster's issuer too.
  So must a cloud's workload identity, where the pods' ServiceAccount is federated to a cloud identity, as the `cloudsql-iam` session store's login is.
  Dispatch's server and the Envoy listener each take one issuer (`DISPATCH_OIDC_ISSUER`, `ENVOY_OIDC_ISSUER`).
  Where a token of the operator's projected volume is for either of them, that service needs a change of its own that makes it accept the other cluster's tokens, and the pods move only after that change.

- **Every address a pod needs, reachable from the other cluster.**
  The pods reach the daemon's worker stream (`advertise_host`, or `bind` with none set, at `worker_stream_port`) and its API (`daemon_url`), the project's services (`envoy_url`, `dispatch_url`, each `nats_urls` entry and `runtime.kubernetes.agent_secrets.url`), and the outside services the roles use, such as GitHub and the model route.
  A Service name of the daemon's cluster (`<service>.<namespace>.svc`) resolves in no other cluster, so `advertise_host` and `daemon_url` name an address the other cluster's pods reach, such as an internal load balancer's.
  Put the daemon's API on a load balancer that keeps the caller's address: a caller that states no `Legion-Plugin-Contract` header (such as a pod on an older plugin) is placed by the request's source address alone, so the daemon knows which pod asks and serves it the answer its plugin's contract reads (`contractsFor` and `stateFor` in `packages/daemon/internal/api/shaping.go`, and `Options.CallerPod` in `packages/daemon/internal/api/server.go`).
  Such a caller whose address the load balancer replaced is served the answer as the daemon's own contract writes it.

- **A daemon that reaches the other cluster's pod addresses.**
  The daemon reads each Ready repository cache's `/healthz` every minute at the cache pod's address, `http://<pod IP>:8418`, with no cluster name (`readCacheHealth`, `packages/daemon/internal/runtime/sandbox/repocache.go`), and it asks a running cache pod's `/healthz` before it replaces that pod.
  So the daemon's network routes to the other cluster's pod addresses, and a NetworkPolicy there admits the daemon on that port.

The kubeconfig's user looks like this, each `<…>` a value of the deployment:

```yaml
users:
- name: legion-daemon
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1
      command: <a command that prints an ExecCredential carrying the daemon's own cloud identity token>
      interactiveMode: Never
```

Then move the pods in this order:

1. Release the project: `legion project release --operator-token-file <file>`.
   The release must end with no pod of the project left: the command exits 0, or `GET /legion/v1/operator/project/release` answers a `finishedAt`, no `endedAt`, no `result.failure`, and every line of `result.sandboxes` deleted.
   Recover a pod it left first ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)).
   A daemon process that has run no release refuses the release `409 PROJECT_PAUSED` while the project is paused or its pause still holds a pod, and moves nothing: resume it and end each pod's hold first, as that section says.

2. Run `legion probe-boot --config <the configuration that names the other cluster>` as the daemon's identity ([Probing a configuration before the daemon boots on it](probing-a-configuration-before-the-daemon-boots-on-it.md#probing-a-configuration-before-the-daemon-boots-on-it)).
   It refuses, as the boot would, a pod the other cluster would not admit, mount or start.

3. Restart the daemon on that configuration.
   The restarted daemon waits up to about 90 seconds for the stopping daemon's hold on the project, before it reads or writes the database ([One daemon of a project on a database](one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database)).
   Its boot ends the release and starts each claim the release stopped in the other cluster, each on its own session (the controller's in a fresh session where the controller keeper replaces its session), except the claims the boot leaves stopped, as [Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods) says.
   Each claim starts in a new pod, which builds its workspace from the issue's pushed branch and restores no copy of the old pod's workspace.

No role of the project runs between the release and the restart.
The move back is the same three steps, with the first cluster's configuration in the last two.

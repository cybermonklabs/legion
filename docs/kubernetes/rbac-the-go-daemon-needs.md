# RBAC the Go daemon needs

The daemon runs as a restricted identity (in production, an IAM role mapped to the `legion-daemon` group).
It needs:

- `sandboxes`: create, get, list, watch, patch, delete; `sandboxes/status`: get;

- `secrets`: create, delete, update, get, but never list;

- `pods`: get, list, watch, which the incarnation fence's pod informer reads; `pods/log`: get;

- `pods/eviction`: create, which a due update round uses to replace a worker pod. The request names the pod's UID, so the API server refuses it for a successor of the same name, and a disruption budget can delay it. Kubernetes itself, not the daemon, must check that the pod belongs to the daemon's project ([An eviction stays in its project](#an-eviction-stays-in-its-project));

- `services`: list, watch, which the Service informer reads, so a launch hands an issue pod its repository cache's address only once the Service of that name is the cache's own ([The repository cache](the-repository-cache.md#the-repository-cache));
  without them the daemon refuses at boot, naming the refused list;

- `events`: list;

- a cluster-scoped get on `customresourcedefinitions` named `sandboxes.agents.x-k8s.io`, and a get on the `agent-sandbox-controller` Deployment in `agent-sandbox-system`, for the boot refusal when either is missing.

It has no pod create or delete and no PVC verb (LEGION-206 Requirement 8). An eviction is not a delete: the API server applies the pod's disruption budgets and admission before it ends the pod.

# RBAC the Go daemon needs

The daemon runs as a restricted identity (in production, an IAM role mapped to the `legion-daemon` group).
It needs:

- `sandboxes`: create, get, list, watch, patch, delete; `sandboxes/status`: get;

- `secrets`: create, delete, update, get, but never list;

- `pods`: get, list, watch, which the incarnation fence's pod informer reads; `pods/log`: get;

- `pods/eviction`: create, scoped to the pods of this project's own workers by their ownership, never by name, which a replacement sends with the UID of the pod instance its caller recorded, so the API server ends that instance alone and refuses a missing or stale one;

- `services`: list, watch, which the Service informer reads, so a launch hands an issue pod its repository cache's address only once the Service of that name is the cache's own ([The repository cache](the-repository-cache.md#the-repository-cache));
  without them the daemon refuses at boot, naming the refused list;

- `events`: list;

- a cluster-scoped get on `customresourcedefinitions` named `sandboxes.agents.x-k8s.io`, and a get on the `agent-sandbox-controller` Deployment in `agent-sandbox-system`, for the boot refusal when either is missing.

It creates and deletes no pod and has no PVC verb (LEGION-206 Requirement 8); its one write to a pod is the eviction above.

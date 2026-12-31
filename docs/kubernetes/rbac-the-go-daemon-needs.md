# RBAC the Go daemon needs

The daemon runs as a restricted identity (in production, an IAM role mapped to the `legion-daemon` group).
It needs:

- `sandboxes`: create, get, list, watch, patch, delete; `sandboxes/status`: get;

- `secrets`: create, delete, update, get, but never list;

- `pods`: get, list, watch, which the incarnation fence's pod informer reads; `pods/log`: get;

- `services`: list, watch, which the Service informer reads, so a launch hands an issue pod its repository cache's address only once the Service of that name is the cache's own ([The repository cache](the-repository-cache.md#the-repository-cache));
  without them the daemon refuses at boot, naming the refused list;

- `events`: list;

- a cluster-scoped get on `customresourcedefinitions` named `sandboxes.agents.x-k8s.io`, and a get on the `agent-sandbox-controller` Deployment in `agent-sandbox-system`, for the boot refusal when either is missing.

- only where `legion.yaml` sets `runtime.kubernetes.caller_records`: `configmaps`: get, list, watch, create, update, patch, delete in the records namespace (`model-gateway-callers` by default), in the cluster where the model gateway reads the records.
  The daemon writes one caller record (a ConfigMap) for each issue pod and for the controller's pod, and the gateway reads the call's class from it.
  The daemon deletes the record when the pod ends or is replaced, and lists the project's records at boot and every minute to repair them.
  The daemon uses its own in-cluster ServiceAccount for these requests, unless `caller_records.kubeconfig` and `caller_records.context` name another identity.
  It touches only records whose name starts with its project and whose `legion.dev/project` label is its project.

It has no pod create or delete and no PVC verb (LEGION-206 Requirement 8).

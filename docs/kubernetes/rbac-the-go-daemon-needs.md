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

- only where `legion.yaml` sets the top-level `caller_records` block: `configmaps`: get, list, create, update, delete in the namespace `model-gateway-callers`, in the cluster where the model gateway reads the records.
  The namespace is fixed: the gateway reads that namespace alone, and the block has no key to change it.
  The daemon writes one caller record (a ConfigMap) for each issue pod, for each warm pod that an issue adopted, and for the controller's pod, and the gateway reads the call's class from it.
  The daemon deletes the record when the pod ends or is replaced. It lists the project's records at boot and repairs them, and then does this again with an interval of one minute between passes.
  The daemon uses its own in-cluster ServiceAccount for these requests, unless `caller_records.kubeconfig` and `caller_records.context` name another identity.
  It touches only records whose name starts with its project and whose `legion.dev/project` label is its project.
  Without this grant, or without the namespace, the daemon still boots and runs its pods. It writes no record, and it logs one warning when it finds that the records are not deployed and one line when they are deployed again. It tries again once each interval.
  Where `legion.yaml` sets no `caller_records` block, the daemon needs no grant. At each boot it tries once to delete the records its project left (see [Caller records](configuration.md#caller-records)); without the grant that try logs one line and does nothing.

It has no pod create or delete and no PVC verb (LEGION-206 Requirement 8).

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

- only where `legion.yaml` sets the top-level `caller_records` block: `configmaps`: get, watch and update, with `resourceNames: [<project>-callers]`, in the namespace `model-gateway-callers`, in the cluster where the model gateway reads the caller record.
  This grant has no create, no delete and no list.
  `<project>` is the project key in lower case.
  The name and the namespace are fixed: the gateway reads that object alone, and the block has no key to change them.
  The deployment makes this ConfigMap, the caller record of the project (agent-infra cluster-grants).
  The daemon does not make it and does not delete it.
  The record lists each issue pod, each warm pod that an issue adopted, and the controller's pod, with its class, and the gateway reads the call's class from it ([Caller records](configuration.md#caller-records)).
  The daemon writes the full record at each pass: at boot, when a pod starts, is replaced or ends, when the class of an issue changes, and once each minute.
  Each write is an update at the `resourceVersion` that the pass read.
  On a conflict, the pass starts again from a new list of the callers.
  The daemon uses its own in-cluster ServiceAccount for these requests, unless `caller_records.kubeconfig` and `caller_records.context` name another identity.
  Without this grant, or without the object, the daemon still boots and runs its pods.
  It writes nothing, and it logs one warning when it finds that the record is not deployed and one line when it is deployed again.
  It tries again once each minute.
  Where `legion.yaml` sets no `caller_records` block, the daemon needs no grant, and it does not read or write the record.

It has no pod create or delete and no PVC verb (LEGION-206 Requirement 8).

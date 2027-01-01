# RBAC the Go daemon needs

The daemon runs as a restricted identity (in production, an IAM role mapped to the `legion-daemon` group).
It needs:

- `sandboxes`: create, get, list, watch, patch, delete; `sandboxes/status`: get;

- `secrets`: create, delete, update, get, but never list;

- `pods`: get, list, watch, which the incarnation fence's pod informer reads; `pods/log`: get;

- `services`: list, watch, which the Service informer reads, so a launch hands an issue pod its repository cache's address only once the Service of that name is the cache's own ([The repository cache](the-repository-cache.md#the-repository-cache));
  without them the daemon refuses at boot, naming the refused list;

- `events`: list, and create for the `KeptVolumeLimitReached` Event of `keep_volume_limit` ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)); without create the daemon logs that it could not write the Event and makes the Sandbox all the same;

- a cluster-scoped get on `customresourcedefinitions` named `sandboxes.agents.x-k8s.io`, and a get on the `agent-sandbox-controller` Deployment in `agent-sandbox-system`, for the boot refusal when either is missing.

- only where `legion.yaml` sets the top-level `caller_records` block: `configmaps`: get and update, with `resourceNames: [<project>-callers]`, in the namespace `model-gateway-callers`, in the cluster where the model gateway reads the caller record.
  This grant has no create, no delete, no list and no watch.
  `<project>` is the project key in lower case.
  [Caller records](configuration.md#caller-records) tells what the daemon writes in this ConfigMap, and what it does without the grant.

It has no pod create or delete and no PVC verb (LEGION-206 Requirement 8).

# RBAC the Go daemon needs

The daemon runs as a restricted identity (in production, an IAM role mapped to the `legion-daemon` group).
It needs:

- `sandboxes`: create, get, list, watch, patch, delete; `sandboxes/status`: get;

- `secrets`: create, delete, update, get, but never list;

- `pods`: get, list, watch, which the incarnation fence's pod informer reads; `pods/log`: get;

- `pods/eviction`: create, which a due update round uses to replace a worker pod.
  The request names the pod's UID, so the API server refuses it for a successor of the same name, and a disruption budget can delay it.
  Kubernetes itself, not the daemon, must check that the pod belongs to the daemon's project ([An eviction stays in its project](#an-eviction-stays-in-its-project));

- `services`: list, watch, which the Service informer reads, so a launch hands an issue pod its repository cache's address only once the Service of that name is the cache's own ([The repository cache](the-repository-cache.md#the-repository-cache));
  without them the daemon refuses at boot, naming the refused list;

- `events`: list, and create for the `KeptVolumeLimitReached` Event of `keep_volume_limit` ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)); without create the daemon logs that it could not write the Event and makes the Sandbox all the same;

- a cluster-scoped get on `customresourcedefinitions` named `sandboxes.agents.x-k8s.io`, and a get on the `agent-sandbox-controller` Deployment in `agent-sandbox-system`, for the boot refusal when either is missing.

- only where `legion.yaml` sets the top-level `caller_records` block: `configmaps`: get and update, with `resourceNames: [<project>-callers]`, in the namespace `model-gateway-callers`, in the cluster where the model gateway reads the caller record.
  This grant has no create, no delete, no list and no watch.
  `<project>` is the project key in lower case.
  [Caller records](configuration.md#caller-records) tells what the daemon writes in this ConfigMap, and what it does without the grant.

It has no pod create or delete and no PVC verb (LEGION-206 Requirement 8).
An eviction is not a delete: the API server applies the pod's disruption budgets and admission before it ends the pod.

## An eviction stays in its project

RBAC cannot name a label, so `pods/eviction` create lets the daemon evict every pod in its namespace.
This admission policy lets the daemon's user evict only a pod in its own namespace that carries its own project's label, and only with that pod's UID as the precondition.
It reads the target pod as its parameter.
Put the project name, the namespace and the user name that the API server gives the daemon's identity in place of `<PROJECT>`, `<NAMESPACE>` and `<DAEMON USER>`, and apply one copy for each project.
It was tested on Kubernetes 1.37.

```yaml
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata: {name: legion-daemon-<PROJECT>-eviction}
spec:
  failurePolicy: Fail
  paramKind: {apiVersion: v1, kind: Pod}
  matchConstraints: {resourceRules: [{apiGroups: [""], apiVersions: ["v1"], resources: ["pods/eviction"], operations: ["CREATE"]}]}
  matchConditions: [{name: daemon-identity, expression: "request.userInfo.username == '<DAEMON USER>'"}]
  variables:
  - {name: target, expression: "params.metadata.name == request.name"}
  - {name: hasUID, expression: "has(object.deleteOptions) && has(object.deleteOptions.preconditions) && has(object.deleteOptions.preconditions.uid)"}
  validations:
  - {reason: Forbidden, expression: "request.namespace == '<NAMESPACE>'", message: "the <PROJECT> daemon may evict pods only in namespace <NAMESPACE>"}
  - {reason: Forbidden, expression: "variables.hasUID", message: "eviction must set deleteOptions.preconditions.uid to the pod's UID"}
  - {reason: Forbidden, expression: "!variables.target || (has(params.metadata.labels) && 'legion.dev/project' in params.metadata.labels && params.metadata.labels['legion.dev/project'] == '<PROJECT>')", message: "the <PROJECT> daemon may evict only pods labelled legion.dev/project=<PROJECT>"}
  - {reason: Forbidden, expression: "!variables.target || !variables.hasUID || object.deleteOptions.preconditions.uid == params.metadata.uid", message: "deleteOptions.preconditions.uid does not match the pod's UID"}
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata: {name: legion-daemon-<PROJECT>-eviction}
spec: {policyName: legion-daemon-<PROJECT>-eviction, validationActions: [Deny], paramRef: {selector: {}, parameterNotFoundAction: Deny}}
```

The policy has two limits:

- The parameter cache: a pod made in the last 10 to 25 ms can be missing from the API server's cache of parameters, so the policy lets its eviction through, and only the API server's own UID precondition then stops an eviction that names another pod's UID.

- The empty namespace: in a namespace where the API server caches no pod, the policy finds no parameter and refuses every eviction with a 422 that says "no params found".

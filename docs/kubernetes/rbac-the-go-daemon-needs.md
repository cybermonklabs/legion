# RBAC the Go daemon needs

The daemon runs as a restricted identity (in production, an IAM role mapped to the `legion-daemon` group).
It needs:

- `sandboxes`: create, get, list, watch, patch, delete; `sandboxes/status`: get;

- `secrets`: create, delete, update, get, but never list;

- `pods`: get, list, watch, which the incarnation fence's pod informer reads; `pods/log`: get;

- `events`: list;

- a cluster-scoped get on `customresourcedefinitions` named `sandboxes.agents.x-k8s.io`, and a get on the `agent-sandbox-controller` Deployment in `agent-sandbox-system`, for the boot refusal when either is missing.

It has no pod create or delete and no PVC verb (LEGION-206 Requirement 8).

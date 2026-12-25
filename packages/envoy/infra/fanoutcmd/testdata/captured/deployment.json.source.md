# deployment.json

This is a stand-in for a GKE cluster's Kubernetes API answer to `GET https://<endpoint>/apis/apps/v1/namespaces/<namespace>/deployments/<name>` for a Deployment that carries the owner-serves label, built from the API's published reference, not a captured answer.
The committed JSON has SHA256 `7a8a83571975c7151628418b6f91e2f4ad277aea2887337fb62d87707e2fcd1c`.

## Why no answer was captured

A Kubernetes read needs the cluster's endpoint and CA from GKE's `projects.locations.clusters.get` first, and no identity this capture could use reads GKE in the staging project: `cluster.json.source.md` gives each call and its 403 answer.
A read-only identity holding `container.clusters.get` and `container.deployments.get` on the staging project is the missing grant.

## Source and method

- The `Deployment` resource of the Kubernetes API reference, `apps/v1`: https://kubernetes.io/docs/reference/kubernetes-api/workload-resources/deployment-v1/, and its `get` operation, which answers 200 with the `Deployment` object.
- The object is the one `kubectl apply` of a one-replica Deployment leaves once its rollout ends: `metadata` with the server's fields (`uid`, `resourceVersion`, `generation`, `creationTimestamp`, `managedFields`), the `deployment.kubernetes.io/revision` and `kubectl.kubernetes.io/last-applied-configuration` annotations, the defaulted `spec`, and a `status` with the `Available` and `Progressing` conditions.
- The label `dev.theorem.envoy.owner-serves` is `restore-last-intent.lane-reader.owner-lane`, the three rule names the check reads.
- `TestTheCheckReadModeExitsByItsSteps` serves the file as written, and for one case with that label replaced.

## Placeholders

Every value that would name a deployment is a placeholder of the same form: the name and service account `example-owner`, the namespace `example-namespace`, the `uid`, the image `registry.example.com/example-owner@sha256:<zeros>`, the env value, the times, the ReplicaSet's hash, the other label's value and the `last-applied-configuration` copy.
The owner-serves label keeps its real form, since the check reads it.

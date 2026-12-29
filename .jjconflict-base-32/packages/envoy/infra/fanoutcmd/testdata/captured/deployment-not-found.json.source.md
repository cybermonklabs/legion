# deployment-not-found.json

This is a real Kubernetes API answer, HTTP 404, from a GKE cluster to `GET https://<endpoint>/apis/apps/v1/namespaces/default/deployments/envoy-turn-on-check-absent`, from an identity that may get Deployments there, where no such Deployment exists.
The committed JSON has SHA256 `6a3f4a75af83a0e1a0a2ea51462804edba33015c9ea9e814ffdc8a6f8b26adc4`.

## Source and method

- The cluster is one of the deployment's own infrastructure project, not staging: no identity the capture could use reads GKE in the staging project (`cluster.json.source.md` gives each call and its 403 answer).
  A 404 for this fixed name holds nothing of the cluster it came from.
- The capture ran on 2026-12-24 from a Legion session pod, as that pod's Workload Identity principal: `gcloud container clusters describe <cluster> --project <project> --location <location>` gave the cluster's `endpoint` and `masterAuth.clusterCaCertificate`, and `curl --cacert <that CA, base64-decoded> -H "Authorization: Bearer <gcloud auth print-access-token>"` sent the `GET` above.
  The answer's status line was `HTTP/2 404` and its `content-type` `application/json`.
- `envoy-infra fanout marks check-read <project>/<location>/<cluster>/default/example-owner`, run the same day as the same identity against the same cluster, reported `other_refused` with `ok` false and `http_status` 404.
- `TestTheCheckReadModeExitsByItsSteps` serves the file as written where a case asks for a 404: the check's `other_refused` step fails on it.

## Rewrites

The raw answer had no final newline; the committed file adds one.
It has no other change: the answer names only the probed Deployment, whose name is fixed, and its namespace is `default`.

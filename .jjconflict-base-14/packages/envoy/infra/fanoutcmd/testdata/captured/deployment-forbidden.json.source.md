# deployment-forbidden.json

This is a real Kubernetes API answer, HTTP 403, from a GKE cluster to `GET https://<endpoint>/api/v1/namespaces/kube-system/secrets/envoy-turn-on-check-absent`, from a Google identity that may not get Secrets there, with the identity and the error id replaced by placeholders.
The committed JSON has SHA256 `2eb78e7b3eb77772735546577e50e6e99203e68fbe6d814a0745ef65b2d3b989`.

## Source and method

- No identity the capture could use reads GKE in the staging project, which is the missing grant: `cluster.json.source.md` gives each call and its 403 answer.
  The cluster is the one `cluster.json` comes from, of the deployment's own infrastructure project.
- The capturing identity, the Legion session pod's Workload Identity principal, may get Deployments in every namespace of that cluster, so no Deployment get is refused to it.
  A get of a Secret in `kube-system` is, and the Secret's name is the one the check probes, so `details.name` is `envoy-turn-on-check-absent`.
- On 2026-12-24, `gcloud container clusters describe <cluster> --project <project> --location <location>` gave the cluster's `endpoint` and `masterAuth.clusterCaCertificate`, and `curl --cacert <that CA, base64-decoded> -H "Authorization: Bearer <gcloud auth print-access-token>"` sent the `GET` above.
  The answer's status line was `HTTP/2 403` and its `content-type` `application/json`.
- The answer names the kind `secrets`, not `deployments`, and has no `details.group`, since Secrets are in the core API group.
  The check reads only `kind`, `reason` and `details.name` (or the message where `details` names nothing), so `TestTheCheckReadModeExitsByItsSteps` serves the file as written, with no rewrite, for each 403 a case asks for, and the check's `other_refused` step passes on it.

## Rewrites

- The user in `message` is `serviceAccount:example-project.svc.id.goog[example-namespace/example-account]`.
- The `Error ID` in `message` is `CiQwMDAwMDAwMC0wMDAwLTAwMDAtMDAwMC0wMDAwMDAwMDAwMDASAA==`, the base64 of the answered id's form (a length-prefixed UUID and an empty second field) with a zero UUID.
- The raw answer had no final newline; the committed file adds one.
  Nothing else changed: Biome's formatting left the answer's own layout as it was.

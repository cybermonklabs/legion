# cluster.json

This is a real GKE answer to `GET https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>` (`projects.locations.clusters.get`), with every identifying value replaced by a placeholder of the same form and its node pools cut to six.
The committed JSON has SHA256 `068e1ddf5098a3a658669c99156b0c930146d2b2d9d668ba23b183b3c186266c`.

## The missing staging grant

No identity this capture could use reads GKE in the staging project.
Each call below lists the project's clusters, the least a read of one cluster needs, and each was refused:

- The capturing session's own Workload Identity principal, `gcloud container clusters list --project <staging project>`, answered `ResponseError: code=403, message=Permission denied on resource project <staging project>.`
- A builds Job (`legion-remote-test --sh`, the deployment's builds Job route), whose pod read its service account's access token from the metadata server and sent `GET https://container.googleapis.com/v1/projects/<staging project>/locations/-/clusters`, answered HTTP 403 with `"message": "Permission denied on resource project <staging project>."`

A read-only identity holding `container.clusters.get` on the staging project is the missing grant.
The answer here is from a regional Standard cluster of the deployment's own infrastructure project, which the same session identity reads.

## Source and method

- On 2026-12-24, from a Legion session pod, as that pod's Workload Identity principal: `curl -H "Authorization: Bearer <gcloud auth print-access-token>" https://container.googleapis.com/v1/projects/<project>/locations/us-central1/clusters/<cluster>`.
  It answered `HTTP/2 200` with 600,919 bytes, holding 120 node pools and 460 instance group URLs.
- A `jq` program made the committed file from the raw answer, with the rewrites below, and Biome formatted it; the committed JSON decodes to the program's output.
- The answer holds both `endpoint` and `controlPlaneEndpointsConfig.dnsEndpointConfig.endpoint`, so a reader that takes the DNS endpoint instead of `endpoint` reaches no stand-in.
- `TestTheCheckReadModeExitsByItsSteps` replaces `endpoint` and `masterAuth.clusterCaCertificate` with its Kubernetes stand-in's address and certificate, and serves the rest as written.

## Rewrites

- `nodePools` keeps 6 of the 120 pools, in their order: the fewest whose fields together hold every field any pool holds, counting each map (`labels`, `resourceLabels`, `metadata`, `linuxNodeConfig.sysctls`) as one field.
  The top-level `instanceGroupUrls` keeps the 21 groups of those six pools, in pool order.
  With map keys and array positions set aside, the committed answer holds the raw answer's 204 field paths, and its top-level fields are in the raw answer's order.
- The project id is `example-project`, the project number `000000000000`, the cluster `example-cluster` in every name built from it (subnetwork, secondary ranges, storage pools, links), and the network `example-network-0000000`.
- The node pools are `example-pool-a` to `example-pool-d`; the two auto-provisioned pools keep the machine part of their names, with the random suffix `00000000` and `00000001`.
  Their links follow, and each instance group manager is `<gke|gk3>-example-cluster-example-pool-<pool>-<0000000n>-grp`.
- The node service accounts are `example-nodes`, `example-nodes-b` and `example-nodes-c` `@example-project.iam.gserviceaccount.com`, the authenticator security group `gke-security-groups@example.com`, and the workload pool `example-project.svc.id.goog`.
- The public endpoint, wherever it appears, is `203.0.113.10` (a documentation address), the private endpoint `10.0.0.2`, the pod ranges `10.4.0.0/14` and `10.32.0.0/12`, and the service range `10.8.0.0/20`.
- The DNS endpoint is `gke-<40 zeros>-000000000000.us-central1.gke.goog`, the cluster `id` 64 zeros, each `etag` a zero UUID, and `labelFingerprint` and `maintenancePolicy.resourceVersion` `00000000`.
- Each custom compute class, as a label value and as a taint value, is `example-class-a` to `example-class-e`; each label under the operator's own domains is `example.com/label-a` to `example.com/label-c`, and each taint of the operator's own keys `example.com/taint`, each with the value `true` where it was `true` and `example-value` otherwise.
  GKE's own label and taint keys, and their values, are kept.
- The cluster's one custom resource label is `example-label` with the value `20260101t000000z`, and the maintenance exclusion's name is `example-exclusion`.
- `masterAuth.clusterCaCertificate` is the base64 of a throwaway self-signed RSA 2048 certificate made with `openssl req -x509 -newkey rsa:2048 -subj /CN=00000000-0000-4000-8000-000000000000 -days 1825 -set_serial 1`, whose key was deleted.
- Versions, image names, machine types, zones, times, counts and enumerated values are as answered.

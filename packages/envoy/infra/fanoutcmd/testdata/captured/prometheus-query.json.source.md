# prometheus-query.json

This is a real Google Cloud Managed Service for Prometheus answer to `GET https://monitoring.googleapis.com/v1/projects/<project>/location/global/prometheus/api/v1/query?query=up{namespace="envoy"}`, the Prometheus HTTP API's instant query that Cloud Monitoring serves for a project, with every identifying label value replaced by a placeholder of the same form.
The committed JSON has SHA256 `a700a6971667e32cca822e8d2141c86d228ea112ba93d13d6dcf07c7dcd95fa2`.

## The missing staging grant

No identity this capture could use reads Managed Prometheus in the staging project.
Each call below was refused:

- The capturing session's own Workload Identity principal, `GET https://monitoring.googleapis.com/v1/projects/<staging project>/location/global/prometheus/api/v1/query?query=up`, answered HTTP 400 with `{"error": {"code": 400, "message": "Request contains an invalid argument.", "status": "INVALID_ARGUMENT"}}`.
  Its `testIamPermissions` on the staging project answered that it holds no `monitoring.timeSeries.list` there: `alert-policies.json.source.md` gives the call.
- A builds Job (`legion-remote-test --sh`, the deployment's builds Job route), whose pod read its service account's access token from the metadata server and sent the same `GET`, answered HTTP 400 with the same body.

A read-only identity holding `monitoring.timeSeries.list` on the staging project is the missing grant.
The answer here is from the deployment's own infrastructure project, which the session identity reads.

## Source and method

- On 2026-12-24, from a Legion session pod, as that pod's Workload Identity principal: `curl -G -H "Authorization: Bearer <gcloud auth print-access-token>" --data-urlencode 'query=up{namespace="envoy"}' https://monitoring.googleapis.com/v1/projects/<project>/location/global/prometheus/api/v1/query`, with no `time`, so the query ran at the answer's own time, Unix `1798128984.266`, 2026-12-24T16:16:24.266Z.
  It answered `HTTP/2 200` with `content-type` `application/json` and 1,830 bytes on one line, with no final newline.
- The answer is a `vector` of five samples, each `up` at `"1"`: one for the `envoy-listener` Deployment's pod, one for each of the three `envoy-nats` StatefulSet pods' exporters, and one for the `envoy-nats-listener` Deployment's pod.
  The three `envoy-nats` samples carry `container`; the two Deployment samples do not.
- The endpoint answers a query it refuses in the Prometheus API's own error form, not Google's: it answered `query=count by (__name__) ({__name__=~"envoy_.*"})` with HTTP 400 and `{"status": "error", "errorType": "bad_data", "error": "invalid parameter \"query\": substitute queries failed: =~ is an unsupported matchtype for the __name__ label: invalid argument"}`.
- A `jq` program made the committed file from the raw answer, with the rewrites below, writing one field to a line, and Biome formatted it, which put each `value` pair on one line; the committed JSON decodes to the program's output.

## Rewrites

- `project_id` is `example-project` and `cluster` `example-cluster` on every sample.
- Each Deployment pod's generated suffix, the ReplicaSet's hash and the pod's own five characters, is `0000000000-00000`, in `pod` and in `instance`; the StatefulSet pods' ordinals are as answered.
- The namespace and the job, controller, container and port names are as answered: they are the names under which `packages/envoy/infra` deploys Envoy.
- `location`, the time, the values and the sample order are as answered.

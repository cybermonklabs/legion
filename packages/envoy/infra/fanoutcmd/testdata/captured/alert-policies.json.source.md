# alert-policies.json

This is a real Cloud Monitoring answer to `GET https://monitoring.googleapis.com/v3/projects/<project>/alertPolicies?filter=display_name = "<display name>"` (`projects.alertPolicies.list`), which lists one policy, with every identifying value replaced by a placeholder of the same form.
The committed JSON has SHA256 `e1a072a0e482877bfab940daf0029f3c336462ec166214615e69b70bcea0fcf7`.

## The missing staging grant

No identity this capture could use reads Cloud Monitoring in the staging project.
Each call below was refused:

- The capturing session's own Workload Identity principal, `GET https://monitoring.googleapis.com/v3/projects/<staging project>/alertPolicies?pageSize=1`, answered HTTP 404 with `"message": "Requested entity was not found."` and `"status": "NOT_FOUND"`.
  The same principal's `POST https://cloudresourcemanager.googleapis.com/v1/projects/<staging project>:testIamPermissions` for `monitoring.alertPolicies.list`, `monitoring.notificationChannels.list` and `monitoring.timeSeries.list` answered HTTP 200 with `{}`: it holds none of them there.
- A builds Job (`legion-remote-test --sh`, the deployment's builds Job route), whose pod read its service account's access token from the metadata server and sent the same `GET`, answered HTTP 404 with the same body.
  The same pod's `GET` of the infrastructure project's policies answered HTTP 403 with `"message": "Permission denied (or the resource may not exist)."` and `"status": "PERMISSION_DENIED"`.

A read-only identity holding `monitoring.alertPolicies.list` on the staging project is the missing grant.
The answer here is from the deployment's own infrastructure project, which the session identity reads.

## Source and method

- On 2026-12-24, from a Legion session pod, as that pod's Workload Identity principal: `curl -G -H "Authorization: Bearer <gcloud auth print-access-token>" --data-urlencode 'filter=display_name = "<display name>"' https://monitoring.googleapis.com/v3/projects/<project>/alertPolicies`.
  It answered `HTTP/2 200` with `content-type` `application/json; charset=UTF-8` and 3,344 bytes: one policy and `"totalSize": 1`, with no `nextPageToken`.
- The same list without a filter answered, with `pageSize=1`, one policy, `nextPageToken` and `"totalSize": 422`, and with `pageSize=1000` all 422 policies, `"totalSize": 422` and no `nextPageToken`.
- Of those 422 policies, 299 have one condition, a PromQL one (`conditionPrometheusQueryLanguage`), the condition of a policy built from a Prometheus alerting rule.
  With map keys and array positions set aside, they hold 22 field paths, and this policy is one of the two that hold the most, 21: all but `alertStrategy.autoClose`.
- Every one of the 422 policies answers `enabled`, `true` on 379 and `false` on 43, and none answers `validity`.
- The policy's one notification channel is the channel of `notification-channels.json`.
- A `jq` program made the committed file from the raw answer, with the rewrites below, and Biome formatted it; the committed JSON decodes to the program's output.

## Rewrites

- The project id is `example-project` in every name built from it: the policy, its condition, its notification channel and the query's `project_id` matcher.
- The policy id is `00000000000000000001`, the condition id `00000000000000000002` and the channel id `00000000000000000003`, 20 digits each, as answered.
- `creationRecord.mutatedBy` and `mutationRecord.mutatedBy`, one service account of another project, are `example-writer@example-other-project.iam.gserviceaccount.com`.
- The policy's `displayName` is `EXAMPLE-0000 example-component: an example series is above 0`, an issue key, a component and a sentence, as answered, and the condition's `displayName` the sentence `an example series's newest point in 25 hours is above 0`.
- The query keeps its functions, its 25-hour range, its `monitored_resource="global"` matcher and its comparison with 0; its custom metric is `custom_googleapis_com:example_metric` and its two grouping labels `example_label_a` and `example_label_b`.
- `documentation.content` is placeholder Markdown in four paragraphs with inline code, as answered, naming no file or command of the deployment.
- `documentation.subject` keeps its template form: the two grouping labels and `{value}` as variables, and a link, `https://example.com/runs/{value}`.
- The one user label is `example_key`, with the value `example-value`.
- The times, `combiner`, `duration`, `evaluationInterval`, `disableMetricValidation`, `enabled`, `alertStrategy`, `severity`, `mimeType` and `totalSize` are as answered.

# Report: block mm-fixtures (INFRA-9512)

Status: done. Workspace `/legion/scratch/tmp/impl9512/ws-aux`. No commit and no jj or git write.

## Files added

All six are new, in `packages/envoy/infra/fanoutcmd/testdata/captured/`. The package's `BUILD.bazel` already has `data = glob(["testdata/**"])`, so Bazel picks them up with no edit.

| File | SHA-256 |
| --- | --- |
| `alert-policies.json` | `e1a072a0e482877bfab940daf0029f3c336462ec166214615e69b70bcea0fcf7` |
| `alert-policies.json.source.md` | `b434d1280555501350a1bd78d15a3dc8612d35c9573812577a29a2a7133536fd` |
| `notification-channels.json` | `efd0d517b74d5541a57a5db1ac97b7cf2ad1ebc1d28f34c6e53230059b8f1f4c` |
| `notification-channels.json.source.md` | `32a0d510297dc543d8644fc2454da7f7957c92005aa0dc48335639d4a261144c` |
| `prometheus-query.json` | `a700a6971667e32cca822e8d2141c86d228ea112ba93d13d6dcf07c7dcd95fa2` |
| `prometheus-query.json.source.md` | `37a13fad31c1f9302902ea943fd4d1e75c1ba5352fbc9a7e9f551a76ac6acdd2` |

Each source file follows INFRA-9901's form: what the answer is, the committed file's SHA-256, the missing staging grant, the source and method, and each rewrite. None of them gives a raw answer's hash.

## The captures

All three are from the deployment's own infrastructure project. On 2026-12-24 they were read as this pod's Workload Identity principal, with `gcloud auth print-access-token` as the bearer token.

1. **Alert policies list.** `GET https://monitoring.googleapis.com/v3/projects/<project>/alertPolicies` with `filter=display_name = "<display name>"`.
   - It answered HTTP/2 200 (3,344 bytes): one policy, `"totalSize": 1`, no `nextPageToken`.
   - I chose the policy from the project's 422 policies. It is one of the two policies with one PromQL condition that hold the most field paths (21 of the 22 that such policies hold; it lacks only `alertStrategy.autoClose`).
   - It names one notification channel, which is the channel in capture 2.
2. **Notification channels list.** `GET https://monitoring.googleapis.com/v3/projects/<project>/notificationChannels` with `filter=name = "<channel name>"`.
   - It answered HTTP/2 200 (707 bytes): one channel, `"totalSize": 1`, no `nextPageToken`.
   - The channel is of type `pubsub`, and so are all 113 channels in that project. None of them answers `verificationStatus`.
3. **Managed Prometheus query.** `GET https://monitoring.googleapis.com/v1/projects/<project>/location/global/prometheus/api/v1/query` with `query=up{namespace="envoy"}` and no `time`.
   - It answered HTTP/2 200, `application/json` (1,830 bytes): a `vector` of five `up` samples.

For each capture, a `jq` program applied the rewrites, and Biome 2.5.15 then formatted the result with the repository's formatter settings. Raw answers were kept only under `mktemp -d` in `$TMPDIR`. I deleted both scratch directories at the end, by their exact paths.

## Refused calls: the missing staging grant

Pod Workload Identity principal, staging project:

- `GET .../v3/projects/<staging project>/alertPolicies?pageSize=1` gave HTTP 404 `{"error":{"code":404,"message":"Requested entity was not found.","status":"NOT_FOUND"}}`.
- `GET .../v3/projects/<staging project>/notificationChannels?pageSize=1` gave HTTP 404 with the same body.
- `GET .../v1/projects/<staging project>/location/global/prometheus/api/v1/query?query=up` gave HTTP 400 `{"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT"}}`.
- `POST https://cloudresourcemanager.googleapis.com/v1/projects/<staging project>:testIamPermissions` for `monitoring.alertPolicies.list`, `monitoring.notificationChannels.list` and `monitoring.timeSeries.list` gave HTTP 200 `{}`, so none of the three is held. The same call on the infrastructure project returned all three.

Builds Job route: `legion-remote-test --ref 2bb252049435d6ab3bbeee7fae83462ca46df848 --sh …`, run `20261224T161749Z-2bb252049435-464e`. The pod took its service account's token from the metadata server.

- Staging alertPolicies gave 404 NOT_FOUND, staging notificationChannels gave 404 NOT_FOUND, and the staging Prometheus query gave 400 INVALID_ARGUMENT, each with the same bodies as above.
- The infrastructure project's alertPolicies gave 403 `{"code":403,"message":"Permission denied (or the resource may not exist).","status":"PERMISSION_DENIED"}`. So this identity cannot read the fallback project either.
- The full Job log is at `/legion/scratch/tmp/legion-remote-test-20261224T161749Z-2bb252049435-464e.log`, outside the workspace.

**Missing grant, for the architect:** a read-only identity that holds `monitoring.alertPolicies.list`, `monitoring.notificationChannels.list` and `monitoring.timeSeries.list` on the staging project.

## Checks

Each JSON file parses:

```
$ jq -e . <file> > /dev/null   (each file)
alert-policies.json parses
notification-channels.json parses
prometheus-query.json parses
```

Leak check on each file alone and on each JSON + source pair. Every run printed nothing and exited 0:

```
leak-check alert-policies.json exit=0
leak-check alert-policies.json.source.md exit=0
leak-check notification-channels.json exit=0
leak-check notification-channels.json.source.md exit=0
leak-check prometheus-query.json exit=0
leak-check prometheus-query.json.source.md exit=0
pair alert-policies exit=0
pair notification-channels exit=0
pair prometheus-query exit=0
```

(Command: `legion leak-check text fixture < <file>`, and `cat <json> <json>.source.md | legion leak-check text fixture` for each pair.)

The leak check does not flag private project names: a test line that held the infrastructure project's id exited 0. So I also ran my own check:

- I took every token of 5 or more characters from the three raw answers' string values (116 tokens) and searched for them as substrings in the six committed files. Only generic words, Envoy's public names, `us-west1`, the times and enumerated values matched.
- A case-insensitive grep for the known private names (the projects, the cluster, the alert channel, the service account, the alert-sink labels, the ids and the pod hashes) found nothing. The only hits were the word "staging" in the source files, used as INFRA-9901's source files use it.

Biome, with the repository's own config:

```
$ bunx @biomejs/biome@2.5.15 format <the three JSON files>   (from the ws-aux root)
Checked 3 files in 23ms. No fixes applied.
```

No raw answer is in the workspace. `find` over ws-aux (skipping `.jj`) for files newer than the brief lists only these six files.

## Using the fixtures

I wrote a scratch Go program, since deleted. It used the infra module's `google.golang.org/api v0.312.0` types `monitoring.ListAlertPoliciesResponse` and `ListNotificationChannelsResponse`, decoded with `DisallowUnknownFields`, plus a Prometheus-answer struct. It joined the policy's channel to the channels answer. Output:

```
policy "EXAMPLE-0000 example-component: an example series is above 0" enabled=true validity=<nil> channels=1 totalSize=1 next=""
  channel "example-alerts: alerts to an example topic" type=pubsub enabled=true verificationStatus=""
prometheus status=success resultType=vector samples=5
  job=envoy-listener pod=envoy-listener-0000000000-00000 instance=envoy-listener-0000000000-00000:9020 at=1.798128984266e+09 value=1
  ... (5 samples)
```

Wrong input: I passed the channels file as the policies file. The output was `policies: notification-channels.json: json: unknown field "notificationChannels"`, exit 1.

## Departures and judgment calls

- **Filtered list calls.** I used filtered list calls that answer exactly one item (with `totalSize`, no `nextPageToken`), not `pageSize=1` calls. A `pageSize=1` answer would carry a `nextPageToken`, which a stand-in serving one file could not honour. The source file records that an unfiltered `pageSize=1` list answers `nextPageToken` and `totalSize`.
- **Values kept as answered in the Prometheus answer.** I kept `location` (`us-west1`), the namespace `envoy`, the jobs, controller, container and port names (`envoy-listener`, `envoy-nats`, `envoy-nats-listener`, `prom-exporter`, `prom-metrics`, `9020`), the times and the values. The names are the ones `packages/envoy/infra` deploys and are already public in the repository. INFRA-9901 also kept regions, zones and times. I replaced `project_id`, `cluster` and the Deployment pods' generated suffixes. If the brief's "every metric label value" is meant to include public names too, these need placeholders as well.
- **Free text replaced whole.** The policy's display names, its documentation content and subject, its query's custom metric and grouping labels, and its user label are all placeholders of the same form. The same holds for the channel's display name, description and topic.
- **No verified channel type.** The only channel type the identity can reach is `pubsub`, so no capture holds a `verificationStatus` (for example `VERIFIED`). The source file says so, and says that an absent field means `VERIFICATION_STATUS_UNSPECIFIED`.
- **No policy with `validity`.** No policy in the reachable project answers `validity`, so the fixture has none.
- **Not done:** I did not confirm that `mm-turnon`'s reader tests read these files. That code does not exist yet; the block's confirmation step belongs to `mm-turnon`.

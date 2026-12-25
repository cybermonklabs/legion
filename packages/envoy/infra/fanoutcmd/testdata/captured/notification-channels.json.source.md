# notification-channels.json

This is a real Cloud Monitoring answer to `GET https://monitoring.googleapis.com/v3/projects/<project>/notificationChannels?filter=name = "<channel name>"` (`projects.notificationChannels.list`), which lists one channel, with every identifying value replaced by a placeholder of the same form.
The committed JSON has SHA256 `efd0d517b74d5541a57a5db1ac97b7cf2ad1ebc1d28f34c6e53230059b8f1f4c`.

## The missing staging grant

No identity this capture could use reads Cloud Monitoring in the staging project.
Each call below was refused:

- The capturing session's own Workload Identity principal, `GET https://monitoring.googleapis.com/v3/projects/<staging project>/notificationChannels?pageSize=1`, answered HTTP 404 with `"message": "Requested entity was not found."` and `"status": "NOT_FOUND"`.
  Its `testIamPermissions` on the staging project answered that it holds no `monitoring.notificationChannels.list` there: `alert-policies.json.source.md` gives the call.
- A builds Job (`legion-remote-test --sh`, the deployment's builds Job route), whose pod read its service account's access token from the metadata server and sent the same `GET`, answered HTTP 404 with the same body.

A read-only identity holding `monitoring.notificationChannels.list` on the staging project is the missing grant.
The answer here is from the deployment's own infrastructure project, which the session identity reads.

## Source and method

- On 2026-12-24, from a Legion session pod, as that pod's Workload Identity principal: `curl -G -H "Authorization: Bearer <gcloud auth print-access-token>" --data-urlencode 'filter=name = "<channel name>"' https://monitoring.googleapis.com/v3/projects/<project>/notificationChannels`.
  It answered `HTTP/2 200` with `content-type` `application/json; charset=UTF-8` and 707 bytes: one channel and `"totalSize": 1`, with no `nextPageToken`.
- The channel is the one notification channel of `alert-policies.json`'s policy.
- All 113 channels of the project are of type `pubsub` and answer `"enabled": true`, and none answers `verificationStatus` or `userLabels`.
  The API's JSON leaves out an enum field at its zero value, so a channel with no `verificationStatus` has `VERIFICATION_STATUS_UNSPECIFIED`, the status of a type that needs no verification.
  No channel of a verified type, such as `email`, was there to capture.
- A `jq` program made the committed file from the raw answer, with the rewrites below, and Biome formatted it; Biome changed nothing, and the committed JSON decodes to the program's output.

## Rewrites

- The project id is `example-project` in the channel's `name` and in its `labels.topic`.
- The channel id is `00000000000000000003`, 20 digits, as answered.
- `displayName` is `example-alerts: alerts to an example topic`, and `description` a sentence of the answered form that names an example topic and a document path.
- `labels.topic` is `projects/example-project/topics/example-topic`.
- `type`, `enabled`, the times and `totalSize` are as answered.

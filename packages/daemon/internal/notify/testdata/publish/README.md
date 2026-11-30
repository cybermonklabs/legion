# The publish route's answers to the owner-step's request

Each fixture here is one answer the Envoy listener's `POST /v1/messages/publish` gave the request
the daemon's owner-step publishes, saved beside the request that drew it. The request is the one
`notify.HTTPPublisher.Publish`, the owner-step's client, sends: `Authorization: Bearer`, the topic
`notifications.role.<the owner's token>` (`record.OwnerClaim` of the issue), `message`, `payload`,
`dedupe_key`, `keep: false` and `"handoff": false`, and no `source_session`.

The answers are every answer the listener at `1917c68c619e8ead89046ff83011df4e392d5810` gives that
request, and the `receipt_timeout` 504 of the older listener at
`d05a4bb416e691aafc56df0016894fd367116e2a`, which waited for its holder's receipt: 20 answers, the
list of INFRA-4382's plan (dispatch://INFRA-4382/artifact/plan-md, "The answers of the publish
route") but `400-forward-refused`, which the capture found no holder can carry (below).
`TestEveryAnswerOfThePublishRouteHasACapturedFixture` (`../../publish_answers_test.go`) holds the
fixtures to that list, its `capturedAnswerRules`: every answer has its fixture, captured from the
listener the list names, and no fixture names another answer.

## Layout

- `<id>.json`: one fixture per answer, named by the answer's id (`200-holder.json`). The id opens
  with the answer's status.
- `<id>.request.json.gz`: the request body of a fixture whose body passes 256 KiB, gzipped:
  `413-body` (a 4.5 MiB payload) and `413-forward-too-large` (1.5 MiB). Every other body is inline.
- `capture.sh`: makes the fixtures (below).
- `../../publishcapture/main.go`: the capture program, outside `testdata/` so that `go build ./...`
  and `go vet ./...` compile it. It builds the notice, calls `Publish` of the daemon it is built in,
  and saves what went out and what came back through an `http.RoundTripper` of its own, which
  `Publish` reaches as `http.DefaultTransport`.

A fixture holds:

| Field | What it is |
| --- | --- |
| `answer` | the answer's id, the file's name |
| `listener` | the commit of the listener that answered |
| `base` | the commit the capture program was built at, whose `Publish` sent the request |
| `command` | the `capture.sh` command that made the fixture |
| `run` | the Job or run that made it |
| `request.method`, `request.path` | `POST`, `/v1/messages/publish` |
| `request.headers` | the request's headers as `Publish` set them, with `Host`; `Authorization` keeps its scheme alone (`Bearer <redacted>`) |
| `request.body` | the JSON body sent, indented as the fixture is: compacted (`json.Compact`) it is the bytes sent |
| `request.body_gzip` | in place of `request.body`, the file holding the body's exact bytes, gzipped |
| `request.body_sha256` | the SHA-256 of the exact bytes sent |
| `response.status` | the answer's status |
| `response.headers` | every header of the answer but `Date`, each one's values joined by `, ` |
| `response.body` | the answer's body as it came |
| `published` | what that `Publish` returned for the answer: `holder`, and `error`'s text |

In the body, `payload` is the notice as a JSON document in a string (the listener's
`listenerwire.MessageBody.Payload`). A test that sends the fixture's request again passes it as
`json.RawMessage(payload)`, whose encoding is the payload's own bytes. A test that replays the answer
serves `response.status`, `response.headers` and `response.body` as they are.

## The answers, and how each was made

`capture.sh` puts the listener in each state through its own routes (`POST /v1/interests/subscribe`,
`POST /v1/roles/set`, `PUT /v1/legion/projects/<project>`, `PUT /v1/legion/agents`,
`DELETE /v1/sessions/<id>`), the `nats` CLI, and the NATS servers' processes. Each publish names its
own issue, so its own role: `ACME-9001` is the role a live holder holds.

| Answer | How `capture.sh` made it |
| --- | --- |
| `503-starting` | A listener whose NATS user's password is wrong. The server refuses the credential and the listener waits it out (180 s), its `/healthz` answering and its `/v1` shut. |
| `401-unauthorized` | The main listener, sent a bearer it does not hold. |
| `503-identity-unchecked` | A listener that verifies projected tokens (`ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE`) against an issuer address where nothing listens, sent a JWT-shaped bearer. |
| `421-host` | An open listener on every interface (`ENVOY_API_ALLOW_UNAUTHENTICATED=1`, `ENVOY_ALLOWED_HOSTS=capture.invalid`), reached by the machine's own address. |
| `413-body` | A payload of 4.5 MiB, past the 4 MiB the listener reads of a body. |
| `200-holder` | A session registered with a consumer of its own and holding the role. |
| `200-duplicate` | The same dedupe key again, to the same holder. |
| `404-unclaimed` | A role nobody claimed, in a project that said it answers, whose registry names for the role a session that never registered (gone): without `"handoff": false` the publish would be handed off. |
| `404-lapsed-unresponsive` | A holder that registered once and was read 330 s later: past the 5-minute live window, inside the 1-hour gone horizon. |
| `404-lapsed-gone` | A holder whose session record `DELETE /v1/sessions/<id>` removed, in a project that says it answers and whose registry names it, as for `404-unclaimed`. |
| `403-capability` | A payload whose `delivery.mode` is `steer`, which the holder, registered with no capability, does not advertise. |
| `403-publish-denied` | A holder whose agent subject the listener's NATS user may not publish (`permissions.publish.deny`). |
| `413-forward-too-large` | A payload of 1.5 MiB: the body is read whole, and the forward is past NATS's `max_payload` of 1 MiB. |
| `400-forward-refused` | Not made: it leaves the list. The capture copied a live holder's session record under the session id `ses_capture..dotted`, whose agent subject has an empty token. `nats kv put` refused the key (`nats: error: nats: invalid key`: nats.go refuses `..` in a key, as the listener's own reads do), and `nats pub --jetstream '$KV.envoy_sessions.ses_capture..dotted'` was answered `nats: error: nats: no responders available for request`: the NATS server captures no such subject in the bucket's stream, so it stores no such record, and no live holder can carry the id. |
| `500-claim-unreadable` | `nats kv put envoy_roles <role> '{}'`: a claim that names no holder. |
| `503-bus-unanswered` | The NATS server stopped under the listener after `/v1` opened. |
| `503-maybe-stored-in-process` | Three NATS servers. The listener is connected to `n1` alone; its stream is held in three copies led by `n1`, and each of its buckets in one copy on `n1` (a bucket elsewhere is raised to three copies, led by `n1`, and lowered to one, which keeps the leader), since a bucket's direct get may be answered by any copy. `n2` and `n3` are stopped (`SIGSTOP`) for the send: the first forward waits out its 2 s with no answer, and the next is refused as in process under the same `Nats-Msg-Id` until the 4 s window ends. |
| `503-stored-copy-unreadable` | A publish stored for the holder, its stored message removed (`nats stream rmm`), and the same key again: the listener's record of that forward names the removed copy. |
| `503-stored-copy-unreadable-maybe-stored` | A publish stored for holder B and its stored message removed, the role then claimed by holder A, and the listener started again, which keeps no record of the forward to B. The stream is filled to its `ENVOY_STREAM_MAX_BYTES`, and the same key sent: each forward to A fails with no refusal, the stream being full. A second into the send, B's claim record is written back with `nats kv put` (the listener's own claim route refuses a takeover while the stream is full, since it first stores a takeover record there), and the forward to B meets the stream's duplicate verdict, which names the removed copy. |
| `504-delivery-failed` | A stream at its `ENVOY_STREAM_MAX_BYTES` (1 MiB), filled with `nats pub`: every forward is refused as full until the 4 s window ends. |
| `504-receipt-timeout` | The listener at `d05a4bb416e`, and a live, self-subscribed holder no process answers for, so no receipt comes. |

The plan makes `503-stored-copy-unreadable-maybe-stored`'s first forward go unanswered under the
frozen cluster of `503-maybe-stored-in-process`, then thaws the routes and removes the stored copy.
But the first forward is stored the moment the routes thaw, and the send's next forward, refused
as in process until then, asks again 50 ms later (`inProcessPause`) and reads that copy before a
`nats stream rmm` can remove it; and a cluster whose followers are stopped writes no role claim, so
the send cannot be turned to another holder while it waits. The capture fails the first forwards
with a full stream instead, which is a forward that failed with no refusal (`roleSend.unanswered`)
as an unanswered one is, and moves the role to a holder whose copy it removed beforehand. The answer
is the one the plan names: `deliveredHeld`'s stored-copy 503 with `code: maybe_stored`.

## Running capture.sh

```sh
capture.sh 1917c68c619e8ead89046ff83011df4e392d5810
capture.sh d05a4bb416e691aafc56df0016894fd367116e2a 504-receipt-timeout
```

It takes the commit of the listener, and answer ids where it makes only those; with none it makes
every answer of a listener that confirms a role message before it answers, which is every answer
but `504-receipt-timeout`. It runs from a checkout of this repository: it builds
`packages/envoy/cmd/listener` at that commit in a worktree of its own, `nats-server` at the version
that commit's `packages/envoy/go.mod` requires (v2.15.1 for both listeners), natscli v0.5.2, and the
capture program at the checkout's own commit. `CAPTURE_OUT` is where the fixtures go (this
directory by default), `CAPTURE_WORK` its scratch, where every process's log stays, and
`CAPTURE_RUN` the run each fixture names. A run exits 1 when an answer is not the one its id names
(the test's rule of it), or when the listener answers `400-forward-refused`, which the list does not
hold, after writing that fixture, so the test refuses it.

It runs listeners and up to five NATS servers, and compiles the listener, so it is heavy work: run
it in a build Job, never in an issue pod. The Job that made these fixtures:

- Job `<capture-job>`, namespace `builds`, cluster `<cluster>` (project
  `<project>`), on 2026-11-29, outside CI, in the image `golang:1.27.3-alpine` at
  `sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb`: the digest of the row
  `golang-1.27.3-alpine-d200d2dd` of `.github/ci-images.yaml`, whose copy in this repository's CI
  package holds the same bytes.
  It cloned this repository over https with no token, checked out
  `0744e763f40678ea1fa443833bc749711daae77b`, put in it the `capture.sh` and the capture program
  (then `capture/main.go` beside it) of
  `gs://<bucket>/in/<path>/inputs.tgz`, and ran
  `capture.sh 1917c68c619e8ead89046ff83011df4e392d5810` and then
  `capture.sh d05a4bb416e691aafc56df0016894fd367116e2a 504-receipt-timeout`, with
  `CAPTURE_RUN` naming the Job.
- Its log: Cloud Logging, project `<project>`, filter
  `resource.type="k8s_container" resource.labels.namespace_name="builds" labels."k8s-pod/job-name"="<capture-job>"`,
  kept 30 days.
- Its fixtures, every process's log and the setup publishes:
  `gs://<bucket>/out/<path>/result.tgz`, kept 60 days.

Since that run, `capture.sh` sends each body of the full stream's fill on `nats pub`'s standard
input (a 256 KiB body passed as one argument is refused by Linux, `E2BIG`, and its size was passed
over), and checks each answer by the test's rules (`capturedAnswerRules`), which every fixture here
passes. Neither changes what a fixture holds.

The Job ran with the deployment's own issue key and project, and the fixtures and this file first
named the deployment's cluster, project, bucket and Job. Each of those is now a placeholder
(`<cluster>`, `<project>`, `gs://<bucket>/…`, `<capture-job>`) and each issue key the neutral key
`ACME` (`ACME-9001`, `legion-acme-acme-9001-architect`), in the fixtures, the gzipped bodies and
`capture.sh` alike, as `AGENTS.md` asks of this public repository. A fixture's `body_sha256` and
each `Content-Length` were computed again over the bytes as they now read, so the tests hold the
fixtures as they stand; the answers are otherwise the ones the listeners gave.

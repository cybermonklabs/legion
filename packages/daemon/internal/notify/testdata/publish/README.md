# The publish route's answers to a role publish request

Each fixture here is one answer of the Envoy listener's `POST /v1/messages/publish` to a role
publish request, saved beside the request that drew it. The requests carry
`Authorization: Bearer`, a role topic (`notifications.role.<token>`), `message`, `payload`,
`dedupe_key`, `keep: false` and `handoff: false`, and no `source_session`.

The fixtures come from live listeners: every answer the listener at
`1917c68c619e8ead89046ff83011df4e392d5810` gives that request but the two 413s of a message past
the server's max payload; those two, `413-too-large-before-role` and `413-forward-too-large`, of
the listener at `43f31250427b7084ac960d97b0d37d2947e3cfbb`, which refuses an envelope past that
bound before it resolves the role, and gives the forward's own 413 only to an envelope within it
(below); and the `receipt_timeout` 504 of the older listener at
`d05a4bb416e691aafc56df0016894fd367116e2a`, which waited for its holder's receipt: 21 answers.
`capturedAnswerRules` (`../../publish_answers_test.go`) maps each answer id to how `Publish` reads it.
The fixtures cover the route's answers to this request.
They include no `400-forward-refused`, which the route never gives this request (below).
Each is the answer as the listener gave it, saved by the capture program
(`../../publishcapture`) that `capture.sh` in this directory builds and runs (below).
`TestPublishSendsTheCapturedRequest` (`../../publish_request_test.go`) publishes
each fixture's topic, message, payload and dedupe key through `notify.HTTPPublisher.Publish` and
checks that the request it sends holds every key of the saved request, each with the same bytes,
and no other. `TestPublishAnswersTheHolderTheListenerForwardedTo`
(`../../publish_request_test.go`) replays each fixture's response through a stand-in listener to
check how `notify.HTTPPublisher.Publish` reads every answer.

The fixture's type, its one writer and its one reader are `../../publishfixture`'s `Fixture`,
`Write` and `Read`: the capture program writes each fixture with `Write`, and the tests read each
with `Read`, which refuses a member the type does not hold.

## Layout

- `<id>.json`: one fixture per answer, named by the answer's id (`200-holder.json`). The id opens
  with the answer's status.
- `<id>.request.json.gz`: the request body of a fixture whose body passes 256 KiB, gzipped, which
  the fixture's `request.body_gzip` names: `413-body` (a 4.5 MiB payload),
  `413-too-large-before-role` (1.5 MiB) and `413-forward-too-large` (just under 1 MiB). Every other
  fixture's request body is inline. Each fixture's `body_sha256` records the SHA-256 of the
  compacted inline body or the uncompressed gzipped body.
- `capture.sh`: makes the fixtures (below).
- `../../publishcapture/main.go`: the capture program, outside `testdata/` so that `go build ./...`
  and `go vet ./...` compile it. It builds an owner-step notice, calls `Publish` of the daemon it
  is built in, and saves what went out and what came back through an `http.RoundTripper` of its
  own, which `Publish` reaches as `http.DefaultTransport`.

A fixture holds:

| Field | What it is |
| --- | --- |
| `answer` | the answer's id, the file's name |
| `listener` | the commit of the listener that answered |
| `base` | the commit the capture program was built at, whose `Publish` sent the request: the commit of the checkout `capture.sh` runs from (`git rev-parse HEAD`) |
| `command` | the `capture.sh` command that made the fixture: the listener's commit in full, and the answer ids it was given |
| `run` | the value of `CAPTURE_RUN`, which must identify the actual Job or run for new captures, with no host, private name or angle-bracket placeholder |
| `request.method`, `request.path` | `POST`, `/v1/messages/publish` |
| `request.headers` | the request's headers as `Publish` set them, with the `Host` it was sent with; `Authorization` keeps its scheme alone (`Bearer <redacted>`) |
| `request.body` | the JSON body, indented as the fixture is: compacted (`json.Compact`), it is the bytes `request.body_sha256` names |
| `request.body_gzip` | in place of `request.body`, the name of the file beside the fixture that holds the body gzipped |
| `request.body_sha256` | the SHA-256 of the bytes the request carried: `request.body` compacted, or the bytes the gzipped file holds |
| `response.status` | the answer's status |
| `response.headers` | every header of the answer but `Date`, each one's values joined by `, `; `Content-Length` is the length of `response.body` |
| `response.body` | the answer's body as the listener wrote it |

In the body, `payload` is the notice as a JSON document in a string (the listener's
`listenerwire.MessageBody.Payload`). A test that sends the fixture's request again passes it as
`json.RawMessage(payload)`, whose encoding is the payload's own bytes. A test that replays the answer
serves `response.status`, `response.headers` but `Content-Length`, and `response.body` as they are.

## The answers, and how each is made

`capture.sh` puts the listener in each state through its own routes (`POST /v1/interests/subscribe`,
`POST /v1/roles/set`, `PUT /v1/legion/projects/<project>`, `PUT /v1/legion/agents`,
`DELETE /v1/sessions/<id>`), the `nats` CLI, and the NATS servers' processes. Each publish names its
own issue, so its own role: `ACME-9001` is the role a live holder holds.

| Answer | How `capture.sh` makes it |
| --- | --- |
| `503-starting` | A listener whose NATS user's password is wrong. The server refuses the credential and the listener waits it out (180 s), its `/healthz` answering and its `/v1` shut. |
| `401-unauthorized` | The main listener, sent a bearer it does not hold. |
| `503-identity-unchecked` | A listener that verifies projected tokens (`ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE`) against an issuer address where nothing listens, sent a JWT-shaped bearer. |
| `421-host` | A listener that takes no bearer, so it serves loopback and the names in `ENVOY_ALLOWED_HOSTS` alone (`capture.invalid`), sent the `Host` `192.0.2.1:19023`, a documentation address (RFC 5737), on a connection to `127.0.0.1` (the capture program's `-host`): the listener judges the request's `Host`. |
| `413-body` | A payload of 4.5 MiB, past the 4 MiB the listener reads of a body. |
| `200-holder` | A session registered with a consumer of its own and holding the role. |
| `200-duplicate` | The same dedupe key again, to the same holder. |
| `404-unclaimed` | A role nobody claimed, in a project that said it answers, whose registry names for the role a session that never registered (gone): without `"handoff": false` the publish would be handed off. |
| `404-lapsed-unresponsive` | A holder that registered once and was read 330 s later: past the 5-minute live window, inside the 1-hour gone horizon. |
| `404-lapsed-gone` | A holder whose session record `DELETE /v1/sessions/<id>` removed, in a project that says it answers and whose registry names it, as for `404-unclaimed`. |
| `403-capability` | A payload whose `delivery.mode` is `steer`, which the holder, registered with no capability, does not advertise. |
| `403-publish-denied` | A holder whose agent subject the listener's NATS user may not publish (`permissions.publish.deny`). |
| `413-too-large-before-role` | The listener at `43f31250427`, and a payload of 1.5 MiB: the envelope, as the route builds it, is past NATS's `max_payload` of 1 MiB by itself, so the route refuses it before it resolves the role (`refuseTooLargeToPublish`). |
| `413-forward-too-large` | The listener at `43f31250427`, and a payload sized so that the envelope, as the route builds it, is NATS's `max_payload` (1 MiB) itself: the route passes it, and the forward to the holder, under the forward's own dedupe key and with its `Nats-Msg-Id` header, is past it (below). |
| `400-forward-refused` | Not in the list: no session can hold an id whose agent subject is invalid, so the route never gives that answer to this request. A live holder's session record copied under the session id `ses_capture..dotted`, whose agent subject has an empty token, was refused by `nats kv put` (`nats: error: nats: invalid key`: nats.go refuses `..` in a key, as the listener's own reads do), and `nats pub --jetstream '$KV.envoy_sessions.ses_capture..dotted'` was answered `nats: error: nats: no responders available for request`: the NATS server captures no such subject in the bucket's stream, so it stores no such record. |
| `500-claim-unreadable` | `nats kv put envoy_roles <role> '{}'`: a claim that names no holder. |
| `503-bus-unanswered` | The NATS server stopped under the listener after `/v1` opened. |
| `503-maybe-stored-in-process` | Three NATS servers. The listener is connected to `n1` alone; its stream is held in three copies led by `n1`, and each of its buckets in one copy on `n1` (a bucket elsewhere is raised to three copies, led by `n1`, and lowered to one, which keeps the leader), since a bucket's direct get may be answered by any copy. `n2` and `n3` are stopped (`SIGSTOP`) for the send: the first forward waits out its 2 s with no answer, and the next is refused as in process under the same `Nats-Msg-Id` until the 4 s window ends. |
| `503-stored-copy-unreadable` | A publish stored for the holder, its stored message removed (`nats stream rmm`), and the same key again: the listener's record of that forward names the removed copy. |
| `503-stored-copy-unreadable-maybe-stored` | A publish stored for holder B and its stored message removed, the role then claimed by holder A, and the listener started again, which keeps no record of the forward to B. The stream is filled to its `ENVOY_STREAM_MAX_BYTES`, and the same key sent: each forward to A fails with no refusal, the stream being full. A second into the send, B's claim record is written back with `nats kv put` (the listener's own claim route refuses a takeover while the stream is full, since it first stores a takeover record there), and the forward to B meets the stream's duplicate verdict, which names the removed copy. |
| `504-delivery-failed` | A stream at its `ENVOY_STREAM_MAX_BYTES` (1 MiB), filled with `nats pub`: every forward is refused as full until the 4 s window ends. |
| `504-receipt-timeout` | The listener at `d05a4bb416e`, and a live, self-subscribed holder no process answers for, so no receipt comes. |

`503-stored-copy-unreadable-maybe-stored` is `deliveredHeld`'s stored-copy 503 with
`code: maybe_stored`, which follows a forward that failed with no refusal
(`roleSend.unanswered`). A cluster whose followers are stopped, as for
`503-maybe-stored-in-process`, does not give it: the first forward is stored the moment the
routes thaw, and the send's next forward, refused as in process until then, asks again 50 ms
later (`inProcessPause`) and reads that copy before a `nats stream rmm` can remove it; and such a
cluster writes no role claim, so the send cannot be turned to another holder while it waits.
`capture.sh` fails the first forwards with a full stream instead, which is a forward that failed
with no refusal as an unanswered one is, and moves the role to a holder whose copy it removed
beforehand.

`413-too-large-before-role` and `413-forward-too-large` are one answer from two places of the
route: the 413 of `bus.ErrTooLarge`, in the bus's one wording for a message past the server's max
payload (`pastMaxPayload`), which names the size of the message refused and the bound.
`refuseTooLargeToPublish` counts the envelope as the route builds it, before the role is
resolved, with no `Nats-Msg-Id` header, since a role lane goes over core NATS
(`bus.Client.TooLargeToPublish`). The forward to the holder (`bus.Client.StartRequestStoredTo`,
answered by `roleSend.refused`) counts the envelope under the forward's own dedupe key, the
request's with `envoy.role.forward.` before it, 19 bytes longer, and its `Nats-Msg-Id` header,
102 bytes here: `NATS/1.0`, the header's name and the message id
`envoy.role.forward.legion-outbox:113:notifications.agent.ses_capture_holder`, with their line
ends. So an envelope from the max payload less 120 bytes up to the max payload itself passes the
route and is refused at the forward, and `capture.sh` sends `413-forward-too-large` the top of
that band. It reads what the route counts of an envelope from the route's 413 to
`413-too-large-before-role`'s request, which it sends again for this: the two requests have one
topic, one message and dedupe keys of one length, and their notices differ in their tasks'
lengths alone, so the band's task is shorter than that one by what that envelope is past the
bound. The size each answer names is the only response difference between these two cases.
`notify.HTTPPublisher.Publish` reads both as `ErrMessageRefused`.

Each fixture records the capture program's commit in `base`, the listener's commit in
`listener`, and the capture command in `command`.
These commits identify historical source and need not be on `main`.
A cold clone must fetch a preserved ref containing the fixture's `listener` and `base` commits before replaying its capture.
The retained `run` value is the placeholder `job/<capture-job>`, not an identifiable execution
record; it does not establish which build Job made these captures.
Do not use this literal value for a new capture.
The response bytes and size bands above are retained, not a claim of a new capture on the current
source.
Every name in them is the script's own: the neutral key `ACME` (`ACME-9001`,
`legion-acme-acme-9001-architect`), loopback addresses, and the documentation address
`192.0.2.1` (RFC 5737) that `421-host`'s request sends as its `Host`.

## Running capture.sh

Run it in a build Job, never in an issue pod: it compiles the listener and runs listeners and up to five NATS servers.
Run it from a checkout at the commit the fixtures are to be made at.
`git status` must show no change under `packages/daemon` or `packages/envoy`.
Keep `CAPTURE_OUT` at a scratch directory outside the checkout.
Copy the fixtures into this directory only after all capture commands succeed.

For the retained 413 captures, this preserved ref contains listener `43f31250427b7084ac960d97b0d37d2947e3cfbb` and capture-program base `e8b15df21a4ed7b1621f1e9c43db8008614813a8`.
Fetch it before running those historical sources:

```sh
git fetch origin refs/tags/preserve/INFRA-8446/head-0491a380:refs/tags/preserve/INFRA-8446/head-0491a380
```

Fetch a containing preserved ref for any other historical commit the clone lacks.
The fetch does not change the source identities recorded in the retained fixtures.

Replace `<actual-public-job-name>` below with the public name of the Job that runs these commands.
The `&&` chain stops if a capture fails, before any later capture or copy:

```sh
CAPTURE_OUT="$(mktemp -d)" &&
export CAPTURE_RUN='job/<actual-public-job-name>' CAPTURE_OUT &&
packages/daemon/internal/notify/testdata/publish/capture.sh 1917c68c619e8ead89046ff83011df4e392d5810 &&
packages/daemon/internal/notify/testdata/publish/capture.sh d05a4bb416e691aafc56df0016894fd367116e2a 504-receipt-timeout &&
packages/daemon/internal/notify/testdata/publish/capture.sh 43f31250427b7084ac960d97b0d37d2947e3cfbb 413-too-large-before-role 413-forward-too-large &&
cp "$CAPTURE_OUT"/*.json "$CAPTURE_OUT"/*.request.json.gz packages/daemon/internal/notify/testdata/publish/
```

It takes the commit of the listener, and answer ids where it makes only those; with none it makes
every answer of a listener that confirms a role message before it answers but the two 413s of a
message past the server's max payload, which is every answer but those two and
`504-receipt-timeout`. Each of those three it makes only when it is named, from the listener the
provenance above names for it. It builds `packages/envoy/cmd/listener` at that commit in a worktree of
its own, `nats-server` at the version that commit's `packages/envoy/go.mod` requires (v2.15.1 for
each of the three listeners), natscli v0.5.2, and, at the checkout's own commit, the capture
program. Every listener and NATS server it
starts listens on loopback alone, and each listener starts under `env -i`, with an explicit
`PATH`, a `HOME` of its own and the settings the script gives it. The capture program reads each
bearer from a file in `CAPTURE_WORK` (`-token-file`).

Its environment:

- `CAPTURE_RUN` (required): the public identifier of the actual Job or run, saved in each new fixture's `run`.
  It must contain no host, private name or angle-bracket placeholder.
- `CAPTURE_OUT`: where the fixtures go, `fixtures/` in `CAPTURE_WORK` when unset. Keep it outside
  `packages/daemon`, since a fixture written there is a change the next run refuses, and copy the
  fixtures into this directory after the run, as above.
- `CAPTURE_WORK`: its scratch, where every process's log stays, a new `mktemp -d` when unset.

Each fixture's `base` is the checkout's `git rev-parse HEAD`, its `command` the script's command
line (`capture.sh <listener commit> [<answer id>...]`, with the commit in full), and its `run` the
value of `CAPTURE_RUN`. The capture program is built from the checkout's
`packages/daemon`, whose `go.mod` replaces `github.com/sjawhar/envoy` with `../envoy`, so the
script refuses to start, before it builds anything, when `git status` shows a change under
`packages/daemon` or `packages/envoy`: `base` would then not be the code that sent the request.

Before each capture the script removes that answer's fixture and gzipped body from `CAPTURE_OUT`.
The capture program must exit successfully and leave a nonempty `<id>.json`, or the capture fails.
The program prints the recorded response's status and body excerpt, whatever the listener answered.
Recording a fixture alone does not validate the response contract or mean that a test passed.

The `503-maybe-stored-in-process` scenario requires HTTP 503 and `code: maybe_stored` in the parsed response body.
It makes at most three attempts and resumes the stopped followers after each attempt.
After an unsuccessful attempt, it waits for all three servers' JetStream endpoints to answer again.

`400-forward-refused` is an optional attempt, including in a run with no answer ids.
When NATS refuses the session record, or the listener answers something else, the evidence stays in
`logs/400-forward-refused.*` and no fixture for that answer is retained in `CAPTURE_OUT`.
If the listener gives that 400, the script retains its fixture without rejecting an unlisted answer.

The script exits 0 when the requested capture scenarios complete and their required fixtures exist.
It exits 1 when a required capture fails or writes no fixture, or when the script stops a setup step.
It also exits 1 if the race gives no matching response in three tries.
It exits 2 when it refuses to start: no listener commit, no `CAPTURE_RUN`, an angle-bracket placeholder in `CAPTURE_RUN`,
or a change under `packages/daemon` or `packages/envoy`.
Other failing commands retain their exit status.

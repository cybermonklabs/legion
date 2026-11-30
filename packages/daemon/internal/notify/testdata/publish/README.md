# The publish route's answers to a role publish request

Each fixture here is one answer of the Envoy listener's `POST /v1/messages/publish` to a role
publish request, saved beside the request that drew it. The requests carry
`Authorization: Bearer`, a role topic (`notifications.role.<token>`), `message`, `payload`,
`dedupe_key`, `keep: false` and `handoff: false`, and no `source_session`.

The fixtures come from live listeners: every answer the listener at
`1917c68c619e8ead89046ff83011df4e392d5810` gives that request, and the `receipt_timeout` 504 of
the older listener at `d05a4bb416e691aafc56df0016894fd367116e2a`, which waited for its holder's
receipt: 20 answers, each answer the route's code can give that request (the files and functions
`capturedAnswerRules` names) except `400-forward-refused`, which the route never gives it (below).
Seventeen of them are captured answers whose names were replaced; three, `413-body`,
`413-forward-too-large` and `421-host`, are edited by text rather than captured as they read
(below).
`TestEveryAnswerOfThePublishRouteHasACapturedFixture`
(`../../publish_answers_test.go`) holds the fixtures to that list, its `capturedAnswerRules`:
every answer has its fixture, captured from the listener the list names, and no fixture names
another answer. `TestPublishAnswersTheHolderTheListenerForwardedTo`
(`../../publish_request_test.go`) replays each fixture's response through a stand-in listener to
check how `notify.HTTPPublisher.Publish` reads every answer.

The fixture's type, and the one reader of a fixture both tests use, are
`../../publishfixture`'s `Fixture` and `Read`. `Read` refuses a member the type does not hold.

## Layout

- `<id>.json`: one fixture per answer, named by the answer's id (`200-holder.json`). The id opens
  with the answer's status.
- `request.body_gzip` names `<id>.request.json.gz` for the two fixtures whose request body passes
  256 KiB: `413-body` (a 4.5 MiB payload) and `413-forward-too-large` (1.5 MiB). This directory
  holds neither of those two files, so the tests check those two request bodies by their name and
  the shape of their `body_sha256` alone. Every other fixture's request body is inline, and the
  tests check it against its `body_sha256`.

A fixture holds:

| Field | What it is |
| --- | --- |
| `answer` | the answer's id, the file's name |
| `listener` | the commit of the listener that answered |
| `base` | the commit the capture program was built at, whose `Publish` sent the request |
| `command` | the capture command recorded when the fixture was made (this directory holds no capture script) |
| `run` | the Job or run that made it |
| `request.method`, `request.path` | `POST`, `/v1/messages/publish` |
| `request.headers` | the request's headers as `Publish` set them, with `Host`; `Authorization` keeps its scheme alone (`Bearer <redacted>`) |
| `request.body` | the JSON body, indented as the fixture is: compacted (`json.Compact`), it is the bytes `request.body_sha256` names |
| `request.body_gzip` | in place of `request.body`, the name of the file beside the fixture that holds the body gzipped (this directory holds neither of the two files the `413` fixtures name) |
| `request.body_sha256` | the SHA-256 of the body's bytes as they read here, after the names below were replaced: `request.body` compacted, or the bytes the gzipped file holds |
| `response.status` | the answer's status |
| `response.headers` | every header of the answer but `Date`, each one's values joined by `, `; `Content-Length` is the length of `response.body` as it reads here |
| `response.body` | the answer's body as it reads here, after the names below were replaced |

In the body, `payload` is the notice as a JSON document in a string (the listener's
`listenerwire.MessageBody.Payload`). A test that sends the fixture's request again passes it as
`json.RawMessage(payload)`, whose encoding is the payload's own bytes. A test that replays the answer
serves `response.status`, `response.headers` but `Content-Length`, and `response.body` as they are.

## The answers, and how each was made

Each fixture was captured against a live listener put in that state through its own routes
(`POST /v1/interests/subscribe`, `POST /v1/roles/set`, `PUT /v1/legion/projects/<project>`,
`PUT /v1/legion/agents`, `DELETE /v1/sessions/<id>`), the `nats` CLI, and the NATS servers'
processes. Each publish named its own issue, so its own role: `ACME-9001` is the role a live
holder held.

| Answer | How each was captured |
| --- | --- |
| `503-starting` | A listener whose NATS user's password is wrong. The server refuses the credential and the listener waits it out (180 s), its `/healthz` answering and its `/v1` shut. |
| `401-unauthorized` | The main listener, sent a bearer it does not hold. |
| `503-identity-unchecked` | A listener that verifies projected tokens (`ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE`) against an issuer address where nothing listens, sent a JWT-shaped bearer. |
| `421-host` | An open listener on every interface (`ENVOY_API_ALLOW_UNAUTHENTICATED=1`, `ENVOY_ALLOWED_HOSTS=capture.invalid`), reached by the machine's own address, which the fixture holds as the documentation address `192.0.2.1` (below). |
| `413-body` | A payload of 4.5 MiB, past the 4 MiB the listener reads of a body. |
| `200-holder` | A session registered with a consumer of its own and holding the role. |
| `200-duplicate` | The same dedupe key again, to the same holder. |
| `404-unclaimed` | A role nobody claimed, in a project that said it answers, whose registry names for the role a session that never registered (gone): without `"handoff": false` the publish would be handed off. |
| `404-lapsed-unresponsive` | A holder that registered once and was read 330 s later: past the 5-minute live window, inside the 1-hour gone horizon. |
| `404-lapsed-gone` | A holder whose session record `DELETE /v1/sessions/<id>` removed, in a project that says it answers and whose registry names it, as for `404-unclaimed`. |
| `403-capability` | A payload whose `delivery.mode` is `steer`, which the holder, registered with no capability, does not advertise. |
| `403-publish-denied` | A holder whose agent subject the listener's NATS user may not publish (`permissions.publish.deny`). |
| `413-forward-too-large` | A payload of 1.5 MiB: the body is read whole, and the forward is past NATS's `max_payload` of 1 MiB. |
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
cluster writes no role claim, so the send cannot be turned to another holder while it waits. The
capture failed the first forwards with a full stream instead, which is a forward that failed with
no refusal as an unanswered one is, and moved the role to a holder whose copy it removed
beforehand.

These fixtures were captured in build Job `<capture-job>` (namespace `builds`,
cluster `<cluster>`) from live listeners built at the commits each fixture names.

The Job ran with the deployment's own issue key, cluster and project. Here each is a placeholder
(`<cluster>`, `<capture-job>`) or the neutral key `ACME` (`ACME-9001`,
`legion-acme-acme-9001-architect`), as `AGENTS.md` asks of this public repository. Every
`request.body_sha256`, each `Content-Length` and each `response.body` describe the bytes after
those names were replaced, as they read here.

Three fixtures are edited by text, not captured as they read, so their answers are not answers a
listener gave to the request each fixture holds:

- `421-host`: the Job reached that listener at the build machine's own private address, which the
  request's `Host` and the answer's error held. Both hold the documentation address `192.0.2.1`
  (RFC 5737) in its place, with the port the listener had, and the answer's `Content-Length` is
  that of the edited body.
- `413-body` and `413-forward-too-large`: the request bodies they name were edited by text to
  replace the names, so `body_sha256` names the edited bytes, not the bytes the listener read.

The other 17 answers are the ones the listeners gave, with the names above replaced.

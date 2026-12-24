# The publish route's answers to a role publish request

Each fixture here is one answer of the Envoy listener's `POST /v1/messages/publish` to a role
publish request, saved beside the request that drew it. The requests carry
`Authorization: Bearer`, a role topic (`notifications.role.<token>`), `message`, `payload`,
`dedupe_key`, `keep: false` and `handoff: false`, and no `source_session`.

The captured-answer rules require 21 answers: 14 from the confirming listener at
`1917c68c619e8ead89046ff83011df4e392d5810`, the physical and relay-room 413s from
`69d535656cbbd4b0138e0e5fd0f265ccd727a8bf`, the `receipt_timeout` 504 from the older listener at
`d05a4bb416e691aafc56df0016894fd367116e2a`, which waited for its holder's receipt, and
`200-holder`, `200-duplicate`, `404-lapsed-unresponsive` and `404-lapsed-gone` from the listener at
`e4228bc5e7bbd16c7dbdedd3633f7f91f5b7acc7`, which answers a role publish's first 200 with the forward it stored, that forward's
holder epoch (`holder_epoch`) included, and a lapsed holder's 404 with the epoch of the claim it
names and the moment of the grant that wrote that claim (`claimed_at`).
They cover each answer the route can give this request (the files and functions
`capturedAnswerRules` names), except `400-forward-refused`, which the route never gives it (below).
Each fixture must be the answer as its pinned listener gave it, saved by the capture program
(`../../publishcapture`) that `capture.sh` in this directory builds and runs (below).
The capture script runs `TestACapturedPublishAnswerHoldsItsRule` (`../../publish_capture_operator_test.go`)
to check the new fixture against the rule for that answer and the listener revision the script names.
`TestPublishSendsTheCapturedRequest` (`../../publish_request_test.go`) publishes
each fixture's topic, message, payload and dedupe key through `notify.HTTPPublisher.Publish` and
checks that the request it sends holds every key of the saved request, each with the same bytes,
and no other. `TestPublishAnswersTheHolderTheListenerForwardedTo`
(`../../publish_request_test.go`) replays each fixture's response through a stand-in listener to
check how `notify.HTTPPublisher.Publish` reads every answer.
`TestTheSizeAnswerFixturesCannotStandInForEachOther` exchanges the two captured size responses
and requires each rule to reject the other's diagnostic, although both have status 413 and name
the maximum payload.

The fixture's type, its one writer and its one reader are `../../publishfixture`'s `Fixture`,
`Write` and `Read`: the capture program writes each fixture with `Write`, and the tests read each
with `Read`, which refuses a member the type does not hold.

## Layout

- `<id>.json`: one fixture per answer, named by the answer's id (`200-holder.json`). The id opens
  with the answer's status.
- `<id>.request.json.gz`: the request body of a fixture whose body passes 256 KiB, gzipped, which
  the fixture's `request.body_gzip` names: `413-body` (a 4.5 MiB payload),
  `413-forward-too-large` (1.5 MiB), and `413-forward-relay-room` (calibrated against the live
  listener's relay room). Every other fixture's request body is inline.
  The tests check each body, inline or gzipped, against its `body_sha256`.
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
| `run` | the run that made it: the value of `CAPTURE_RUN`, a placeholder that names no host and no private name |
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
| `200-duplicate` | The same dedupe key again, to the same holder. The request names no session, so it may not read the stored forward, and is answered with the envelope it built itself, which carries no `holder_epoch`. |
| `404-unclaimed` | A role nobody claimed, in a project that said it answers, whose registry names for the role a session that never registered (gone): without `"handoff": false` the publish would be handed off. |
| `404-lapsed-unresponsive` | A holder that registered once and was read 330 s later: past the 5-minute live window, inside the 1-hour gone horizon. |
| `404-lapsed-gone` | A holder whose session record `DELETE /v1/sessions/<id>` removed, in a project that says it answers and whose registry names it, as for `404-unclaimed`. |
| `403-capability` | A payload whose `delivery.mode` is `steer`, which the holder, registered with no capability, does not advertise. |
| `403-publish-denied` | A holder whose agent subject the listener's NATS user may not publish (`permissions.publish.deny`). |
| `413-forward-too-large` | A payload of 1.5 MiB: the body is read whole, and the message with its physical publish headers is past NATS's `max_payload` of 1 MiB. The diagnostic must say `its headers included`, not name the relay frame. |
| `413-forward-relay-room` | The first task byte refused in a bisection of real publishes to `ses_capture_holder`, which holds `ACME-9001`'s role. The forward fits physically but exceeds the relay room; its diagnostic must say `which reaches a session in a relay frame of`. The adjacent smaller input must return 200 to the same live holder, without a duplicate verdict. |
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

These fixtures were captured in a build Job by `capture.sh` at the commit each fixture's `base`
names, from listeners built at the commits each fixture's `listener` names, with `CAPTURE_RUN`
set to the placeholder `job/<capture-job>`. Every name in them is the script's own: the neutral
key `ACME` (`ACME-9001`, `legion-acme-acme-9001-architect`), loopback addresses, and the
documentation address `192.0.2.1` (RFC 5737) that `421-host`'s request sends as its `Host`.

## Capturing kept publishes

The sibling `publish-kept/` set records requests made with `PublishKeptNotice` to the
`EXAMPLE` scope, a `60m` keep, and `legion-daemon:EXAMPLE` as sender. It covers a forward
to a holder (200), a kept copy (202), refusals from the holder's capabilities and the
listener's publish grant (403), and an unacknowledged forward (503 `maybe_stored`).
A lost connection has no HTTP answer to capture and is tested separately.

In a daemon Go build Job, run `packages/daemon:./internal/notify/publishcapture:TestCaptureKeptPublishFixtures`
with `--no-nats --env LEGION_CAPTURE_LISTENER_REVISION=<the full, tested listener commit>`.
The capture starts its own NATS servers, so it does not need the runner's. The test starts
a scratch broker on loopback and calls `capture.sh --kept`. The daemon exchanges the broker
rig's projected pod identity for a two-minute, project-scoped access token. The real listener
verifies its proof of possession and introspects it through the scratch broker. No production
identity is read. The recorder saves the authorization scheme and removes the proof header;
the request body and listener response body are not rewritten.

After all cases pass, collect the Job's `artifacts/publish-kept/` files in `testdata/publish-kept/`,
including `listener.rev` (the exact listener revision the Job built). Keep the capture program's
`base` commit distinct from that listener revision. The ordinary notify suite requires the entire
set and replays each file. `publish_capture_fixtures` exports both sets to daemon tests. Do not
fill in missing replies by hand or relabel an old capture with a newer listener commit.

## Running capture.sh

The listeners use ports 15020–15050, and the unavailable issuer control uses 15059.
These ports are below gVisor's ephemeral range, so the build Job's dynamically assigned
servers and client sockets do not take them. The script checks the selected cases' ports
before building; `capture.sh --check-ports` checks the whole set without building or
starting a service.

Run it in a build Job, never in an issue pod: it compiles the listener, and runs listeners and up
to five NATS servers.
Use a clean committed capture-input checkout containing this tooling, not a dirty working copy:
`git status` must show no change under `packages/daemon` or `packages/envoy`.
The listener SHA is independent of that checkout's HEAD: the two size answers must use exactly
`69d535656cbbd4b0138e0e5fd0f265ccd727a8bf`, while `base` records the actual capture-input HEAD.
Do not repin or regenerate the other historical fixtures with that listener.
In a build Job, set `CAPTURE_OUT` to a directory the Job collects on success and failure.
Give each command a separate `CAPTURE_WORK` beneath it so the native logs are collected too.

To capture and import only the two size answers, with scratch, caches and outputs under an
existing `TMPDIR` outside the checkout:

```sh
: "${TMPDIR:?set TMPDIR to the build Job scratch directory}"
export GOCACHE="$TMPDIR/go-build" GOMODCACHE="$TMPDIR/go-mod" GOPATH="$TMPDIR/go"
export CAPTURE_RUN='job/<capture-job>'
export CAPTURE_OUT="$(mktemp -d "$TMPDIR/publish-capture.XXXXXX")"
CAPTURE_WORK="$CAPTURE_OUT/sizes" packages/daemon/internal/notify/testdata/publish/capture.sh \
  69d535656cbbd4b0138e0e5fd0f265ccd727a8bf \
  413-forward-too-large 413-forward-relay-room
cp "$CAPTURE_OUT/413-forward-too-large.json" \
  "$CAPTURE_OUT/413-forward-too-large.request.json.gz" \
  "$CAPTURE_OUT/413-forward-relay-room.json" \
  "$CAPTURE_OUT/413-forward-relay-room.request.json.gz" \
  packages/daemon/internal/notify/testdata/publish/
```

It takes the listener's commit and optional answer ids.
With none it attempts every confirming-listener answer.
Scratch captures are judged against the supplied listener commit and every other rule of their
answer (below), while committed fixtures must match the listener each rule pins, so use explicit
ids for this mixed-provenance set.
Against the confirming listener both size answers are mismatches: its physical 413 lacks
`its headers included`, so the relay-room search stops at its upper input (below), and the run
still makes every later answer it was given before it exits 1.
To recapture a historical answer, name only that answer and the listener its rule pins;
`504-receipt-timeout` still uses `d05a4bb416e691aafc56df0016894fd367116e2a`, and `200-holder`,
`200-duplicate`, `404-lapsed-unresponsive` and `404-lapsed-gone` use
`e4228bc5e7bbd16c7dbdedd3633f7f91f5b7acc7`.
It builds `packages/envoy/cmd/listener` at the supplied commit in a worktree of its own,
and in the same worktree that commit's `fixturebuckets` where its tree holds one (below),
`nats-server` at the version that commit's `packages/envoy/go.mod` requires, and, at the
checkout's own commit, the capture program and notify package's test binary (`go test -c`); it
fetches natscli v0.5.2, the `natscli` row of `.github/ci-tools.yaml`, with
`.github/scripts/fetch-ci-tool.sh`.
Every listener and NATS server it starts listens on
loopback alone, and each listener starts under `env -i`, with an explicit `PATH`, a `HOME` of its
own and the settings the script gives it. The capture program reads each bearer from a file in
`CAPTURE_WORK` (`-token-file`).

A listener of a commit whose tree holds `packages/envoy/internal/testnats/cmd/fixturebuckets`
creates none of the key-value buckets it copies, and keeps its `/v1` shut until its NATS server
holds them. For such a commit the script builds that command from the listener's worktree, with
nothing but `go`, and runs it on each NATS server it starts, before the first listener there: the
main server (port 4221), the cluster through `n1` (4231, once all three servers answer), the full
stream's server (4241) and the receipt listener's (4251). It creates each bucket in one copy, the
copies of a listener that sets no `ENVOY_NATS_REPLICAS`, as no listener the script starts sets it,
and the marker stream `ENVOY_TEST_FIXTURE`, which the cluster's placement moves to `n1` as it
moves a bucket. It acts once per server, so each later listener there, a restart included, finds
the buckets as the run left them. On the main server it connects as `admin`, and the listener's
own user keeps its publish deny; that URL carries the login, so it reaches the command in its
environment (`FIXTUREBUCKETS_URL`), never in its arguments.
A subshell attempts to unset each exported variable listed by `compgen -e` and ignores failures.
It then exports `FIXTUREBUCKETS_URL` and `PATH=/usr/bin:/bin` and execs the command.
Readonly exported variables and exported functions can remain.
This does not guarantee an empty environment.
Its output goes to `logs/<server>.fixturebuckets.log` in `CAPTURE_WORK`. A failed build of it fails the run, and a
failed provisioning stops the run with that output, in which the command names the server by its
host and port alone. A commit whose tree holds no `fixturebuckets`, such as the four listener commits above,
built a listener that creates its own buckets: the script builds no such command for it and starts
its listeners on bare servers, as when these fixtures were captured. It never builds the command
from the checkout for another commit's listener. A commit whose `fixturebuckets` cannot read
`FIXTUREBUCKETS_URL`, and answers with its usage (`usage: fixturebuckets -url ...`) where the
variable is set, stops the run at its first provisioning with a message that says so, its output
kept in that log: the script gives no `fixturebuckets` a server's URL in its arguments, since the
main server's carries a login, and builds no other `fixturebuckets` for that commit.

Its environment:

- `CAPTURE_RUN` (required): what each fixture's `run` holds, a placeholder for the run that made
  it, such as `job/<capture-job>`, which names no host and no private name.
- `CAPTURE_OUT`: where the fixtures go, `fixtures/` in `CAPTURE_WORK` when unset. Keep it outside
  `packages/daemon`, since a fixture written there is a change the next run refuses, and copy the
  fixtures into this directory after the run, as above.
- `CAPTURE_WORK`: its scratch, where every process's log stays, a new `mktemp -d` when unset.
  Set it beneath the Job's collected directory, outside the checkout, separately for each command.

Collect `CAPTURE_WORK/logs` on success and failure; the script keeps the native logs there and
copies none to another directory.
When a readiness wait reaches its existing bound, it prints the last 40 lines of the native log
whose path its caller supplied, then exits nonzero.
Each caller names its process's log directly, such as `logs/open.log` for the open listener,
without inferring a process from its port; cluster placement names `logs/placement.log`.
A restarted listener appends to the same named log, keeping its earlier output.

Each fixture's `base` is the checkout's `git rev-parse HEAD`, its `command` the script's command
line (`capture.sh <listener commit> [<answer id>...]`, with the commit in full), and its `run` the
value of `CAPTURE_RUN`. The capture program and the test binary are built from the checkout's
`packages/daemon`, whose `go.mod` replaces `github.com/sjawhar/envoy` with `../envoy`, so the
script refuses to start, before it builds anything, when `git status` shows a change under
`packages/daemon` or `packages/envoy`: `base` would then not be the code that sent the request.

Before each capture the script removes that answer's fixture and gzipped body from `CAPTURE_OUT`,
so a capture that writes no fixture leaves none to judge. The test binary runs the fixture's
subtest under `TestACapturedPublishAnswerHoldsItsRule` (or `TestEveryKeptPublishAnswerHasACapturedFixture`
in kept mode). It reads the fixture directory from `LEGION_TEST_PUBLISH_FIXTURES` and writes its
judgment to `logs/<id>.judged.log` in
`CAPTURE_WORK`. The fixture passes only where the binary exits 0 and prints the `--- PASS` line
of the test and of that subtest, so a test renamed, or a subtest filter that matches nothing, fails
it. The script exits 0 when every fixture passed; 1 when one did not, a capture wrote none, or the
relay-room search met an answer it cannot use (below), after it has written every fixture it could
(a listener that answers `400-forward-refused`, an answer the list does not hold, is one); 2 when
it refuses to start: no listener commit, no `CAPTURE_RUN`, or a change under `packages/daemon` or
`packages/envoy`; and, when a step of the run fails, such as a server that does not start within
its bound, 1 where the script stops the run itself, else the status of the command that failed.

Beside `LEGION_TEST_PUBLISH_FIXTURES` the script sets `LEGION_TEST_PUBLISH_LISTENER_REVISION` to
the listener commit it was given, in full. The test holds the fixture in that directory to that
commit, as its `listener` and in its `command`, rather than to the commit the list pins for its
answer, and to every other rule of the answer as it holds the fixtures here: a capture is judged
against the listener it was asked to capture from. The test takes the two variables together or
not at all. It refuses a directory without a revision, a revision that is not a full lowercase
commit, and a revision without a directory, so no revision changes the listener a fixture here is
held to: run without either, the test holds each fixture here to the commit the list pins for its
answer (`capturedListener`, `capturedSizeListener` for the two size answers, or
`capturedReceiptListener` for `504-receipt-timeout`).

### Relay-room sizing evidence

The size search uses the existing capture executable's `-task-bytes`, not a copied envelope or
header builder.
That flag pads the owner-step notice's task with ASCII `x` bytes while keeping its summary fixed.
The script brackets an ordinary 200 and the existing 1.5 MiB physical 413, then bisects to the
first refused integer task size.
The refusal must name the relay frame: the listener checks physical publish size before relay
room, so a generic `max payload` 413 is not sufficient.
It publishes the adjacent smaller input again and requires 200 to `ses_capture_holder`, then
makes the final capture under its registered answer id.
Where an answer of the search is not the one it needs, the script records `413-forward-relay-room`
as a mismatch, prints that probe's answer, whose fixture stays in its probe directory, and writes
no fixture of that id.
Such an answer is an ordinary input or adjacent smaller input that is not a new forward to the
live holder, an upper input that is not the physical 413, a probe that is neither a new forward
nor a 413, or a first refused size whose 413 does not name the relay frame.
The run then makes every later answer it was given, and exits 1.
A probe for which the capture program writes no answer stops the run, as a failed step does.

Every probe and the final capture uses a fresh six-digit row.
Reusing a successful key can return the confirmed forward's 200 before a new forward-size check;
changing the key's width would change the forward and its physical headers.
Probe fixtures, gzipped bodies and capture logs stay under `CAPTURE_WORK/relay-band.XXXXXX`,
never directly in `CAPTURE_OUT`.
That directory's `inputs.tsv` records each row and requested task size before publishing;
`answers.tsv` records its returned status and request-body SHA-256.
`boundary.tsv` names the adjacent sizes, their raw probe directories and the fresh final row.
Retain this directory and the process logs as capture evidence.
Only the two final JSON fixtures and their gzipped request bodies are imported.
The existing Bazel `notify_test` data glob includes both JSON fixtures and gzipped bodies.

After an import, run these separately from `packages/daemon`:

```sh
go test -count=1 -v -run '^TestPublishSendsTheCapturedRequest$' ./internal/notify/
go test -count=1 -v -run '^TestPublishAnswersTheHolderTheListenerForwardedTo$' ./internal/notify/
go test -count=1 -v -run '^TestTheSizeAnswerFixturesCannotStandInForEachOther$' ./internal/notify/
```

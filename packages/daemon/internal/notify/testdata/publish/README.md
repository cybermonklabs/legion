# The publish route's answers to a role publish request

Each fixture here is one answer of the Envoy listener's `POST /v1/messages/publish` to a role
publish request, saved beside the request that drew it. The requests carry
`Authorization: Bearer`, a role topic (`notifications.role.<token>`), `message`, `payload`,
`dedupe_key`, `keep: false` (`true` for the keep-failure fixtures) and `handoff: false`, and no `source_session`.

The captured-answer rules require 25 answers: 14 from the confirming listener at
`1917c68c619e8ead89046ff83011df4e392d5810`, the physical and relay-room 413s from
`69d535656cbbd4b0138e0e5fd0f265ccd727a8bf`, the `receipt_timeout` 504 from the older listener at
`d05a4bb416e691aafc56df0016894fd367116e2a`, which waited for its holder's receipt,
`200-holder`, `200-duplicate`, `404-lapsed-unresponsive` and `404-lapsed-gone` from the listener at
`e4228bc5e7bbd16c7dbdedd3633f7f91f5b7acc7`, which answers a role publish's first 200 with the forward it stored,
that forward's holder epoch (`holder_epoch`) included, and a lapsed holder's 404 with the epoch
of the claim it names and the moment of the grant that wrote that claim (`claimed_at`).
Three answers come from `c06b521035b1ffa82e1833a7d34dd1851adacfe4`, the commit each fixture also
names as its `base`: its 409 `stream_refused` and its two 503s of a keep that failed on the bus.
`403-reserved-key` comes from the listener at `10d13cdd8dd93f97f7c9299f9e5ff9dc8a4f865b`, which,
under `ENVOY_LEGION_KEY_POLICY=enforce`, refuses a publish whose `dedupe_key` begins `legion-`
from every caller but the Legion daemon's own broker token.
They cover each answer the route can give this request (the files and functions
`capturedAnswerRules` names), except `400-forward-refused`, which the route never gives it (below).
Each fixture must be the answer as its recorded listener gave it, saved by the capture program
(`../../publishcapture`) that `capture.sh` in this directory builds and runs (below).
`TestPublishSendsTheCapturedRequest` (`../../publish_request_test.go`) publishes
each fixture's topic, message, payload and dedupe key through `notify.HTTPPublisher.Publish` and
checks that the request it sends holds every key of the saved request, each with the same bytes,
and no other. `TestPublishAnswersTheHolderTheListenerForwardedTo`
(`../../publish_request_test.go`) replays each fixture's response through a stand-in listener to
check how `notify.HTTPPublisher.Publish` reads every answer, as the rule's `reading` says.
Each of the two runs a subtest named by each id of `capturedAnswerRules`
(`../../publish_answers_test.go`), which reads the fixture of that id: an answer of the list
without its fixture fails both, and no test reads a fixture of an id the list does not hold.
`TestCallerKeyReservedKeyAnswerIsTheCapturedFixture` (`packages/envoy/cmd/listener`) holds the
listener to the fixture of `403-reserved-key`.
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
| `403-reserved-key` | A listener beside the main one, on its NATS server, started with `ENVOY_LEGION_KEY_POLICY=enforce` and the main listener's `ENVOY_API_TOKEN`, and sent the daemon's role publish to `ACME-9001`'s live holder with that shared bearer: the request's `dedupe_key` is the notice row's `legion-outbox:` key, which begins `legion-`, and its bearer is not the Legion daemon's own broker token. The listener answers 403 with `expected: ["dedupe_key"]` and no `reason` or `code`, which `Publish` reads as a plain refusal, to be retried. |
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
| `409-stream-refused` | The producer listener described below, a registered live holder, and `ENVOY_NOTIFICATIONS` sealed through the JetStream update API before the forward. |
| `503-keep-failed` | The same producer listener with `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1`, an unclaimed role and a full stream; `PublishKept` asks for a keep and the stream refuses it as full. The answer has no `code`. |
| `503-keep-failed-maybe-stored` | The same producer's keep setting and `PublishKept`, against the three-server cluster with its followers stopped. The keep went out but its acknowledgement never arrived, so the 503 carries `code: maybe_stored`. A full stream's answered refusal alone cannot prove this unknown outcome. |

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

## Running capture.sh

Run it in a build Job, never in an issue pod: it compiles the listener, and for `403-reserved-key`
the listener's tests, and runs listeners and up to five NATS servers.
Use a clean committed capture-input checkout containing this tooling, not a dirty working copy:
`git status` must show no change under `packages/daemon` or `packages/envoy` but to a fixture of
this directory (below).
The listener SHA is independent of that checkout's HEAD: the two size answers must use exactly
`69d535656cbbd4b0138e0e5fd0f265ccd727a8bf`, while `base` records the actual capture-input HEAD.
Do not repin or regenerate the other historical fixtures with that listener.
The script writes each fixture into this directory of the checkout, where the tests that judge it
read it, so a run leaves its fixtures there as changes of the working copy.
In a build Job, collect them
(`git status --porcelain -- packages/daemon/internal/notify/testdata/publish`) on success and
failure, and give each command a separate `CAPTURE_WORK` beneath the Job's collected directory so
the native logs are collected too.

To capture only the two size answers, with scratch and caches under an existing `TMPDIR` outside
the checkout:

```sh
: "${TMPDIR:?set TMPDIR to the build Job scratch directory}"
export GOCACHE="$TMPDIR/go-build" GOMODCACHE="$TMPDIR/go-mod" GOPATH="$TMPDIR/go"
export CAPTURE_RUN='job/<capture-job>'
CAPTURE_WORK="$(mktemp -d "$TMPDIR/publish-capture.XXXXXX")" \
  packages/daemon/internal/notify/testdata/publish/capture.sh \
  69d535656cbbd4b0138e0e5fd0f265ccd727a8bf \
  413-forward-too-large 413-forward-relay-room
```

The fixtures for `409-stream-refused`, `503-keep-failed` and `503-keep-failed-maybe-stored`
need a producer whose listener writes those answers.
The reader-only publisher checkout cannot produce them; it only reads the saved fixtures.
Use a clean checkout of exactly `c06b521035b1ffa82e1833a7d34dd1851adacfe4`, the producer recorded
in all three fixtures, or a clean checkout of `main` after the listener change merges.
The listener and capture program must both come from that producer commit.
`capture.sh` makes these answers only when they are named, so the run above makes none of them.
The recorded producer's script writes to `CAPTURE_OUT`.
Run the following from that producer's repository root in a builds Job, with `READER_CHECKOUT`
set to the checkout that will read the fixtures:

```sh
: "${READER_CHECKOUT:?set it to the checkout that reads the captured fixtures}"
export CAPTURE_RUN='job/<capture-job>' CAPTURE_OUT="$(mktemp -d "$TMPDIR/publish-answers.XXXXXX")"
bash packages/daemon/internal/notify/testdata/publish/capture.sh c06b521035b1ffa82e1833a7d34dd1851adacfe4 409-stream-refused 503-keep-failed 503-keep-failed-maybe-stored
cp "$CAPTURE_OUT/409-stream-refused.json" "$CAPTURE_OUT/503-keep-failed.json" "$CAPTURE_OUT/503-keep-failed-maybe-stored.json" "$READER_CHECKOUT/packages/daemon/internal/notify/testdata/publish/"
```

For a producer on `main` after the listener change merges, run its script from that clean
checkout with its own commit as the listener argument.
The script documented here writes into `packages/daemon/internal/notify/testdata/publish`,
where its behavioral tests read each new fixture; copy the three JSON files from there into
the reader checkout.
These requests need no separate gzipped body.
Each fixture records the actual producer: `listener` is the listener commit, `base` the
capture-program commit, and `command` the command run.
When reproducing the recorded producer's fixtures, normalize only the top-level `run` to
`job/<capture-job>` and require every other field to match.
When comparing a newer listener's captures, exclude only `listener`, `base`, `command` and
`run`; keep every captured request and response field and byte string.
`TestHTTPPublisherTellsTheConfirmedSendAnswersApart` reads them as `captured_409-stream-refused`,
`captured_503-keep-failed` and `captured_503-keep-failed-maybe-stored`.
`claimAnsweredStreamRefused` of `packages/pi-shared/src/legion-claim-core.test.ts` reads
`409-stream-refused` too, as the producer listener's 409 to a role claim whose write the stream
refused, which the claim boot reads by its code.
A missing capture fails the row and prints the capture command; it never skips.
Without `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1`, the no-source-session rule answers the
kept daemon request 404 before it can reach NATS.

The script takes the listener's commit and optional answer ids.
With none it attempts every confirming-listener answer except the three same-producer answers;
`504-receipt-timeout`, `403-reserved-key` and those three are attempted only when named.
Each fixture of a command names the listener commit it was given, and no test the script runs
holds a fixture to the listener its rule pins, so name only the answers whose rule pins that
commit, or the producer their fixture records.
Against the confirming listener the relay-room search stops at its upper input, whose physical
413 lacks `its headers included` (below), and the run still makes every later answer it was given
before it exits 1; `413-forward-too-large` passes there, since no test the script runs reads a
rule's `errorHas`.
To recapture a historical answer, name only that answer and its recorded listener;
`504-receipt-timeout` still uses `d05a4bb416e691aafc56df0016894fd367116e2a`, and `200-holder`,
`200-duplicate`, `404-lapsed-unresponsive` and `404-lapsed-gone` use
`e4228bc5e7bbd16c7dbdedd3633f7f91f5b7acc7`.
`403-reserved-key` uses `10d13cdd8dd93f97f7c9299f9e5ff9dc8a4f865b`, a listener that reads
`ENVOY_LEGION_KEY_POLICY`: one that does not answers its publish 200, and the run exits 1.
It builds `packages/envoy/cmd/listener` at the supplied commit in a worktree of its own,
and in the same worktree that commit's `fixturebuckets` where its tree holds one (below),
`nats-server` at the version that commit's `packages/envoy/go.mod` requires (v2.15.1 for
the listeners at `1917c68` and `d05a4bb`), and, at the checkout's own commit, the capture program,
the notify package's test binary (`go test -c`) and, for `403-reserved-key`, the test binary
of `packages/envoy/cmd/listener`; it
fetches natscli v0.5.2, the `natscli` row of `.github/ci-tools.yaml`, with
`scripts/fetch-ci-tool.sh`.
Every listener and NATS server it starts listens on loopback alone.
Each listener starts under `env -i`, with an explicit `PATH`, a `HOME` of its own and the settings the script gives it.
The capture program reads each bearer from a file in `CAPTURE_WORK` (`-token-file`).

The ports are fixed, since the fixtures record them: each request's `Host`, and `421-host`'s response body.
So after each server's readiness wait, the script requires that every port the server binds (client, monitoring, route and listener ports alike) is held by that server's process alone, and otherwise stops, naming the port and each process that holds it with its command, before another program can answer in the server's place.
`scripts/e2e/lib/rig.sh`'s `held_only_by` reads the holders, so the script also needs GNU find 4.9 or later and a readable `/proc`.

A listener of a commit whose tree holds `packages/envoy/internal/testnats/cmd/fixturebuckets`
creates none of the key-value buckets it copies, and keeps its `/v1` shut until its NATS server
holds them. For such a commit the script builds that command from the listener's worktree, with
nothing but `go`, and runs it on each NATS server it starts, before the first listener there: the
main server (port 4221), the cluster through `n1` (4231, once all three servers answer), the full
stream's server (4241), the sealed stream's server (4242) and the receipt listener's (4251). It
creates each bucket in one copy, the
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
host and port alone. A commit whose tree holds no `fixturebuckets`, such as each listener commit
above but `403-reserved-key`'s and the same-commit producer's,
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
- `CAPTURE_WORK`: its scratch, where every process's log stays, a new `mktemp -d` when unset.
  Set it beneath the Job's collected directory, outside the checkout, separately for each command.

Collect `CAPTURE_WORK/logs` on success and failure; the script keeps the native logs there and
copies none to another directory.
When a readiness wait reaches its existing bound, it prints the last 40 lines of the native log
whose path its caller supplied, then exits nonzero.
Each caller names its process's log directly, such as `logs/open.log` for the open listener,
without inferring a process from its port; cluster placement names `logs/placement.log`.
A restarted listener appends to the same named log, keeping its earlier output.

Beside every process's log, `logs/` in `CAPTURE_WORK` keeps the values the stream decides, which a comparison of a run's fixtures with the committed ones checks.
`stored-forward.<row>.json` is what `nats stream get` read of each stored forward that a capture's state removes with `nats stream rmm`, kept before the removal: its sequence, its subject and, in its data, its dedupe key.
`<id>.claim-watch.log` holds every record of the claim key of `404-lapsed-gone` and of `404-lapsed-unresponsive` that a watch the script starts before the request printed, the gone holder's watch before its session is deleted: `nats sub '$KV.envoy_roles.<key>' --stream KV_envoy_roles --last`, whose output gives each record's stream sequence, which is its revision, above the record's value, which names its holder.
The script sends the request once the watch has printed its first record, and stops the watch once it has printed whole the record of the `claim_revision` the answer names, or of a later revision.

Each fixture's `base` is the checkout's `git rev-parse HEAD`, its `command` the script's command
line (`capture.sh <listener commit> [<answer id>...]`, with the commit in full), and its `run` the
value of `CAPTURE_RUN`. The capture program and the notify test binary are built from the
checkout's `packages/daemon`, whose `go.mod` replaces `github.com/sjawhar/envoy` with `../envoy`,
and the listener test binary from its `packages/envoy`, so the script refuses to start, before it
builds anything, when `git status` shows a change under `packages/daemon` or `packages/envoy`:
`base` would then not be the code that sent the request. It does not count a fixture of this
directory (`<id>.json`, `<id>.request.json.gz`), which a run writes and no binary is built from, so
a command can follow another, or a failed one, in the same checkout.

Before each capture the script removes that answer's fixture and gzipped body from this
directory, the committed ones included, so a capture that writes no fixture leaves none to judge.
Each fixture it writes there must name that answer id and the status the id opens with
(`404-lapsed-gone`, 404).
It is also judged by the tests that read it, each test binary run from its package's directory,
as `go test` runs it, with `-test.v`, its output in `logs/<id>.judged.log` in `CAPTURE_WORK`:

- the notify package's test binary, built from the checkout, runs
  `-test.run '^(TestPublishSendsTheCapturedRequest|TestPublishAnswersTheHolderTheListenerForwardedTo)$/^<id>$'`;
- for `403-reserved-key`, the test binary of `packages/envoy/cmd/listener`, built from the same
  checkout, then runs `-test.run '^TestCallerKeyReservedKeyAnswerIsTheCapturedFixture$'`.

The fixture passes only where each binary exits 0 and prints the `--- PASS` line of each test and
of each subtest of the id, so a test renamed, or an id with no subtest, as an answer
`capturedAnswerRules` does not hold, fails it.
The two notify tests check the request the fixture saved and how `Publish` or `PublishKept`
reads its answer, as the rule's `reading` says; neither holds the fixture to its rule's listener,
status, `fields` or `errorHas`, which `TestTheSizeAnswerFixturesCannotStandInForEachOther` alone
reads, for the two size answers.
The script's separate status check and those behavioral tests must all pass.
The script exits 0 when every fixture passed; 1 when one did not, a capture wrote none, or the
relay-room search met an answer it cannot use (below), after it has written every fixture it could
(a listener that answers `400-forward-refused`, an answer the list does not hold, is one); 2 when
it refuses to start: no listener commit, no `CAPTURE_RUN`, or a change under `packages/daemon` or
`packages/envoy`; and, when a step of the run fails, such as a server that does not start within
its bound, 1 where the script stops the run itself, else the status of the command that failed.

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
never in this directory.
That directory's `inputs.tsv` records each row and requested task size before publishing;
`answers.tsv` records its returned status and request-body SHA-256.
`boundary.tsv` names the adjacent sizes, their raw probe directories and the fresh final row.
Retain this directory and the process logs as capture evidence.
Only the two final JSON fixtures and their gzipped request bodies are written into this directory.
The existing Bazel `notify_test` data glob includes both JSON fixtures and gzipped bodies.

Before committing a run's fixtures, run these separately from `packages/daemon`:

```sh
go test -count=1 -v -run '^TestPublishSendsTheCapturedRequest$' ./internal/notify/
go test -count=1 -v -run '^TestPublishAnswersTheHolderTheListenerForwardedTo$' ./internal/notify/
go test -count=1 -v -run '^TestTheSizeAnswerFixturesCannotStandInForEachOther$' ./internal/notify/
```

and, for `403-reserved-key`, this from the repository root:

```sh
go -C packages/envoy test -count=1 -race -v -run '^TestCallerKeyReservedKeyAnswerIsTheCapturedFixture$' ./cmd/listener/
```

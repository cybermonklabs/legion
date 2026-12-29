# Envoy client

Shared HTTP transport, tool contract, inbound delivery renderer, and consumer delivery for Envoy
hosts. pi-envoy and claude-envoy consume these modules rather than maintaining host-specific
envelope parsers.

This package has no release of its own, so it takes no changelog entries. `CHANGELOG.md` is history.

## Session answers

`@legion/envoy-client/session-answers` owns the 72-hour window and the capped rendering used by Claude Code's answers hook.
Oh My Pi reads answers on demand with `dispatch answers`.
`renderSessionAnswers(items, options)` returns `{ text, shown }`: the list text, or undefined
when nothing renders, and the kind/id identities of the items actually printed.
`sessionAnswersWithinWindow` filters source items, `sessionAnswersWindow` supplies their comparison
words and window start, and `decodeSessionAnswerWord` reads a serialized word's identity and time.

`readSessionAnswers({ includeSnapshot: true, … })` also returns a `SessionAnswersSnapshot` with
the source items, render options and actual shown identities.
An explicit omission at a cut has an empty snapshot that keeps that cut and shows no identities.
Hosts can remove Stop-withdrawn message ids locally without changing ordinary history reads or
the shared answer cache.

## Turn-end stale-ask reminder

`src/stale-asks.ts` (`@legion/envoy-client/stale-asks`) decides the turn-end reminder of a session's old open asks for the three host adapters, the Envoy plugins of Oh My Pi, Claude Code and Codex CLI: each reads its session's open asks (`GET /api/v1/asks/open?author_session=<id>`) when a main agent's turn ends, and `evaluateStaleAsks` answers whether to continue that turn once, with what prompt, and what the session's ledger holds next.
It makes no request and reads no clock: the host passes the snapshot, the ledger and its time.
An open ask is old at 24 hours (`DEFAULT_STALE_ASK_SECONDS`); `ENVOY_STALE_ASK_HOURS` sets that age in hours, at least one second once floored, `0` turns the check off, and an unset, empty or unreadable value reads as the default (`staleAskThresholdSeconds`).
An old ask is due unless a reminder named it less than that same span before the snapshot's `as_of` (the host's time where `as_of` is unreadable), so one left open because its facts still hold is named again one span later and not at every turn's end.
The prompt lists the due asks and then the session's other open asks, each oldest first, with its age, kind, whom it waits on, owner, question head, id and link, and ends with the instructions for the cases its due asks are in: a question (check its facts, rewrite it with `dispatch edit-ask`, close it with `dispatch resolve-ask` or leave it open), an approval request (which Dispatch refuses to reword, so its instructions never name that command, and which `dispatch request-approval` hands back), a person's reply (answered in the ask's thread first), and an approval request a newer version moved (handed back by `dispatch request-approval`, never by a reply); a Codex prompt adds how to run those commands through the `envoy` MCP server's `dispatch` tool.
It lists at most 20 asks in at most 8,000 characters, with the owner cut to 80 characters and the question to its first line of 120 (`sanitizeAskQuestionHead`, the rule of Oh My Pi's run-end self-check), and the header, the instructions and the overflow line are reserved first, so the line that does not fit ends the list and one `+N more` line counts the rest and names `dispatch open-asks`.
Claude Code and Codex keep the ledger in `stale-asks.json` in the directory the host passes for its session (`readStaleAskLedger` and `writeStaleAskLedger`, which makes that directory owner-only and writes through `writeAtomically`), while Oh My Pi keeps it in the session transcript (`STALE_ASKS_PROMPTED_ENTRY`, `packages/pi-envoy/src/stale-asks-stop.ts`): each ask id and the time a reminder last named it, stamped only for a due ask the prompt listed and pruned to the asks the snapshot holds, and a missing or malformed ledger reads as empty.

## Session mail host

`openSessionMailHost` in `src/host/session-mail-host.ts` adapts the native library to the shared delivery and record rules.
It is not enabled or exported by the package yet.
The plugin supplies `SessionMailHarness`, and routes the path controller's notices to the returned `tellPath` method on the same open host.
The controller and library can report one outage; the host shows its silence once, and its recovery once each of them has reported the end.
Its saved list, unanswered changes and owed notices survive a restart through host records.

The plugin keeps these rules, which the types do not show:

- `identity` is saved with each line and message, so that the plugin's store finds it after a crash.
- `subject` is the verified subject on which the message was published, a subagent's own address too.
- `isDaemonInstruction` comes from the verified origin alone, never from the words, the sender or the source.
- `show`: `effect` resolves once the message is durable in the conversation.
  It rejects with `NeverShownError` where it never can be, and the host then refuses the message for good.
- `note` stops no turn.
- `takeBack`: `taken` is out of the harness's queue and unseen, `seen` is in the conversation, and `not-known` can still come.
- `accept` asks Dispatch until it answers or `signal` is aborted.
  An attempt that this session took before is `taken`, also where an earlier process or another copy asked for it.
  `card` means that another take stands: the message shows, and nothing of it runs.
- `carryOut` awaits `begin` right before a command starts.
  Where `begin` rejects, nothing starts, and `effect` rejects with the same error.
- `mayHaveSeen` also counts a step that has no saved end.
- `wasRead` is true on Claude Code only for a row that a request carried.
- `mailTimes` gives times at which a call went out, so that none is too late.
- `startsFirst` is true only on an empty conversation, when this program starts the session's id for the first time.
- `record` is `gone-beside-native-lines` if the record is missing although the conversation has a line that came by native.
- `endedHere` names only the replaced sessions that this process ended itself: a process that is gone may have shown mail of any other.
- No subagent may send before `firstList` resolves.
- The plugin hands what `change` returns to the library.
- The plugin calls `releaseRole` right before the library's `release`, and `claimRole` right before its `want` or `take`.
  The library's notices do not name a claim, and the answer to a release can end a silence after the role was claimed again.
  So after a new claim the end of a silence that was told is shown only once the role is held.
- For each role the library tells `silent` and `answers` in turn, and never the same one twice.
  It tells no new `silent` where a role is claimed again during the same silence.

## Running the suite

`bun run test` runs two `bun test` commands, each with the row-deadline preload (which
`bunfig.toml` loads for every `bun test` here) and one
`--timeout`, the command's guard: 45000 ms for the first, and 120000 ms for the second, which runs
the two files whose rows take far longer than the rest once they set no guard of their own
(`broker-credential-signins.test.ts` and `dispatch-write-outcomes.test.ts`); the first runs every
other file. A wait of
`@legion/test-fixtures/wait` (`until`, `settled`, `span`) ends before its declared guard, with a
failure that names what it waited for, and it cannot infer a row's own timeout argument; the
command supplies that guard by default.
For a shared wait in a row that keeps a guard of its own (`test`'s third argument), declare that
same value with `useRowGuard` (`@legion/test-fixtures/deadline`), so the wait ends before that
guard instead.
A row on Bun's fake clock calls `turnsUntil(what, done, { state, each, turn })` from
`@legion/test-fixtures/fake-clock`. The wait takes no duration and ends at the row's deadline,
read in real time while the fake clock stands still.
No row's own guard is shorter than a shared wait inside it. Each says why beside its number.

The Bun process that `src/__tests__/process-group.test.ts` starts runs its shared wait outside
`bun test`, so the row passes it one absolute deadline: `LEGION_PROOF_DEADLINE_MS`, the epoch
milliseconds at which the row's remaining budget ends (`Date.now() + timeLeft()`).

Bun reads the guard from the command line alone.
`bunfig.toml` has no `[test] timeout` key, a preload that calls `jest.setTimeout` governs the first test file of a run only, and `BUN_TEST_TIMEOUT` is not read, each of the three measured on Bun 1.4.4.
So a bare `bun test <file>` here has the command-line guard of Bun's 5,000 ms default. Bun kills each row at that guard, except in the files that call `setDefaultTimeout(HANG_GUARD_MS)`, whose rows it kills at 120,000 ms. A row's shared waits end at the row's start plus the command-line guard less the shared wait's margin, in those files too (`bunfig.toml` preloads the row-deadline marks).
For the whole local suite, run `bun run test`.

In Bazel, `//packages/envoy-client:bun_test_dispatch_io` covers the raw Dispatch
API over HTTP and the subprocess cases of `dispatch-bin.test.ts`,
`dispatch-delivery-rank.test.ts` and `dispatch-next-issue.test.ts`.
`:bun_test_dispatch_config_cli` and `:bun_test_dispatch_config_shapes` each run one
config subprocess file under its own 60-second limit, so neither file's process starts
count against the other's deadline or against `:bun_test_dispatch_io`'s.
These three targets start the declared `dispatch_cli_bundle` (`test/dispatch-entry.ts`),
which Bazel builds once from `bin/dispatch.ts`, with the same Bun executable in each child.
One case of `dispatch-delivery-rank.test.ts` starts the source entry, as
`bun packages/envoy-client/bin/dispatch.ts` runs from a checkout. Apart from that case,
no child transpiles the client's sources again.
Other targets start `bin/dispatch.ts`: `:bun_test_dispatch_proxy`
(`dispatch-job-result.test.ts`), `:bun_test_dispatch_subcommands`
(`results-reading-one-line.test.ts`), the three `entry_` parts of
`:bun_test_dispatch_cli`, the targets of `dispatch-proxy-process.test.ts`, and
15 stack lanes: the three `:bun_test_ci_report*` targets,
the three `:bun_test_ci_results*` targets, `:bun_test_ci_result_refusal_log`, and the
eight lanes whose test runs the CLI through `test/dispatch-cli-live.ts`
(`comment_mention`, `design_gate_advice`, `followers`, `issue_blocker`,
`moved_approval_advice`, `result_role`, `retired_document_read` and
`typed_block_insert`). In `BUILD.bazel`, the `bin/dispatch.ts` entry of
`_RUNTIME_READS` names each test file and test helper in this package that starts
it under Bazel. Targets in other packages take the CLI through the public
`:dispatch_cli` filegroup.
`:bun_test_dispatch_subcommands` runs focused command cases such as artifact uploads
and historical reads.
`:bun_test_device_login` runs the device sign-in and cross-process credential refresh tests.
`:bun_test_dispatch_cli` and `:bun_test_dispatch_proxy_process` each run part of
one test file, `dispatch-cli.test.ts` and `dispatch-proxy-process.test.ts`.
The targets that `envoy_bun_test_parts` names after them in `BUILD.bazel` run the
file's other rows, so running a whole file takes them all.

A row that reads one of the client's own timers without reading a clock takes one of three ways:
Bun's fake clock (`jest.useFakeTimers()`, which holds `AbortSignal.timeout` as well), which the row
moves; a hold of the timer (`@legion/test-fixtures/held-deadlines`,
`DispatchWriteRetry.armSilence`), which the row ends; or, for a NATS dial whose bound the row ends
itself, a clock the row drives (`NatsDialClock`, `src/__tests__/driven-dial-clock.ts`), which holds
each wait and bound of `connectNats` until the row ends it, with nats.js's own timers held until the
row runs them (`src/__tests__/held-nats-timers.ts`) and the timers nats.js's own code armed and ran
read from `@legion/test-fixtures/timer-record`. Sockets and child processes run beside the fake
clock, on turns of the event loop. A row whose verdict reads a time moves the clock only while the
code waits on a timer and no socket is read, since a fake clock moved while a socket is read runs
ahead of it: the relay socket's rows once the relay has set its wait (`listener-relay.test.ts`),
`nats-handshake.test.ts`'s silent server once the server holds the dial's connection, and
`nats-redial.test.ts`'s outage to the next timer due, only while each connection is closed, asleep
in its redial loop, or up and idle, and no trade is in flight. A row that bounds the work of a scan
reads the scan's own count of what it read (`fenceColonsReads`, `trailingPunctuationReads`).

## Inbound delivery

`renderInbound(raw, sessionID, subject?)` accepts an additive Envoy envelope and returns a TOON
block with recognized routing and delivery fields. The renderer includes `to` only for a direct
message to the reader, formats sender identity and reply metadata, renders structured payloads
once as `message`, and marks unknown sources or fields with `unrecognised`.

A payload the TOON encoder cannot lay out is shown as the text its sender sent, under `message`:
one nested deeper than the encoder's recursion reaches, and one whose layout passes the card's
bound, as an array chain 1,400 levels deep does from a 3 KB frame. A Dispatch event is shown under
`dispatch` as the card's `dispatch` block written as JSON text - the owner, type, actor, relation
and payload or compact record the card lays out from the event `readDispatchPayload` read, with a
body read whole in place of the part the frame carried - never as the frame's payload, so a key
the reader drops reaches no card; an event too deep to write as JSON, or whose
text still passes the bound, shows its owner, its type, a targeted post's `attempt`, id and
`edited_at`, its actor's `kind` and `id`, the
`act` of the agent or token that acted for its person (`act: "not shown"` for an act
`ActorActSchema` does not read) and a session's `service`, the verified service token that made
the write (`service: "not shown"` when it is no string), no other key of the actor, and the
reason, held to the bound too. When even that passes it, the card drops its other fields (they
repeat the issue key) and keeps the owner, the type, the actor and the reason; when those pass it,
it drops the owner (a document's owner is read from a topic: the one the host names, or the
frame's own) and keeps the type, the actor and the reason - the type and the actor are bytes of
the frame, the reason is short, and the bound is at least twice the frame; and the reason alone is
the last answer. Each is held to the bound. The
bound is
`INBOUND_CARD_MAX_BYTES` (1 MiB, the hub's largest frame), or twice the text the card lays out
(its frame and a body read whole) when that is more, so a comment Dispatch's API gives whole
still lays out whole. The result's `payloadShownAsText` says which. Each host logs that once,
with the message id, and takes the frame: a throw out of the renderer would fail every delivery
of it. A payload that is text already is never held to the bound; its frame bounds it.

Malformed input is safe: a non-JSON frame becomes a TOON block naming its topic and an
`unrecognised` parse failure. Dispatch envelopes
(`source: "dispatch"`) render through the same TOON path as every other source, nesting the
parsed event under `dispatch` as a block, but for a `subscription.removed` or follower event that names the reader, which is
one plain sentence. The block's `owner` is the issue key, else `PROJECT / slug` from a
document topic, else the artifact id; an event with none of those, as a direct message, has no
`owner`. The block has `type`, `attempt` where the frame carries a delivery request (the number of
that request), `actor`, and `relation` where the card says why it reached the
session, and in place of `payload` a compact record where the card has one (an ask's `question`,
a reply on an ask with its `comment` id, `edited_at` where it was edited, `question`,
`reply` and `state`, a human edit's `edit`) - with `payload` typed per event type. The card's `payload`
leaves out each field that states nothing (`null`, `""`, `false`,
`[]`, or an object left empty; a list keeps every item), each field that repeats the card
(`issue_key`, an `author` or `actor` each of whose fields is the event's `actor`'s, a `target`
naming this session on a card whose `to:` names it, a `created_at` less than a second from the
time Envoy issued the card, whose `at` is that time cut to the second, and a comment's
`thread_root_id` and `answers` equal to its `reply_to`), and Dispatch's own outbox and client
bookkeeping (`deliveries`, `thread_logins`, `references_changed*`, `mentions_decide_routes`,
`suppress*`, an issue's board `rank`). A `check.state_changed` that names one check leaves out
`checks`, the head's whole set of checks, which the Legion daemon keeps each head's set from; the
set form, which names no check, keeps it. A field whose value is the fact even when empty stays as
written: each field an update's `changed` names, a present `suggestion`, and a present `forced`.
A session actor's `origin` keeps only its `session_title`, and an event on no issue and no
document, as a direct message is, prints no `owner`. A payload whose shape disagrees with its
event type's schema keeps its raw parsed fields under `dispatch.payload`, under the same rules, but a `subscription.removed` or follower event with such a payload is skipped. A frame from which `readDispatchPayload` reads no event shows no `dispatch` block, and marks `unrecognised: payload`. A dispatch envelope with no payload at
all falls back to the same `summary` field every other source gets and marks `unrecognised:
payload`. On a `notifications.dispatch.*` owner topic the
renderer skips the events Dispatch marks `quiet` before a host can steer or record them in its inbox, as well as, on any topic, events whose actor is the reader's own session
and `subscription.removed` and follower events that name another session. Dispatch's form of one session's agent
subject, `notifications.dispatch.agent.<project>.<session id>`, is a per-session form
(`perSessionForm`), not an owner topic: it carries that session's own copies, so the renderer shows
their quiet events as it does on `notifications.agent.<session id>`; it skips a quiet event on
another session's Dispatch form as on an owner topic. A Legion controller's
renderer skips none of them. It does not skip on `notify`,
which answers whether to wake the owner's route and is false for every event whose actor is an agent but a `child.*` one: a
session that subscribed to an issue's topic subscribed for exactly that activity. A frame with no
`quiet` was published before Dispatch stated it and is judged by `notify`, so a frame from the 72
hours the stream still holds shows no receipts.

`lostAnswerNotice` (`@legion/envoy-client/lost-answer`) writes what a host tells its session when no
try of an answer to a direct post, or to a message outside an issue, is stored: the post, the
answer's text and the command that sends it. After a write that may have landed, it says to read the
conversation first.

`sendDispatchAnswer` (`@legion/envoy-client/host/dispatch-answer`) sends an answer for a host with
records and tells the session: it waits 1 s after the first failed try, doubles each wait up to one
minute, and ends when Dispatch stores the answer, refuses it for good, or the session ends. It gives
`post` the options of a client that sends one request, for `postDeliveryReply` to take. It tells of
an answer to any post of a person that is not stored (`unstoredAnswerNotice`), with the words of
`lostAnswerNotice`. After ten minutes without an accepted sign-in, `waitingAnswerNotice` says once
that the answer waits and is sent by itself. Each notice has an id made from the attempt and its
recipient, since one comment can reach a session by its own name and by a role. Where `beforeRecord`
is set, the host's `tell` ends only once the notice is on disk, because the caller records the
answer next.

## Consumer delivery

`createConsumerDelivery` (`@legion/envoy-client/consumer-delivery`) is a session's side of the
listener's relay of its durable consumer (`sessionRelays` in
`packages/envoy/cmd/listener/session_relay.go`). A
host makes one per session, subscribes its `subject` (`notifications.envoy.deliver.<session id>`)
before it registers, passes `registration()` as the registration's `delivery` field, and gives the
registration's answer to `answered`. It hands `receive` each relay message. The delivery
decodes the frame's `Envoy-*` headers (`decodeRelayFrame`), answers `received` on the frame's
reply subject before any host work, and hands the host the frames one at a time in stream order
(`ConsumerDeliveryHost.deliver`): the next waits until `deliver` returns or the host calls
`release`, `done` or `nak`. The host calls `done` once it wrote the frame, or skipped or refused
it, and `nak` when the session cannot take it; `progress` goes out every 20 s until then. A frame
whose `deliver` throws is answered `nak`, and from its third delivery the delivery ledger's
`liveFailed` shows its failure notice instead; the frame is answered `done` when that notice
reached somebody and `nak` when it did not, so a give-up nobody was told of waits on the stream
for whoever takes the session next. A frame on the session's own subjects needs no follow: its
agent subject in either form, and each per-session form whose `perSessionForm` names
the session (Dispatch's form, the merge-state form, the broker's wake and the notice). A frame the
ledger holds, one on a subject no followed topic matches, one on a per-session form that names
another session or none, whatever the follows cover, and one stored before its topic was
followed (`setFollowed`) are answered `done` and never handed over. A frame delivered
before, or stored before the current epoch began, is `late`, and a host runs no side turn for it.
`beginEpoch` starts a new epoch for each new NATS connection. `resumePoint` is the stream id and
the sequence below which the session holds nothing unwritten; `snapshot` and `restore` carry it,
the follow times, the time each ended follow ended (`ended`) and the frames such a follow is owed
(`drain`) across a restart. `adoptFollows` adds listener-only topics with follow time 0 while keeping
known times; `endFollowsAt` stops later posts on a topic, while a post stored before the end still
arrives, however late it comes; `resumeFollows` cancels an end for an actual follow while keeping the
first follow time; `setFollowed` neither cancels an end nor drops an ended topic, and only `unfollow`
drops one. The `persist` option receives
changed snapshots and a notification after a durable gap confirmation becomes ready, even if that
snapshot is unchanged.
A session with no resume point of its own has its first consumer created at the first message
the stream holds on its own agent subject, and at the stream's end only when it holds none, so
a message stored for it before it registered reaches it.
A registration answer that reports a gap or names another stream, and a frame that carries
`Envoy-Gap`, call the host's `gap`. Keyless reports retain the legacy once-per-episode behavior.
A gap answered to a resume point above the consumer's start on the same stream lowers that
point to the start less one; a gap on another stream is told as `stream_recreated`.

A notice's key is the listener's own (`stream_id` and `sequence`). The client compares it and sends
it back, and reads no stream or message from it. One key can cover several losses, and messages
that leave the stream after the notice and before the session's next answer are told by no notice
of their own. So the words of a `retention_gap` say that more can be lost until the session takes
its next message. A host that supplies `durableGap` advertises `confirms_gap`; it must resolve that
callback only after the notice's conversation effect and gap record are durable.
Reports with the same key join pending work; different keys remain distinct, even at lower
sequences. Failure leaves the loss unconfirmed and eligible on its next report.
The next registration carries `confirmed_gap`, and repeats it until an answer no longer
names that loss. The following `persist` callback can request that registration; requesting it
inside `durableGap` is too early. Snapshots contain no gap-completion authority.
A host without `durableGap` confirms no loss. Its `gap` notice carries the `key` of a
loss the listener names, so it can keep from telling that loss again. Closing the consumer invalidates unfinished gap
callbacks, answers every unsettled frame `nak`, and answers every later frame `nak`.
The delivery tells the listener why each frame is refused, and measures each refusal episode. A
host names why it refuses with `nak(refusal)` and `close(refusal)`: `switch`, `shutdown`,
`claim_release`, `startup_deferral` or `other` (a `nak`'s default; `close`'s is `switch`), and a
throw from `deliver` is `busy`. Each such `nak` goes just after `refused:<class>` on each of the
frame's reply subjects: a host's own `nak`, each `nak` of `close`, and the `nak` of a throw that
comes again; the client's give-up and a frame that arrives after `close` send none. An episode
runs from the host's first refusal to the next frame the host places (it answers the frame `done`,
or its `deliver` returns without a throw, which for an async host is its promise resolving;
`release` places nothing), or to `close`. A give-up's `done`, and the `done` of a frame the host
never got, neither add to an episode nor end it. Its end writes one line to the host's `log`, and
publishes `refusal:<taken|closed>:<refused_ms>:<last_refusal_ms>:<refusals>:<classes>` on each
reply subject of the frame that ends it while the relay still awaits that frame: at the placement
for `taken`, and before the `refused:` body of the first frame `close` answers for `closed`. A
`close` that answers no frame publishes none. The times are whole milliseconds on the host's
monotonic clock (`monotonic`, `performance.now` by default), each number saturates at ten digits,
and the classes are listed once each, in that order. An owning relay that predates these bodies
ignores them; an edge's relay socket that predates them answers `publish_not_granted`, which the
socket client logs once and which leaves the socket open.
No client judges whether the stream stores a topic it registers or follows: the subjects a client
was built with can be older than the deployed stream's, which during a roll hold a newer build's
too. The listener judges each topic on a fresh read of the deployed stream's subjects, and keeps a
topic nothing captures yet in the session's row and its consumer's filter, with a warning. The one
check on a client's own compiled list is `pi-envoy`'s refusal of a deployment role topic
(`ENVOY_ROLE_TOPICS`) under no kind `STORED_TOPIC_KINDS` names.

## Durable host records

The Codex plugin keeps these records. The Oh My Pi and Claude Code plugins do not yet: each still
answers a repeated frame from the delivery ledger of the next section.

`@legion/envoy-client/host/records` defines the append-only record format and its indexed
projection. `host/identity` owns repeat matching, `host/card-correlation` puts a message's names on
its card as marks, `host/frame-identity` gives the identity that a
relay frame carries, `host/record-delivery` owns delivery ordering,
`host/follows` says whether mail is for the main conversation, `host/saved-follows` reads and writes
the records of a session's follows, and `host/legacy-takeover` imports prior host records. Storage
adapters implement `HostRecords`; they do not decide which messages are repeats.

Two processes can serve one session, such as the server and a hook. So a `follow-change` record
holds only what its process added and removed, and `savedFollows` merges the changes. Two things
replace the whole list: a takeover, and the first list that Envoy gives a session on the native
path. The `topics` of that first list's record are Envoy's list with the changes that have no answer
yet, so a topic that the agent has ended does not come back.

On the native path a session takes its mail straight from Envoy. No session is on it yet.
`host/records-native` defines what such a session must still know after a restart, and
`view.native` holds it: its topic changes without an answer, the list as Envoy last gave it with its
number in Envoy's log (`at`), the sessions that it replaced, the library's own record of projects,
and the notices that the agent has not read.

When another session replaces this one, the host writes the list of `replacedChain` as `replaces`
into a `native-session` record of the new session. It names this session and those before it, the
newest first and at most 1,000 together, each with the answer that Envoy gave for it. An answer that
comes later goes into `replaced`, and the newest one counts. Only a new session replaces another, at
its own first start. A resumed session replaces nothing.

A host writes all that the library gives in one `save` as one record, so a crash keeps the whole
step or none of it. That record is a `native-session`. Where the step changes what the session
follows, it is a `follow-change` with the step in its `native` field, so an older build still reads
the follows. `at` and `projectRecord` come back as they were given, and nothing here acts on them.
`notice-shown` says that a notice is in the conversation. `operator-replay` keeps the message id and
the time of a copy that an operator gave again.

A completion holds the time at which Envoy stored the message (`logStoredAt`) only for mail of the
session's own mailbox, and not for mail that it took over from a session that it replaced. It also
holds that time for the oldest message of the own mailbox that is still open (`oldestOpenStoredAt`),
and leaves it out where none is. `listConfirmedAt` is the time at which Envoy last confirmed the
session's own list, as the library's `status()` gives it. The library has none from a restart until
the first answer without a gap. So the newest one that any completion saved counts, and a completion
without it erases nothing. For `oldestOpenStoredAt` only the last completion counts.

`missingSince` makes one time of these facts, for this session and for each that it replaced: the
earliest of the newest handled message, the oldest open one and the confirmed list, less five
minutes. For this session alone, while the program runs, the host also gives it the two times of
`status()`: the newer `listConfirmedAt`, and `nothingMissingAt`. The second can move the result
forward, but not past the confirmed list, and it is never saved. They say nothing about the mailbox
of a replaced session, so only the times in its own entry count for that. A session that has handled
none has the time of its first connection instead. A refused message does not count as handled
there. `orEarlier` is true where the first connection or the confirmed list is not known.

A session takes over no record of another. A fork starts with a copy of the first session's entries,
so a store that keeps its records there leaves those out, and the projection refuses any that reach
it.

A `Binding` names the original recipient session and journal. A conversation effect includes
the exact entry or byte range and a receipt from that journal's current incarnation. Byte
receipts include the canonical file id, start, end and digest of the complete row. A keeper
receipt also names the launch generation and opening that saved it. Record-file prefix
confirmation is separate from transcript-row confirmation.

`createDeliveryCoordinator({records, ...})` returns `deliver({binding, identity, effect, ...})`.
Each delivery has two promises: `admitted` releases the next harness handoff, and `effect`
settles only after the effect and completion record are durable. Concurrent copies join the
same handling. A later attempt waits for the outcome of the first one, and is admitted
meanwhile, so it holds up no other message. A read, lookup, append or confirmation outage leaves
handling pending rather than throwing into the relay's three-failure path. The relay continues
progress while it waits.

A command starts through `begin(text)`, which `effect` gets, or through `withStart`'s `reserve`. It
reads the records again, saves the start, and rejects with a `StartRefusedError` where a copy of the
message has started or a Stop took this one back (`isTakenBack`). `takeBack(work)` is what a host's
Stop asks for each message: `true` means that no start was saved, and that none is from then on.

`recordsOutage({show, stopping})` is the one line that a host shows its agent while the records do
not answer: after more than a minute, only where a message waits or a start cannot open the
records, once for each outage, and once more when they answer again.

Adapters return `found`, `absent` or `unavailable` when reading records and looking up a
conversation row. Only a complete successful search proves absence. An initialized missing
file, corruption or unsupported required record is unavailable, not a fresh store.
`findRow` finds the line of the message itself, and `findRepeat` any line that makes a new copy a
repeat, such as the line of an earlier attempt. `confirmRow` proves that exact row is durable before a recovered
effect suppresses a delivery. A committed completion remains handled even when a later rewind
removes its row from the conversation.

The projection retains records for the conversation's lifetime without count eviction.
`repeats` in `host/identity` decides whether a copy is a repeat, from the names that `namesOf` gives.
Source-bound event ids identify copies across delivery routes. A session publication also
matches its sender and exact words, of which a record holds the SHA-256 alone. A person's exact attempt includes resource id, recipient,
attempt and text version; older text does not reappear after a newer version was handled, except
after a crash between the newer text's line and its record: a line cannot say which text is older. The mode is
no part of it, since Dispatch can send one attempt again in another mode. It counts only where the
attempt was passed over: nobody saw it and it started nothing, so a copy in another mode shows.
An identity of a comment says `direct` where the comment is a direct post, which a host handles as
a message, and not a mention.
A different attempt with the same eligible key is suppressed for 72 hours after a shown effect
or answered side question, unless its words were corrected since. A durably started or answered command never launches again, and no
other copy of its message does, whatever its words, mode, attempt or recipient.
Refused, withdrawn, failed and passed-over deliveries record no shown effect. A `withdrawn` one says
`knownToDispatch` where Dispatch itself told of the withdrawal, so no later start asks about it.

`createRecordProjection(binding)` incrementally reads committed suffixes. Its `prepare(batch)`
validates a batch without exposing it; the adapter writes and confirms the bytes before
calling the prepared batch's `commit()`. Optional unknown fields and record kinds retain their
original bytes. Required unknown semantics stop handling. A build that adds an outcome, a mode or a
follow operation gives that record the next `format`: an older build cannot read a new value in the
format that it knows, and stops, also where the record says `required: false`.

At startup, `computeLegacyTakeover` makes the records of confirmed legacy cards, exact person takes,
command states and follows, and the host adds the relay position that it had saved. Acceptance alone
does not prove that a person had a turn.
A detected older-writer change after rollback triggers takeover again and replaces the
follow list.

Records with `capability: "unconfirmed-host"` are for a Pi host without both confirmation APIs. They
use the same record format and matcher, but a normal write is not a durable receipt. A host selects
its capability once, at startup, and one that has both APIs never falls back after a storage failure.

`@legion/envoy-client/test/host-records-conformance` supplies the shared adapter suite. An adapter
whose records are files also runs its cases for file mutation, a torn tail and a killed owner.
Its deterministic entry fixture tests policy only.

## The delivery ledger

`createDeliveryLedger` (`@legion/envoy-client/delivery-ledger`) is what keeps a frame from being
shown twice: the session's consumer redelivers everything it has not acknowledged, and the ledger
holds what the host already wrote. A
host makes one per session process and hands it its live path's `createDeliveryDedupe`, the
listener client and callbacks (`DeliveryLedgerHost`): the session id, the followed subjects, how
to show a failure notice and a one-time notice, and how to
persist a change. Role forwards reach a session as stored copies on its own subject, so they go
through the ledger like any other frame.

The ledger holds the identity of each frame the session finished with (its `event_id`, and its
`dedupe_key` when that names its event, `ledgerIdentity`), each expiring 72 hours after it
was recorded, at most 20,000, the oldest dropped first. A host calls
`recordDelivered` once it wrote the frame to the session's record, before it settles the
claim, and drops a frame `delivered` finds. A `createDeliveryDedupe` claim is settled (`settle()`)
once the host is done with the frame, shown or not, or released as before; until then `pending()`
reads it true. A host that hands a frame, or a failure notice,
on without having
written it yet (Oh My Pi holds a card sent mid-turn until the turn takes it) claims the frame and
answers `queued`: nothing is recorded, so a process that
ends first is sent it again after the restart, until the host calls `recordDelivered` and settles the
claim once written. `recordDeliveredFor(sessionID, frame)` records the same way for the session a
frame was delivered in while the host shuts down: it writes while the host's optional
`writeSessionID()` still names that session, once `sessionID()` already answers none, and the
ledger holds the frame from the call on (Oh My Pi records every BTW's event id so, before its side
turn and before any reply is posted). It answers whether the write that keeps the record reached
the host, so a caller told `false` - the host moved while the write waited behind the writes
before it, or the write failed - reports the loss rather than settling the frame in silence.

The state holds the topics the session follows, so a host can follow them again after the
listener reaped its interests, and the person's unfollows whose release the listener has not
confirmed: `followedChanged(unfollowed)` records them, and `released(topics)` or a follow again
forgets them.
A resume releases such a topic by `releasedOnResume(entry, state, followedNow)` rather than follow
it from the listener's entry.
An older client ignores the added `unfollowed` field.
`restore(snapshot)` loads what a host persisted, dropping expired ledger entries and keeping the
state at any age. A write carries the state only when it changed. A frame the host fails to show is answered `nak` and sent again, and
on its third delivery the host shows a notice naming it instead (`showFailureNotice`); a host whose
delivery path failed a frame outside the relay calls `liveFailed(sessionID, envelope, error)`,
which shows that notice at once, to the session the frame was addressed to and to no other: a
frame that failed because the host moved on names a session that is closed here now, and nothing
is shown or recorded for it then. It answers whether the frame was reported, so the relay settles
a give-up nobody was told of with `nak` rather than acking a message that then exists nowhere; a
notice shown to the session it names is reported even where the host moved before it resolved,
and only its record waits for a host that is still on that session. `failureNoticeFields` words
that card, and
`envoyNoticeText` renders a notice's fields under `envoy:` in TOON, so a sender's summary that
holds a newline stays inside its own field. Work started for one session stops, writing nothing, once
`sessionID()` names another.

The host policy both plugins share sits in `@legion/envoy-client/stream-topics`, so each host keeps
only how it shows a card, how it warns, and how it persists. `replayFollowedSubjects(
ownAgentSubject, topics, heldForRole?)` is what a host's `followedSubjects()` answers, which is
what a restart follows again: its own agent subject and every topic it follows but a role lane, a
subject it holds for a role, and a topic reaching a private stream subject.
`reachesPrivateStreamSubject(ownAgentSubject, topic, roles?)` is the listener's own rule,
`privateStreamSubjects` and `ReachesPrivateStreamSubject` in
`packages/envoy/internal/bus/stream.go`, which a host's registration applies too; `roles` names
the controller roles the session holds.
A session holding a project's controller role registers that project's lane, since its consumer
is the only way the notice reaches it (`controllerNoticeRole` names the role a lane is for).
`rememberedTopics(topics)` is what a restore follows again from a persisted state: every subject
but agent subjects and role lanes.
`registrationTopics(ownAgentSubject, followed, roles?)` is what every registration carries: the
session's own agent subject and every followed topic but one reaching a private stream subject.
It leaves out no topic for being outside the stream subjects this build was compiled with, and
`expandSubscriptionTopics` (`@legion/envoy-client/transport`) carries the base of every `<base>.>`
it expands for the same reason. For a topic no deployed stream subject captures yet, the listener
answers a warning in the words of `@legion/contracts`'s `uncapturedTopicWarning`, which
`packages/contracts/scripts/gen-go.ts` emits as `listenerwire.UncapturedTopicWarning`. A host's
subscribe tool shows its caller the listener's warnings through
`warningsForNamedTopics(answer, named)`: every warning but the uncaptured-topic warning of a
topic the caller did not name in this call, such as the base a named `X.>` adds or another topic
the session follows. That topic stays registered, and the listener still logs its warning. The
function reads a warning as the uncaptured-topic warning only when it is the exact text
`uncapturedTopicWarning` builds for its topic and the answer's `session_id`. A host registers on
every subscribe call, so a caller that names a followed topic again is shown its warning again.

## Role mail

`RoleMail` (`src/native/role-mail.ts`) holds the roles of one session in one process.
No host uses it yet.
`openRoleMail` (`src/native/role-links.ts`) gives it the NATS `RoleWire`.
The host supplies its session id, process id, host callbacks, logger, presence callback and sign-in function.
It throws for a session id that no native session can have, since no later dial cures that.
`RoleLinks` can also be constructed separately: pass it as `wire`, pass `links.capabilities` to the mail's `capabilities` option, and call `links.start(mail)` once.
`capabilities()` returns the capabilities of the presence last written on the connection.
It is empty until that first write, and a change to the presence callback alone does not change it.

`brokerSignIn` (`src/native/broker-sign-in.ts`) builds the sign-in function from the environment, the session, the server addresses and a connection name.
It trades through the package's shared broker client; a host with a client of its own gives that client's `NatsTokenFunctions` as `tokens`.
Each connection gets a `brokerNatsCredential` of its own, which takes only tokens that state the rights the connection was made with.
Those rights are the token answer supplied by the broker, not decoded from the access token.
File credentials state no role rights and leave all mail with the listener.
The host must have a native-session NATS grant that permits heartbeats and the context-bound role and catchup reply subjects.
No plugin starts this wire automatically.

A custom sign-in returns `SignedIn`: `connection`, `rights`, `current()` and `follow(changed)`.
`current()` must be false if the rights changed during the dial.
`follow` starts credential renewal and reports a change of rights; its returned function stops that work.
The wire owns and closes each supplied connection.
The old connection keeps heartbeats while a replacement waits, and redials only with a token of its own rights until the replacement stands.
The host ends role mail with `close(withinMs)` or `crash()`, not by releasing every wanted role.

The host names a role with its project.
`want` takes a role that nobody live has, and `take` takes one by force from the holder whose epoch `holder` gave.
A session in which a process goes on names its last session as `previous` in its first `want`, since that one still counts as live and holds the role.
The library names it in each claim until the role is held, and never after that.
`holder` asks the service each time, and says `not-known` when 5 seconds bring no answer.
A host that wants a role by force asks `holder` first, asks it again after `not-known`, and calls `take` only where the holder is somebody else.
Once it hears `not-allowed`, that wish has ended.
`release` lets a role go once the host has answered its open calls and the service their receipts, or after 10 seconds.
These 10 seconds start again where a late claim gives the session the role anew, since its receipts must go first.
It answers `taken` once that release is through and the session cannot have the role by it any more, also where the host has asked for the role again meanwhile, and `going-on` where 11 seconds, or the program's end before that, do not bring it.
Of two calls of `release` the last one's mode counts, also for a release that goes again and for a role that a late claim gives.
A `want` or a `take` before the release can have reached the service keeps the role, so none of its messages comes again.
`close(withinMs)` ends the program's part within that time, 10 seconds where the host names none.
It releases only a role that the host has let go before, and that release waits no longer than the end leaves it.
No claim goes out after it. Where something is owed or let go, and the library is not sure who has the role,
it asks, so that what the host has handled still gets its receipt.
The host's open calls have all of it but the last second, or about 40% of a shorter time, and then their receipts go.
The end of the session's presence always keeps a share, since a start that comes while the last program still counts as live hears `pending` for its own roles.
A `want` for a role that the session holds already gives no word, so the host keeps the last word itself.
One for a role that the host has let go, before its release went out, gives `held` at once.
After the word `lost`, the library claims the role only when the host asks for it again.
Where the host had asked again before that word came, that claim goes on.

The library calls `RoleHost.give` with one item of a role, whose `kind` says what it is: a message (`copy`, with its decoded `envelope`), or the word that messages of the role expired or can have been lost, and when (`gap`).
The calls of a role start in stored order, and at most 16 of them are open.
The host answers each one through `answer`, once:

| Answer | When the host gives it | What the library does |
| --- | --- | --- |
| `handled` | Its own record is durable | Confirms the message |
| `handled-before` | Its record already says so | Confirms the message |
| `never` | No session can ever take the message, and its record says so | Refuses it as `host_refused`, so that its sender hears of it |
| `{ never: case }` | The host may not run this agent instruction | Refuses it as `agent_input_refused` with that case |
| `not-now` | It has not shown the item and will not | Gives it again after 5 seconds, and each later one after it |

The host supplies no refusal text or other reason.
It records a refusal as a refusal, not as handled, so that after a restart it answers `never` again.
`RoleMailOptions.capabilities` is required: it returns the `capabilities` of the presence that the wire wrote last.
The library refuses a message as `host_refused`, without calling the host, when its payload's `delivery.mode` cannot be read or is not among those capabilities.
A payload with no delivery request needs no capability.

A `give` that throws, or whose promise fails before an answer, counts as `not-now`, and the library logs the error with the role, once until that item is through or the role is lost.
An error that comes after the answer is logged each time.

A gap cannot be refused, so the type of its `answer` has no `never`.
One that comes all the same counts as `not-now`: the gap comes again until the host has saved it, the role's later items wait behind it, and one error in the log says so.

Two rules are the host's:

- It never shows an item before an earlier one of the role that is open or that it put off.
  So with a `not-now` it answers `not-now` for every later one that is open too, and it takes items back from its queue from the end.
  What it is given after that is a fresh start.

- It drops what it has not shown of a role once `tell` says that the role is lost, pending or not allowed, and answers `not-now` for it.

`tell` gives each word at the moment at which the library knows it, also beside open calls:

| Word | Meaning |
| --- | --- |
| `held`, `pending`, `lost`, `not-allowed` | Whether the session has the role. `pending` means that another process of the session still counts as live. `lost` names the holder where the service says it within 5 seconds, and comes again where the library then hears of another one |
| `newer` | A message waits whose `format` only a newer release can read. It stays in the mailbox |
| `unreadable` | One message in a known format could not be read and is refused. Each such message is told once during a hold, with the role and its id (`copy`) and no message content |
| `silent` | For two minutes the role has had no connection, or one of its calls has had no definite answer, whatever the other calls have |
| `answers` | After `silent`: neither is so any more |

`tellSession` does the same for the heartbeat, a lost connection included: `presence-silent`, `presence-answers`, and `presence-refused` with the service's code.
Where the service refuses the end of the presence, the close goes on, and one line in the log says that the session can look alive for 300 seconds.
`presence-unfit` names an invalid session or process identity, and presence waits until the host supplies one that fits.
The library fits the other presence text, including title, tmux place and directory: controls become spaces, broken characters are replaced, and long text is cut at a whole UTF-8 character.
One log line names each changed field and its original byte length, never its text.
None of these ends a role.
Its word `no-rights` means that the session's sign-in states no rights: the library makes no call for a role, and the session's mail stays with the listener.
The host hears it once, and the roles go on by themselves as soon as a renewed token states rights.

## NATS connection

`natsConnectionOptions({ servers, name, credential })` (`@legion/envoy-client/nats-connection`) is
the nats.js `connect` options every session plugin dials with: the credential `natsAuthOptions`
builds from the resolved `NatsCredential` (`src/nats-auth.ts`, which the package does not export, so
a plugin dials only with these options), a dial timeout of 10 s (`NATS_DIAL_TIMEOUT_MS`),
reconnecting forever (2 s apart for a seed or no credential), and a ping every 10 s
(`NATS_PING_INTERVAL_MS`) with the connection dropped on the tick that finds two pings unanswered
(`NATS_MAX_PINGS_OUT`). So a
path that freezes without closing is left within 30 s and redialed at once, and a session is back
within 42 s when that redial also hangs for its 10 s timeout and the 2 s wait (a broker-token
session lost less than a minute after its last dial: within 50 s); nats.js's
default 120 s interval left a frozen path for up to 6 minutes. A session that presents its broker
token never gives up over a refused credential, and redials on `brokerRedialDelays` instead of
2 s apart: at once when it loses a connection that lived a minute or more past its last dial,
then after waits drawn anew between half and all of 4 s, 8 s, 16 s, then 20 s for good
(`brokerRedialWaitBounds`), so a hub that refuses every session at once is asked again about 73
times a second by 1,100 of them rather than 550, and each one's next redial comes within 20 s of
the hub admitting again. A connection lost less than a minute after its last dial (for one that
was admitted at once, the dial that opened it) keeps its place in the backoff: its first redial
waits out the rest of the wait drawn at that dial. A token the connection has yet to present (a
renewal, a session switch) goes out within about a second (`BROKER_REDIAL_POLL_MS`), in the middle
of a wait too, once for each token, between the planned redials, whose schedule it does not move.
A token of another session than the last one dialed (a switch) goes out so whatever the wait; a
renewal goes out so at most once between two planned redials while the hub refuses, and once more
after each admission (`BrokerNatsCredential.admitted`). A seed or no credential keeps the flat 2 s.
A `wss://` server uses TLS WebSocket with the runtime's trusted certificate authorities; its
default port is 443. WSS and TCP addresses cannot be mixed in one server list. WSS reconnects to
the configured addresses, not server-advertised addresses, so a private load balancer remains the
route after a hub restart. A `wss://` address that holds a second `://` is refused: nats.js would
dial what follows it. A TCP connection learns the server's other addresses from any `INFO` but the
first one of a TLS connection, which arrives before the handshake, unprotected. `connectNats`
dials options that hold every dial to WSS (`wssOnly`, which `natsConnectionOptions` sets for a
`wss://` list) through nats-core's `wsconnect` in place of the `connect` it is handed.
One `tls://` address, in any letter case, makes the connection ask every server of its list for TLS,
as the Go clients do (`AsksForTLS` in `packages/envoy/natsurl`), and the advertised ones too.
nats.js then sends no CONNECT, so no credential, before TLS stands: a server that offers none fails
its dial with `server does not support 'tls'`, and `connectNats` does not dial again once a
`connect()` ended with that error (`src/__tests__/nats-connection-tls.test.ts`). nats.js adds up to
1 s to the 2 s wait of such a connection under a seed or no credential. A list with no `tls://`
address uses TLS with each server that offers it, and connects in clear to one that does not.

A plugin opens its connection with
`connectNats(connect, options, plan, hooks)`: one bound around the whole `connect()` (the name
lookup, every address and every server, which nats.js times one at a time), and a failed dial
dialed again 250 ms later, doubling to 4 s, inside a budget (`NATS_DIAL_PLAN`, `natsDialBudget`),
unless no redial can cure the failure. Under a broker token (`hooks.credential`) a hub's refusal
waits on the broker-token backoff instead, 2-4 s, 4-8 s, 8-16 s, then 10-20 s, and a token it
refuses twice is dropped and another trade started at once, once for the session until a dial is
admitted, on the count the credential keeps and its keeper shares
(`BrokerNatsCredential.refused`). Each refusal in one `connect()` counts on its own, one for each
server and each address of a name that refuses, also when another server's failure ended that
`connect()`, and the backoff waits once for all of them; the host logs each drop as it is made,
whether or not another dial follows (`hooks.onTokenDropped`, `NATS_DIAL_TOKEN_DROPPED`). The bounds
and the budget's
reading are those of `hooks.clock` (`NatsDialClock`), the process's own unless a test hands it a
clock it drives, and so are the waits, the broker-token backoff's included, unless a test sets
`hooks.delay`, which then waits each of them in place of the clock's `sleep`. A server that
closes a dial during its handshake, as
nats-server does to a CONNECT that comes more than 2 s after its INFO, fails it at once
(nats.js's `ProtocolHandler.prepare`), naming that dial's own failure and never an earlier
server's refusal (`patches/@nats-io%2Fnats-core@3.5.0.patch`). A failed connect is logged as
`natsDialFailure(named, error, presenting)`: `could not connect to NATS at <servers> presenting
<credential>: <reason>`, built once for every caller (pi-envoy and the channel server). The
servers are named by the setting that holds them
(`natsServersForLog(setting, count)`: `the server ENVOY_NATS_URL names`, `the 2 servers
envoy.natsUrls in <file> names`), never by any part of their text: a server's text can be a
credential, and every rule that tried to tell a host from a secret by its spelling missed one. The
reason (`natsFailureReason`, `./errors`) is an allowlist, since nats.js passes the runtime's own
errors on and those quote what they were handed, and keeps a server's `-ERR` text whole, which a
peer that is no nats-server can fill with the CONNECT it was sent: nats-server's fixed words for its
refusals (`Authorization Violation`, `User Authentication Expired`, `Account Authentication
Expired`, `Authentication Timeout`) and otherwise that the server's text is withheld, the text
nats.js writes in fixed words for its other errors (`connection refused`, `timeout`, `closed
connection`, `connection disconnected`, its refusal of a websocket server), `no responders` for a
request no one answers, the syscall and code of a runtime error (`getaddrinfo EAI_AGAIN`,
`ERR_SOCKET_BAD_PORT`, `ERR_INVALID_URL`), the message of a `LoggableError` (this package's own
reasons and a caller's; it keeps no cause), and for anything else its type and `(message
withheld)`. nats.js tells its errors apart by class, read by name (`AuthorizationError`,
`ConnectionError`, `TimeoutError`, …); a server's refusal of a CONNECT by its text as well
(`natsRefusal`), since one class holds an authorization violation, an account's expired
authentication and an authentication timeout. `natsDialedAddress(server)` is the host and port
nats.js itself dials (the entry its own server list makes with its `hostPort`), which a caller
that checks where a server leads reads, never a log.

A session's NATS credential (`@legion/envoy-client/nats-credential`) is one of three: the nkey user
a seed names, the session's broker token, or none. The broker token is the session's own, the one
its listener calls present too where they present a broker token rather than a bearer
(`brokerTokenFor`). It goes on the CONNECT as its token, with a proof of its key over the nonce the
server sent that one connection as its signature
(`DpopKey.connectionProof`), which is what the auth service of a hub that runs one admits as that
session alone. `sessionNatsCredential(env, session)` selects the exchange client or the token-file client.
The exchange client's `ready()` waits for a live token from the retry loop before a dial.
By default a failure that the loop will retry fails `ready()` at once and names the cause.
The exchange client waits up to 20 s (`TRADE_DEADLINE_MS`, nats.js's own dial timeout) if the pod session has not registered yet.
`ready({ waitForReady: true })`, an Oh My Pi session's start, waits for ready for at most those
20 s, through every failure the loop trades again on, and then fails naming the last one: in a
pass of 30 s, the floor of the pass's deadline (`ENVOY_PASS_DEADLINE_MS`; by default it is the
heartbeat, 90 s), 20 s leaves 10 s for the rest of the pass, and a start bounds it by its own
pass deadline less those 10 s where that is shorter, or by half a pass shorter than 20 s; and it
is longer than the loop's longest first wait, 15 s, so a first trade that fails at once is traded
again inside it. `ready({ life })`, a Claude Code channel server's start, waits for ready until a
token lands, a refusal no trade cures ends the loop, or `life` ends. `authenticator(nonce)` signs
one snapshot of it per CONNECT; where the token in hand has lapsed, or its answer named the problem
`try_again`, it first takes the session's token client's live token, one that the client or another
caller renewed, and it presents nothing, starting a
trade, where neither holds a live token. `renew()` takes the token again, the next session's
after a switch, failing fast unless asked to wait for ready, as a switch's follow
(`followNatsCredential`) does. A server that
sends no nonce runs no auth service, so nothing there checks a broker token:
the CONNECT fails, naming that and the setting to undo for that hub (`unset NATS_AUTH`, or take
`natsAuth` out of the file that set it; `noAuthService`), rather than going out with no credential.
`keepNatsCredential(connection, credential, warn)` renews ahead of each token's expiry and
reconnects the connection with each new token, so no CONNECT presents a lapsed token. It reconnects
once the server has taken what the connection published, or after 5 s (`reconnectAfterFlush`,
`src/nats-reconnect.ts`), since nats.js destroys the socket of a forced reconnect with all that
still waits in it; a session switch does the same. A renewal or a switch whose token a later one has
replaced leaves the reconnect to that one. Where that is a renewal's token to try again, a switch
still reconnects and a renewal does not. The reconnect
flushes at most three times, so what a stream publishes during the last flush can still be lost. A renewal
that fails is retried at 2 s doubling to a minute, while the token in hand is live no more than
half of what is left of it apart, and warned about once, then every 30 minutes, never naming the
token. The auth service answers a session's user with ten minutes at most,
whatever the token's life, so the server also closes the connection then
(`User Authentication Expired`), and nats.js reconnects, decided again; that close is no refusal of
the token. The keeper reads the connection's status too: a server that refuses the live token in
hand (`Authorization Violation`) is warned of at once, and at that token's second refusal the
keeper drops it (`BrokerNatsCredential.refused`, here and in the token client) and trades for
another. Refusals are counted per token (`tokenGeneration`), and a drop is made once per session
until the connection is back (`tokenSession`), so a session switched to has its revoked token
dropped in its turn, and an auth service that is away costs each session one trade for the
outage. The hub refuses a token whose answer named the problem `try_again` for as long as it lives,
since the auth service could not tell the session's mail path. Refusals of such a token drop
nothing: the token client trades again 30 s after it (`PATH_ASK_EVERY_MS`), the keeper reconnects
only with a token without that problem, and a first dial takes the token again before each redial.
Where a token landed that the keeper did not trade itself, a session switch's or one that a CONNECT
took, the connection's next status sets the keeper's timer by that token's own renewal time.
`followNatsCredential(connection, credential,
boundMs?)` is a session switch's: it takes the token of the session the name reads now and, where
the hub has not admitted the connection with that token yet (`BrokerNatsCredential.awaitsAdmission`),
reconnects and returns only once the connection
is back admitted with it, so a caller subscribes the new session's subjects after it, never
before (the server refuses a subscribe the old session's user was not granted, and nats.js
closes that subscription). A call after one that failed waits for that admission too. It takes at
most `boundMs`, `FOLLOW_DEADLINE_MS` (28 s) by default:
the trade all of it but the connection's share, 8 s or half the bound. A reconnect that waits for
its flush when the bound ends still goes, unless the connection has closed, no longer needs it, or
leaves it to a later token (above).
The module imports nats.js's types alone, since every bundle that reads `envoySettings` imports it.

The plugins run nats.js 3 (`@nats-io/transport-node` and `@nats-io/nats-core`). The tests and the
e2e drivers read streams and buckets with `@nats-io/jetstream` and `@nats-io/kv` as well.
nats.js destroys the socket of a transport that never finished connecting when the dial gives up
on it at its dial timeout (a TCP connect that hangs, or a server that never sends `INFO`), so no
such socket keeps a channel server alive past SIGTERM; its stale-connection close (two unanswered
pings) and every other disconnect close the transport without flushing it, so data a dead path never
acknowledged cannot hold the close back (`ProtocolHandler.disconnect` marks the transport stale,
which `NodeTransport._closed` reads); a transport a later dial replaced closes nothing of the
connection's; and a `close()` during a handshake, a name's lookup or an address's dial leaves the
client closed, with no further address dialed. `src/__tests__/nats-stall.test.ts` fails where a
stale close flushes, and `src/__tests__/nats-handshake.test.ts` holds the rest.
Two patches (root `package.json`'s `patchedDependencies`, applied by bun at install and so carried
by both plugins' bundles) add what nats.js 3 lacks, each in both of a package's builds (`lib/` and
`lib/esm/`). `patches/@nats-io%2Fnats-core@3.5.0.patch` makes a dial whose transport closes during
the handshake fail naming the `-ERR` that dial was told, else the transport's own error, never an
earlier server's refusal; makes a dial whose caller aborted `abandonSignal` (the option
`connectNats` passes, `src/nats-connection.ts`) look up no further name and dial no further address
or server; keeps the server's authentication timeout, which says a CONNECT came late, out of the
rule that closes a connection for good on a second authorization error, and applies that rule only
to the same refusal twice in a row; reports the failure of the last address tried as the failure of
a name with several, which decides whether `connectNats` dials again; hands each address's failure
to `dialFailed` (an option `connectNats` passes for the first connection), so that each server's
refusal of the session's broker token counts (without it `nats-redial.test.ts` and
`nats-error-acts.test.ts` in `src/__tests__/` fail); dials the first server of a list without moving it to
the end, so that the first redial waits as every later one does; fails only the dial at hand when a
session's token file is not ready (`NatsTokenFileError`, `src/nats-credential.ts`), sending no
CONNECT and keeping the connection for the file's next token; and makes the reader loop print only
an error's name, on stderr, since a parse error's message can hold the CONNECT a peer echoed and
stdout is the MCP stream in Claude Code's channel server. In the WebSocket transport
(`ws_transport.js`) it verifies a `wss://` server's certificate whatever
`NODE_TLS_REJECT_UNAUTHORIZED` says, fails a dial at once when the socket closes before the server's
INFO, reports a socket's own error (a TLS refusal) as the dial's or the disconnect's, and drops a
closed socket with Bun's `terminate()`, since a peer that is gone never answers the close handshake;
sends the bytes of a frame alone, not of the whole buffer behind it; and ends a reader that waits
for a frame when its transport is discarded.
`patches/@nats-io%2Ftransport-node@3.5.0.patch` makes the transport's close print only an
error's name, on stderr, for the same reasons. Bun ignores a `patchedDependencies` entry for a
version that is not installed without a word, so moving nats.js means carrying the patches to the
new version.

`@legion/envoy-client/test/stall-proxy`, `@legion/envoy-client/test/envoy-stack` and
`@legion/envoy-client/test/stall-scenario` (Bun only, not built, in `test/`) are what the stall
tests run: a TCP proxy whose `freeze()` stops forwarding on, and stops reading, the connections
open at that moment without closing either side, and which records when each connection was
accepted, first subscribed and closed; a real natsd and listener on loopback, with the copied
key-value buckets provisioned by `fixturebuckets` before the listener starts (`monitorUrl` is
natsd's monitoring port); and
`runFreezeScenario`, the freeze both plugins' stall tests put their session through. The stack's
`exited()` names natsd or the listener once either has exited, with its exit code or signal, and
each live wait (`@legion/test-fixtures/wait`'s `until`) checks it on every
poll, so a process that exits mid-row fails the wait by name rather than at the command's guard.
A `signal` handed to `startEnvoyStack` stops a start still in progress: the start ends its build,
provisioning or wait, stops the processes it started and rejects. `startStoppableEnvoyStack` keeps
a start with that stop: a live describe's `beforeAll` starts the stack with it and its `afterAll`
calls the `stop` it answers, which aborts a start still running and stops a stack that started,
so a `beforeAll` the guard cut off leaves nothing running.
The stack's listener answers `consumer`, so the scenario checks consumer delivery across the
freeze: the connection nats.js dials in place of the frozen one subscribes the relay subject again
(`/connz`), the session's `envoy_sessions` entry names a new epoch, and the message sent during the
freeze and one sent after it are each shown once, neither as a replay. A test that uses the stack
runs only with `LEGION_E2E_ENVOY_STACK=1`. This package's two stall files run from this directory
through a script each, `LEGION_E2E_ENVOY_STACK=1 bun run test:stall:nats`
(`src/__tests__/nats-stall.test.ts`) and `LEGION_E2E_ENVOY_STACK=1 bun run test:stall:session`
(`test/session-stall.ts`, whose name `bun test` does not discover). The newer-subject delivery row
(`src/__tests__/newer-subject-delivery.test.ts`) runs the same way, through
`LEGION_E2E_ENVOY_STACK=1 bun run test:newer-subject`. In Bazel, run
`//packages/envoy-client:bun_test_nats_stall`, `:bun_test_session_stall`, or
`:bun_test_newer_subject_delivery` without setting that variable. Each target sets it
and starts the toolchain it declares. `:bun_test_nats_auth` also starts a declared
NATS binary for the session authentication and reply grant tests.

The local client tests run in separate small Bazel targets: `:bun_test_connections` covers broker,
NATS and token-file tests, `:bun_test_settings` covers settings, and `:bun_test_transport` covers
listener calls. Each retains the same tests and the small target's 60 s limit.

Run `bazel test //packages/envoy-client:bun_test_delivery` for the delivery and
card-rendering tests, including the deeply nested payload cases.

`LEGION_ENVOY_STACK_BIN`, when nonempty, names an absolute directory of the Go commands the stacks
start, each built from this checkout as a regular file named as `go build` names it, but
`./cmd/cipher`, which is `agent-secrets`: `natsd`, `fixturebuckets` and `listener` for the Envoy
stack, `dispatch` for the Dispatch stack, `cipherd`, `dev-oidc-issuer`, `dev-proxy-stands` and
`agent-secrets` for the CI results stack, `ci-report` and `spec-check` for the fixture CI job's
suite, and `calloutd` for the broker credential suite. A start refuses a relative directory, or one
that lacks what it starts or holds it as no regular file. Build them from this checkout in
`packages/envoy` to run the commands above with `LEGION_ENVOY_STACK_BIN=<dir>`. The first build has
`-tags testhooks`, which the stacks' Dispatch server needs for the `DISPATCH_TEST_*` settings they
start it with; that one `go build` gives the tag to every command it builds:

```bash
go build -tags testhooks -o <dir>/ ./internal/testnats/cmd/natsd ./internal/testnats/cmd/fixturebuckets ./cmd/listener \
  ./cmd/dispatch ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dev-proxy-stands ./cmd/ci-report \
  ./cmd/spec-check ./internal/testnats/cmd/calloutd
go build -o <dir>/agent-secrets ./cmd/cipher
```

The Bazel targets start their own `//packages/envoy:envoy_stack_binaries` runfile.
They do not inherit a path from the CI job or build binaries during the test.

`test/dispatch-stack.ts` (Bun source) starts
a real Dispatch server: by default the `dispatch` of the directory `LEGION_ENVOY_STACK_BIN` names,
else one it builds with `go build` from `packages/envoy` into its
own scratch directory, makes a database of its own on the server `DISPATCH_TEST_DATABASE_URL`
names and drops it at the end, starts the server, which migrates that database as it boots, and
answers its URL and the agent bearer token it minted for the run. Its wait for the server to answer
ends at the guard in force: the row's under `bun test`, which a hook with a timeout of its own
declares with `useRowGuard`, and `LEGION_PROOF_DEADLINE_MS` outside it, where a start with neither
refuses before it makes its database. Among the tests that run on it,
`src/__tests__/design-gate-advice.live.test.ts` proves the design-gate clause end to end,
`src/__tests__/moved-approval-advice.live.test.ts` proves the moved-approval line of a document
write's advice the same way, `src/__tests__/comment-mention.live.test.ts` proves a comment's
`--mention`, a bare `--reply-to` and `dispatch read --comment`,
`src/__tests__/result-role.live.test.ts` proves that the CLI sends no role, that a
recorded result stores the role its session holds on the issue,
and what the CLI prints of it, `src/__tests__/typed-block-insert.live.test.ts` proves that
`dispatch doc-edit`'s insert anchored on a paragraph of a requirement lands inside that
requirement, and `src/__tests__/retired-document-read.live.test.ts` proves the reads of a retired
document (Retired documents, below); each is the real CLI reading from or writing to that server,
the server's record and the client's sentence together. They share `test/dispatch-cli-live.ts`, which holds the real CLI's `docEdit`,
`docEditOps` (one edit of the operations a row names) and `read`, `runAs` (one run of the CLI as
the session a row names, with its exit status and both streams), `holdRoles` (an issue's role holders, published through `PUT /api/v1/issues/{key}/role-holders`), the person's and the machine's writes,
and the issue and document a row writes about; each file keeps the constants and the sentences
that are its own. The CLI `dispatch-cli-live.ts` runs is this checkout's entry `bin/dispatch.ts`, or the executable whose absolute path `DISPATCH_CLI_ENTRY` names, such as a wrapper that runs another tree's build for a negative control. A test that uses this stack, but the shared Codex one, runs only with `LEGION_E2E_DISPATCH_STACK=1`, and it needs `DISPATCH_TEST_DATABASE_URL` and, without `LEGION_ENVOY_STACK_BIN`, `go` on `PATH`; with the variable set it fails rather than
skips, but outside GitHub Actions Pi Legion's stack tests still skip without `LEGION_TEST_OMP` and `LEGION_TEST_NATS_URL`. So, to run envoy-client's here:

```sh
cd packages/envoy-client
LEGION_E2E_DISPATCH_STACK=1 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  bun test src/__tests__/design-gate-advice.live.test.ts \
  src/__tests__/moved-approval-advice.live.test.ts src/__tests__/comment-mention.live.test.ts \
  src/__tests__/result-role.live.test.ts src/__tests__/typed-block-insert.live.test.ts \
  src/__tests__/retired-document-read.live.test.ts
```

The launcher's default is trusted `X-Dispatch-User` header identity.
`identity: "cookie-dev-signin"` instead enables real cookies, loopback-only dev sign-in and insecure cookies for its plain HTTP origin, as the count-filters HTTP driver needs.
Use its `readDatabase` method to read the isolated database without exposing its DSN.
`binary` runs an existing Dispatch binary instead of building this checkout, for a negative control; the launcher still owns its database, port, readiness and cleanup.

Each Bazel Dispatch test starts a declared PostgreSQL server, then creates and
drops its database on that server. It does not use the CI job's database.

The manual real-Actions probe uses the same Dispatch process and database lifecycle without starting brokers.
Its driver and candidate checkouts are pinned separately.
[`docs/ci-results.md`](docs/ci-results.md#real-actions-result-proof) gives its inputs, command, receipts and cleanup.

## The listener's relay socket

A session whose settings say `ENVOY_INBOUND=listener` takes its inbound messages through the
listener's relay socket rather than NATS, so an agent on a machine outside the deployment's network
reaches Envoy over HTTPS alone. `connectListenerRelay(options, signal)`
(`@legion/envoy-client/listener-relay`) opens it and answers a `ListenerRelay` once the first socket
is open: a connection of the shape a session plugin holds over NATS (`InboundConnection`:
`subscribe`, `publish`, `flush`, `isClosed`, `drain`, `close`, `status` and `closed`), so the
plugin's consumer delivery runs on either. Each open is `GET <listener>/v1/sessions/<session>/relay`,
a WebSocket of subprotocol `envoy-relay.v1`, with a fresh proof of the session's broker token
(`Authorization: DPoP`, `DPoP`, `htm` GET, `htu` the socket's https URL). With the setting, a NATS
server named or not, a listener at a plain http address of another machine turns Envoy off as a
whole, its tools included, since the token would cross the network unencrypted (a conflict with a
NATS server is named first); this machine's own
listener may be plain http, and a session not set to `listener` (a pod inside its cluster, say)
keeps a plain HTTP listener. The frames are JSON. The session sends `sub` for its own relay
subject and `unsub`. An ordinary `pub` replies only to a frame the socket forwarded. For a direct
Send with a first-handling subject, the session can claim it on that subject even after the
socket reconnects. The claim does not acknowledge the frame. The listener sends `msg`, whose
`headers` keep each name's case and the order of its values (`RelaySocketHeaders.get` and
`values`), and `err`. The socket drops frames larger than 2 MiB.
`sub` the listener refuses (`subject_not_granted`, or `subscription_limit` past the one
subscription a socket holds) ends that subscription with an error naming its subject and code, as
a nats.js subscription a server refused does, and is logged once; a frame it cannot
read it answers `bad_frame` and closes the socket 1008, which the client logs naming the ops of the
frames it sent since the listener last answered a ping, since the answer names none.
The listener reads a socket's frames one at a time and answers no `sub` it grants, so `flush` sends
a WebSocket ping and resolves at its pong, after every `sub` before it is held; a flush whose
socket closes or is replaced first rejects. The socket carries
neither the connection probe nor the agent stream, so a host opens no live view over it, and the
start notice says so. The listener closes an open socket by why: 4401 (the token lapsed) and 1012
(it is stopping) open again at once however often they come, the first with a fresh trade; 4403
(the token was revoked or no longer names what the socket was opened with) after 1 s doubling to a
minute, with a fresh trade; 1013 (the broker or NATS cannot be asked) after 5 s doubling to a
minute; 1001 and 1006 at once, then after 1 s doubling while they repeat; any other close, 1008
included, after 1 s doubling (`relayReopenDelay`). An upgrade the listener refuses names its status
in Bun's `error` event: 401 and 403 wait as 4403 does and trade a fresh token, 503 after a 1013
goes on with the 1013's waits, and any other status, an upgrade not answered within 20 s, a
listener that cannot be reached and a failed trade are tried again after 1 s doubling to a minute.
Each cause doubles its own waits, and a socket open a minute starts them all afresh. Every other
open presents the token in hand, with a fresh proof. A trade that failed is told to the session
once per outage (`inboundUnavailable`), and so is a refusal of the session's own relay subject,
at once: the host's hold of a registration that found no relay subject is for an open still
being tried. The socket never ends an outage: the report is the
host's, shared with its registrations, so only a registration the listener accepted ends it, and
one follows every open. A repeated
failure is logged once until its words change. Each reopen takes every live subscription again and
reports `reconnect`, so the host registers a new epoch and the listener redelivers what it never
acknowledged. `follow()` opens the socket again for the session the name reads now, which a host
runs when it moves to another session.

## HTTP transport

`createEnvoyClient` sends and receives the listener's `/v1` JSON contracts. Send and publish
accept optional `inReplyTo`, `supersedes`, `urgency`, `expectsReply`, and `expiresAt` metadata.
Successful direct sends return both the envelope and listener-selected recipient, and
`duplicate` when the listener already held a send under that target and idempotency key.
`send` and `publish` return a `KeyTakenResult` instead, `{ keyTaken: { eventId, topic, issuedAt },
delivered: false }`, when another sender's message already holds the idempotency key: Envoy stored
nothing for this caller, and the listener names only that message's `event_id`, topic and time,
with none of its text. A delivered result never carries `keyTaken`, so a caller tells the two
apart by it; `keyTakenText` and `keyTakenDetails` (`tool-contract`) give the line and the fields a
host shows for it. The listener gives that answer only to a request that names it, in the header
`Envoy-Reads: key-taken`, which the client sends on a send or a publish that names its source
session; a call that names none gets the envelope the listener built for it, with `duplicate`,
since the listener cannot tell that caller's own earlier attempt from another sessionless
sender's. A publish returns the envelope and an optional role holder. A role publish has three
answers, told apart by status. 200 is a live holder that took the message, named by `holder`.
202 is a message the listener kept for one hour because no live session holds the role, with `kept`,
`keptReason` (`unclaimed`, or `holder_lapsed` with the `holder`, its `holderState` and its
`lastSeen` when the claim's holder is not live) and `keptUntil`, the end of that hour in epoch
milliseconds. The next session to hold the role live before `keptUntil` is handed the message. If
none does, the listener drops it and sends the publishing session a dead letter, when the publish
named that session as its source and the listener did not drop it more than an hour late. A
listener of an earlier release sends no `keptUntil`. 404 is nothing kept, thrown as an
`EnvoyApiError`, and the sender's own fallback must run. A sender that
keeps a queue of its own passes `keep: false` to get the 404. Network failures, timeouts (5 s an
attempt, the answer's body included), a 408 and 5xx responses retry once after a uniform random
wait of half to all of `retryDelayMs` (125–250 ms by default), under the same idempotency key;
a 4xx whose body does not arrive is still a refusal. A send any attempt of
which got no answer, an unreadable 2xx, a 5xx or a 408 throws `EnvoySendUnconfirmedError`, even
when a later attempt was refused: the message may or may not have arrived. The listener writes no
408, so one is a hop's timeout, and a hop can send one after it forwarded the whole request (an
Envoy proxy's `stream_idle_timeout`, Google's load balancer's `client_timed_out`). The error names
its `idempotencyKey` and says in `resendSafe` whether the listener's dedupe key for it
(`agent.<target>.<key>`) is one a repeat is recognised by (`MINTED_DEDUPE_KEY_PATTERN`); when it
is, a resend under that key inside the 72-hour duplicate window is dropped as a repeat if the
first copy arrived (`DELIVERY_DUPLICATE_WINDOW_MS` names the rare cases a recipient that restarted
still sees it twice). One 5xx is not such an attempt: the listener's `503` whose `error` opens
with `MESSAGE_NOT_SENT_PREFIX` (`@legion/contracts`), which says the message bus refused the
message before anything went out, because the deployed stream does not capture its topic for
now, as during a hub move. It is sent again like any 5xx or 408, under the same key, and a send or
a publish that gets it on every attempt throws that `EnvoyApiError`, whose `notSent` is true and
whose message is the listener's: nothing was stored, so the message may be sent again later.
After an earlier attempt that got no answer, another 5xx or a 408, a send is unconfirmed as above,
and a publish throws that attempt's error, with `notSent` false, however its retry then fails. Its
message ends with what became of the retry, whose own error is its `cause`: `lastAnswerOf` gives the
listener's last answer of either form, for a caller that acts on it. When only the retry says that
the message may be stored, by the `code` `maybe_stored` or by no answer, the publish throws the
retry's error instead. A send
refused with a 4xx other than a 408 on every attempt stays an `EnvoyApiError`. An `EnvoyApiError`
keeps the listener's `error` as its message, with ` (reason: <reason>)` after it where the body
names one,
and keeps the body's `code`, `reason` and `expected`, and the `retry_after_seconds` of a refusal
for the sender's rate as `retryAfterSeconds`. A 429 is not sent again: the client throws it at
once, and the caller decides whether to wait `retryAfterSeconds` and send the message again.
`isBusUnanswered` tells the listener's bus-outage answer apart: an `EnvoyApiError` with status
503 whose `error` begins with `BUS_UNANSWERED_PREFIX` (`@legion/contracts`), `envoy: the message
bus did not answer`. Part of the request can have landed before it: an unsubscribe gets it after
the record was written, when only the update of the consumer's filter met a NATS reconnect or
lost its request with its NATS connection.
A `subscribe` or an `unsubscribe` an attempt of which got that answer fails with it, also where its
retry got no answer or a 5xx that names no reason: a registration is told as one that is not
recorded for certain, and a removal is warned as one that may already have landed. A refusal on
the retry is still the refusal: a 4xx, and a 5xx that names a reason, such as a registration's
`consumer_limit` 503. Every other call throws what its last attempt got, except a `publish` whose
retry fails after an attempt that may have stored the message (above). The
listener's bearer is the `token` the client is given (`envoySettings`); without one it sends no
`Authorization` header.

Every call whose body names the session it acts for — `subscribe`, `unsubscribe`,
`unregisterSession`, `setRole`, and a `send` or `publish` with a `sourceSessionID` —
presents that session's own credential, since the listener holds such a write to the session its
broker token names and answers 403 to any other. That is what lets a process that has switched
sessions hand back a role the session it left still holds: the old session's credential is a
client of its own and answers out of the token it already has. A read of another session's
record (`getInterest`, `getRole`, `listSessions`) names no session and is answered the
credential the client was built with. A bearer is the same header whichever session a call acts
for.

The client's stop gate: a host passes its reading that the
session's stop has begun as `stopping`, and the client reads it before each attempt and before
each retry. Once it answers true, a call of the session's registration and role state is refused
before anything is sent, with `EnvoyStoppingError`, whose `call` names it: `subscribe` (a
registration and every heartbeat), `unsubscribe`, `getInterest`, `setRole` (a claim, a transfer
and a re-assertion) and `getRole`. The one list is `STOP_GATE` in `transport.ts`. The stop's own
calls still go: its DELETE (`unregisterSession`) and, where the host's stop hands its roles back
(the Envoy entry's does; claude-envoy's does not), the hand-back of each role hold
(`stopHandBack(client)`). A `send` and a `publish` still go too: they carry a message the
model asked for before or as the stop began, and losing it is worse than sending it. An attempt
already sent when the stop begins is not cancelled, and its answer is read as any answer is. A
retry the gate refuses after an earlier attempt was sent ends the call with that attempt's own
error, as a call whose retries ran out ends: that attempt may have landed. Only a call none of
whose attempts was sent throws `EnvoyStoppingError`, and an attempt the listener answered with
the `503` that says nothing was sent (`EnvoyApiError.notSent`, above) counts as not sent.

`subscribe` sends the host's `plugin` (`{name, version}`, required) as `plugin` and
`plugin_version` on every registration, and exposes listener warnings, including a topic that has
no event in the configured stream. It sends the client instance driving the session
(`clientInstanceID`: one Oh My Pi Envoy extension instance, one Claude Code channel-server
process, minted once when that instance starts) as `client_instance_id`, omitted when the host
has none so an older listener sees an unchanged body; the listener stores it on the session's
registry entry and renews with it every role claim this session holds that names that same
process, so each registration is the holder's answer for the roles it holds. It renews every such
claim the listener has not marked handed back, whatever topics the registration carries: what
says a role was given up is the mark a hand-back leaves on a claim it could not free, and a
marked claim is renewed by nobody. A registration that
states no instance renews the claims of its own session that name no process, and adopts none, so
a claim standing at a deploy is kept by a client that cannot say which process it is.
`getRole` returns a role holder with its last-seen timestamp and, where the
claim names a process, the `client_instance_id` of that process; a claim that names none leaves
the field out, on the 200 as on a lapsed holder's 404. It also returns `handed_back` where the
claim carries the listener's hand-back mark, on both answers and left out where it carries none.
`listSessions` accepts optional directory
and title filters; its rows carry `plugin` and `plugin_version` when the session registered them.

`roleHeldBy(info, sessionID, clientInstanceID)` and `mayActOnRoleRecord(writer, clientInstanceID,
holdsRole)` are exported beside `RoleInfo` as the two rules every client keeps over those ids:
whether a role lookup's answer is this caller's own hold of the role — this session *and* this
process, a claim naming no process read as this one's, and a claim the listener marked handed
back no hold of anyone's — and whether a persisted role record, a
transcript's claim entry or a channel server's role file, is this process's to act on, which a
record another process wrote is only while this one holds no role. Both read an empty id as no
process named, exactly as an absent one. The mark is why a holder an older client's hand-back
reached claims its role again at its next heartbeat and has it back, the grant writing a fresh
record that carries no mark, rather than reading the lookup as confirmation until the role claim
reaper frees the role a live window and up to one reap interval later. That holds for a claim
that names the holder's process. A soft claim over a marked claim that names no process is
weighed by that claim's renewal and refused until the renewal is older than the live window or
the reaper frees the claim; the way back is an outright claim (`setRole` without `soft`), which
lands at once and writes a fresh record with no mark.

`setRole` and `unsubscribe` take a `clientInstanceID` of their own, sent as `client_instance_id`
and omitted from the wire when the caller states none: the listener records the claim's as the
process holding the role, and frees on a release only the role claims naming the release's own,
so a second process that resumed this session id can neither take the role nor hand it back, and
a release naming no process frees no claim at all, and no release but the administrator's force
frees a claim that names no process. `unsubscribe` answers in `removed` the topics that left the
record rather than the ones it named: a role lane topic whose claim the release did not free
stays in the record, because one interest record serves every process running under one session
id and that topic is the interest half of a claim that still stands. Such a release, where it
names that role's own lane topic, is a hand-back, and the listener marks the claim it could not
free, whether that claim names a process or none. A release the holder's own renewal beat under
each of its three conditional deletes fails rather than answering success, so `unsubscribe`
rejects and the caller sends the hand-back again rather than treating the role as given up. A
`setRole` soft claim (`soft`) naming a predecessor (`previousSessionID`) takes the role from it
only when that predecessor has no live registry entry, when its live entry carries this client
instance's own instance id, or when either side carries no instance id. A soft claim of a role
already held under the claimant's own session id is decided on the standing claim rather than on
the session record: granted when that claim names this very process, granted when nobody renewed
it inside the listener's live window, and otherwise `{claimed: false, holder}` naming that same
session — which `getRole`'s `client_instance_id` tells apart from a different session holding
the role. Any other live holder keeps the role and is answered as `{claimed: false, holder}`.
On any claim, soft or outright, `previousSessionID` also names the session this claim replaces,
sent as `previous_session_id`: once the claim lands, a listener that supports it hands that
session's unread direct messages and role messages to this session, for as long as that session is
not live, and a listener from before it ignores the field on an outright claim.
A granted claim answers `{claimed: true, interest, warnings}`: `warnings` is what the listener
says about the claim, each a sentence its caller logs, such as a handover of the replaced session
it did not make and why, and `[]` when it sent none, as every answer of a listener from before
the field is.
`setRole` can opt into `retryUnansweredConditionally`: the first claim keeps its normal rules, and
a retry after an unanswered attempt requires the role to be unheld or held by the same session
or the predecessor named by the first claim.
The client retries connection failures for up to 30 seconds, starting with a 250 ms wait and
doubling it to at most two seconds. A conditional 503 is returned to the caller unchanged.
`retryState` preserves the first claim's predecessor and the conditional decision across outer retries.
An older listener answers the conditional route 405, so the client resumes its normal legacy
retry rules. An older listener cannot prevent a legacy retry from taking a role another session
claimed after the unanswered attempt.
`unregisterSession({sessionID, clientInstanceID?})` deletes the session's registry entry: with an
instance id the listener deletes it only when the entry carries the same id or none, so a
departing client instance never deletes the registration a successor instance made under the
same session id, and without one it deletes the entry as before. The answer says whether the
entry stayed, and the call resolves `void` because no caller acts on it: a deregistering client
has nothing to retry either way.

`subscribe`'s answer carries the registration's `delivery` field; a registration the listener can
give no consumer is refused by name, and its reason is on `EnvoyApiError`, under the one canonical
list of them (`ErrorWireSchema.reason` in `src/transport.ts`). The same list holds
`sender_rate_limited`, the reason of the 429 a send or a publish gets when its agent session has
sent faster than the listener lets one session send: the message was not stored. A listener in
edge mode refuses a whole registration that names a topic of no project of the session's token,
403 `topic_not_in_project` or `repository_not_in_project`, naming each refused topic as the
registration carried it (`EnvoyApiError.refused`): `registerWithRelay`
(`@legion/envoy-client/relay-registration`) has the host drop exactly those and tell the session
which, once, with the reason (`drop`, worded by `refusedTopicsNoticeText`), logs one line naming
them, and registers the rest at once, whichever path registered. The resend names only the topics
the session still follows (`followed` is read again before it), so one unsubscribed while the
registration waited is not put back, and the relay forgets only the refused topics
(`ConsumerDelivery.unfollow`), so one another registration added meanwhile stays followed. Once the
host's `stopping` answers true, a project refusal drops nothing, tells nothing and sends nothing
again, and a registration not yet sent is not sent. Its 503 `repositories_unknown` and 403
`token_not_admitted` drop nothing. The 503 `repositories_unknown` says that the edge could not
read the repositories of the session's projects: it withholds the messages of the session's
GitHub topics. Where the edge already held the session's registration, it keeps that registration
and the session's consumer, so the session's other messages still reach it; where it held none,
it creates none, and the session receives nothing until a registration is accepted. The client
cannot tell which. So `inboundUnavailable` sorts it once into the kind `github_withheld`
(`InboundOutageKind`) and hands the host that kind beside the message (`InboundOutage`), and
`inboundUnavailableNoticeText` words it as "Envoy GitHub topics withheld", which says both cases,
not as a session that receives nothing. Each host looks up the words of its own lines by the kind.

A call each attempt of which met a name that did not resolve or a connection nothing took throws
`EnvoyUnreachedError`, with the message such a call has always had: the listener saw none of it.
A call an attempt of which may have reached the listener throws `EnvoyUnansweredError` when it got
no answer, or the listener's own error when it answered 5xx: the call decides the class as it ends,
from whether any attempt went unanswered. A conditional `setRole` keeps that history independently
of its route, including a fallback to the legacy route, and throws the error its last request
built. It throws `EnvoyUnreachedError` only when no attempt of any round reached the listener.
`mayHaveReachedListener` says whether a call's error may have reached the listener:
`EnvoyUnansweredError`, a 5xx or a 408. `inboundUnavailable` sorts a registration that reached no
listener into the kind `unreached`, told as a refused one is, that the session receives nothing.
Its notice and each host's line use the lane's retry wording: the session registers again within
15 s until a registration is accepted (`UNREACHED_RETRY_TEXT`), or the extra tick when one is owed.

`registrationLane` (`@legion/envoy-client/registration-lane`) is the one path by which a session
process registers. It sends one registration at a time, in the order they were asked for. A
request that carries only the session's state (`register()`: a reconnect, a relay retry, the short
retry, claude-envoy's heartbeat) rides on the next registration the lane sends, whatever its kind,
and gets that registration's answer, the topics its edge refused included. When only such requests
wait, the lane sends them as one registration through the host's own register function, which
reads the session, its topics, its roles and its delivery modes as it is sent. A request with
inputs of its own (`register({ send, fence })`: a pass's or subscribe tool's registration) is sent
by itself and gets its own visit's answer. A tool's pending subscription collects project refusals
from every registration that runs while it waits.
The lane mints a visit token at each change of session and at a DELETE of the current session,
even before the host changes its id. Queued own-input requests of the ended visit reject with
`RegistrationSessionChangedError`; state-only riders move to the new visit. An ended visit's
acceptance, short retry and backoff are cleared, while an extra tick owed stays owed. Its late
answer counts for nothing and cannot establish a session through its caller. Just before it sends
a request, inside the host's chain, the lane checks its visit and retry ownership again. An
independent request still goes when a queued short retry is dropped. It checks an own-input
request's fence and drops it unsent with the fence's error when the fence has ended. A host whose
send waits, or sends again inside one registration, checks its fence again at each send. The
registration in flight holds the lane until it ends, however long the host's send takes; the
transport bounds each listener call in it (by default `LISTENER_CALL_ATTEMPTS` ×
`LISTENER_CALL_TIMEOUT_MS` + `LISTENER_CALL_RETRY_DELAY_MS`, 10.25 s; the client's `timeoutMs`,
`retry` and `retryDelayMs` change it). Within one visit a state-only
request waits for at most the registration in flight, and an own-input request for that one and
each own-input request ahead of it; a host's chain adds its preceding steps. A state-only rider
whose carrying visit ends waits again for a registration of the new visit. Each registration hands
the host a `RegistrationSend`: `check` rechecks its visit, DELETE fence and remaining send demand,
so a host calls it again after a wait before sending; a revoked retry-only send stops, while an
own caller or state rider still needing the send continues. `counts` says whether its visit is
still current, and one that is not tells the outage report nothing; `fenced` says whether the
DELETE of its session has begun, and the host passes it to `subscribe` and to `registerWithRelay`'s
`stopping`, so no attempt and no resend of that registration follows the DELETE. A host that orders
every registry write in a chain of its own gives it as `serialize`, and the lane sends inside it.

`deregister` fences the session's registration and, when that registration has started, sends the
session's DELETE once it has ended, or at the settle bound (`REGISTRATION_SETTLE_MS` unless the
host gives its own, through `settledWithin`) while it is still on the wire, whose answer to an
attempt already sent can then come after the DELETE; a registration still waiting in the host's
chain is not waited for, and is not sent for that visit. A later registration of that session waits
until every earlier DELETE of it has ended, including one a later DELETE overtook. `stop`
drops every request that still waits, with `RegistrationStoppingError`, and what is owed; the
host's DELETE after it waits only for the registration in flight.

The lane reads outcomes in the order it sent the registrations, so the last outcome is always the
newest, and keeps what is owed. A registration that reached no listener (`EnvoyUnreachedError`)
owes a short retry after half to all of 1 s, and each retry that fails so waits up to twice as
long, to 15 s (`unreachedRetryDelayMs`). The retry is one registration and nothing else: it takes
the registration in flight when it comes as its own, and otherwise the lane sends one; with no
session current, nothing is owed. It is owed for one session: an accepted registration and a
change of visit end it. The extra tick is owed by an interval tick's timeout, 5xx or later-step
failure (`heartbeatFailed`), and by a short retry that ends in a timeout or a 5xx
(`mayHaveReachedListener`); it comes 20 to 40 s later (`heartbeatRetryDelayMs`), once. A tick whose
own registration reached nothing keeps that registration's short retry. A qualifying failure
drops an owed or queued short retry when it owes the extra tick. Until that tick fires, a
registration that reaches nothing owes no short retry. Every path's own registration still goes,
and any other path's timeout or 5xx owes nothing. `heartbeatBegan()` returns the tick's settle
function, which captures the identity of the extra-tick debt owed then and drops only that debt.
A debt created after the tick began stays owed even when its send had already started.
`retryingText` words when the session registers again, for a host's failure lines and notices, and
`acceptedAfter(mark)` says whether a registration of the current visit sent after `mark` was
accepted. Pi binds each pass and its inbound-open state to `visit()`, so returning to the same id
opens its relay again before registering and an old pass cannot establish that new visit.

## envoy.json

Every client and command reads one envoy.json holding a `dispatch` section and an `envoy` section:

```json
{
  "dispatch": {
    "enabled": true,
    "serverUrl": "https://dispatch.example",
    "token": "!secrets get DISPATCH_TOKEN"
  },
  "envoy": {
    "enabled": true,
    "url": "http://127.0.0.1:9020",
    "natsUrls": ["nats://nats.internal.example:4222"],
    "token": "listener-token",
    "natsSeed": "!secrets get NATS_NKEY_SEED"
  }
}
```

`envoyConfigPath(harness, env)` (`envoy-config.ts`) picks the file. A plugin reads its own
harness's directory and no other harness's: Oh My Pi's `$PI_CODING_AGENT_DIR/envoy.json` when
`OMP_PROFILE` names a profile other than `default`, Claude Code's `$CLAUDE_CONFIG_DIR/envoy.json`.
Without that directory it reads the file `ENVOY_CONFIG_FILE` names, else
`${XDG_CONFIG_HOME:-$HOME/.config}/legion/envoy.json`. A script outside any plugin (harness
`command`: `scripts/dispatch/ask-census.ts`, the e2e operator scripts, `claude-envoy`'s
`envoy-send`) reads `ENVOY_CONFIG_FILE` first, then the Oh My Pi and Claude Code directories in
that order (Claude Code's only under `CLAUDE_CODE_CHILD_SESSION=1`, which Claude Code alone sets,
in every Bash it runs), then the same neutral file. A relative `ENVOY_CONFIG_FILE`, harness
directory or `XDG_CONFIG_HOME` is refused, naming it and its value, when the rule would use it.
Each plugin hands the path it chose to the commands its session runs in `ENVOY_CONFIG_FILE` (Oh My
Pi sets it in `process.env` at load, Claude Code's `SessionStart` hook appends it to
`$CLAUDE_ENV_FILE`), beside `DISPATCH_HOST`; the innermost session's value wins.

The `dispatch` command reads the file its session's plugin chose: with `DISPATCH_HOST` set, the
file `ENVOY_CONFIG_FILE` names, else its host's own rule (`envoyConfigPath(host)`). A Bash that
lacks what the hook wrote, as a Claude Code subagent's can (Claude Code issue 46696), has
`DISPATCH_HOST` unset and `CLAUDE_CODE_CHILD_SESSION=1`, which Claude Code sets in every Bash it
runs; `dispatch` then takes host `claude` and Claude Code's rule, so `CLAUDE_CONFIG_DIR`, the
session's own directory, comes ahead of any `ENVOY_CONFIG_FILE` an outer session exported.
`dispatch login` reads no envoy.json, and `dispatch proxy` reads it only under
`DISPATCH_TOKEN_BROKER=1`.

`readEnvoyConfig(path, env, { cwd })` reads that file and a checkout's `<cwd>/.envoy/envoy.json`
as written, running no command, and resolves to the result: every file it reads or looks for is
read through `fs/promises`, so a read waiting on a loaded disk holds the read alone and never the
process's event loop, as do `askNudgeSetting` and the files the `*_FILE` variables name
(`readSecretFile`). Each section is strict: an unknown key is refused naming it, and
so is a top-level `natsUrls`, which belongs in `envoy.natsUrls`; a top-level section no setting
reads is ignored, with no error and no notice. JSON that does not parse is
refused at its line and column, never with the parser's message, which quotes the text it stopped
at. A missing chosen file contributes nothing and sets `missing`: each section is then on only when
its variables name it, and a section still off says `no envoy.json at <path>: Dispatch is off`
(`Envoy is off`, or `Dispatch and Envoy are off` when neither is on; Dispatch with
`DISPATCH_TOKEN_FILE` set says the lost `DISPATCH_URL` instead, below), with
`(a link to <target>, which does not exist)` after the path when it is a dangling link. A chosen
file that cannot be read or is not valid is `failed`, naming the file and the key, and both
sections are off with that error.

Nothing reads the OpenCode-era `$HOME/.config/opencode/envoy.json`. While it is there and the
chosen file is missing, the notice ends with what to do about it, decided by the chosen file's
path: for `$HOME/.config/legion/envoy.json`, whichever rule chose it,
`; <old file> is not read: mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/`;
for a profile's own file, `; <old file> is not read for this profile; copy or link it to <path>, or
write that file`; for the neutral file under a relocated `XDG_CONFIG_HOME`, as a Legion pane's is,
`; <old file> is not read under XDG_CONFIG_HOME=<dir>`, without asking anyone to move it.

No notice tells anyone to `mv` across a mount. When the old file's directory and the nearest
existing ancestor of the new file's directory are on different filesystems (`stat`'s device
differs, as in an agent box whose `~/.config/opencode` is a bind mount of its host's), the move
reads `<old file> is not read, and is on another filesystem than <new file> (a mount): create <new
file>, and move <old file> on the machine that owns it`, with no command, for the user file and the
checkout's `.opencode/envoy.json` alike; `readEnvoyConfig`'s `deviceOf` option answers a
directory's device, `stat`'s by default. The Go Dispatch server's refusal and warning follow the
same rule.

A checkout's file is the repository's, and its failure is its own: one that cannot be read or is
not valid refuses Dispatch with its error only while `DISPATCH_URL` is unset (a session's start
notice then says `<error>; not read while DISPATCH_URL is set`), Envoy never reads it, and a `.envoy`
that is a plain file is no checkout file. It may configure Dispatch alone: a top-level `natsUrls`
there is refused saying a checkout's envoy.json holds only a `dispatch` section, and an `envoy`
section, whatever it holds, is not read, which the start notice says
(`<checkout>: envoy is not read from a checkout's envoy.json; put it in <chosen file>`). So a cloned
repository neither chooses where a session's deliveries come from or which servers the user's NATS
seed signs in to, nor turns off the Envoy the session's environment configured. The Go Dispatch
server, which reads the same files, refuses to start on a checkout's `envoy` section. A checkout's
OpenCode-era `.opencode/envoy.json` is never read.
While the checkout has `.opencode/envoy.json` and no `.envoy/envoy.json`, the raw `warnings` array holds `<old file> is not read: mkdir -p <cwd>/.envoy && mv <old file> <cwd>/.envoy/envoy.json`, or, where the two directories are on different filesystems, `<old file> is not read, and is on another filesystem than <cwd>/.envoy/envoy.json (a mount): create <cwd>/.envoy/envoy.json, and move <old file> on the machine that owns it`.
Each path in that `mkdir -p … && mv …` command is one shell word (`@legion/envoy-client/shell-quote`), so a checkout whose path holds a space or a quote gets a command that pastes as it reads.
The start notice uses that raw warning.
The `dispatch` command, the three Dispatch census scripts, and the operator-dispatch helper print every physical warning line as `dispatch: warning: <line>`.
They treat CRLF as one boundary and also recognize LF, lone CR, U+2028 (LINE SEPARATOR), and U+2029 (PARAGRAPH SEPARATOR).
Formatting leaves the raw `warnings` unchanged and preserves every separator and path character.
Deployed line readers recognize the warning category; the CLI also recognizes older one-line checkout notices by their anchored legacy form and each form's fixed ending (`/.envoy/envoy.json`, optionally followed by `'`, for `mkdir -p`, and `on the machine that owns it` for the cross-filesystem form).

Each section is resolved on its own: `dispatchSettings(env, config)` reads the chosen file's
`dispatch` section and, while `DISPATCH_URL` is unset, the checkout's, and `envoySettings(env,
config)` reads the chosen file's `envoy` section alone. Both follow one rule for `enabled`:
`enabled: false` turns the section off whatever else is set; otherwise the section's fields apply,
whether or not it sets `enabled`, and it is on when its address resolves, from the file or a
variable:

|                                        | Dispatch                                    | Envoy                                               |
| -------------------------------------- | ------------------------------------------- | --------------------------------------------------- |
| off whatever else is set               | `dispatch.enabled: false`                   | `envoy.enabled: false`                              |
| its address, from the file             | `dispatch.serverUrl`                        | `envoy.url`, `envoy.natsUrls`                       |
| its address, from a variable           | `DISPATCH_URL`                              | `ENVOY_URL`, `ENVOY_NATS_URL`                       |
| `enabled: true` with no address names  | `http://localhost:8766`                     | the listener `http://127.0.0.1:9020`, no NATS server |
| off, saying so, when nothing names one | `<file> names no Dispatch server, and DISPATCH_URL is not set: Dispatch is off` | `<file> names no Envoy listener or NATS server, and neither ENVOY_URL nor ENVOY_NATS_URL is set: Envoy is off` |

So a file `{"envoy": {"url": …, "token": …}}` with no `enabled` is on with its bearer, and so is
`{"dispatch": {"serverUrl": …, "token": …}}`; a section holding only a token is off until a variable
names its server. `DISPATCH_URL` replaces a checkout's file whole: while it is set, the checkout's
server, token and `dispatch.enabled: false` are neither used nor refused. Otherwise a checkout
contributes only its `dispatch.enabled: false`, or a `dispatch.serverUrl` with the `dispatch.token`
written beside it, which is an address: its `dispatch.enabled: true` alone turns nothing on, since it
would name the default server and draw a variable's token to it. A checkout's `dispatch.serverUrl`
without its own token is refused, and so is its `dispatch.token` without its own
`dispatch.serverUrl`, unless `DISPATCH_TOKEN` or `DISPATCH_TOKEN_FILE` replaces it. A checkout's
server with its own token points the session at that server as that token's holder, whichever
server it names, the user's own included; what a checkout cannot do is take the user's token, or a
variable's, anywhere.

A `token` or `natsSeed` value starting with `!` is a command (`fileValue`): it runs under
`/bin/sh -c` in the directory of the envoy.json that names it, never the session's working
directory, so `./bin/token` or a directory-configured shim (mise, direnv) resolves against that
file and not whatever repository the session started in. It runs in its own process group for at
most 10 s, and its trimmed stdout is the value. The read waits for it without holding the process:
every resolver that can run one (`fileValue`, `fileBearer`, `dispatchSettings`, `envoySettings`,
`sessionSettings`, `sessionDispatchSettings`, `sessionEnvoySettings`) returns a Promise, so the
session's timers, deliveries and NATS pings are served while it runs, and `sessionSettings` runs
the two sections' commands at once. The command's exit status decides: a command that exited 0
has printed its value even when a process it left running holds stdout open; a timeout kills the
whole group. The group also ends with the process however the process ends: its own exit, a
signal it handles through `process.reallyExit` (as Oh My Pi's SIGINT, SIGTERM, SIGHUP and
fatal-error handlers do), or a SIGKILL. A watch in the group (`spawnWatched` in
`src/process-group.ts`) reads a pipe the process holds and kills the group once the kernel has
closed it. The command's stdout goes to a file whose name is removed before the command starts,
so no exit leaves the value on disk under a name. It runs only when its section's resolver is
about to use the value (the section on, no variable overriding the field). A Dispatch read given
`commands: "kept"` (`fileValue`, `fileBearer`, `dispatchSettings`, `sessionDispatchSettings`)
never runs it: only an outcome a run already kept in the process answers, and with none Dispatch
is off with an error saying the command has not run. `commands` may instead be a function, for a
caller whose deadline the reads before the command spend too (the Codex hook): a read that would
start the command asks it just before the start, once the command's output file is made, and an
answer of `kept` reads as above. Its value
is kept for the process, shared across module instances (one map on `globalThis` under
`Symbol.for("legion.envoy-config.commands.v1")`, since Oh My Pi loads each extension instance, a
`task` subagent's included, as a fresh module, and pi-envoy and pi-legion, released separately,
each bundle this module; a change to an entry's shape takes a new key), and keyed by the command,
its file and its working directory. A read that starts while the same command runs, in any of
those instances at or after this change, waits for that run rather than starting another (a second
map, of the runs under way, under `Symbol.for("legion.envoy-config.command-runs.v1")`); a bundle
from before it keeps no such map, so a read in it starts a run of its own. A command that ran out
of time is kept as failed for the life of the process: a hanging command never runs again in that
process, since each run would hold every read waiting on it for the whole 10 s. A failure that
ended on its own (a non-zero exit, empty output, more than one line) is kept for 60 s
and then the command runs again, so a cause that clears (a keyring unlocked after the session
started) needs no restart. The `dispatch` command is one process per call, and each Claude Code
hook one per event, so a `!` token runs once for each. A non-zero
exit, a timeout or empty output is an error naming the field and the file, never the output. A
value with whitespace or a control character inside it, written, printed by a command, or given in
`DISPATCH_TOKEN`, `ENVOY_TOKEN` or a `_FILE` variable's file, is refused without being echoed, since
it cannot go in a header as one bearer. A checkout's file is the repository's, so a command in it
is refused.

`envoySettings` is the Envoy a session uses: `{ enabled: true, url, token, inbound, heartbeatMs }`,
or a `SectionOff`, `{ enabled: false, notice, error }` with exactly
one of the two set. A `notice` says why nothing is wrong: `<file> sets envoy.enabled to false:
Envoy is off`, `<file> names no Envoy listener or NATS server, and neither ENVOY_URL nor
ENVOY_NATS_URL is set: Envoy is off`, or the missing-file text. An `error` names what could not be
read or used. `ENVOY_URL`, `ENVOY_NATS_URL` (comma-separated), `ENVOY_TOKEN_FILE` then
`ENVOY_TOKEN`, `NATS_NKEY_SEED_FILE` then `NATS_NKEY_SEED`, `NATS_AUTH` and `ENVOY_INBOUND` each
override their own field of the section; with no `envoy` section, `ENVOY_URL` or `ENVOY_NATS_URL`
alone names an Envoy, which is how a Legion pane gets the one its daemon names. An empty `ENVOY_*`
or `NATS_AUTH` variable counts as unset; an empty `NATS_NKEY_SEED_FILE` or `NATS_NKEY_SEED` is
refused, naming it. `inbound` is how the session takes inbound messages: `{ natsUrls,
natsCredential }`, never with an empty `natsUrls`; `{ relaySetting, relayCredential }`, the
listener's relay socket (below); or `{ off }`, `off` saying why: `Envoy has no NATS server
(envoy.natsUrls, ENVOY_NATS_URL)` when nothing names one, a credential's refusal (below), or
`this session opens no NATS connection` for a caller that opens none (`{ nats: false }`: the
`dispatch` command, `claude-envoy`'s `envoy-send`, pi-legion's extension). `ENVOY_INBOUND`, else
`envoy.inbound`, chooses between the first two: `nats`, or nothing set, is NATS, resolved as
before; `listener` is the relay socket at `<ENVOY_URL>/v1/sessions/<session>/relay`, presenting the
session's broker credential (`relayCredential`, `brokerCredential`), which is the only credential
the socket admits. `listener` is refused, turning off inbound messages alone, beside a NATS server
(`ENVOY_INBOUND is listener, and ENVOY_NATS_URL names NATS servers: set one of the two`, or the
file's `envoy.natsUrls`), with a bearer for the listener, on a machine with no broker route, and for a
caller that names no session (`noSessionNamed`); a listener at a plain http address of another
machine turns Envoy off as a whole (`localhost`, 127.0.0.0/8 and `::1` may stay plain http); any
other value is refused as `ENVOY_INBOUND
is neither nats nor listener`, never echoing it. The NATS credential is resolved only when there
are NATS servers to use it on, so a caller that opens no NATS connection resolves none.
A seed is the credential wherever one is set. Otherwise
`NATS_AUTH`, else `envoy.natsAuth`, names it: `broker` is the session's broker token, and `none`, or
nothing set, is no credential, whatever broker route the machine has, since that route says nothing
about whether the hub runs an auth service. `broker` on a machine with no broker route
(`NATS_AUTH is broker, but <gap>`), `broker` beside a seed (`NATS_AUTH is broker, and
NATS_NKEY_SEED names an nkey seed: set one of the two`), the file's `broker` with an
`ENVOY_NATS_URL` naming other servers than the file's own (`ENVOY_NATS_URL names other servers
than <file>'s envoy.natsUrls; set NATS_AUTH=broker for them`, as for the file's seed) and any other
value (`NATS_AUTH is neither broker nor none`, never echoing the value, which may be a credential
pasted into the wrong place) turn off inbound messages alone. A set `_FILE` pointer that
cannot be read is refused, never a fallback. The file's `envoy.token` goes with `ENVOY_URL` only
when it names the origin of the listener written in the file (`http://127.0.0.1:9020` when it names
none), and is otherwise refused with `ENVOY_URL names <origin>, but <file>'s envoy.token is for
<origin>; set ENVOY_TOKEN or ENVOY_TOKEN_FILE for it`; an empty `envoy.token` is refused, as an
empty `dispatch.token` is. A refusal of the listener's bearer turns Envoy off with that `error`.
The file's `envoy.natsSeed` goes only with the servers written in the file, since a server that is
not the real one can relay the real server's nonce and replay the signature: `ENVOY_NATS_URL` gets
it only when it names those servers, compared as a set of normalised URLs (scheme and host
lower-cased, a trailing `/` dropped, and the default port 443 for `wss` or 4222 otherwise written
when none is, so `nats://a:4222` and `nats://a:4222/` pair), and is otherwise refused with `ENVOY_NATS_URL names
other servers than <file>'s envoy.natsUrls; set NATS_NKEY_SEED_FILE for them`. The seed is for NATS
alone, so its refusal (that pairing, a `natsSeed` command that fails, or a seed variable that cannot
be read) leaves Envoy on with its listener and bearer, and turns off inbound messages: `inbound.off`
names the refusal. A credential from the variables
goes with whatever address resolves. `natsAuthOptions` takes the resolved credential and names a
seed's source when it is not a user seed; `natsSeedFromEnvironment` resolves one from the two
variables alone.

Every caller resolves through `session-settings.ts`. `sessionConfigFile(harness, env)` is the file
`envoyConfigPath` chooses, with the rule's refusal of a relative path as `error` instead of a
throw, so a plugin that cannot work out its file still loads, with both sections off;
`handedConfigFile(env)` is the file `ENVOY_CONFIG_FILE` names, the one a plugin hands its
session's commands, or null when that is unset or empty. `sessionSettings(file, env, { cwd, nats
})` reads it once and returns both sections (`dispatchSettings`, `envoySettings`) and the one
notice the session shows at its start: the file's error (`<error>: Dispatch and Envoy are off`),
the missing file's notice, the missing-file text for a section still off when a variable turned
the other on, the lost-`DISPATCH_URL` notice for Dispatch when `DISPATCH_TOKEN_FILE` is set and no
server is named (below), or a section's own error (`Dispatch is off: <error>`,
`Envoy is off: <error>`), then what a checkout's files hold that the session does not read (its
`envoy` section, its `askNudge` section as `askNudge in <checkout file> is not read; set it in
<session file>`, the file's own error while `DISPATCH_URL` replaces it, or its
`.opencode/envoy.json`), then, for a session that opens a NATS connection (`nats` not `false`),
that an Envoy that is on takes no inbound messages: `Envoy's inbound messages are off:
<inbound.off>; the Envoy tools still work`. Otherwise a file that turns a section off, or holds no
section for it, says nothing.
`askNudgeSetting(file)` reads the session file's top-level `askNudge` section, read now, on its
own, so a section that does not parse never fails the Dispatch or Envoy read.
`{"askNudge":{"enabled":false}}` turns pi-envoy's run-end self-check off.
A missing file or section leaves it on.
An invalid setting leaves the file switch on, with an `error` naming the file and `askNudge.enabled`.
It returns `SessionSwitchSetting`.
It does not change Dispatch or Envoy settings.
The caller supplies only the session's file, never a checkout's `.envoy/envoy.json`.
`readEnvoyConfig` records a checkout's `askNudge` section in `checkout.askNudgeError`, not in `warnings`.
`sessionSettings` includes it only in the startup notice, so Dispatch CLI calls print no notice for this section.
pi-envoy also disables this check when `ENVOY_ASK_NUDGE=off`, regardless of the file setting.
The plugin adds the effective state to each invalid-setting warning at startup.
It says the check stays on only when neither form disables it.
Otherwise, it says which form turns the check off.
`sessionDispatchSettings(file, env, { cwd })` reads
Dispatch alone, now: `{ dispatch, warnings, missing }`, Dispatch's resolution beside the files the
read found and did not read and the missing-file record, for a command, which says the `warnings`
itself, and for a plugin whose Dispatch calls follow a file that changes. `activeDispatchSettings`
turns its `dispatch` into the configuration a caller uses, null when nothing configures Dispatch,
or a `dispatch config: <reason>` throw. `sessionDispatchUrl(file, env, { cwd })` resolves to the
URL alone (`dispatchUrl`), without the token's value, so no `!` command runs, or undefined when
Dispatch is off before its token is read: what a caller on a deadline names to
`readSessionAnswers` as `dispatchUrl` while a kept resolution is off with an error, so only the list
read from that URL stands in. `sessionEnvoySettings(file, env, { cwd, nats })` reads
Envoy alone, for a command such as `envoy-send`.

## Dispatch

`dispatch-http.ts` sends the native Dispatch JSON API with the configured bearer
token. `dispatch-execute.ts` validates a call against its shared spec, derives
the caller's session origin and Legion issue reference, executes the operation,
and returns its text and typed details. No result carries a subscription topic:
`dispatch ask` and an ask reply through `dispatch comment` return
`details.follows = { ask }` (the session follows that ask server-side).
A write can print `envoy_subscribe notifications.dispatch.issue.<PROJECT>.<KEY>.>` to suggest a subscription to the whole issue.
It prints no hint if an existing subscription covers the issue or if the client cannot read the session's subscriptions.
`dispatch-subscribe.ts` turns `details.follows` into the one-time host notice.
`dispatch-first.ts` reads the `dispatch-first` skill from a plugin's staged `skills/` and wraps it in
`DISPATCH_FIRST_MARKER`, the text pi-envoy and claude-envoy inject into a session with Dispatch.

`DispatchClient` sends named `POST` and `PATCH` calls, and the `PUT` that takes a direct post (`acceptCommentDelivery`), under one key, except the read-only `deliveryRank` and `deliveryRankAcross` POSTs.
Those routes declare `NoRequestKey` and neither store nor replay their answers.
Raw `sendRoute` calls also carry no key.
Each keyed JSON or multipart call mints a `crypto.randomUUID()` `Idempotency-Key` once (`#writeCall`), or uses
the key its caller gives (`docEdit` and a project's upload take one, and an empty key names
nothing: [`docs/write-answers.md`](docs/write-answers.md)), and sends it on every attempt: the
write's own attempts, the re-send after `401 BROKER_TOKEN_NOT_ACTIVE`, and each retry after an old
build's answer of no route.
So Dispatch makes the write at most once however many attempts of one login reach it within 24
hours and answers a repeat without making it again
([Keyed writes](../../docs/site/src/content/docs/dispatch/server/keyed-writes.md#keyed-writes) says with what).
A `GET`, any other `PUT`, `DELETE` or the read-only `deliveryRank` and `deliveryRankAcross` POSTs carry none, the `DELETE` of
`deleteComment` and `deleteMessage` included, and each is sent
again after `429 OVERLOADED` or `429 EDIT_QUEUE_FULL`, which Dispatch answers before the request
runs, and a `GET` also after `503 DATABASE_BUSY` or `503 REQUEST_TIMEOUT`, each time once the
answer's `Retry-After` passes, three sends at most.
A read, which is each `GET` and the two read-only POSTs, also goes out once more when no answer comes
(`second-ask.ts`): after 10 s without progress (`READ_SILENCE_MS`), or at once when its connection
breaks before the whole answer is here. The headers and each part of the body are progress.
Each request of a read has a connection and a credential of its own: on a kept connection that breaks,
Bun sends a `GET` again by itself, with the same single-use proof, and Dispatch answers that with 401.
A silent first request goes on beside the repeat. The first whole answer counts and ends the other
request, but a 408, 429 or 5xx ends nothing while the other request still runs: a busy Dispatch may
refuse the repeat of a read it is about to answer. One repeat is all a read gets, however often it is sent, and the client's deadline
bounds every send. A server that no connection reaches gets no repeat,
and a read that ends within those 10 s, as a hook's does, starts no timer for them.
No Dispatch request follows a redirect
(`redirect: "manual"`): Dispatch's API
answers none, and followed, a 301, 302 or 303 turns a write's `POST` into a `GET` whose 2xx would
read as the write's answer, while a 307 or 308 sends it again to another origin without its
credential.
The body is encoded once
for the whole call, a multipart form under a boundary of its own, since a retry whose bytes differ
from the first attempt's is a different request to Dispatch and its key is refused.
A transport
failure, any 5xx but `503 CHECK_STATES_UNSETTLED`, a 408, a 429 and Dispatch's `409 KEY_IN_FLIGHT`
(`retriesUnderKey`, the rule the page shares from `@legion/contracts`) are asked again under that
key, `DISPATCH_WRITE_RETRY`'s
pace: at most five attempts, 1, 2, 4 and 8 s apart, a longer `Retry-After` waited instead, and no
attempt started more than 30 s after the first.
After `429 EDIT_QUEUE_FULL`, a refusal that stores nothing, the fifth attempt is not the last: the pause stays 8 s, or a longer `Retry-After`, and no attempt starts more than 48 s after the client was made (`queueFullWithinMs`).
An attempt that goes 20 s without progress before
its answer begins (`silenceMs`) is cut off and asked again the same way, so a write Dispatch is
slow to finish is answered `409 KEY_IN_FLIGHT` and then replayed rather than waited on for the
whole deadline.
Progress is a read of the body, or Dispatch reporting that it has read more of it.
A body of a megabyte or more goes out as a stream read 64 KiB at a time, with its `Content-Length`, and each read restarts the bound; a smaller body leaves in one write.
Bun's fetch reads the
next 64 KiB only once the connection's buffers have room for it, and they hold megabytes, so on a
slow line the reads come seconds apart and the last read comes while megabytes are still to go.
Measured in build pods
against a stand-in Dispatch that reads at a fixed rate, with the 20 s bound counting the reads alone: at 128 KiB/s an
upload was cut off 20 s after its last read, 0.88 MiB of its 12 MiB short of the stand-in, and at
64 KiB/s 20 s after a read part way through, 9.88 MiB short.
So while such an upload waits for its answer and has not moved for a quarter of the bound (5 s), the client asks Dispatch how much of the body it has read (`GET /api/v1/request-keys/{key}/received`, one ask at a time, each given 5 s to answer).
An increase in the count Dispatch reports restarts the bound, dated at the moment the ask before it went out, since Dispatch read the new bytes after it answered that ask: an upload whose bytes reach Dispatch at least once every 10 s is not cut off for silence, and one whose bytes stop is cut off within 20 s of the last byte Dispatch read.
Dispatch keeps that count per process, in the memory of the process that reads the body, so an ask that reaches another replica, or a Dispatch older than the route, is answered 404, which tells the client nothing.
The bound then counts the reads alone: an attempt is cut off when its next read takes longer than `silenceMs`, or when the rest of its bytes and Dispatch's answer after its last read take longer together, and either can happen while the upload is still going out.
The `dispatch` command's client ends every call, an upload's included, at its 60 s deadline (`DISPATCH_TOOL_DEADLINE_MS`), so an upload through the command must finish within 60 s: 5 MiB at 128 KiB/s takes 40 s, and 12 MiB takes 96 s, which no attempt bound can save.
Once a small write's attempt was cut off for silence or answered `409 KEY_IN_FLIGHT`, Dispatch may still be running it.
The client asks every 3 s at most until 55 s after construction (`inFlightPauseMs`, `inFlightWithinMs`), then every 10 s (`runPauseMs`), honoring a longer `Retry-After`.
It asks until Dispatch's run limit and one lease after the attempt that could have started the run: 10 minutes plus 60 s (`IDEMPOTENCY_RUN_LIMIT_MS`, `IDEMPOTENCY_LEASE_MS` in `@legion/contracts`).
That window is read once, so repeated silence never extends it.
The default 60 s deadline extends once to the first run window's end and one silence interval for the final answer.
Later requests on that client share the same finite deadline, including the owner read or next write of a multi-step command.
Neither a later request nor another run wait renews it.
For each write that waits, the `dispatch` command prints one line on stderr saying that it waits, under which key and for how long at most.
It says the write is still running only after Dispatch answered `409 KEY_IN_FLIGHT`; after silence alone it says it may still be running.
A body of a megabyte or more keeps the five-attempt schedule, since each repeat sends it whole again: an upload, and a call that stores nothing with such a body, such as the round trip of text near a megabyte or of a file of about 768 KiB or more, which goes as base64 inside JSON.
After `429 EDIT_QUEUE_FULL` such a body is also sent past the fifth attempt, whole each time, until the same 48 s.
A call that stores nothing with a body under a megabyte, such as a conversion, a related-item check or a dry run, keeps only the in-flight asking: once an attempt may still be running it asks every 3 s at most until 55 s, with no run window, no deadline extension and no run-wait notice.
Without evidence of a running write, no ask starts more than 55 s after the client was made.

A caller's named `deadlineMs` or `signal` still ends the wait.
In-process delivery replies name a minute of their own (`DISPATCH_IN_PROCESS_DEADLINE_MS`), and takes of a person's post a deadline of their own (`USER_TURN_ACCEPT_TIMEOUT_MS` in `@legion/pi-shared/accept-user-turn`: 10 s for a message, 18.75 s for a comment, which leaves time for the no-route waits), rather than holding an agent's turn or delivery queue for a whole server run.
At a deadline a write in the run wait throws `DispatchWriteUnsettledError` with `running` set, naming its key and saying it is still running on Dispatch, or may be after silence alone.
The same request under that key collects the outcome once Dispatch's run ends.
Callers post no replacement error reply over a reply that may still be running.
`dispatch result --project` also sets `runWithinMs: 0`, preserving its final reserve (`ResultBound`).
The credential gets the remaining budget less the request's reserve (`#credentialSignal`).
Its trade still runs under its own 30 s bound for other requests that share it.
The original retry and silence values come from 3,612 successful `dispatch` write commands timed whole between 2026-10-31 21:00Z and 2026-11-02 07:30Z (p50 1.8 s, p95 19.6 s, p99 45.5 s).
How a write ends is one transition table (`write-outcome.ts`, `writeStep`), and the write
loop (`#sendWrite`) decides nothing else.
A write is in one of two states: nothing sent, or may have landed.
An attempt may have landed when it got a 5xx, a 408 (`mayHaveReachedServer`: a hop in
front of Dispatch can answer 408 after it forwarded the write) or `409 KEY_IN_FLIGHT`, was cut off
for silence (an upload's included), failed in transport after it went out (a reset after Dispatch
read it), its answer's body broke off or was ended by the deadline or the caller's stop, or it was
ended by either while it was in flight; a refused connection, a name that did not resolve and a
429 reached nothing.
Every answer's body is read inside its attempt, so a 2xx settles only once its body is read whole.
From "may have landed", only a 2xx Dispatch wrote, read whole (not an empty,
untyped or non-JSON one; a bodiless 204 or 205 is one; not one that names no key back or another
request's), `409 KEY_COMMITTED` (a landing) or a final refusal settles the write.
Dispatch's keyed
layer names exactly the request's key back on every answer it gives a keyed write, so only an
answer that does can settle it.
A final refusal is one of these:

- an answer marked `Idempotency-Replayed: ?1`: Dispatch's stored answer, or a recovery replay;
- `422 KEY_REUSED`. Every attempt of one call sends the
  call's one key and its bytes encoded once, and Dispatch's digest covers the method, the route
  pattern, its path values, the query, the content type less its boundary, and the body
  (`writeRequestFields`), so a key held under another digest was claimed by no attempt of this
  call. That needs the client never to send one key for two different writes: `#writeCall`
  (`src/dispatch-http.ts`) mints one per call, `dispatch-keyed-writes.test.ts` ("send one
  Idempotency-Key per write call") shows five writes going under five keys, and
  `dispatch-write-outcomes.test.ts` fails any run whose attempts carried two keys. A caller that
  names its own key (`projectArtifact`, `docEdit`) names one intent with it, so `KEY_REUSED` there
  means another writer of that intent;
- a fresh answer that has a 4xx status `storedStatus` keeps
  (not 401, 408 or 429), and has none of the keyed layer's own codes `KEY_IN_FLIGHT`,
  `KEY_COMMITTED` and `KEY_REUSED`: a handler answered under the key's claim, and Dispatch keeps
  that answer for the key;
- a fresh `503 CHECK_STATES_UNSETTLED` (`isStoredKeyAnswer`): a test handoff whose wait for the
  check states its issue's results changed ran out, which records nothing, from a release whose
  test handoff waits for its check states. Dispatch keeps it for
  the key on every route, as it keeps another 5xx only of a run that keeps its failure
  (`storedAnswer` in `request_keys.go`), so it is not asked again, and a repeat under the key,
  such as the poll after an attempt cut off for silence, is answered it again, replayed, rather
  than writing the handoff once the states settle later.
  `dispatch handoff-write` prints it as `CHECK_STATES_UNSETTLED: …` and exits 1; a second
  `dispatch handoff-write` mints a new key and records the handoff once the states are published.

An echoed 401 settles nothing either: the keyed layer releases the key on it, and it can come
after the handler committed, so the write may have landed (`uncommitted-401`).
A refusal made
before the key claim echoes no key (a 401, a 403, a 413, `400 REQUEST_BODY_UNREADABLE`), and
neither does a build without the keyed layer, so each leaves the write unsettled.
An echoed key alone does not prove that a write committed, because failures before the key claim can echo it too.
The key decides
only how a final answer reads; every retry goes regardless.
Each clause holds only once every replica runs `b1c42d1d7d` (below).
Even the run wait is far shorter than the 24 h `IdempotencyKeyTTL` (`packages/envoy/internal/contracts/generated.go`), after which Dispatch deletes a key and claims a later request under it fresh.
A 2xx that is no answer of Dispatch
settles nothing from either state: one whose body is empty or not typed JSON (a captive portal's
200 page; every Dispatch write answers JSON, or a bodiless 204 or 205), whatever key it names back,
and one that names no key back, or another request's key, whatever its body but JSON that does not parse, which is asked again (a proxy's page, a
gateway's own JSON 201), since every answer the keyed layer gives a keyed write names its key back
(`foreign-2xx`).
Every other end — a 3xx,
a page something in Dispatch's place wrote, a refusal Dispatch's auth made before its keyed layer
ran (a 401, `403 READ_ONLY_TOKEN`, a second `401 BROKER_TOKEN_NOT_ACTIVE`), a credential that
cannot present, no route to the end, the deadline, the caller's stop, or no attempt or time left,
a 5xx included — is `DispatchWriteUnsettledError`, with what ended it as its cause and the
write's key as its `key`.
Before anything may have landed, a write that ends is told that event's own error: the refusal (a
3xx included, which says nothing reached Dispatch), the transport's failure (a refused connection
on every attempt is told as Dispatch being unreachable), the credential's, the deadline's (the last answer's refusal, where the wait it ends followed one)
or the stop's.
A credential whose trade goes on (the broker credential's fail-fast `TradeRetryingError`)
is presented again on the write's pacing, and before anything may have landed a deadline or a stop
that ends the wait after it ends the write with that credential's error (after a landing, the write
is unsettled with the deadline's or the stop's own); a trade still unanswered, a pod's registration
still pending (each told only once the credential has waited out its share of the deadline) and a
credential refused for good end the write at once.
A write presents as one identity.
Dispatch keys
a write per login: the person, the service, the CI job of a results token, the two sessions of a
delegated token, or the shared agent token (`requestKeyLogin`), so a repeat
as another person or as the machine is a new key there and could run the write twice.
The client's
pin is stricter than that key on purpose: an identity is the session and the broker variables the
client was made from as well as the sign-in it trades (`RequestCredential.identity`), since the
client cannot tell whether another session trades as the same person.
So once an attempt may have
landed, a presentation as another identity (a sign-out, a sign-in, a session switch) is never sent,
and the write ends unsettled with its key; before that, a repeat reaches no handler and goes as the
new identity.
One change no identity sees is the broker binding another person to the same sign-in between two trades of one write; the broker does not do that today.
When the write ends unsettled,
the error says Dispatch finishes an attempt it received, and to read the write back before sending
it again, since a new command sends it under a new key; a write whose deadline ended while
Dispatch may still run it (`running`) says instead that the same request under its key collects
the outcome.
A call that writes nothing (the markdown round trip, the related search, a result's dry run)
never leaves "nothing sent", so it keeps its own answers.

The write-state table (`write-outcome.ts`) uses declared answer rows (`dispatch-write-rows.ts`).
Each keyed POST or PATCH declares the row its callers read and whether it stores anything.
The unkeyed `deliveryRank` and `deliveryRankAcross` POSTs bypass that table and return their complete JSON answers.
The markdown round trip, related-item check and result dry run store nothing.
A successful keyed answer is usable only when the table settles on it and it matches the row.
It must name this call's key back, with its body read whole as JSON or a bodiless 204 or 205.
Extra members from a newer server are allowed.
Such a 2xx proves commitment even when its JSON is not the row, or it carries no body where the row needs one.
It is `DispatchWriteLandedError` with `ANSWER_LOST`, not a retry.
An echoed `KEY_COMMITTED` or replayed `ANSWER_NOT_KEPT` is also a landing.
A non-storing keyed route instead reports `DispatchAnswerMissingError`.
A 2xx without the matching key cannot settle a storing write.

Every Dispatch that carries `b1c42d1d7d` runs the keyed layer on its `POST` and `PATCH` routes,
except read-only computations declared `NoRequestKey`, such as delivery rank.
The deploy order below says when the client may rely on that.
A keyed retry therefore always sends the same key and encoded body again, without probing `/healthz` or keeping
process or session memory of a server capability. A transport failure, a silence cut, a gateway or
Dispatch 5xx (but `503 CHECK_STATES_UNSETTLED`, which Dispatch keeps for the key), a 408, a 429 and
`409 KEY_IN_FLIGHT` each retry within the write's pacing and
deadline. `dispatch-keyed-resend.test.ts` uses a Bun stand-in that stores one comment for a retry
under its key while `/healthz` is unavailable. `dispatch-keyed-resend-live.test.ts` starts a real
Dispatch whose first caller lookup answers 503 before it stores anything, then proves the client's
same-key resend stores one comment. `dispatch-write-outcomes.test.ts` drives every (state, event)
pair and every sequence of events up to its limits.

Before sessions use this client, every replica that can serve a write route must run
`b1c42d1d7d` or later; only then does a final refusal prove that nothing earlier landed. An older
build runs the handler with no key when it cannot resolve the caller or the body is past its limit
(`keyedWrites`), so an earlier attempt can land unkeyed and lose its answer: this client's retry
under its key then runs the write again, and a fresh echoed refusal or a `KEY_REUSED` after it
would read as nothing written. A fleet commit that names `b1c42d1d7d` while a rollout is still
going does not prove that every replica runs it.

A non-2xx answer is thrown as `DispatchServiceError`, unless it leaves a write unsettled, is a
`409 KEY_COMMITTED` (a `DispatchWriteLandedError`, or a `DispatchAnswerMissingError` for a call
that stores nothing; below), or is an answer the airlock proxy wrote itself before anything of the
write left it (`Cipher-Proxy-Forwarded: false`), which is an `AirlockRefusedError`.
Dispatch's own refusal, JSON with a string
`error`, is the error's message under its `code` (`HTTP_<status>` when the server set none), with
`fromDispatch` true. Any other body — a gateway's HTML page, an empty body, JSON of another shape —
did not come from Dispatch, so it is a `DispatchGatewayError` (`fromDispatch` false) whose message
names the method, the request's URL as built where the configured URL is a plain http(s) URL and
that URL's fixed phrase otherwise (`requestForText`, `@legion/contracts/log-text`; never the
bearer, which is a header), the status and reason phrase, a one-line plain-text excerpt of the
body, and what asking again can do. The excerpt
drops scripts, styles and tags, reads at most the body's first 64 KiB in linear time, and, like the
reason phrase, has the value after `Authorization:`, `Bearer` or `DPoP` redacted, every value shaped
as a JWS (`eyJ…`, a proof or a JWT) wherever it stands, escaped or in a list, and every run of 8
or more of the characters of each token the client presented lately (its credential's now, and
those it sent before a renewal: `SentTokens`, `excerpt.ts`; a shorter token only whole), so a copy
cut short, split by markup or overlapping another leaves no such piece. A body none of whose read
part is text is named
by its size in bytes; only a body with nothing in it is "an empty body". A status that cannot clear
answers the same until the Dispatch URL, or whatever
answers in its place, is fixed. A 5xx, 408 or 429 may clear: a GET may succeed on a retry.
So may the unkeyed `deliveryRank` and `deliveryRankAcross` POSTs or a keyed POST whose route stores nothing
(the markdown round trip, the related search, a result's dry run), and so
may a write answered 429, the gateway's own rate limit, which it sends before it forwards anything
(`mayHaveReachedDispatch` false); a write answered 5xx or 408 may or may not have reached Dispatch,
since a gateway can time a request out after it forwarded it, so the advice is to check whether it
took effect before retrying. A write the gateway answered so on its last attempt ends
`DispatchWriteUnsettledError`, as the write table above says. The error's `answer`,
`advice`, `transient` and `mayHaveReachedDispatch` let a caller that knows more about its own
request, such as `dispatch issue-update`'s close path, give its own advice instead. The executor
reads a status as Dispatch's meaning (a 404 as no linked issue, no such document, or a server
without the route) only when `fromDispatch` is true. A 2xx is no answer of Dispatch's either where
its body is empty, not typed JSON (`application/json` or a `+json` type, letter case aside, as
Dispatch's own rule reads it) or not JSON, but for a bodiless 204 or 205: every route this client
reads as JSON answers JSON (`WriteJSON`), so such a read is a `DispatchGatewayError` too, naming
the body the same way, and a retry may succeed, since a proxy or a captive portal in the way can
be got past. Before, its text was handed back as the route's answer, and `dispatch open-asks` read a
portal's page as no asks at all. Such a 2xx reaches that advice only for a read, an unkeyed `PUT`
or a `DELETE`: a keyed write's 2xx is read by its own table
(`write-outcome.ts`), which says the write may have landed. A 2xx such a read gets that carries
`Content-Disposition: attachment` is a stored file's bytes, as Dispatch serves a file's version and
each version a document keeps from the file it was before a Markdown upload made it one, whatever
their type: it is refused with a plain `Error` before its body is read, never parsed and never
asked again, since a file saved as JSON can spell any answer, a document version holding `""` among
them. `docRead` of such a version fails so; `fileVersion` reads its bytes.
`readRoute` and `sendRoute`, which send the route `dispatch api`'s caller wrote, give every 2xx
but Dispatch's JSON back as the bytes that came, with its Content-Type (`RouteAnswer`): a file
version's bytes and a document version's Markdown download are such answers, and an answer that
carries `Content-Disposition: attachment` is stored content whatever its type, JSON included, so it
is never parsed. A 2xx whose body holds a credential the request presented, a token or its DPoP
proof, is refused instead (`DispatchCredentialEchoError`, code `CREDENTIAL_ECHOED`), since no
route of Dispatch's answers the caller's own credential.

`DispatchWriteUnsettledError` is deliberately not a `DispatchServiceError`, since a caller reads
one as a refusal Dispatch decided: its message is the last answer or failure, the number of
attempts, why the write may have landed (Dispatch's own 5xx, which it answers when a write fails,
which can be after it committed; an attempt or an earlier attempt that may have reached Dispatch;
or one Dispatch was still running), and that the write may or may not have taken effect, so check
before running it again - a new command is a new key. Where that last answer is one of the two
503s of the bound of one server transaction, the message says what it means instead
(`boundEnding`): after `TRANSACTION_TIMEOUT` that the attempt was stopped before its commit and
wrote nothing, after `TRANSACTION_OUTCOME_UNKNOWN` that its outcome is unknown, and after either
that sending the write again is safe, under its key where it carried one. `key` is the key every attempt carried and
`last` what ended the write, so a caller still reads a 5xx's code and status there; its `answer`
is the message's first clause, which a caller with its own account of the write, such as
`dispatch issue-update`'s close path, joins that account to in place of the rest. A write that
ends with no answer at all names the request: its last attempt failed on the network ("failed on
its last attempt (<the failure>)"), was cut off for silence ("made no progress for 20 s, so it was
cut off"), could not present its credential for another attempt ("could not present its credential
for another attempt (<the failure>)"), was stopped by its caller ("was stopped by its caller with
no definitive answer"), or the call's deadline ended it while an attempt was out or after one
that may have reached Dispatch ("had no definitive answer when its deadline ended it"). The client
throws a transport failure as a `DispatchUnreachableError`, naming the configured URL and the
failure's class, never the runtime's message, and the advice for a moved URL ("Dispatch at <url>
is unreachable: …"): a read prints it as it stands, and an unsettled write quotes it whole as its
failure. An unkeyed PUT or a DELETE, and `dispatch api`'s write through `sendRoute` (any method but GET, a
POST or a PATCH among them), carry no key, and each is sent again only where Dispatch ran none of
it: after `429 OVERLOADED` or `429 EDIT_QUEUE_FULL`, which Dispatch answers before the request
runs, each time once the answer's `Retry-After` passes, three sends at most; once more after
`401 BROKER_TOKEN_NOT_ACTIVE`; and, for an unkeyed PUT or a DELETE, after an old build's answer of no
route. Unlike a GET, none is sent again after `503 DATABASE_BUSY` or `503 REQUEST_TIMEOUT`, which
can follow an earlier commit of the write. Each is unsettled the same way, with one attempt and no
`key`, when
its transport fails after it went out, its answer's body breaks off after the status came, the
call's deadline ends it in flight or Dispatch answers its own 5xx (`#send`, which reads such a
write's whole body inside the request), but for its `503 BROKER_UNAVAILABLE` and
`503 PROOF_STORE_UNAVAILABLE`, which it answers before any handler runs (`tokenNotChecked`),
its `503 CHECK_STATES_UNSETTLED`, a test
handoff's definite refusal that recorded nothing and that the keyed layer stores as a key's answer
(`isStoredKeyAnswer`), and its `503 TRANSACTION_TIMEOUT`, a write the bound of one server
transaction stopped before its commit, which wrote nothing (`storedNothing`), each thrown as the
`DispatchServiceError` it is. The unsettled write's
message says to check whether it took effect before retrying it, with no words of a key. A body
lost so names the request and the status
("lost the body of its <status> answer (<the failure's class>)"), as a keyed write's does. A
gateway's 5xx to it stays a `DispatchGatewayError`, whose advice already says the write may or may
not have reached Dispatch, and its caller's cancellation in flight and a transport failure that
reached no server, such as a refused connection or a CONNECT the airlock proxy refused
(`AirlockTunnelRefusedError`), are thrown as they are.
A GET and the read-only `deliveryRank` and `deliveryRankAcross` POSTs are never unsettled.
Those POSTs return Dispatch's 5xx and 408 as read refusals, without GET's extra 503 retries.
The keyed POSTs whose routes store nothing (`rowStores`), the markdown round trip, the related search and a result's
dry run, keep their key and their attempts but are no writes, so none of their endings is a
`DispatchWriteUnsettledError`: a refusal or a transport failure is thrown as a read's would be,
with none of these words; a silence cut names the request ("<request> made no progress for 20 s,
so it was cut off."); an answer that is not their row, a `409 KEY_COMMITTED` among them, is a
`DispatchAnswerMissingError`; and a second replay Dispatch kept no copy of is a
`DispatchAnswerNotKeptError`.

A write Dispatch made whose answer is gone is a `DispatchWriteLandedError` (`code`, a
`DispatchLandedCode`, and
`status`): `409 KEY_COMMITTED`, a write that landed before its answer was lost, which Dispatch will
not run again, a replayed 2xx (`Idempotency-Replayed: ?1`) reading `ANSWER_NOT_KEPT`, a first
answer Dispatch gives no copy of: one larger than the 1 MiB a key keeps, or a success that holds a
comment or a message that was deleted, or a document version name a delete replaced
(`answerNotKept`, shared with the page; `IDEMPOTENCY_ANSWER_NOT_KEPT` in `@legion/contracts`), or
a 2xx the table settled on whose body gives no row (`#writePayload`), the client's own
`ANSWER_LOST`. It is no refusal and no `DispatchServiceError`, and it is never asked again. Its
message is the one line the session reads: the method and URL were made, why the answer is gone,
and to read what it made back with `dispatch read` or the matching list. The `dispatch` command
exits 0 on one and records `landed_without_answer: <code>` in its ledger entry. A step before the
command's own write that lands this way fails the command (exit 1) with that line and what it
means: a picture upload (nothing else was written: run the call again, which uploads it as its
next version), or the closing reason of `issue-update --status done` (the close was not sent: read
the issue's messages for the reason, then close with one that points at it). The close's own
`PATCH` landing this way is the command's write, and exits 0.
The `PATCH` of
`dispatch issue blocker add` or `dispatch issue blocker remove` landing this way exits 1 instead:
only its answer's `needs_change` tells a change from a Dispatch older than the member, which
ignores it, so the line adds that whether the links changed is unknown and to read the issue.
A `POST` that writes nothing
(`markdownRoundTrip`, `fileRoundTrip`, `related`, `dryRunResult`) made nothing either, so that
replayed 2xx is no landing: the client asks the call once more under a new key, which runs it
afresh, and a second such answer is a `DispatchAnswerNotKeptError` (`code` `ANSWER_NOT_KEPT`,
`status`), no `DispatchServiceError`. Its message says the call wrote nothing, that Dispatch kept
no copy of its answer, and to run the command again, which asks under a new key: `dispatch related`
and a `dispatch result --dry-run` exit 1 on one. `dispatch artifact` refuses an upload of text
that is not blank, given inline, read from `--content-file` or from stdin, when the check of that
text got such an answer, saying to send it again; blank text given any of those ways and a
Markdown `--path` file go up unchecked when their check gets no answer, as
the account of the dry run further down says. A replayed refusal is the refusal Dispatch first
gave, thrown as any other.

[`docs/write-answers.md`](docs/write-answers.md) says what each answer of Dispatch becomes, and
what the `dispatch` command prints for each. It covers Dispatch's refusal, a gateway's page, a
refused redirect, a path value that names nothing, and a write whose outcome is unknown. It also
covers a landing whose answer is gone, and a 2xx that names no key back, which is never the call's
answer. A landing needs the key that Dispatch names back. The line of a refused redirect names the
target's origin and the body as one redacted line, as for any gateway's page.

Successful write responses may include `advice`. The executor preserves that object as
`details.advice` and appends short pointers after the subscription/follow suffix: a primary spec
with no ask blocks, three or more session writes without a human response (with stronger
wording from six), a write while the issue is still in triage, and up to two still-open asks owned
by the session. Ask replies do not trigger the write-cadence pointer and suppress an open-ask
pointer when replying to that ask; a status-setting issue update does not trigger the triage
pointer. Triage advice is shown once per issue for the lifetime of the executor process; absent
`advice` leaves the prior result text and details unchanged.

`dispatchSettings(env, config)` (`dispatch-config.ts`), which `sessionDispatchSettings` runs over
the envoy.json a caller reads, enables Dispatch only when both its URL and bearer token resolve,
under the `enabled` rule above. `DISPATCH_URL` overrides `dispatch.serverUrl`, and
`dispatch.enabled: true` with neither names `http://localhost:8766`, the Go server's listen
address; an empty `DISPATCH_*` variable counts as unset. The token resolves from
`DISPATCH_TOKEN_FILE` (a path; the trimmed file contents are the token — how the Legion daemon hands
the bearer to a pane without putting it on argv), then `DISPATCH_TOKEN`, then the chosen file's
`dispatch.token`; while `DISPATCH_URL` is unset, a checkout that names its own `dispatch.serverUrl`
gives that server and its own token instead. A set `DISPATCH_TOKEN_FILE` that is unreadable or blank
disables Dispatch and names the variable and the read error's code in `error`, never the path; it
never falls back. The chosen file's token goes
with `DISPATCH_URL` only when it names the origin of the server written beside it: any other server
needs `DISPATCH_TOKEN` or `DISPATCH_TOKEN_FILE`, and is refused with
`DISPATCH_URL names <origin>, but <file>'s dispatch.token is for <origin>; set DISPATCH_TOKEN or
DISPATCH_TOKEN_FILE for it`. Invalid configuration, malformed URLs, and empty tokens leave Dispatch
disabled and name the failing source in `error`; nothing configuring it, or a file turning it off,
leaves it disabled with a `notice` (`<file> sets dispatch.enabled to false: Dispatch is off`,
`<file> names no Dispatch server, and DISPATCH_URL is not set: Dispatch is off`, or the
missing-file text). One case is told apart: `DISPATCH_TOKEN_FILE` set while nothing names the
server. Legion sets that variable only beside `DISPATCH_URL`, a Legion pod has no envoy.json, and
an Oh My Pi session keeps one shell, where an `unset DISPATCH_URL` lasts for every later command.
So the notice names the lost variable rather than the file (`lostDispatchUrlNotice`):
`DISPATCH_TOKEN_FILE is set and DISPATCH_URL is not, so Dispatch is off: this shell lost the
DISPATCH_URL it started with. Export DISPATCH_URL again, set to the Dispatch server that token is
for`. When the chosen file is missing, what may have named the server follows it: a dangling link
(`; <file> is a link to <target>, which does not exist`), then the unread OpenCode-era user file,
as in the missing-file text. The session's start notice (`sessionSettings`) says the same for
Dispatch. `DISPATCH_TOKEN` alone keeps the file's notice, since it also goes with a server an
envoy.json names. `DISPATCH_PUBLIC_URL`, when set, is Dispatch's dashboard as people open it, for
a session that reaches Dispatch at an address they cannot (a Legion pod's in-cluster one): the
settings carry it as `publicUrl`, less a trailing slash; every link the executor prints resolves
against it rather than the API's URL, which every call still goes to; a dashboard URL given as a
`ref` resolves on either address; and a value that is not an http or https URL disables Dispatch,
naming it in `error`. Beside the `dispatch` command's token files it has a second meaning: it
decides which `DISPATCH_URL` the command takes, and its origin is the one each proof names when
`DISPATCH_URL` is a Kubernetes Service name (the `dispatch` command's token files, below).

With no bearer configured at all, the session's credential is traded at the secrets broker
instead (`AGENT_SECRETS_URL` with `AGENT_SECRETS_MACHINE_IDENTITY`, `brokerCredential`). The
credential is then a DPoP-bound access token presented under the `DPoP` scheme rather than a
bearer. Every bearer source above is resolved first and unchanged, so a session that has one
behaves exactly as it did. The machine's identity is one of six (`machineIdentity` in
`@legion/cipher-client/environment`). `kubernetes` reads a pod's projected token from
`AGENT_SECRETS_MACHINE_TOKEN_FILE`. `metadata` asks the metadata server for a Compute Engine
machine's Google identity token, for the audience `AGENT_SECRETS_MACHINE_AUDIENCE`. `pool` mints
a Google identity token through a workload identity pool, as the Go client's `PoolIdentity`
does (`pool-identity.ts`), for a machine with no Google service account of its own, such as an
Azure box. `pool` needs all four of `AGENT_SECRETS_MACHINE_TOKEN_FILE`,
`AGENT_SECRETS_MACHINE_AUDIENCE`, `AGENT_SECRETS_POOL_AUDIENCE` and `AGENT_SECRETS_POOL_ACCOUNT`.
`github-actions` asks GitHub for a GitHub Actions run's OIDC token, as the Go client's
`GitHubActionsIdentity` does (`github-actions-identity.ts`), from `ACTIONS_ID_TOKEN_REQUEST_URL`,
`ACTIONS_ID_TOKEN_REQUEST_TOKEN` and `AGENT_SECRETS_MACHINE_AUDIENCE`, read in that order. GitHub
sets the first two in a job that holds `id-token: write`. The client adds `audience` to the
request URL's own query and sends the request token as its bearer, follows no redirect, and reads
the answer's `value`; it refuses a request URL that is not https, except on this machine's
loopback, and no refusal names the URL or the token. It asks for a new token at every trade,
since the broker takes each GitHub token once, and the broker answers it from the workflow's
entry. `AGENT_SECRETS_MACHINE_AUDIENCE` must equal the broker's `BROKER_EXCHANGE_GITHUB_AUDIENCE`.
An identity with one of its variables missing is an error that names the variable.
A CI job's `dispatch result --project` trades no identity: it holds the proxy placeholder of
its run (`DISPATCH_RESULTS_TOKEN`, [`docs/ci-results.md`](docs/ci-results.md)).

`pane` is the identity of a Legion tmux pane under `dispatch_token_broker`
(`pane-identity.ts` in `@legion/cipher-client`). The pane holds no machine token: before the pane
opened, its daemon registered at the broker, under the box's own machine identity, the pane's
session and the key in `AGENT_SECRETS_KEY_DIR`, and told the pane `AGENT_SECRETS_PANE_REGISTRAR`,
the machine the broker answered for that registration. The client presents that registrar as the
subject, under the type `urn:envoy:params:oauth:token-type:pane-session`, with the caller's
session and a DPoP proof of the `key.pem` there (below); the broker admits the trade only for the
session and the key the registration names. `pane` without `AGENT_SECRETS_PANE_REGISTRAR` is
refused, naming the variable. Only this client trades a pane identity: the Go tools that read
`AGENT_SECRETS_MACHINE_IDENTITY` refuse `pane` as a kind they do not take.

`device-login` is the identity of a machine that has none of its own, such as a person's laptop
(`device-login.ts` in `@legion/cipher-client`). The machine logs in once with
`dispatch login --device` (below), and the login is kept in the file
`AGENT_SECRETS_DEVICE_LOGIN_FILE` names, else `~/.config/legion/device-login.json`, mode 0600:
the login's P-256 key as base64 PKCS#8 DER, its launcher credential's `credential_id` and
`expires_at`, its `refresh_token`, the `broker` it was made at, and the last `access_token` with
its `access_expires_at` and `access_life_seconds`, the life in whole seconds that token had when it
landed, and for a Dispatch sign-in its `dispatch_scopes` (absent for a machine login, so a file an
earlier build wrote reads as one). The file is refused when its group or anyone else may read it,
when its directory lets them write to it, or when another user owns either. A trade presents that
access token as the subject, under RFC 8693's own `urn:ietf:params:oauth:token-type:access_token`,
with no actor, and
every trade's DPoP proof is signed with the login's key; a read trade adds a holder proof (below).
A login made at another broker than `AGENT_SECRETS_URL` names is refused, and so is a broker on
`http` off this machine's loopback: the login's tokens cross that connection. It names the projects
`AGENT_SECRETS_PROJECTS` lists, and its session is the caller's own, else `AGENT_SECRETS_SESSION`,
else `device-login-<thumbprint>`, the first 12 characters of the key's thumbprint. The login is the
person's own credential, so no `agent-secrets login` sign-in on the machine is read beside it, and a
process with `PERSON_SIGNIN_TRADE=off` (the controller `legion controller start` launches) is
refused it, since the broker mints its trade as that person. Only this client trades a device
login. The Go tools that read `AGENT_SECRETS_MACHINE_IDENTITY` (`agent-secrets`, the helper,
`legion controller start`) refuse `device-login`, naming it as the TypeScript client's alone, so a
machine that sets it for its sessions sets it for them, not for those tools.

A refresh rotates the login's refresh token and revokes every access token the login answered
before, and the broker revokes the whole login when a rotated refresh token is presented again
after its five-minute grace. So each trade runs under the login's lock, the file beside it with
`.lock` added, which its holder touches every 5 s; a lock untouched for 15 s is taken as one whose
holder died (`device-login-lock.ts` holds the protocol). A holder stopped for longer, as a laptop
that sleeps is, loses the lock the same way: once it goes on, it refreshes and keeps nothing, it
looks at the lock again just before it replaces the file, and a trade of it the broker refuses is
traded again. Under the lock a process reads the file again, refreshes when the access token kept
there has less than a minute left, or when the broker refuses it as a token it no longer honours
("Token is not valid or has expired", or the login ended: a revoke ends a login before its token
lapses), keeps the rotated login, and trades. A read trade refreshes first while the access token
has less than five minutes and a second left (`READ_LEAST_LIFE_MS`), capped at half the life the last
refresh gave it (`access_life_seconds`) and never under the minute: a token fresh from a refresh
meets it wherever that life is over a minute, and the next refresh comes no sooner than half a life
later wherever that half is over the minute. A file with no `access_life_seconds`, as an older
build writes it, keeps the minute alone until the next refresh. A refusal of the trade's session or
projects is not refreshed: a refresh cures none of those. A refresh the broker did not answer is
sent once more at once: the broker redeems the spent refresh token again within its five-minute
grace, and past it the login ends. The broker's 400 or 401 `invalid_grant` to a refresh is final
(`DeviceLoginEndedError` in `token-errors.ts`, decided by `endsGrant` in `oauth-refusal.ts`): the
login was revoked or ran out, and only a new `dispatch login --device` cures it. An
`invalid_grant` at another status, a 403 or a 429, is a refusal like any other
(`BrokerRefusedError`), and a later refresh gets past a 429. A trade whose time ran out while
another process of the machine held the lock says so (`LockHeldError`), and not that the broker
did not answer.

A pod writes under a session name only once its deployment has registered that name for the pod,
and its trade can reach the broker first. The broker refuses that trade with a description
beginning `pod_session_not_registered:`, and that refusal is never final (`podSessionUnregistered`
in `@legion/cipher-client/token-errors`).

The client trades through one retry loop per session (`BrokerTokenClient.token`), and no caller
starts a second one or cuts its wait short, so the broker sees one trade per slot of the loop's
schedule however many callers ask. This is gRPC's connection backoff (grpc/grpc,
`doc/connection-backoff.md`): capped exponential backoff with jitter, each wait between half its
length and all of it, around a per-trade timeout of 30 s. A caller is one of gRPC's two kinds. A
fail-fast caller, the default, is told at once, with `TradeRetryingError`, where the loop's last
trade failed in a way it trades again on and no live token is in hand: every Dispatch and Envoy
call, and a NATS connection's keeper. A wait-for-ready caller waits through the loop's retries:
the startup paths, which have nothing to do until they hold a token: a Claude Code channel
server's start (`ready({ life })`), for its life, and an Oh My Pi session's start
(`ready({ waitForReady: true })`) and a switch's follow, each for 20 s. Every caller waits
out a pod session not registered yet within its own deadline. What a trade comes to decides the
next one:

| The trade | The loop |
|---|---|
| a token | answers every caller, and both schedules start over |
| a pod session not registered yet | trades again 2 s later, doubling to 30 s, so the trade after a registration lands is at most 30 s away; that trade has its own 30 s |
| no answer within 30 s, no connection, a 5xx, a 408 or a 429, a DPoP refusal, a 4xx naming no OAuth error, an answer that is not the grant's, an identity source that could not be read | trades again 15 s later, doubling to 5 minutes, the Go client's schedule |
| a 503 with `Retry-After`, as the broker answers while it cannot read the key set of the identity's issuer | trades again after the larger of the row above's step and that wait, a wait above 60 s read as 60 s; no trade of the client, a `proxyPlaceholder` among them, goes sooner, and a live token in hand still answers every caller |
| a refusal no trade cures | ends; a call before the next slot is told the same refusal with no trade |

The loop logs through `console.warn`, as the Go client does: a pod session not registered yet
once, naming the session, again every 30 minutes while it lasts and once when it ends; every other
failure at each wait, saying when it trades again. Each Dispatch and Envoy call hands the
credential its own deadline (`RequestCredential.headers`), so a call still waiting on a pending
registration at that deadline fails with `RegistrationPendingError`, which names the session.
An Envoy call whose first trade (or the first since its token lapsed) is still out when an
attempt's share of the deadline ends sends nothing on that attempt and waits on the same trade in
the next; only its last attempt goes without the credential (`TradeUnansweredError`). A call
whose first attempt is held has one attempt left that reaches the listener. A role claim that
makes its rounds itself (`retryUnansweredConditionally`) holds a round back the same way while
more than 12 s of its 30 s budget is left (`RequestOptions.lastWord`), so against a broker that
never answers it goes without the credential at about 24 s, not 4 s. A trade that failed, and a
machine with no broker route, send without it at once.
Once a renewal has failed, a call made while the token in hand is live goes on with that token.

The identity the client trades depends on the sign-ins on the machine (`brokerTokenClient`). With
no sign-in, the client trades the machine. The machine's identity is the subject, and the session
name is the caller's own session, else `AGENT_SECRETS_SESSION`. Where `AGENT_SECRETS_KEY_DIR`
names a directory and the identity is `kubernetes`, `metadata` or `pane`, the DPoP key is the
agent-secrets key in it, the `key.pem` there. A `key.pem` that cannot be read or holds no P-256
key fails the call naming the variable. A directory with no `key.pem` proves a key this process
makes, but in a pod and in a tmux pane, where the call fails the same way, and in an agent box whose launcher's
enrollment did not finish (below).

- In a pod, where `AGENT_SECRETS_MACHINE_IDENTITY` is `kubernetes`, it is the role's own key, which
  `agent-secrets keygen` wrote and the broker holds the pod session's trade to.
- In a Legion tmux pane, where it is `pane`, it is the pane's own key, which the daemon wrote and
  registered at the broker for the pane's session before the pane opened.
- In an agent box, where it is `metadata`, it is its session's key, which the person's launcher
  enrolled under the session's name. The broker holds that name for the person, and admits the
  machine's trade under it only when the trade proves the key of the person's own live enrollment
  of the name, so the box presents its session's token and every process that cannot read the key
  is refused the name. The token names the machine's fleet and no person: the Envoy hub and
  listener take it as the session, and Dispatch reads as the session and refuses every write it
  makes. The launcher starts the box before it copies the key in and enrols it, and marks that
  window with `enrollment.pending` in the directory: while that marker is fresh and `key.pem` or
  `enrollment` is not there yet, the client waits for both, for `AGENT_SECRETS_ENROLL_WAIT` at most
  (a Go duration, 20 s by default, as the Go `agent-secrets` waits), and fails the call if they do
  not come, so the next call asks again rather than trade before the enrollment holds the name.
  Once no fresh marker is there, a directory that holds `key.pem` beside a non-empty `enrollment`
  is enrolled. One that shows a launcher's enrollment that did not finish fails the call and
  trades nothing, before any sign-in on the machine is read. Such a directory holds a stale
  marker, the launcher's `enrollment.error`, `key.pem` or `enrollment` without the other, or an
  empty `enrollment`, or the client saw a fresh marker there while it waited. An entry of one of
  those names counts whatever it is, a link to nothing among them. Only a directory with no entry
  of a launcher's name proves a key of the process's own.

Everywhere else, `pool` and `github-actions` included, the DPoP key is one this process makes. A
host session names no key directory. Where a person ran `agent-secrets login`
on the machine, the client trades that person, as the Go client does:

- The subject is the person's Google identity token. The client renews it at every trade, from
  the refresh token the sign-in keeps, at the sign-in issuer (`person-identity.ts`).
- The actor is the machine's identity token. The broker takes only a Google identity token as
  the actor, so the machine's identity is `metadata` or `pool`. The broker refuses a `kubernetes`
  or `github-actions` actor in its own words.
- The DPoP key is the sign-in's box key. So the broker records one sign-in for the box, and a
  revoke of that sign-in stops the session's trades.
- The session name is the caller's own session, else `signin-<person>-<thumbprint>`, where
  `<thumbprint>` is the first 12 characters of the box key's thumbprint (Go's `SessionFor`). It
  is never `AGENT_SECRETS_SESSION`: the machine trades under that name, and the broker gives a
  name to one identity only.
- The projects the token names are the ones `AGENT_SECRETS_PROJECTS` lists, project keys separated
  by spaces (`tradeProjects`). The broker names them only when Dispatch says the person may see
  each one, and refuses the trade naming the first they may not see. A person who signs in is of
  the broker's sign-in domain, so the broker asks Dispatch no member kind for this trade. A value
  that is no list fails the call naming the variable. The machine's own trade names no project.

Dispatch gives the token that names a person the `person` scope, so the session writes as that
person. Dispatch gives `approve` to two broker-issued tokens: a confirmed box sign-in's
`person approve` token, which this client sends reviews and approval-ask answers with straight to
Dispatch, and the approve-only token that the secrets broker spends through Cipher's proxy and
never releases to the box, which this client sends only a review with (`dispatch review`, below).
Dispatch gives `p0` to one broker-issued token only: a Dispatch sign-in's whose person ticked `p0`
(`dispatch login --device --scope`, below), never this trade's. So an answer to an approval
request needs a token that holds `approve`: a confirmed box sign-in's, the person's browser, or a
personal token (`DISPATCH_TOKEN`) the person gave `approve`. A machine login's decision and a
personal token's mint need the person's browser, or a personal token the person gave `approve`:
Dispatch refuses a confirmed box sign-in's token there.

A browser sign-in, a personal token with `p0`, or a Dispatch sign-in with `p0` can make work P0.
These credentials can set priority `0`, move an issue under a P0 parent, clear its priority to inherit P0,
or file a child with no priority under a P0 parent.
The project's registered Legion controller can make all four writes in its own project without `p0`.
Its broker credential must prove the registered session, and Dispatch binds a controller for P0 only when its project's daemon, running under `dispatch_token_broker` with `controller_p0` on, publishes it.
The parent's own architect can also file a child with no priority under a P0 parent without `p0`.
A read trade's token (`DISPATCH_TOKEN_BROKER_READ`, below) holds `person` too, and writes nothing.

The client reads the sign-ins as the Go client reads them (`signins.ts`). The directory is
`AGENT_SECRETS_SIGNIN_DIR`, else `$XDG_STATE_HOME/agent-secrets/signins`, else
`$HOME/.local/state/agent-secrets/signins`. With two or more people signed in,
`AGENT_SECRETS_PERSON` names the person the session acts for. Without it, the client refuses and
names the people. The renewal goes to the issuer `AGENT_SECRETS_SIGNIN_ISSUER` names
(`https://accounts.google.com` when it is unset). It authenticates as the client
`AGENT_SECRETS_SIGNIN_CLIENT_ID` names, with the secret in the file
`AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE` names. A sign-in on a machine that sets neither client
variable is an error that names both, unless the sign-in holds no live enrollment (the second
exception below).

While a sign-in that may still serve is on the machine, the client never trades the machine in its
place. An error while it chooses, reads or trades the sign-in fails the call. Each refusal that a new
sign-in cures names `agent-secrets login`. Some refusals are final (`isFinalRefusal`): the broker
refused the sign-in, or the issuer answered the renewal of the sign-in 400 or 401 `invalid_grant`.
An issuer's 403, 429 or 5xx is an outage that a later call asks again about, whatever its body
names. The process keeps a final refusal against that sign-in, the person and the box key's
thumbprint, for the session it was refused to.
A later call of that session in that process fails with the same words and sends nothing to the
issuer or the broker. This stops when the store no longer holds that sign-in: a new
`agent-secrets login` makes a new sign-in, with a new box key. A new process, such as the next
`dispatch` command, keeps nothing and asks the broker again.

The first exception is `PERSON_SIGNIN_TRADE=off` (`PERSON_TRADE_VAR` in `signins.ts`). A process
sets it where its own credentials are a service's and never a person's. Under it, the client
trades the machine as where nobody signed in, even where a sign-in record is on the machine, and
it reads no sign-in at all. Unset or blank, the person trade is on. Any other value is refused
with an error that names the variable. `legion controller start` sets it for the controller
under every configuration. So the controller's own Dispatch credential, and its Envoy
credential where no Envoy bearer is set, trade the machine even where the operator ran
`agent-secrets login`, and no credential the controller trades at the broker acts in its
operator's name. A bearer the controller is given is presented as it is at main: the token
`dispatch_token_file` names, and an Envoy bearer from the operator's environment or from the
`envoy.json` under the HOME the controller keeps, each of which resolves before the broker
route. Only this client reads the setting, so the controller's `agent-secrets` secret reads are
signed as they would be without it. Its name lies outside `AGENT_SECRETS_*` because
`agent-secrets NAME -- <cmd>` strips most variables of that prefix from its child, so a
`dispatch` command the controller runs under `agent-secrets NAME --` keeps it.

The second exception is a sign-in that this machine cannot renew and that holds no live
enrollment (`signin-pass-over.ts` in `@legion/cipher-client`). The machine cannot renew it when it
sets neither client variable, or names another client than the one the person signed in with. The
sign-in holds no live enrollment when its record names none, or when the broker answers
`GET /v1/enrollments/self`, signed with a session proof of that enrollment, that it is not live.
Then the client trades the machine as where nobody signed in, as `agent-secrets` does. Any other
answer, a redirect among them, or no answer within 15 s, fails the call. The refusal names the
check and the status, the broker's code or the runtime's error, never the broker's text. A
sign-in that this machine can renew is never checked.

Dispatch answers `401 BROKER_TOKEN_NOT_ACTIVE` for a token the broker no longer holds as live,
such as one a revoke ended before it lapsed. `DispatchClient` then tells the credential which
presentation was dead (`stale(session, presented)`), presents the credential again and sends the
request one more time. The credential drops that dead token alone, from the client that presented
it: a session the host moved to in between keeps its live token, and a token the client traded
since is kept; the next presentation uses the token the client holds now, trading at the broker
where it holds none. A keyed write, a named command's (`#write`), goes again under the same
`Idempotency-Key`. A read does this once for each send, and a keyed write once for the call: a
second such answer is a refusal Dispatch's auth made before its keyed layer ran, so it is the
write's refusal while nothing may have landed and the write is `DispatchWriteUnsettledError` once
something may have (`write-outcome.ts`). If the broker refuses the new trade, the call fails in
the broker's words, unless an attempt of a keyed write may have landed: then that write asks again
on its pacing, and with no ask left it is `DispatchWriteUnsettledError`. `dispatch api`'s request,
its GET or its write, goes through one `#send`: one resend after `401 BROKER_TOKEN_NOT_ACTIVE`, and
never on a pacing. Its GET also gets a read's one repeat when no answer comes. Its GET is never `DispatchWriteUnsettledError`. Its write is one, of one attempt
and no key, where Dispatch answers it with its own 5xx, but for its `503 BROKER_UNAVAILABLE`, its
`503 PROOF_STORE_UNAVAILABLE` and its `503 CHECK_STATES_UNSETTLED`, a test handoff's definite
refusal that recorded nothing, which the command prints as the refusal it is, or where it got no
answer after it went out or its answer's body broke off after the status came,
but for the caller's own stop in flight and a transport failure that reached no server, which are
thrown as they are (`#send`, above). Dispatch's answer of no route does not repeat it, and the
command prints a refusal, the broker's refusal of the trade among them, as it came.

A sign-in reaches the sessions that start after it. The broker holds a session name for one
identity for 90 days after the last token minted under it expires. A session that traded as the
machine keeps writing under its own name once it trades as the person: the broker admits the
person's trade under a name the machine account holds at each trade where that machine's own trade
under it would be granted, a token so admitted lives at most five minutes, and the machine account
keeps holding the name. Any other holder refuses the trade, and the
refusal says what holds the name (by kind, never another person's address) and what to do. A
session that used a bearer did not trade at the broker, so you can resume it.

Each person's trade costs one refresh at the issuer and one `launcher_credential.token_login`
audit row at the broker. The broker writes that row for every person's ordinary trade, and it lets
no such trade decline the launcher credential (`personDeclinesNothing`). A person's read trade
declines it and writes no such row. The client also reads the issuer's discovery document once.
A broker access token lasts `BROKER_ACCESS_TOKEN_SECONDS` (900 seconds by default), and the client
trades again once half the life the token had when it landed has passed (`renewalAt`), as the Go
client does: that leaves its retry loop the other half to renew it through a machine that cannot
get a trade out for minutes, such as one whose name lookups stall. While the token in hand is live,
the loop's waits are at most half of what is left of it, and at least a second, unless a 503's
`Retry-After` asks for longer, which wins: read from the moment a failed trade ends, the next trade
lands in time where the wait the loop takes, such a `Retry-After` included, and a trade the broker
answers both fit in what the token has left. A trade not answered
within its 30 s is named by how far it got: still reading the identity, its request's body not yet
read by this machine's runtime, that body read with no response headers back, or answered and still
being read. So with the broker's default, a long-lived
session that keeps calling trades about every seven and a half minutes. `dispatch proxy` is such
a session: it runs for the life of the command it starts (below). Every other `dispatch` call that
calls Dispatch, Claude Code hook and `envoy-send` is a process of its own, so each one trades once, and a
`dispatch` call once more where Dispatch answers `401 BROKER_TOKEN_NOT_ACTIVE` and `DispatchClient`
sends the request again. `dispatch login` trades none: it makes the login that a machine's trades
use.

A revoke of the sign-in on Dispatch ends the tokens of that sign-in, and the next trade is
refused with words that name `agent-secrets login`. Dispatch gives the sign-in's tokens no
`approve` (above), so an agent under it makes no personal token and decides no machine login. A
Dispatch release before that rule did give them `approve`: a personal token or a machine-login
approval an agent made under one then is not ended by the revoke, so revoke each on its own
Dispatch page.

`DISPATCH_TOKEN_BROKER=1` makes the broker route the only one. No bearer is read at all: not the
variables, not the chosen file's `dispatch.token`, not a checkout's pair. A machine that can trade
none leaves Dispatch disabled with an `error` naming the broker variable that is missing, rather
than falling back to whatever bearer the box holds. The broker route includes a person's sign-in
on the machine, as above. A deployment sets the variable on a session whose Dispatch credential
must be traded at the broker. The controller that `legion controller start` launches under
`dispatch_token_broker` is such a session. It runs in the operator's own HOME, where that
person's envoy.json holds their `dispatch.token`. Any other value of the variable is refused,
naming it: `DISPATCH_TOKEN_BROKER is "<value>" and takes 1 …`. The start also sets
`PERSON_SIGNIN_TRADE=off` for the controller, so its broker route trades the machine and never
the operator's sign-in (above).

`DISPATCH_TOKEN_BROKER_READ=1` narrows the trade of Dispatch's credential to reading. The trade
asks the broker for the scope `read`, and the token keeps the identity the same trade would have
had and writes nothing. `DISPATCH_TOKEN_BROKER_AS_OF=<an RFC 3339 time>` beside it adds a cut
(`as_of`), the past time the token reads at. Either setting takes the broker route as
`DISPATCH_TOKEN_BROKER=1` does and reads no bearer, so a shell that also holds `DISPATCH_TOKEN`
never writes with it. `DISPATCH_TOKEN_BROKER_READ` takes `1` alone. A cut without
`DISPATCH_TOKEN_BROKER_READ=1`, a cut that is not an RFC 3339 time with at most six fractional
digits, and a cut at the zero time (`0001-01-01T00:00:00Z`, under any offset), which the broker
refuses since it would read as no cut, turn Dispatch off with an error that names the setting. No
such error quotes the value.

When `AGENT_SECRETS_MACHINE_IDENTITY=token-file`, the session runtime, not the client, obtains the tokens.
Set `AGENT_SECRETS_SESSION` to the session name, `AGENT_SECRETS_KEY_DIR` to the directory holding its `key.pem`, and `CIPHER_TOKEN_FILE` to the default token file.
Each file contains one JSON object with `access_token`, `token_type` set to `DPoP`, `expires_at` as an RFC 3339 timestamp, and `session` matching `AGENT_SECRETS_SESSION`.
It also holds `envoy_path` and `envoy_path_problem` where the broker's answer named them, so the session's mail path goes with the token.
The runtime replaces each file by rename.
The default file must not be named `read.json` or `read-as-of-<cut>.json`; those basenames are reserved for restricted credentials.

`DISPATCH_TOKEN_BROKER_READ=1` selects `read.json` beside the default file.
Setting `DISPATCH_TOKEN_BROKER_AS_OF` as well selects `read-as-of-<cut>.json`, using the cut as written.
Configure the runtime to issue each restricted token the role uses.
In token-file mode, Envoy and Dispatch do not use a configured bearer.
The separate Dispatch broker token and key files cannot be set beside this mode.
When a selected file is missing, expired, or for another session, the client sends no HTTP request.
It neither uses the default token nor tries an exchange.
Set `NATS_AUTH=broker` to use the file token for NATS.
Code that supports both identities calls `sessionNatsCredential`; `brokerNatsCredential` only accepts exchange identities.
A host with a `BrokerTokenClient` of its own gives `brokerNatsCredential` that client's functions (`NatsTokenFunctions`).
An unreadable or invalid credential aborts that dial before `CONNECT`.
An admitted connection keeps redialling and presents a fresh file when it can read one.

Outside token-file mode, the two settings narrow the Dispatch trade alone (`brokerCredential`'s `read`). The Dispatch
credential gets a broker client of its own, keyed by the session, the broker variables and the two
settings. The Envoy listener and NATS keep the session's shared client, which asks for no scope,
since both refuse a read-only token and a session's inbound messages must keep working. A
person's read trade sends no `launcher_credential`, which the broker reads as declined. It makes a
P-256 key of its own for the process and sends it as the holder key (`DPoP-Holder`) beside the box
key's DPoP proof. That key signs every proof Dispatch sees, so the box key signs the trade alone.
A device login's read trade also sends a holder key of its own beside the login key's DPoP proof,
because the login's key signs the machine login's launcher proofs and a key that signs launcher
proofs is bound to no read token.
The machine's own trade already proves a key the process made, which holds no launcher credential,
so it sends no holder key. A person's read trade is refused once the sign-in's launcher credential
lapses, until one ordinary trade renews it (the token files, below).

Under a read-only token, a write prints Dispatch's refusal (`READ_ONLY_TOKEN: …`) and exits 1.
`dispatch whoami` says that the credential may only read, and names its cut where it has one.
Under a cut, each of the seven read commands reads Dispatch as of the cut, and the cut replaces
any `--as-of` the call gives (Reads at a past time, below). The caller-introspection routes,
currently `GET /api/v2/openapi`, answer with no cut. Any other read of a route that holds no past
answer prints Dispatch's refusal (`AS_OF_TOKEN_NOT_SERVED: …`) and exits 1.
`dispatch issues` is not one of the seven: it reads no whoami first and sends no `as_of`.
`GET /api/v1/issues` answers a token that carries a cut as of that cut, so under such a token
`dispatch issues` lists the issues as they stood at the cut, with no `Left out at` line. A line of
an issue whose route the listing leaves out names the route and says that the listing does not say
whether it reaches anyone. The listing learns the cut from the answer's `Dispatch-As-Of`
(`AnswerCut`), and its row in the details and in `--json` then has no `route_status`,
`route_holder` or `route_status_reason` the listing left out: `null` there says the present's "no
route", "nobody holds it" or "no reason". A listing of the present keeps `null`.

### The `dispatch` command

Agents reach Dispatch through one command, `dispatch <command> [flags]`, which each host plugin
bundles from `bin/dispatch.ts` into its `dist/dispatch.js` and puts on its agents' shell `PATH`
through a `bin/dispatch` shim. The command line has one command per spec, and `proxy`,
`login` and `envoy-credential`, which no spec defines and `dispatch-command.ts` lists in
`COMMANDS_OUTSIDE_THE_SPECS` (all below). `dispatch-command.ts` derives the spec commands and their flags from the specs: one
command per spec, named by the spec's name without its `dispatch_` prefix and with hyphens for
underscores (`issue-update`), except a command of more than one word, which `MULTI_WORD_COMMANDS`
names: `dispatch_issue_blocker_add` and `dispatch_issue_blocker_remove` are `issue blocker add`
and `issue blocker remove`.
It derives one flag per field
(`reply_to_ask` → `--reply-to-ask`), `--<field>-file <path>` for every string (`-` reads stdin),
`--no-<field>` for a boolean, a repeated
singular flag for a list (`--label a --label b`, `--option "Label: what it costs"`, split at the
first `: `; a label holding `: ` goes in `--options-json`, which the generated command line uses
for such a list), and `--<field>-json` for any other object.
`--clear-<field>` sends null for a nullable field, and `[]` for a list whose schema admits an empty one (no `minItems` above 0).
A non-nullable list that requires an item has no clear flag: `--blocked-by` of the blocker commands is one.
Only one flag of a call may read stdin.
The command reads each file and stdin as bytes and decodes them as UTF-8, keeping a byte
order mark as U+FEFF (`readFileText`, `dispatch-file-text.ts`, which `bin/dispatch.ts` hands
`runDispatchCli`). Bytes that are not UTF-8, which it once stored as U+FFFD, refuse the command,
for every field and every command, with exit 1, before anything is sent. A field that holds no
document's text, every field but one, is refused for them alone, in Dispatch's own refusal of the
first U+0000 or byte that is not UTF-8 among them, whichever comes first, as Dispatch reads them
(`unstorableBytes`): `NUL_CHARACTER: <field> holds a NUL character (U+0000) at character N,
which Dispatch cannot store` or `INVALID_UTF8: <field> holds a byte that is not UTF-8 (0xFF) at
character N, which Dispatch cannot store`, where `<field>` is the argument the flag sets (`body`
for `--body-file`) and N is where the character stands, counted from 1 in UTF-16 units, as
Dispatch counts it. UTF-8 holding a U+0000 is not refused there: `dispatch comment --body-file`
sends it to Dispatch, which answers it. The one field the command checks as a Markdown document's
bytes is `dispatch artifact`'s `content`, which the command's entry in the command table names
(`DispatchCommand.documentFields`, `dispatch-commands/table.ts`). Read from `--content-file`
or stdin, its bytes are refused whether or not they are UTF-8, as a Markdown `--path` file of the
same bytes is, in that upload's order and words (`documentBytesRefusal`) under `content`: text
past 1 MiB with `CAP_EXCEEDED` first, then the first U+0000 or byte that is not UTF-8. Text the
strict read decoded is UTF-8, and so is text given inline, so only its size or a U+0000 can
refuse it, and only such text is checked again in its UTF-8 (`documentFieldRefusal`). A value
given inline in argv holds no U+0000 on any kernel, and Bun hands the command its argv already
decoded, each byte that is not UTF-8 written as U+FFFD. Linux holds one argument to
`MAX_ARG_STRLEN`, 32 pages, which is 128 KiB on 4 KiB pages and 2 MiB on 64 KiB pages
(`include/uapi/linux/binfmts.h`), so with 4 KiB pages argv carries no text past 1 MiB, and with
64 KiB pages it can. A program that calls `runDispatchCli` itself can hand it either on any
kernel. The check runs on inline text however it is given, so such text is refused as the same
text read from `--content-file` is, whatever the page size.
For a string or enum field, the command refuses `--<field> -` and `--<field>=-` with exit 2,
and its refusal names `--<field>-file`. The one exception is `dispatch artifact --path`, whose value
names a local file. The command refuses an empty value of each flag that names what a call is
about or narrows a read, before any request, and of each item of such a flag's list
(`dispatch priorities --project`). These flags are `--issue`, `--project`, `--artifact`, `--check`,
`--commit`, `--at`, `--retract`, `--comment`, `--session` of `dispatch send-to-agent`, and
`--parent` of `dispatch issues` and `dispatch issue` (`IDENTIFIER_FIELDS` in
`dispatch-command.ts`). An empty variable gives such a value. The command reads the value trimmed
by Go's white space, the set Dispatch trims a value by (`goBlankPattern`,
`@legion/contracts/go-blank`), so a value of only white space is refused too, U+0085 among it.
For a flag whose value goes into a URL path in some command,
which is `--issue`, `--project`, `--artifact`, `--retract`, `--comment` and `--session`, it
refuses a value of only dots and slashes too, such as `.`, `..` or `./`. The other flags send `.`
and `..` as they are. The refusal names the flag, and the command exits 2. Sent, such a value
named nothing. In a path it reached no route, a redirect of Dispatch's router, or another route:
the URL drops `.` and `..` as steps of the path, so `dispatch read --issue ..` asked
`GET /api/v1/`. A read that it narrowed came back wider: `dispatch search --project ""` answered
every project's rows, and `dispatch issues --project ""` or `" "` every project's issues.
`dispatch issues --parent ""` answered every issue of its project, and `dispatch results --at ""`
as with no `--at`. An empty `--check` of `dispatch results --project` answered the results of
every check at the commit. `dispatch issue --parent ""` made the issue under no parent. Dispatch
refused at once `dispatch open-asks --project ""`, an empty `--commit` of `dispatch results`, and
an empty `--check` or `--commit` of `dispatch result`. To search every project, leave `--project`
out.
`dispatch issue-update --clear-parent` sends `parent: null` to clear the parent.
The executor also maps `dispatch issue-update --parent ""` to `parent: null` for compatibility.
No URL path of this client holds a value that names nothing either: empty, only Go's white space, or
only dots and slashes (`pathNamesNothingPattern`). `DispatchClient` refuses one before any request,
for every caller (`DispatchEmptyPathError`), which a model's tool call can reach. No argument of
the command reaches it, since the command refuses each such value of a path flag first: a program
that ran every command in each of its forms (of an issue, of a project, and of a project's
document) with 14 such values in each string flag found no run that did.
`dispatch --help` lists the commands, `dispatch <command> --help` its flags and
an example, and `--dry-run` runs the call's own argument check (`checkDispatchCall`: the owner, the
strict schema, the cross-field checks and the picture files), refusing the arguments the call would
refuse with the call's message, and otherwise prints the arguments as given, not as the call fills
them (an issue from LEGION_ISSUE or the ref). It stores nothing, and reads no state of this session
but what a `dispatch result` record's dry run reads (below). Each refusal of a file's, stdin's or
inline text's bytes above, and of a Markdown `--path` file's (below), comes before that check,
once the flags are read and before anything that needs Dispatch (its configuration, the refusal
of a Dispatch that is off, any client), by the dry run as by the call, with the same refusal line
and exit 1, with Dispatch on or off, so `dispatch artifact` refuses such a text without asking
Dispatch.
A command whose call asks Dispatch something before it writes asks it in its dry run too, through
its step in the command table (`DispatchCommand.dryRun`, `dispatch-commands/table.ts`). The one
such step is `dispatch artifact`'s: for text given inline, read from `--content-file` or from
stdin, it makes the call's own stored-text check
(`storedTextCheck`), and refuses with the call's refusal and exit code a text the call refuses: one
Dispatch would store under another spelling (`POST /api/v1/markdown/round-trip`, asked for every
text but the empty string), or one the call refuses for the text alone.
If Dispatch would store a different attribute value, both the upload and the dry run refuse the text.
The dry run does not refuse a typed block for different attribute order or escaping if the attribute values stay the same.
For example, `run="true && true"` and `run="true &amp;&amp; true"` give `run` the same value.
For text the upload accepts, if no block's attribute order differs, the upload sends the text as written.
If any block's attribute order differs, the upload sends the whole text as Dispatch stores it and names each block it reordered
(`storedUpload`, `dispatch-commands/stored-spelling.ts`).
The check is the one place that decides what blank text (what Go's `strings.TrimSpace` empties, `goBlankPattern`) is
asked: a refusal alone, never its spelling, and a check of it that gets no answer leaves the upload
to make its own refusal. Text past the 1 MiB of UTF-8 one document holds is refused with
`CAP_EXCEEDED` and exit 1 without asking Dispatch anything (`documentTooLarge`): the call refuses
it before it reads whether the owner holds the name, so the two answer alike under a held name
too, and the dry run builds no client for it, so it refuses it with no Dispatch configured too. A
round trip answer Dispatch marks as its refusal of the text (the `Dispatch-Text-Refusal` header,
`TEXT_REFUSAL_HEADER`, which the client reads for its presence alone), at any status, is refused
with Dispatch's own refusal (`<CODE>: <message>`) and exit 1, as the call refuses it. The route
makes, in the order, status, code and words of an upload, every check that upload makes of the
text alone, and marks each refusal. Every upload makes some of them, a replacement included (a
JSON upload of blank content over a held document is refused as blank before its text is parsed):
a NUL character (`NUL_CHARACTER`), a byte that is not UTF-8 (`INVALID_UTF8`), the bytes, and the
parse's own refusals - its element budget (`CAP_EXCEEDED`), markdown it refuses or that reads
back otherwise (`INVALID_MARKDOWN`), and an ask that breaks its content rule in markdown whose
rendering does not read back, which that refusal names instead (`INVALID_ASK_BLOCK`). Only a new
document's seed makes the rest, which a replacement relaxes: a block id written twice and an
element this build cannot create yet (`INVALID_MARKDOWN`), an ask block that breaks its content
rule (`INVALID_ASK_BLOCK`), a rendering past the bytes or the elements (`CAP_EXCEEDED`), and a
check proved by CI that breaks the rules its attributes keep (`INVALID_CI_CHECK`). The route
makes those only for a request that asks for them (`new_document: true`). It answers any other
as the most permissive replacement takes the text,
one over a document already holding what the text holds: with the rendering that replacement
stores, or with a refusal every replacement makes, the parse's own, the ask refusal it names
instead and a render that fails. The check asks for them where the call makes a new document,
without `--force`; with `--force` the upload may replace a document, judged by those looser
rules, so the check asks for none of them and compares the rendering Dispatch answers as for any
text, and every marked refusal it gets is the call's. So its dry run passes, with no warning, a
text the call's upload can then refuse for one of a new document's checks: under a name the owner
does not hold, because `--force` uploads a new document; under a name the owner holds, because a
replacement holds those rules for the blocks it adds or changes, and refuses a rendering that
grows past the bytes one document holds over the version it replaces. A check Dispatch adds to
the upload reaches the dry run with no change here. An unmarked answer says nothing of the text,
whatever its status. The upload's `--name`, and its path only where the name has no extension,
decides which `--path` file Dispatch stores as a Markdown document, which the upload carries as
`text/markdown` (`uploadIsDocument`). A
name's trailing extensions of the digits 0 to 9 alone do not count, so the name `plan.md.1` reads
as .md and `Plan v1.2` has no extension. A name whose extension is .md or .markdown makes one
whatever the path, a name with another extension makes a file whatever the path (`cases.txt` sent
from cases.md), and a name with no extension makes one only when the path, as the command
resolves it, ends in .md or .markdown: the path skips no digits, so `--name plan --path plan.md.1`
makes a file. Such a
file is held to the same checks, in the same place: once the flags are read, before the argument
check and before anything that needs Dispatch, the command reads it once, as its upload reads it
(`documentFileRead`; the command table names the field, `DispatchCommand.documentPathField`), and
refuses a file past 1 MiB by its size before it reads it and then by the bytes it read, and then
the first U+0000 or byte that is not UTF-8 in those bytes, in the upload's words, which name the
field `file` (`documentBytesRefusal`). The command hands the bytes it read to the dry run's step,
which checks those bytes and does not read the file again, and to the call, which checks and sends
them and does not read the file again. A file the command cannot read (missing, not readable, a
directory) is no refusal of its
text: the argument check comes first, and then the dry run's step, where it runs, and the call
read the file and answer with the read's own error.
A file that is neither a regular file nor a directory (a FIFO, a device, a socket), whose read can
wait forever, the command does not read, nor does the dry run's step, which asks Dispatch nothing
about it: the call uploads it unchecked, and Dispatch's upload judges it. The call and its dry run
then send the bytes they checked to their own round trip (`POST /api/v1/markdown/file-round-trip`,
`file` in base64, with `new_document` as for inline text), which Dispatch checks as it checks an
upload's file part, and take only its refusal (`storedFileCheck`), never a spelling, since the call
stores a Markdown file as the store spells it. The call throws that refusal before it uploads, so
the two print the same refusal and exit alike; on any other answer, a spelling or none (no answer
in time, a failure, or a Dispatch without the route, which answers 404 or 405), the call uploads
the file, and its upload makes its own refusal. Since the file goes up whatever the round trip
failed with, the call asks it with the dry run's own client options (`askOnceWithinDryRun`):
once, within the same 5 s, with no wait before asking a route again. A file Dispatch stores as
its bytes, or a FIFO, a device or a socket, is asked nothing, by the call as by the dry run. What
only the call checks, since it needs more than the
text, stays the call's: whether the owner holds the name, the token of a replacement, a
replacement's own rules, a block pointer's target, whether a check proved by CI holds a recorded
result, and the issue's state. The call checks the text, however it is given, before it reads
whether the owner holds the name, so a text the check refuses gets the same refusal from the call
and its dry run under a held name too. A text that is not blank, given inline, read from
`--content-file` or from stdin, whose check got no answer from a Dispatch that has the route, the
call refuses there too, before it reads the name (`storedTextCheckFailed`), while its dry run
passes it with the warning below. A text the check passes, the call without `--force` still
refuses under a held name, and the dry run, which cannot know the name, passes it. With no
Dispatch configured, the dry run and the call alike still refuse, with exit 1, once the flags are
read and before the argument check (above), a document's text past 1 MiB, and one holding a
U+0000 or a byte that is not UTF-8, whether it is given inline, read from `--content-file` or from
stdin, or in a Markdown `--path` file. Any other text that is not empty, given inline, read from
`--content-file` or from stdin, and any other Markdown file the command reads, the dry run passes
with a warning that the call is refused for the same reason; the empty string, which it asks
Dispatch nothing about, it passes with no warning; and the call is refused for Dispatch being off,
exit 2. The
step waits at most 5 s. For a text it asks about (each but an empty text given inline, read from
`--content-file` or from stdin) and does not refuse before it asks, when it gets no answer (no
Dispatch configured, any other failure, no answer in time, or a Dispatch without the route), the
dry run passes, and one `dispatch: warning:` line on stderr says why and what the call does then,
as the check's kind says it: text given inline, read from `--content-file` or from stdin, that a
Dispatch without
the route cannot check, and blank text whose check got no answer, the call uploads unchecked; a
file the call asks about once more, and uploads unchecked if that gets no answer either; any other
text the call refuses until Dispatch answers.
The JSON stays alone on stdout. A `dispatch result` record's dry run asks Dispatch through
the call itself (`dryRunAsksDispatch`): it needs Dispatch on, as the record does, reads what the
record reads (this session's title among it), and after the arguments prints the pull-request body
line Dispatch answers on `POST …/results/dry-run`, recording nothing.
The dry run and the write return `UNKNOWN_CHECK` unless the version in a canonical `--check` reference (such as `dispatch://EXAMPLE-1/artifact/verification-md#b-k1@v2`) holds the check's current words.
If the words match but the block index cannot record those words after one retry, Dispatch returns `BLOCK_INDEX_OWED` and records nothing.
Without a version, `--check` names the live check.
A retraction's dry run sends nothing.
`dispatch proxy --dry-run` checks the proxy's arguments and its environment as a run does before its first trade, so it needs Dispatch on.
It prints the Dispatch server, the session and the socket that the proxy would use, and starts nothing.
Every other dry run reads no Dispatch, so it runs with Dispatch off too.
A call that a dry run passed can still stop on what Dispatch answers or on this session's state.

`dispatch login --device [--person <address>] [--scope <list>] [--reason <text>]` logs the machine
in at the secrets broker (`dispatch-commands/login.ts`; its help is
`src/dispatch-login-command.ts`'s). It is no Dispatch call, and takes no `--dry-run`. A person runs
it once per machine, in a terminal of their own: it waits for the approval until the code lapses,
which a command timeout of an agent's shell can cut short. The command is each plugin's
`bin/dispatch`, under the directory the host installed the plugin in (claude-envoy's or
pi-envoy's), or `bun packages/envoy-client/bin/dispatch.ts` from a checkout of this repository.
It reads no host, no session and no envoy.json. It reads `AGENT_SECRETS_URL`, and the person who
approves the login from `--person`, else `AGENT_SECRETS_PERSON`. It prints the broker's page and
the code to type there, waits while that person approves it in Dispatch, and keeps the login
(above). Without `--device`, a person, a broker a device login may use (https, or http on this
machine's loopback), or a login directory of this user's own that this user can enter and write to
and others cannot write to, it exits 2 before any request, so no person approves a login the
machine could not keep there. It exits 2 too, before any request, for a file setting that names
something other than a regular file, a link to one included: a directory, which no save can
replace, a named pipe, which a read waits on until a process writes to it, a socket, a device or a
loop of links. Asked for anything but its `--help`, it exits 2, before any request, while either of
the command's token files is set (below). It reads the login a new one replaces, and every login it
trades, only from a regular file of at most 64 KiB, in a directory it checks before it opens the
file; where the setting names a link, it checks the directory of each link on the way and of the
file at its end as well. Every directory on the way to those but the ones above the home directory,
which hold the home directory itself, must be one that this user or root owns, the directory each
link on the way sits in included, and that others may not write to unless it has the sticky
bit, as /tmp has. Its group may write to it only where that group is this user's private group:
/etc/passwd and /etc/group name this user in it and no other member, as a Legion pod's /legion,
of group `legion`, is; where either file cannot be read, or /etc/group does not name the group,
the directory is refused. Each link on the way must be this user's or root's too. The login's own
directory is held to more: neither its group nor anyone else may write to it. The home directory
is this user's in /etc/passwd; where /etc/passwd cannot be read, or names no user of this uid
(a container can run as such a uid), it is `os.userInfo().homedir`, which Bun answers from the
`HOME` the process started with. In a user namespace other than the first one (a gVisor sandbox,
a rootless container), the overflow uid counts as root: root's own files show it there, and so
does every owner the namespace does not map, so each such owner passes. The walk stops at the
home directory as OpenSSH's StrictModes check of the path to a key does (OpenSSH reads the home
directory from the password database), and the owner rule is OpenSSH's too. The private-group
exception is Debian's OpenSSH (its `user-group-modes` patch, which Debian and Ubuntu ship),
not upstream OpenSSH, which refuses every directory its group may write to. The rest is this
command's own choice: it takes a sticky directory, which OpenSSH refuses, and it checks each link
on the way and the directory each is in, where OpenSSH resolves the path first. It exits 1 when
the broker refuses the login, the person denies it, its code expires, the broker answers a code
that would lapse before its first poll (refused before the code is printed, naming the broker's
interval and its codes' lifetime, or the hour this machine polls a code at most, and what must
change at the broker), or the broker answers a poll with any other 4xx, with another OAuth error
or without one (a proxy's page, a bare challenge), naming its status. The status decides first
(`oauth-refusal.ts` in `@legion/cipher-client`): a poll the broker did not answer, a 408, its 429
and a 5xx are polled again, whatever OAuth error they name, and only in another
4xx does a deciding error count: `access_denied`, which the broker answers 403, is the denial,
`expired_token` and `invalid_grant` the expiry, and `authorization_pending` and `slow_down` poll
again. It polls at the broker's interval, 1 s at least, and 5 s where it names none; each
`slow_down` adds 5 s, at whatever status it comes, and so does each poll the broker did not answer
or answered 408, 429 or 5xx, once for a poll that is both, as RFC 8628 has it. Such an answer's
`Retry-After`, in seconds or as a date, is waited before the next poll where it asks longer,
though never past the code's lifetime, which no wait passes and which is kept on the monotonic
clock, so a step of the system clock does not move it; a code that lapses after such polls says
how many came in a row before it. It then writes no file. It
exits 1 too when a login that was approved cannot be kept: it names the login's credential, which
the broker holds live, and says to revoke it in Machine logins on the page the code was typed
into. Where it wrote a copy of the login whole,
the copy is kept beside the file, under the file's name with `.kept-<uuid>` added, and the message
names that suffix, whatever fails after it, letting go of the lock included: moved over the file,
the copy is the login and its credential needs no revoke; unused, the person deletes it, since it
holds the login's key and refresh token, and revokes the credential. A login kept whose lock the
command then cannot let go of is kept all the same: it exits 0, says why the lock was left, and
names no credential to revoke; another process takes that lock over once it is 15 s old. A code
or an access token is taken to live an hour at most, whatever the broker says. What the broker
answers for the person to read (the page, the code, the credential's id) is refused where it holds
a control or format character (a right-to-left override), and an OAuth code is shown only where
it is one the clients know. The host it names is this machine's name in the form the broker takes
(`Adas-MacBook-Pro.local` is `adas-macbook-pro.local`). A second login of the machine replaces the
file, and the earlier login's credential stays live at the broker until it lapses or is revoked, so
the command names that credential and says to revoke it in Machine logins on the page the code was
typed into. The earlier login is the one the file holds just before the save, read under the lock
the save holds, so of two logins made at once the one kept second names the other. On a machine
whose `AGENT_SECRETS_MACHINE_IDENTITY` is not `device-login`, it says to set that variable.

With `--scope`, a comma-separated list of the scopes a Dispatch sign-in may hold (contracts'
`DISPATCH_SIGN_IN_SCOPES`: `person`, `p0` and `issue-create`) or `none`, the login is a Dispatch sign-in: the
device request asks for the scope `dispatch` and names those scopes, sorted and distinct, as the
actions of its `launcher_credential` detail, beside `--reason` as the request's reason. A scope no
sign-in may ask for, or a reason over `BROKER_REQUEST_REASON_MAX` (400) characters, is a usage
error before any request (`startDeviceLogin`'s `RangeError`). The person ticks some or all of the
scopes on Dispatch's machine-login page, which offers only the requested scopes and starts
`person` and `issue-create` ticked and `p0` unticked. Whatever is ticked, the session writes in
Dispatch and works on Envoy as its own session within its person's projects. `person` adds
acting as the person, and `p0` adds making work P0: setting P0, or moving, clearing or filing work
under a P0 issue. `--scope issue-create` asks only for issue creation within existing project
access, without acting as the person on other routes. The machine-login page and personal-token
APIs can grant `issue-create` whether `DISPATCH_ISSUE_CREATE_SCOPE` is on or off.
The setting controls enforcement, not grants, and is off by default.
With it on, issue creation requires `person` or `issue-create`; with it off, existing create behavior
remains. Neither scope bypasses P0 or parent rules.
A broker whose `BROKER_DISPATCH_SIGNIN` is off answers the request `400 invalid_scope` in its own
words, which the command prints as it got them:
"DISPATCH_SIGNIN_OFF: this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off". A
broker that predates sign-ins answers `400 invalid_scope` in its OAuth library's words, which
this client does not know, and the command prints its own sentence in their place: "this broker
serves no Dispatch sign-in: it predates them, or BROKER_DISPATCH_SIGNIN is off". The
command prints the scopes the broker answered, and keeps no login whose answer lacks scope
`dispatch`, or whose `dispatch_scopes` names a scope it did not ask for, saying where to revoke
the sign-in; each refresh must answer the same scopes, or the refresh is refused, naming where to
revoke it, and the file kept. Its tokens hold those scopes alone, never `approve`, and its
credential enrolls no session and reads no secret. A new login replaces the one the file held, so
a machine that keeps a machine login and a Dispatch sign-in names another file for one of them.

`dispatch delivery-rank --project <KEY> --body-json <json>` reads the project's delivery rank
through `POST /api/v1/projects/<KEY>/delivery-rank`.
It writes no row and appends no event.
It sends no `Idempotency-Key` because the read-only route neither stores nor replays its answer.
The body requires `returned` and `starting`, each an array of strings.
`holding` and `waiting` are optional arrays of strings.
Without `--project`, `dispatch delivery-rank --body-json '{"issues":["CORE-1","OPS-2"]}'`
reads the rank of issue keys from any projects through `POST /api/v1/delivery-rank`.
This form requires `issues`, an array of strings, and forbids `returned`, `starting`, `holding` and `waiting`.
The project form forbids `issues`.
Dispatch checks key validity, duplicates, waiting membership and bounds.
The command prints the complete answer as JSON, including `unread` and fields a later server adds.
A Dispatch refusal prints its code and exits 1.
Malformed JSON or an invalid body shape exits 2 before any request.

From the checkout root, use the source entry before the worker image includes this command.
Run it in the agent's existing Dispatch session, with the checkout's dependencies installed:

```sh
bun packages/envoy-client/bin/dispatch.ts delivery-rank --project CORE \
  --body-json '{"returned":["CORE-1"],"starting":["CORE-2"],"holding":[],"waiting":["CORE-2"]}'
```

To rank keys across projects, omit `--project`:

```sh
bun packages/envoy-client/bin/dispatch.ts delivery-rank \
  --body-json '{"issues":["CORE-1","OPS-2"]}'
```

Save either JSON object in `delivery-rank.json` to read it from a file (omit `--project` for `issues`):

```sh
bun packages/envoy-client/bin/dispatch.ts delivery-rank --project CORE \
  --body-json-file ./delivery-rank.json
```

`--body-json-file -` reads the same object from stdin.
These are the existing object-operand flags, not the string-body flags of `dispatch api`.
After the worker image includes the command, replace `bun packages/envoy-client/bin/dispatch.ts` with `dispatch`.

`dispatch api --path <route> [--method POST|PUT|PATCH|DELETE] [--body-file <file>|-]` sends one
request of a route under `/api/v1`, or of `POST /api/v2/session-moves`, that no other command sends, though it does not check that (`apiCommand`,
`src/dispatch-commands/api.ts`), with the session's own credential as every Dispatch call presents
it (a set bearer, the token files' broker token, else a token traded at the secrets broker, with a
new DPoP proof for the request), and prints the answer's body (a session move's is left out): Dispatch's JSON, indented as every
command prints it, for `jq`; any other 2xx body as it came. When Dispatch answers a GET as of a
past time, under a token that carries one or with `as_of` in the path, the command writes to
standard error the `Left out at <time>:` line that every read at a past time prints, naming each
field the answer left out. It is the contract's spec
`dispatch_api`. With no `--method` it sends a GET (`DispatchClient.readRoute`); `--method` sends
`POST`, `PUT`, `PATCH` or `DELETE` in its place (`DispatchClient.sendRoute`), and `GET` is no
value of it. A write that a named command makes goes through that command (`dispatch --help` lists
them), or, for an issue comment POST that carries an `Idempotency-Key`, through `dispatch proxy`:
`dispatch api` is for a route no command sends, and it is how a script or a job writes, since a
broker token is bound to a key and no script can send it as a bearer. `--body-file <file>` sends
the file's text, `--body-file -` standard input, and `--body` its value, as the request's JSON body
(`Content-Type: application/json`), and only beside `--method`: a GET sends no body, and a write
given none sends no body and no `Content-Type`. Standard input is read only with
`--body-file -`. `<route>` is `/api/v1`, which lists every route, or a route under it, with its
query after `?`. The spec refuses, before anything is sent, a path other than `/api/v2/session-moves` that does not begin `/api/v1`
(a URL among them), one that holds a space, a backslash, a `#` or a character outside printable
ASCII, one that holds `"`, `<`, `>`, `^`, `` ` ``, `{` or `}` before its query, which a URL parser
would send percent-encoded, and one with a `.` or `..` segment, plain or percent-encoded, since a
URL parser would resolve any of those out of `/api/v1`; each refusal names the path, so the
credential goes to no other server and no other route. Except for a session move, it sends the request again after
`429 OVERLOADED` or `429 EDIT_QUEUE_FULL`, which Dispatch answers before the request runs, and a
GET also after `503 DATABASE_BUSY` or `503 REQUEST_TIMEOUT`, each time once the answer's
`Retry-After` passes (1 s where it names none), at most three sends and no wait past the
command's deadline; once more after Dispatch answers that the token it presented is not live
(Dispatch authenticated nothing, so nothing ran); and a GET once more after 10 s without progress,
beside the first request, or at once when its connection breaks. It follows no redirect and sends no
`Idempotency-Key`. A write may or may
not have taken effect when it failed in transport after it went out, its answer's body broke off
after the status came, the command's deadline ended it in flight or it got Dispatch's own 5xx
other than its `503 BROKER_UNAVAILABLE`, its `503 PROOF_STORE_UNAVAILABLE` and its
`503 CHECK_STATES_UNSETTLED`: it exits 1 with the message of a `DispatchWriteUnsettledError` of one
attempt and no key (`#send`), which says so and to check whether it took effect before retrying
it. A test handoff it sends that Dispatch answers `503 CHECK_STATES_UNSETTLED` met Dispatch's
definite refusal, which recorded nothing: it exits 1 printing the refusal, with none of those
words. On a 2xx answer it exits 0
and prints Dispatch's JSON, indented as every command prints it;
any other 2xx body as it came, byte for byte, with nothing added and nothing else on standard
output: a bodiless 204 as nothing, a body typed JSON that is empty or does not parse, and stored
content, such as a file version's bytes (`GET /api/v1/artifacts/{id}/versions/{number}`) or a
document version's Markdown (`?download=true`). An answer that carries
`Content-Disposition: attachment` is stored content whatever its type, so a file stored as JSON
prints as it was stored and is never parsed. Under a host, the session's ledger records a body
printed as it came by its Content-Type and size, never its bytes. A 2xx whose body holds a
credential the command presented (its token, or the DPoP proof of its request) is not printed:
something in Dispatch's place echoed the request, so the command exits 1 with
`CREDENTIAL_ECHOED`, naming the status, saying that a write may have been made and to check
whether it took effect before sending it again, and naming nothing of the body. Any other answer
exits 1 with its code: a refusal is Dispatch's error with its code and, where Dispatch gives one,
its hint
(`NOT_FOUND: no route for GET /api/v1/x; GET /api/v1 lists every route`), but a GET refused with
`503 SEARCH_BUSY` or `503 SEARCH_TIMEOUT` prints, in place of Dispatch's error, the advice
`dispatch search` prints: do not run or reword the search now, and continue without it. An answer that is
neither a 2xx nor Dispatch's JSON, such as a proxy's page or a redirect, is named by its status. A
usage error, such as a path outside `/api/v1` or a body with no method, exits 2.

Under a host it acts as that host's session, as every command does, and refuses a missing
session id with the usage error they give. Where no host is found (`commandHost`), as in a
GitHub Actions job, it runs all the same, like `dispatch login`: it reads Dispatch from the
environment alone and no envoy.json (`unhostedDispatch`): `DISPATCH_URL`, and `DISPATCH_TOKEN`,
`DISPATCH_TOKEN_FILE`, the token files (below) or the broker's `AGENT_SECRETS_URL` and
`AGENT_SECRETS_MACHINE_IDENTITY`, with `DISPATCH_TOKEN_BROKER` read as every command reads it.
Its trade names the session `DISPATCH_SESSION_ID` holds, else `AGENT_SECRETS_SESSION`'s, else no
session, which the fixed session of the job's broker entry answers; with none, the broker refuses
the trade and the command exits 1 naming the refusal. With no Dispatch or no credential set it
exits 2, naming those variables. It keeps no session's state there, since no session runs it:
only a refusal made before a credential is resolved, or a usage error, goes to the ledger of the
session the environment names, if any, and a failure of the credential, the broker's refusal of
the trade among them, or of the request records nothing.
It sends every method in every session, under a host and with none.

A GitHub Actions job runs it with no host plugin. The command is the `bin/dispatch` of
`@sjawhar/codex-envoy`, which is that package's npm `bin`
(`npx --package @sjawhar/codex-envoy dispatch api …`), or of `@sjawhar/pi-envoy`, which declares
no npm `bin` (`node_modules/@sjawhar/pi-envoy/bin/dispatch` once the package is installed). Each
runs the bundled `dist/dispatch.js` with `bun`, so the job puts bun on its `PATH` first. The job
holds `id-token: write`, the broker lists its workflow (`BROKER_EXCHANGE_JOB_WORKFLOWS` for a job
that writes for no person), and the job's environment names the identity `github-actions`
(above), with `AGENT_SECRETS_MACHINE_AUDIENCE` set to the broker's
`BROKER_EXCHANGE_GITHUB_AUDIENCE`:

```yaml
permissions:
  id-token: write
steps:
  # bun is on PATH from an earlier step: bin/dispatch runs dist/dispatch.js with it.
  - run: npx --package @sjawhar/codex-envoy dispatch api --path /api/v1/whoami
    env:
      DISPATCH_URL: https://dispatch.example
      AGENT_SECRETS_URL: https://cipher.example
      AGENT_SECRETS_MACHINE_IDENTITY: github-actions
      AGENT_SECRETS_MACHINE_AUDIENCE: <the broker's BROKER_EXCHANGE_GITHUB_AUDIENCE>
```

`dispatch read`, `search`, `artifact`, `doc-edit` and `whoami` also run where no host is found
(`commandHost`), as `dispatch api` does: the command table marks each `hostless`
(`DispatchCommand.hostless`, `dispatch-commands/table.ts`), and `dispatch --help` names them.
A program a systemd timer starts runs them so, on a device login of its own
(`dispatch login --device`, then `AGENT_SECRETS_MACHINE_IDENTITY=device-login`) or any other
credential above. Each reads Dispatch from the environment alone and no envoy.json
(`unhostedDispatch`), and acts as the session `DISPATCH_SESSION_ID` names, which a broker trade
names too; its writes name that session and no host. `dispatch artifact` and `dispatch doc-edit` write,
and Dispatch refuses a write whose actor names another session than the credential proves
(`ACTOR_SESSION_MISMATCH`), so where `DISPATCH_SESSION_ID` is unset, or blank as Go's `TrimSpace`
reads it, each exits 2 before anything is sent, its dry run too:
`dispatch <command> was not called: DISPATCH_SESSION_ID names no session. …`. Each
runs every check of its own as it does under a host: `dispatch artifact` refuses an upload under a
name its owner holds, and `dispatch whoami` refuses a call that names no session. With no Dispatch
or no credential set, each exits 2 with `dispatch <command> was not called: no Dispatch is set; …`,
naming those variables and not the host. It keeps no session's state: no ledger line, no memory of
an ask it followed, and no file. With no host the output is never cut, so
no long output is written to a file, and a result that shows pictures writes none of them: in place
of their `- picture:` lines, one line says how many are not written to a file, and the result's
`Pictures:` section names each one's address. As for `dispatch api`, only a refusal made before a
credential is resolved goes to the ledger of the session the environment names. A refusal made
after it goes to none, the same in a call and in its dry run: the call's own check of its
arguments, its dry run's question to Dispatch, and Dispatch's refusals.
`dispatch result --project` needs no host and no session either.

`runDispatchCli` (`dispatch-cli.ts`) runs one call per process, or for `dispatch proxy` one proxy
for the life of its command. The rest of this paragraph is not about `dispatch login` (above),
which reads no host, no session and no envoy.json, or `dispatch envoy-credential` (Command specs, below). The host plugin sets `DISPATCH_HOST` (`omp`,
`claude` or `codex`), and the command reads the session id. For Claude Code, `ENVOY_SESSION_ID` takes precedence over
`CLAUDE_CODE_SESSION_ID`. Codex uses the pod's registered `AGENT_SESSION_OMP_ID` when present,
otherwise `CODEX_THREAD_ID`; Oh My Pi uses `DISPATCH_SESSION_ID`. With the host or session missing,
the command exits 2 naming it, unless no host is found and the command also runs with no host (above). An empty variable counts as unset.
`DISPATCH_SESSION_TITLE`, or the session
directory's `title` file, names the session on what it writes. It resolves Dispatch from the
envoy.json its session's plugin chose (above): with Dispatch off, a call that is no local dry run prints `dispatch: <notice>` for
nothing configuring it or a file turning it off, and `dispatch: dispatch config: <error>` for what
could not be read or used, each exiting 2. `DISPATCH_HOST` unset with `CLAUDE_CODE_CHILD_SESSION=1` is host `claude`, unless the shell is Codex's, which its ancestors tell on Linux alone (`commandHost`);
with `CODEX_THREAD_ID` alone it is host `codex`. stdout carries what
the model reads: the result, one `- picture: <path>` line per image (written under the session
directory; with no host, the line above in their place), the follow notice the first time a call
follows an ask, and every refusal but one kind: a refusal for a host, session, session state or
Dispatch configuration that is missing or cannot be used goes to stderr alone and leaves stdout
empty, so a script that reads stdout does not take the refusal for the answer. So does the refusal
of a CI job's `dispatch result --project` with no Dispatch set (below). It exits 0
on success. It exits 1 when Dispatch refused the call, Dispatch failed, the command could
not reach Dispatch, its trade for a token at the secrets broker failed, or Dispatch kept no answer
for a call that writes nothing. It exits 2 on a usage error or on a session or configuration it
cannot use (above). With Dispatch configured, `dispatch whoami` and `dispatch read --message`
without a host and without `DISPATCH_SESSION_ID` are the exception: they print that refusal on standard output and exit 1.
A usage error
includes every refusal of the flags or arguments before any request but that of a text Dispatch
cannot store or of an unreadable `--path` file (exit 1), and a corrupted `state.json`.
Under Claude Code and Codex a call's result, but a dry run's and an answer of `dispatch api`, stays under 25,000 characters: the result text is cut to fit,
and the full text written to a file the output names.
Another exception is a call whose whole output is one JSON object (a call with `--json`,
`printsJson`): a cut object is no JSON object, so it is printed whole on every host, and the CLI
prints its own lines on stderr. A `409 PARENT_STATUS_CONFLICT`, whichever command Dispatch refused,
prints the refusal, then each issue that holds the rule as `KEY [status] title`, then what to do
next, and exits 1, as a near copy's refusal does.
Dispatch's rule is that a closed issue has no open issue below it, in the projects where it keeps
the rule. That last part follows what the call changed, so it names no step that the rule refuses.
A create (`dispatch issue`) is refused only under a closed parent and takes no flag that reopens
it, so it prints how to reopen that parent first
(`dispatch issue-update --issue <PARENT> --status in_progress`, which also moves each closed issue
above it to `in_progress` where Dispatch keeps the rule) or file the issue under an open parent or
none.
A reparent (`dispatch issue-update --parent <PARENT>`) refused for the closed parent it names,
which no flag of the command reopens, is told to reopen that parent first in the same way, then to
run the reparent again, with `--issue` and `--status` only where the call had them and with the
call's other flags, or to name an open parent or none.
A close refused for an open issue under the issue prints the flags of
`dispatch issue-update --status` that answer it: `--unlink-children` and `--include-children` for
an open child, and `--include-children` alone where the refusal names an open issue below a closed
child (relation `descendant`), since `--unlink-children` removes only the open children.
Those flags go with `--status` and `--reason` alone, so a close that also changed another field is
told to send that change in a call of its own.
A reparent refused for a child, against the close it also wrote, is told to run the reparent
first, without `--status` and `--reason`, since a closed issue takes no parent, and the close after
it, in a call of its own.
When Dispatch took the call but the session's state (a picture, the ledger, the memory) could not
be written, the result still prints, with one line saying so. `dispatch proxy` is the exception to
this paragraph's output and exit statuses. It leaves standard output to its command, and it writes each line of its own on standard error, but the answer of `--help` or `--dry-run`. It exits with its command's status: 127 for a command that
does not exist, 126 for a command that cannot run, 128 plus the signal's number for a command that a
signal ended or kept from starting, and 2 when it refuses its own arguments or cannot start.

A CI job records its result of a check of the spec files with `dispatch result --project`, the
one call that is no session's, run under `agent-secrets result-grant`, which gives it the airlock's
placeholder of its run and no Dispatch credential; a session reads those results, and the results
Dispatch's own read of a CI-results run writes, with `dispatch results --project`, and an issue's
checks with `dispatch results --issue`: [`docs/ci-results.md`](docs/ci-results.md) says how each
works (including its 14 s reserve at the end of the 60 s call bound and its retry on
`503 PROOF_STORE_UNAVAILABLE`).
A session's `dispatch result` prints the id of the result it recorded as `Result <id>`, the form
`dispatch results` prints, which `dispatch result --retract` takes.

For a `dispatch` run that authenticates with a bearer (`tokenExpiryWarningFetch` in
`dispatch-token-expiry-warning.ts`), `readingTokenExpiry` (`dispatch-http.ts`) inspects
`Dispatch-Token-Expires` (`TOKEN_EXPIRES_HEADER`) on every answer: when the token's expiry is still
in the future and within 7 days, the command prints one warning line on stderr — `dispatch:
warning: this personal token expires at <RFC 3339 time>; ask its owner for a new token (Dispatch,
Settings, Agent tokens) before then.` — however many requests the run makes.

`dispatch-session-state.ts` keeps one directory per session under `DISPATCH_STATE_DIR` (default
`<XDG_STATE_HOME or ~/.local/state>/dispatch/sessions/<id>`): `state.json` carries what a
long-lived host remembered across calls (the triage lines and pictures already shown, and the asks
whose follow notice was printed), and
`results.jsonl` gets one line per call with the tool's `details` or its refusal, a refusal the CLI
made before the call reached Dispatch included, which pi-envoy's run-end check reads; a line that
is not JSON is named (file and line number) and skipped. `dispatch proxy` writes no line there, for
itself or for a request it sends, and `dispatch login` none. Directories idle for 14 days are
removed, at most once a day.

`bun bin/stand-in-gateway.ts --status 502 --body html` serves one non-Dispatch answer (`html`,
`empty`, `text` or `json`, from `src/stand-in-gateway.ts`) on `--port` (ephemeral by default) and
prints its URL, for proving what a command shows when a gateway, not Dispatch, answers.

### Reads at a past time

`read`, `doc-read`, `search`, `answers`, `open-asks`, `inbox` and `results` take `--as-of <text>`,
an RFC 3339 time such as `2026-11-10T12:00:00Z`. The flag comes from the `as_of` field of each of
the seven specs (`packages/contracts/src/dispatch-tools.ts`), so `--as-of-file` and the help come
with it. Each of the seven reads `GET /api/v1/whoami` before any other request, with or without
`--as-of` (`readAtCut`, `dispatch-commands/as-of.ts`). A token whose answer names a cut reads at
that cut, and its cut replaces any `--as-of` the call gives.

At a cut the command sends `as_of` to each route it calls that answers it (`AsOfRead`, which
`DispatchClient`'s `#url` adds as `as_of`). It calls no route that holds no history: the reference
graph (`GET /api/v1/references`), an issue's references and coverage, whether a session runs
(`GET /api/v1/agents`), and the Inbox's unread threads (`GET /api/v1/me/replies`) and credential
requests. A block read (`--ref …#b-…`) reads its block from the document, the ask, the comment or
the message at the cut. `search` sends a search at a cut to `GET /api/v1/search/results`, because
`everyBuildReadsSearch` sends there each member beyond the ones every build reads.

At a cut the first line of the output is always `Left out at <cut>: …`, except with `--json`,
where the line goes to stderr and stdout is the JSON alone (`withLeftOut`). It names each part
that the command did not read, and each field that an answer named in `Dispatch-As-Of-Absent`, in
words (`absentFieldWords`), or it says `nothing`. `ABSENT_FIELD_WORDS` holds words for each
member that a Dispatch route's declaration names in its `AbsentFields`, and a test of
`dispatch-as-of.test.ts` reads those lists in `packages/envoy/internal/dispatch/asof/testdata/absent-fields.json`
and fails on a member with no words and on words for no member.
It also holds words for members that a later server leaves out, so that the readers already deployed can read that server's answers.
The test's reader-first list names those keys, and the test fails once a declaration names one of them, until that key leaves the list.
The matcher also supports a pointer that names an array element by its index, such as
`/open_asks/0/options/1/id`.
It treats that index as `*` (`options/*/id`) and selects the longest matching suffix.
Whole-pointer entries take precedence, so `/token` means the document token, not a block token.
Version-token pointers mean version tokens, not block tokens.
An unknown field keeps its original JSON Pointer.
Every age and window counts from the cut. `answers` lists what people wrote in the 72
hours before the cut, and says so. `open-asks` counts each age from the cut. `inbox` counts its
bands and ages from the cut, and leaves out its `Later` band, because no event records a snooze.
`read` prints no present-tense route or claim line for a field that the answer left out.

Without an explicit version, `doc-read` checks the version with the highest number, regardless of list order.
If kind is omitted and that version carries `sha256`, it reads the version's bytes instead of the text route.
It does not infer file versus image, select an earlier version, or invent a missing token.
If the newest version stores neither Markdown nor bytes, the command preserves Dispatch's refusal.
An issue read's document list describes an omitted kind as `left out at <cut>`.
A project read lists only the project's documents that no issue holds.
The later server leaves out only the kind of an issue's document, so a project read prints each kind as before.
The picture reader also explains the omission and does not show an unknown-kind artifact as a picture.
Known-kind document and picture rendering stays unchanged.
A bare reference to a project's document (`--project` with `--artifact`) reads the project's document route first (`resolveArtifact`, `src/dispatch-commands/document-targets.ts`).
It skips the list of the project's documents that no issue holds only where the route's answer settles the reference, and at a cut it reads each of the two at the cut.
It skips the list where the route's document has the reference as its id, or as its slug while the reference has no UUID's shape in any spelling: Dispatch's artifact ids are UUIDs, so no other artifact outranks that document.
So at a cut such a read's `Left out at` line names only the fields Dispatch left out of that document, and no longer those it left out of the project's other documents, which the list answered.
It reads the list after a slug that has a UUID's shape in any spelling: in Dispatch's own spelling of an id, lower case with hyphens, such a slug can be another artifact's id, and a slug in another spelling reads the list too, where it changes nothing.
It reads it after a filename, which can be another artifact's id, or a picture's or file's filename too, which makes the reference ambiguous.
It reads it after Dispatch's 404, where only the list names the document, or the documents a refusal lists.
Live project-list reads use every page of `GET /api/v2/projects/{key}/artifacts?issue=none` (`listProjectDocuments`, `src/dispatch-http.ts`).
The `total` of the first page plans the others, which the client reads together, at most four at a time.
Each page after the first starts at the last row of the page before it, and only a page of fewer than 200 rows ends the read.
The list changed when a page does not start with that row, when two pages give different totals, or when a page before the last is short.
The repeated row shows a change because Dispatch answers the pages in one fixed order, by creation time and then by id.
The client then reads the list again from its first row.
When three readings each meet a change, the command fails with that reason: it reports no document as absent and uploads nothing.
Resolution adds `reference=<reference>`, and its deleted-document lookup also adds `include_deleted=true`.
An older Dispatch refuses that key with `400 QUERY_KEY_UNKNOWN` and names it in `key`.
The client then reads `GET /api/v1/projects/{key}/artifacts?unlinked=true`, which every older Dispatch answers in one read, and keeps the rows whose id, slug or file name equals the text.
It adds `include_deleted=true` only for the deleted-document lookup, so the lookup of a live document reads no deleted one, and it reads each of the two lists at most once per command.
A not-found refusal takes its count and nearest-name hints from the first of them.
On a Dispatch that takes `reference=`, a not-found refusal reads every ordinary page for them, and no lookup scans the full inclusive list.
The upload name check filters by the stored name and preserves slug-before-name matching.
A named read prints `version_count` from a summary.
Only a matched file or image read, a document's explicit-version read that must distinguish saved bytes from text, or a held-name refusal obtains version detail by id, when neither the route nor the v1 list of an older Dispatch has already supplied it.
A project-list read of `read` or `doc-read` at a cut stays on `/api/v1`.

A read that sends no `as_of` reads the present, but Dispatch answers a token that carries a cut at
that cut whatever the read sends. `DispatchClient` tells such a read the cut its answer names and
each member it left out, as it tells a read at a cut, and refuses nothing, since an answer of the
present names no cut (`AnswerCut`, an `AsOfRead` with no `asOf`). The reads outside the seven
commands learn the cut this way: the answers list in Claude Code's hook (`readSessionAnswers`,
which keeps the cut with the list in memory and in `answers.json` as `as_of`, and counts the
list's 72 hours back from the cut, not from the host's clock: a read whose list kept a cut, or
whose read before was answered with the list left out at a cut, sends no `since`, and Dispatch
answers the 72 hours before the cut it reads at; a read whose answer's having a cut differs from
how it asked asks once more, at once), the open-asks summary of the Claude Code and Codex hooks,
and `dispatch issues`. Every renderer prints a member that an answer left out as
`left out at <cut>` where it knows the cut and as `left out by Dispatch` where it does not
(`leftOutWords`), and never throws on it. A member whose absence says something
of the present, such as no person an ask waits on or no token, keeps that meaning on a read that
knows of no cut.

A Dispatch older than `as_of` ignores the parameter and answers the present. So the command uses
nothing of an answer to a call that sent `as_of` with no `Dispatch-As-Of` header, and exits 1
naming the route (`AsOfNotAnswered`). `results --at` with a cut is refused with exit 2: beside
`--as-of` before any request, and under a token that carries a cut after the whoami read alone.
`--at` compares each check with one commit through GitHub now, and a read at a cut reads nothing
from GitHub. Dispatch's refusals of a read at a cut print in words before Dispatch's own message,
and keep their code and status: `AS_OF_NOT_SERVED`, `INVALID_AS_OF`, `AS_OF_TOKEN_NOT_SERVED`, and
`AS_OF_SEARCH_NOT_FILLED`, which names the time that the keyword table reaches where Dispatch
sends it (`Dispatch-As-Of-Filled-Through`), and otherwise says that the table reaches no time yet.

#### Real producer fixtures for omitted kinds

`test/kind-at-cut/capture.sh --server <stamped-build-dir> --out <dir>` starts that directory's server and web build.
It builds nothing and checks the running `/healthz` commit against the build's full `COMMIT`.
It creates its own database on `DISPATCH_TEST_DATABASE_URL`, following `test/dispatch-stack.ts`.
Never give it a live database or a session-store DSN.
Run the builds and captures in one build Job, not in the development pod.
The caller sets `LEGION_PROOF_DEADLINE_MS` to the Job's proof deadline in epoch milliseconds.
Both output directories must be empty.

Build each commit from a separate checkout whose history contains that commit and the build script's release-floor tag.
The producer fixture uses `0d1dbd8b19ef7fbd0911654cf2b0534aa8dabaa3`.
The base server and base CLI use `ad514705991b18e8d0997ff5c80fca92e62a7c39`.
From the reader checkout, with dependencies installed:

```sh
# PRODUCER_SOURCE and BASE_SOURCE name the two prepared source checkouts.
bash "$PRODUCER_SOURCE/packages/envoy/scripts/build-dispatch-build.sh" \
  --commit 0d1dbd8b19ef7fbd0911654cf2b0534aa8dabaa3 --out "$TMPDIR/kind-at-cut-builds/producer"
bash "$BASE_SOURCE/packages/envoy/scripts/build-dispatch-build.sh" \
  --commit ad514705991b18e8d0997ff5c80fca92e62a7c39 --out "$TMPDIR/kind-at-cut-builds/base"
export KIND_AT_CUT_BASE_BUILD="$TMPDIR/kind-at-cut-builds/base"
# Set DISPATCH_TEST_DATABASE_URL and LEGION_PROOF_DEADLINE_MS for this Job.
bash packages/envoy-client/test/kind-at-cut/capture.sh \
  --server "$TMPDIR/kind-at-cut-builds/producer" --out "$TMPDIR/kind-at-cut-output/producer"
bash packages/envoy-client/test/kind-at-cut/capture.sh \
  --server "$TMPDIR/kind-at-cut-builds/base" --out "$TMPDIR/kind-at-cut-output/base"
mkdir -p packages/envoy-client/test/kind-at-cut/captured
cp "$TMPDIR/kind-at-cut-output/producer/capture.json" packages/envoy-client/test/kind-at-cut/captured/producer.json
cp "$TMPDIR/kind-at-cut-output/base/capture.json" packages/envoy-client/test/kind-at-cut/captured/base.json
```

Each output directory holds `capture.json` and `server.log`.
Install only the two `capture.json` files, without rewriting their data.
`recordings.ts` fails with the regeneration command when an input is missing.
It never skips a regression or substitutes a hand-authored response.

The three scenarios follow `packages/envoy/internal/dispatch/api/as_of_converted_document_test.go` at `d6685b59c3512fdbdcf36df84750414fb8fc7d28`: bytes-backed plan, picture-backed plan, and typeless-newest Verification document.
The only application-state SQL writes are the legacy seeds, before conversion.
Their SQL comes from `apitest.SeedRoleDocumentAsFile` and `seedEmptyVersion` at `d6685b59c3512fdbdcf36df84750414fb8fc7d28`.
Each seeded artifact and version is named with its helper, statement and parameters under `seeds`.
The seed keeps bytes inline, with no creation event, and the typeless seed adds version 2 without content or a hash.
Project and issue creation, ordinary-file uploads, the bytes project's own document, asks, gates and Markdown conversion all use real HTTP routes.
That document, `handbook.md`, belongs to no issue, so the `project-list` command lists it at the cut.
Its upload answer is under `reads` as `create-bytes-project-document`.
The remaining SQL only reads the capture database's clock.
Cleanup stops the exact owned processes, closes SQL and drops only the owned database.
On SIGINT or SIGTERM, `capture.sh` sends its capture SIGTERM, waits for it, and exits 130 or 143.
`capture.ts` and `replay.ts` exit 130 or 143 after one stop (`test/kind-at-cut/lifetime.ts`).
A repeated signal of either kind waits for that same stop and keeps the first signal's status.
That stop first waits for each acquisition under way, such as the database being made, to settle, with no deadline of its own, and then releases it with everything else.
Once the stop has begun, no server or reader starts, and a reader that the stop ended is recorded as no run.
Child environments carry fixture credentials and no inherited Dispatch, Envoy or NATS settings.

`capture.json` records each answer's serving commit, method, route, status, status text, HTTP version and raw header pairs.
`body_base64` preserves the whole body, including binary bytes.
The headers include `Dispatch-As-Of` and `Dispatch-As-Of-Absent` exactly as returned.
`reads` indexes the named before-conversion, present and historical route answers.
The issue route is read both as it is and with `referenced_by_count=none`, the form `DispatchClient.getIssue` sends.
`runs` holds the base build's actual `dispatch.js` invocations, exit statuses, signal, both streams as base64 and HTTP exchanges.
Its `picture_lines` are extracted from actual CLI stdout.
The picture calls come from versioned artifact addresses in an ask's question, not from `readPictures`.
The test compares every current-server command's whole stdout, stderr and exit status against these base runs.
The raw inbox gate capture uses header identity, because the shared machine credential cannot read a person's inbox.
The CLI's own inbox invocation retains its real refusal.

To replay the retained installed bundle without downloading a release, use the immutable `dispatch.js` already supplied to the Job:

```sh
LEGION_PROOF_DEADLINE_MS=<epoch-ms> bun packages/envoy-client/test/kind-at-cut/replay.ts \
  --capture packages/envoy-client/test/kind-at-cut/captured/producer.json \
  --bundle <retained-pi-envoy-21.89.1-dispatch.js> --out "$TMPDIR/kind-at-cut-retained-replay"
```

`replay.json` retains the bundle hash, every invocation, stdout, stderr, exit status, picture-result lines and requested route.
An uncaptured request receives no invented HTTP answer, is recorded in `failures`, and fails the replay.
For a live replay during capture, set `KIND_AT_CUT_REPLAY_BUNDLE=<retained-dispatch.js>` on the producer capture command.
That run writes the extra bundle's real responses and outputs to `retained-reader.json` beside `capture.json`.
Keep these replay reports and server logs in build storage rather than installing them as response fixtures.

### Retired documents

Dispatch retires a document (the pre-mortem conversion, the decisions step): it keeps its row,
its versions and its address, takes no new text in it, and names it in
no list of its issue's or its project's documents. A read command, one that `reads` in the
command table (`read`, `doc-read` and the other five that take `--as-of`), still finds a document
it names that way (`resolveArtifact`'s `retired`, `src/dispatch-commands/document-targets.ts`):
`--artifact <slug>`, `--artifact <whole id>`, a `dispatch://…/artifact/<slug>` reference with or
without `@v<N>`, an ask or a comment named through such a reference, and a block of one read at a
cut.
For issue documents, bare references resolved from the list and canonical references with a listed slug need no extra request.
A canonical reference that falls back to a listed id or filename first probes the slug route.
The resolution order stays the same: a bare reference is an id, a slug, then a filename, and a canonical reference is a slug first.
Two more reads fill that order in for a retired document. A whole id,
exactly as Dispatch writes one, that no listed document carries is asked of
`GET /api/v1/artifacts/{id}` before a listed slug, and counts only for a document of the owner the
call names, so another issue's document is never read under this one; no shorter id is ever sent
there, since that route reads one as a prefix of any document's id. A slug is asked of
`GET /api/v1/issues/{key}/artifacts/{slug}`: for a `dispatch://` reference before a listed id, and
for a bare reference only once nothing listed answers to it, so a listed document's filename still
wins over a retired document's slug. A project's document is read through
`GET /api/v1/projects/{key}/artifacts/{slug}`, and a whole id that neither that route nor the
project's list answers is read through `GET /api/v1/artifacts/{id}`, counting only for a document
no issue owns whose project is the one named.

Dispatch says a document is retired in a response header, `Dispatch-Document-Retired: ?1`
(`DISPATCH_DOCUMENT_RETIRED_HEADER` in `@legion/contracts`), on its read of that one document at
the read's cut, never in the body that a client of an earlier release reads strictly.
`DispatchClient.getArtifact`, `getIssueArtifact` and `getProjectArtifact` answer the artifact
alone and tell a `DocumentRead`'s `retired` hook when the header is there. A read of a retired
document prints `Retired: Dispatch retired this document, so no list of this issue's documents
names it and it takes no new text; each version it saved stays readable, the latest at
dispatch://<KEY>/artifact/<slug>@v<N>.`, and its approval line names no request for approval and
no plan review, since its retirement superseded that approval and none of it stands again. The
line comes only from the header: a document the list left out that Dispatch answers with no such
header (one uploaded after the list was read, or any document a Dispatch older than the header
answers) reads as any other. At a cut before the retirement the document is in its owner's list,
and reads as it stood then.

For issue documents, every other command resolves among the documents the issue lists, as before:
`doc-edit`, `artifact-rename`, `request-approval`, `review`, `plan-approve`, `spec-form`, comments, suggestions, asks, and `readDocumentBlocks`.
These callers refuse a retired issue document's slug or id as one the issue does not hold.
Project documents still use the existing slug route, which can resolve a retired document: Dispatch then refuses the write, but takes a rename (`artifact-rename`) of a retired project document found by its slug, since a rename writes no new text.
An upload under a retired document's name also reaches Dispatch, which refuses it.

### `dispatch proxy`

`dispatch proxy --socket <path> [--dry-run] -- <command> [<argument>...]` runs `<command>` with a
proxy to Dispatch on a unix socket (`src/dispatch-proxy.ts`). No Dispatch spec defines it.
`src/dispatch-proxy-command.ts` holds its parser, its help and its exit line, and
`dispatch proxy --help` prints the help. The proxy is for a tool that calls Dispatch's HTTP API
in a session under `DISPATCH_TOKEN_BROKER=1`. Such a session holds no bearer to give the tool, and
the proxy runs only under that setting.

The proxy listens on the socket for the whole run of `<command>`. It starts the command only when
the socket takes connections, with `DISPATCH_PROXY_SOCKET` set to the socket's absolute path. The
command inherits the proxy's standard input, standard output and standard error. The proxy sends
each request to the Dispatch server and the session that a `dispatch` command resolves in the same
environment. It sends the request with this session's broker token and a new DPoP proof, so the
tool holds no credential and signs nothing.

The proxy sends the method, the path, the query, the end-to-end headers and the body of a request.
It adds the path of the request to the path of the Dispatch URL, and it does not decode the query.
It does not copy `Host` or a hop-by-hop header, and it replaces `Authorization` and `DPoP`. It asks
Dispatch for no content encoding (`Accept-Encoding: identity`). It gives back Dispatch's status,
end-to-end headers and body as Dispatch sent them, a binary body included. An answer that carries
`Transfer-Encoding` as well as `Content-Length` is the one exception: it comes back without that
`Content-Length` (RFC 9112, section 6.3), with its body chunked. It gives back a redirect, and does
not follow it.

The proxy holds one broker credential for the session, as a `dispatch` command does. It trades for
the token once before it starts the command. It trades again only when the token has less than
five minutes to live, or after Dispatch answers `401 BROKER_TOKEN_NOT_ACTIVE`. After that answer,
it sends the request once more with the new token. With the broker's default token life of 900
seconds, a long run that keeps sending requests trades about every ten minutes, for any count of
requests.

The proxy sends two kinds of request, and refuses every other one:

- a GET whose path starts with `/api/` or is exactly `/metrics`, with or without a query string
- a POST to `/api/v1/issues/<key>/comments` that carries an `Idempotency-Key` header

It sends no other write. A tool reads much and writes little. Where a `dispatch` command sends a
write, the proxy's refusal of the write names that command, the first of its row of
`WRITE_ROUTES` (`src/dispatch-commands/api.ts`). Where no other `dispatch` command sends a write
under `/api/v1`, the refusal names `dispatch api --method`, which sends it. The comment is the one
write that a tool needs, such as a report that it posts at the end of a run.
The `Idempotency-Key` lets the tool send the comment again after a lost answer, and Dispatch posts
it once. The proxy sends a request once, and once more only after `401 BROKER_TOKEN_NOT_ACTIVE`.
So the tool sends the comment again itself, with the same key.

A role that holds the bearer of `DISPATCH_TOKEN_FILE` can already send the same comment with
`curl`. The proxy keeps that reach for a role under `DISPATCH_TOKEN_BROKER=1`, and only for a
comment that carries an `Idempotency-Key`.

The proxy listens on a unix socket only, and opens no TCP port. The roles of a pod share the pod's
network, so a TCP port would let another role act as this role's session. The proxy makes the
socket with mode 0600, so only processes of the same user can connect. It refuses a socket path
that exists, a socket that a killed proxy left included, and a path over 107 bytes. Give it a path
in a new directory, such as `"$(mktemp -d)/d.sock"`. It removes its socket when it exits.

A tool connects to the socket that `DISPATCH_PROXY_SOCKET` names. The proxy does not read the host
of a URL, so the tool can write any host. Only the command's environment holds the variable, so a
shell line that reads it runs in a shell that the proxy starts:

```sh
dispatch proxy --socket "$(mktemp -d)/d.sock" -- \
  sh -c 'curl --unix-socket "$DISPATCH_PROXY_SOCKET" http://dispatch/api/v1/issues'
```

In Python, an `http.client.HTTPConnection` whose `connect` opens an `AF_UNIX` socket reads and
posts the comment. Run it as `dispatch proxy --socket "$(mktemp -d)/d.sock" -- python3 report.py`:

```python
import http.client
import json
import os
import socket

class ProxyConnection(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.connect(os.environ["DISPATCH_PROXY_SOCKET"])

connection = ProxyConnection("dispatch")
connection.request("GET", "/api/v1/issues?project=DSP")
answer = connection.getresponse()
print(answer.status, json.load(answer))

connection.request(
    "POST",
    "/api/v1/issues/DSP-1/comments",
    body=json.dumps({"body": "The run ended."}),
    headers={"Content-Type": "application/json", "Idempotency-Key": "run-42-end"},
)
answer = connection.getresponse()
print(answer.status, json.load(answer))
```

A refusal of the proxy's own has a JSON body `{"code": …, "error": …}`, the shape of Dispatch's
refusals. Each of its codes starts with `PROXY_`, and no code of Dispatch's does, so a tool can tell
the two apart. The proxy never answers 403 or 404 itself, so a tool reads each 403 and 404 as
Dispatch's.

| Answer | When |
| --- | --- |
| `400 PROXY_TARGET_REFUSED` | The request target names a host: `http://…` or `//…`. |
| `405 PROXY_METHOD_REFUSED` | Each other method or path, and a comment POST with no `Idempotency-Key`. The error names the `dispatch` command to use, where one exists. For a write under `/api/v1` that no other `dispatch` command sends, it names `dispatch api --method`. The proxy also refuses a target that holds a `#` or a control character, and a path with a `.` or `..` segment (plain or percent-encoded), a backslash, or `%2F` or `%5C` in either case: each can reach another route than the one the target names. |
| `502 PROXY_TRADE_REFUSED` | The token has ended and the broker refused a new one. The error is in the broker's words, and the proxy sends nothing to Dispatch. |
| `502 PROXY_DISPATCH_UNREACHABLE` | Dispatch did not answer. |

When a renewal fails while the token is still live, the proxy goes on with that token.

The proxy sends SIGTERM, SIGINT and SIGHUP on to its command, and serves until the command ends.
Then it removes its socket and exits with the command's status. It exits 128 plus the signal's
number for a command that a signal ended, 127 for a command that does not exist, and 126 for a
command that cannot run. It exits 2 when it refuses its own arguments or cannot start, and then it
runs no command. It names the cause on standard error. It cannot start in these cases:

- `DISPATCH_TOKEN_BROKER` is not `1`
- a `dispatch` command would resolve no session or no Dispatch server
- the session's credential is not a DPoP-bound broker token
- the socket path exists, or the proxy cannot listen on it
- the broker refuses the first trade

A SIGTERM, SIGINT or SIGHUP before the command starts ends the proxy at once with 128 plus the
signal's number, and no command runs.

The last line that the proxy writes on standard error is its exit line. It writes the line on each
run, a run that cannot start included:

```text
dispatch proxy: <n> requests, <m> trades, <r> after BROKER_TOKEN_NOT_ACTIVE
```

`n` counts the requests sent to Dispatch, the one resend after `BROKER_TOKEN_NOT_ACTIVE` included.
`m` counts the trades that gave a token, the first trade included. `r` counts those of the `m`
trades that followed a `BROKER_TOKEN_NOT_ACTIVE` answer. The words are fixed, so a reader matches
one form. `--help`, `--dry-run` and a refusal of the proxy's own arguments write no exit line.

`--dry-run` checks the arguments and the environment as a run does before its first trade, the
socket path included. It prints the Dispatch server, the session and the socket that the proxy
would use on standard output, and starts nothing: no trade, no socket and no command. It exits 0,
or 2 with the cause. The proxy writes nothing to the session's records (`results.jsonl`), for
itself or for a request, and it prints no credential.

### The `dispatch` command's token files

A copy of the command can use a broker token that was traded elsewhere, so the copy holds no
subject token and trades nothing. Two settings name two files (`file-token-credential.ts`):

- `DISPATCH_BROKER_TOKEN_FILE` names a file that holds one broker access token and nothing else.
  Whitespace around it is trimmed.
- `DISPATCH_BROKER_DPOP_KEY_FILE` names a file that holds the P-256 private key the token is bound
  to, as one PKCS#8 PEM block (a block labelled `PRIVATE KEY`, as
  `openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256` writes it). A SEC1
  (`EC PRIVATE KEY`) or PKCS#1 block is refused, though the runtime would read it.

The key is made for the copy that holds the file. It is never a sign-in's box key, it signs no
launcher proof and holds no launcher credential, and no token is bound to it but the read-only
tokens traded for that copy. The broker's read trade binds such a key and refuses a key that a
live launcher credential is bound to. Keeping every other token off the key is the rule of the
driver that trades for the copy.

With both set, the command's one Dispatch credential presents `Authorization: DPoP <token>` and a
proof signed with the key, naming the request's method, a URL without its query, and the token
(`ath`). It sends them to `DISPATCH_URL` alone, and refuses a request to any other origin, that of
`DISPATCH_PUBLIC_URL` included where the two differ. Dispatch takes a proof that names its public
origin (`DISPATCH_SERVER_URL`'s) at any address the request reached, and one that names an origin
its `DISPATCH_PROOF_ORIGINS` or `DISPATCH_SERVED_ORIGINS` adds. When `DISPATCH_PUBLIC_URL` is unset,
the proof names the request's own URL. When it is set, the command takes its origin for that public
origin, and three cases hold, decided before any request:

- A `DISPATCH_URL` on the origin of `DISPATCH_PUBLIC_URL` is used as it is, and the proof names the
  request's own URL.
- A `DISPATCH_URL` whose host is a Kubernetes Service name (it ends in `.svc.cluster.local`), the
  name a pod uses for Dispatch's Service, gets each request, and the proof names the request's path
  on the origin of `DISPATCH_PUBLIC_URL`. The host is the one the URL parser reads, in lower case: a
  host with a trailing dot, the bare `svc.cluster.local`, an IP address, and a name that holds
  `.svc.cluster.local` anywhere but at its end are not Service names. The rule reads the name
  alone: an ExternalName Service can give such a name to a host outside the cluster.
- Any other `DISPATCH_URL`, the public host with another scheme or port among them, makes the
  command refuse to start (below). Dispatch takes a proof for its public origin at any address, so
  such a host would hold the token and a proof Dispatch accepts: the refusal sends that pair only to
  Dispatch's public origin or to a Service name. A caller outside the cluster leaves
  `DISPATCH_PUBLIC_URL` unset, and each proof then names the request's own URL.

The command reads both files again before each request and keeps neither, so the driver renews
the token by writing a new file and renaming it over the old one, and keeps the key. The Envoy
listener never gets the token: it takes only its own settings (`ENVOY_TOKEN_FILE`, `ENVOY_TOKEN`,
`envoy.token`), and the command makes no trade at the broker for Dispatch or for any other service.

A person's read trade does not extend the launcher credential of the person's sign-in. Once that
credential lapses, the broker refuses the driver's read trades and names the cure: one ordinary
trade of the person, which `agent-secrets` makes. The read tokens traded under the lapsed
credential end with it.

Each proof carries the process's own clock in `iat`, and Dispatch takes a proof only within one
minute of its own time, so the command must run on the real clock.

The command refuses to start, exits 2 and names every setting at fault, when one of the two
settings is set alone, when `DISPATCH_URL` is not set, or when any of these is set beside them:
`DISPATCH_TOKEN_BROKER`, `DISPATCH_TOKEN_BROKER_READ`, `DISPATCH_TOKEN_BROKER_AS_OF`,
`DISPATCH_TOKEN`, `DISPATCH_TOKEN_FILE`, `AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY`, a
`dispatch.token` in the chosen `envoy.json`, or a `dispatch.token` in the checkout's
`.envoy/envoy.json`. The checkout's file is read for this check even with `DISPATCH_URL` set, and
one that cannot be read is refused too, since whether it holds a token cannot be told. A `!`
command in either `dispatch.token` is found by the field's presence and never run. It refuses to
start and exits 2 as well when `DISPATCH_PUBLIC_URL` is set and is not an http or https URL
(`DISPATCH_PUBLIC_URL must be an http or https URL`), and when it is set and `DISPATCH_URL` is
neither on its origin nor at a Kubernetes Service name: that refusal names both settings and why,
and quotes neither value, since either may carry user info. `dispatch login` exits 2 too, `--help`
aside, before any request, while either setting is set, and names each of the variables above that
is set beside them: a device login asks the broker and keeps a login in a file, and the token files
trade nothing. A file that cannot be read, a token file that is empty or blank, and a key that is
not P-256 in one PKCS#8 PEM block each fail the request with an error that names the setting and
the file and quotes none of its bytes. Under a read-only token, a write prints Dispatch's refusal
(`READ_ONLY_TOKEN: …`) and exits 1.

Only the `dispatch` command reads the two settings: it passes `tokenFiles` to
`sessionDispatchSettings`. Every other caller of `dispatchSettings` that finds either set, each
plugin and its hooks included (claude-envoy, its Codex server, pi-envoy, pi-legion), turns Dispatch
off with an error that says so, rather than writing with another credential beside them.

## Command specs

`@legion/contracts` `src/dispatch-tools.ts` is the single source for the
Dispatch specs behind the `dispatch` command: each one's name, description, field schemas
and example. `dispatch-command.ts` derives one command and its flags from each spec, and no host
adds aliases or descriptions of its own. No spec defines `dispatch proxy`, `dispatch login` or
`dispatch envoy-credential`, which `dispatch-command.ts` lists in `COMMANDS_OUTSIDE_THE_SPECS`:
`dispatch-proxy-command.ts` holds the proxy's parser and help, `dispatch-login-command.ts` holds
the login's help, and `dispatch-envoy-credential-command.ts` holds the credential command's
parser and help.
`dispatch envoy-credential --method <method> --url <url> [--session <id>]` prints the headers one
request to the Envoy listener needs, one `Name: value` a line, for a shell command that calls the
listener with curl and has no Envoy client of its own: the session's bearer, or its broker token
with a DPoP proof bound to that method and URL, so each request asks again. It refuses a URL
whose origin is not the listener the settings name, exits 3 where this machine has no credential
at all (no bearer and no broker route), naming why on standard error, and 1 where it has one that
could not be minted. Codex's `dispatch` tool refuses it: its answer would carry a live credential
into the model's context.
`dispatch issue-update` reads the issue first and sends `PATCH /api/v1/issues/{key}` as the
session actor: `status` (a Legion lifecycle status), `title`, `labels` (`--label`, replacing the
set), `labels_add` (`--labels-add`, repeated, adding to the labels the issue holds inside
Dispatch's write and keeping the others; never beside `labels`, which is refused before any
request), `priority` (`0` for P0 down to `3` for P3, or `null` to clear it, `--clear-priority`; a
write that sets priority `0` or clears a priority to inherit P0 follows the scope rule below),
`parent` (an issue key of any project, or an empty string for none;
a move that makes the issue or a descendant inherit P0 follows the same scope rule),
`route`,
and `external_links`: a non-empty list merges into the issue's existing links by URL rather than
replacing them, and an explicit empty list (`--clear-external-links`) clears every link instead;
`before` and `after` (`--before <KEY>` / `--after <KEY>`) move the issue in the one board order
across every project — directly above that issue, below it, or between the two, each an issue of
any project the caller may see — and go as the server's `rank` field on the same
PATCH only when a neighbour is named, since a `rank` with neither neighbour ranks the issue last
in its project. Closing an issue (`status: "done"`) requires `reason`, which it posts as an issue
message before the PATCH, so the close carries its note; an issue already closed when it is read
is refused `ISSUE_CLOSED` before anything is posted. A failed post sends no PATCH, and
a PATCH that fails after the post names the posted message. The result is one line —
`KEY: status a -> b; priority -> P1; rank -> before KEY; linked <url> (N links)`, with
`priority cleared` on a clear and `reason posted as message <id> (<ref>)` ahead of a close — and a
server refusal keeps its `code` (`INVALID_STATUS`, `ISSUE_CLOSED`, `EXTERNAL_LINK_TAKEN`) at the
head of the thrown message.

`dispatch issue-update --issue <KEY> --remove-external-link <URL>` removes one exact linked URL.
The command preserves every other link object, its kind and its relative order.
It sends the remaining set, including `[]` for the last link, in one sequence-fenced PATCH.
An explicit `--expected-sequence` wins.
Otherwise the command uses the `last_seq` from the same read that supplied the links and refuses a missing or invalid sequence.
A URL not linked from the issue exits 1 with `<URL> is not linked from <KEY>. Nothing was sent.`
Neither refusal sends a PATCH.
A concurrent update returns `409 ISSUE_CHANGED`, and the command does not retry.
The removal cannot accompany additions, `--clear-external-links`, a closing reason, `--status done` or status-change options.
The going catalogue does not take it: it answers `400 GOING_INPUT` before any request and names `dispatch issue-update --remove-external-link`.

Changing an issue's own priority to `0` requires `p0` unless an exception below applies.
Moves and clears that make work inherit P0 follow the same rule.
So does `dispatch issue` with no `--priority` under a `--parent` that reads P0.
The project's registered Legion controller can make all four writes without `p0` in its own project.
Its broker credential must prove the registered session, and Dispatch binds a controller for P0 only when its project's daemon, running under `dispatch_token_broker` with `controller_p0` on, publishes it.
The parent's own architect can also file the child without `p0`.
Detaching an issue from its parent does not make it P0.
If the credential lacks `p0` and no exception applies, Dispatch refuses the write with `403 OAUTH_SCOPE_REQUIRED`.
The command prints `OAUTH_SCOPE_REQUIRED: <Dispatch's words>` and exits 1.
Each flag's help, from the specs, states the rule.
`dispatch read --issue <KEY>` prints on its `Priority:` line the priority the issue works at:
`Priority: P2` for its own, `Priority: P0 (from ACME-1)` where it has none of its own and takes it
from ACME-1, the nearest issue above it that has one, and no line where it resolves none
(`priorityText`). The rows of `dispatch issues`, `dispatch open-asks` and `dispatch inbox` print it
in the same words. From a Dispatch release that sends no `resolved_priority`, each line prints the
issue's own priority, as before.
`dispatch issue` and `dispatch issue-update` send an issue's due date, a day `YYYY-MM-DD`, as
`due_date`: `--due-date <day>` sets it and `--clear-due-date` sends null. `dispatch issue-update`
sends an empty `--due-date ''` as null too, as it sends `--parent ''`; `dispatch issue` sends what
it is given, and Dispatch refuses anything but a day with `400 DUE_DATE_INPUT`. The update's line
says `due date -> <day>` or `due date cleared`, from the answer. `dispatch read --issue <KEY>`
prints `Due date: <day>`, or `Due date: none`, directly under `Repository:` (`dueDateLine`). A
Dispatch release that predates due dates answers no `due_date` and ignores one in a body, so
`dispatch read` prints `Due date: unknown (this Dispatch server predates due dates; upgrade it)`
and warns on stderr (`olderServerWarnings`); `dispatch issue-update` naming the due date checks
the issue it reads first and, finding no `due_date`, sends nothing, the closing reason included,
and exits 1 (`refuseServerWithoutDueDate`); a PATCH that reaches such a release anyway, while a
release rolls and the read reached the newer build, is answered without `due_date`, and the update
says the day was not saved, or the due date not cleared, and exits 1; and `dispatch issue` naming a
day whose answer carries no `due_date` says the day was not saved and exits 1
(`refuseUnsavedDueDate`), while a create with `--clear-due-date` stores what such a release
stores, no due date, and says nothing of it.
With `--include-children` or `--unlink-children`, `dispatch issue-update`
sends `POST /api/v1/issues/{key}/status-change` (`DispatchClient.changeIssueStatus`) in place of
the PATCH. The two flags go with `--status` alone, with `--reason` beside `done`, and with
`--expected-sequence` beside any other status, which the status change route reads as the PATCH
does. The schema refuses them beside any other field, and `--include-children` beside
`--unlink-children`, before anything is sent (exit 2).
A close with one of them first asks the route's dry run of the same status change
(`DispatchClient.dryRunStatusChange`) and posts the reason only once that dry run passed, so a
close the dry run refuses leaves no reason on the issue. The dry run's `409 PARENT_STATUS_CONFLICT`,
which Dispatch answers whatever its setting, does not stop it. A close whose dry run passed, or
answered that conflict, and which the call itself then refuses keeps the reason it posted, and the
command's refusal says the reason landed.
`--include-parent` and `--no-include-parent` are refused before the command sends any request (exit 2).
The status-change endpoint accepts `include_parent` from older HTTP clients but ignores it.
Reopening an issue moves its closed ancestors in listed projects to `in_progress` without that field.
`--include-children` with `--status done` closes the open issues under the issue together with
it, where the credential may close each of them and their checks allow it. A Dispatch from before that refuses it to a
token (`403 BROWSER_SIGN_IN_REQUIRED`) and refuses its dry run the same way, so the command exits
1 and posts no reason. The answer names each issue
the call changed with its status after the call, so the command reads before it writes: the
issue's own read names its children, and with `--include-children` it reads the project's issues
too. It prints one line for each changed issue, in the order the steps ran: `KEY: status a -> b`, or
`KEY: unlinked from P`. The issue the call names always gets a line, which carries the posted
reason's message where there is one: in the order of the steps where the call changed it, and last
where the call left its status as it was. A refusal names the issues the steps before it changed.
A build older than the route answers no route: the
write asks again as every write does, then the command refuses naming the route and sends no
PATCH, since a PATCH would write the status without the option, and, for a close, posts no reason. The CLI's `--dry-run` prints the
arguments and asks Dispatch nothing.
`dispatch issue blocker add --issue <KEY> --blocked-by <KEY>` and `dispatch issue blocker remove`,
with `--blocked-by` repeated for up to 20 keys, change only the blocked-by links they name: each
sends one `PATCH /api/v1/issues/{key}` as the session actor, holding `needs_add` or `needs_remove`
and no other member of the issue, and reads nothing first (`src/dispatch-commands/blockers.ts`).
Dispatch merges the keys into the issue's links inside its own write, so every link the call does
not name stays, and two calls that change one issue's links at once each keep their change. The
result's first line comes from the answer, `KEY: blocked by A, C; added C; already blocked by A`,
or `removed B; not blocked by D` for a removal: the issue's whole list after the write (`needs`,
else `blocked_by`), and the keys the answer's `needs_change` names as changed. The write's
recipients follow as every write prints them (`withWriteRecipients`). An answer without
`needs_change` comes from a Dispatch older than the members, which ignores them: the command exits
1, saying that the server is older and that the issue's links did not change (`needsChangeFrom`,
`src/dispatch-commands/older-server.ts`).
A `PATCH` that landed without its answer (`DispatchWriteLandedError`) has no `needs_change` either: the command exits 1, saying that whether the issue's links changed is unknown.
Read them with `dispatch read --issue <KEY>`.
Dispatch's own refusal prints with its code (`ISSUE_CLOSED: …`) and exits 1.
Neither command takes `--clear-blocked-by`, since `--blocked-by` must name a key.
`dispatch issue-update` takes no `--blocked-by` and no
`--clear-blocked-by`: either is refused before any request (exit 2), naming the two commands.
`dispatch issue --blocked-by` still sets the first list of a new issue.
`dispatch issues --json` prints `{issues, total, offset, limit}`, each issue with its status, its
own `priority`, `resolved_priority` and `priority_from` (neither of the two from a Dispatch older
than that walk), parent and labels, as one JSON object and nothing else.
With no `--project`, `dispatch issues` reads every project's issues in that one board order
(`order=rank`), a page at a time with `--limit` and `--offset`, and each line names its project.
`dispatch request-approval` refuses, before it sends anything, while the version the request would
name (the document's latest, `approval.latest_version`) holds an ask block open. It reads the
live document's `ask` blocks (`GET /api/v1/artifacts/{id}/blocks`), then that version's markdown
and the owner's asks (the issue's for an issue document, since the artifact route refuses those),
and judges each block: an answer or a resolution closes the ask at
once but reaches a version only when the document settles or the next edit is written. A block the
version does not hold yet, or one with no ask yet and no settled source, counts as open. The refusal names each block and any ask it has and
tells the agent to ask the human to answer or waive it. A document already approved at its latest
version skips the reads and gets the server's answer. `dispatch doc-edit` refuses, before it sends
anything, a `delete` or `retype` by block id that would take an `ask` block out of the document
(the block itself, or one inside a deleted block) while its ask is open: the edit would write its
version at once and settlement would retract the ask without writing another, so the question
would leave the human's Inbox unanswered and the approval refusal would find no block to judge.

`dispatch request-approval` prints a refusal for the form of The Spec as Dispatch writes it, after its code (`SPEC_FORM: <error>`), and exits 1.
A request that Dispatch records ends with one line on the form when a root of The Spec covers the document (the answer's `spec_form`): the count of each kind of text it read, or that it found no text of The Spec.
The line names no terms: `dispatch spec-form --terms` prints the list of terms of the root.

`dispatch spec-form --issue <KEY> [--artifact <document>] [--version <N>]` prints the form of The Spec in one version of a document, as an approval request would judge it, and writes nothing (`specFormCommand`, `src/dispatch-commands/spec-form.ts`, over `GET /api/v1/artifacts/{id}/spec-form`).
The version is the latest settled one by default.
A version number belongs to one document, and an issue has several, so `--version` needs `--artifact` (or a `--ref` that names the document), and the argument check refuses it beside an issue alone before any request.
A covered document prints that Dispatch refuses its approval request and each finding as `- <kind> <node> in <where>: <detail>.`, or what Dispatch read.
Dispatch writes these lines (`finding_lines` of the read), each finding's line as its refusal writes it, and the command prints them as they are.
The read lists at most 500 findings; when it holds more, the lines say how many it lists.
A document out of scope first says why Dispatch refuses nothing for it, by its scope, and still lists its findings.
With no `--artifact`, it reads the spec and the Verification document of the issue, and names a document that has no version yet.
It reads them from the issue's own read, so for a key that names no issue it prints what `dispatch read` prints (`NOT_FOUND: not found`) and exits 1.
`dispatch spec-form --root <KEY>` walks every issue under KEY with the issue list, one parent at a time, and prints one line for each issue and one for each spec and Verification document, with its version, its scope, the count of each kind of text and its findings.
It ends with the count of issues and documents it read.

`dispatch spec-form --issue <KEY> [--artifact <document>] --terms` prints the list of terms of the document's root in place of the findings.
Each term has one line, `<term>: <definition> (<document> version <N> of <KEY>)`, which names the approved document that defines it.
The lines keep the server's order, sorted by term.
Before the list comes the line of each approved version under the root that Dispatch cannot read (the answer's `unread`).
The list can lack the terms of such a version, also when the document read is that document, and the details carry `terms` and `unread` both.
With no `--artifact`, it reads the list from the spec of the issue, or from its Verification document while the spec has no version.
It reads them from the issue's own read too, so for a key that names no issue it prints what `dispatch read` prints and exits 1.
A document that no root holds has no list, and `--terms` goes with no `--root`.

`dispatch review --issue <KEY> [--artifact <document>] --version <N> --verdict <verdict>
[--reason <text>]` records a person's review of one version of an issue's document: what the
document header's Approve and Request changes record (`reviewCommand`,
`src/dispatch-commands/reviews.ts`). The verdict is `approved` or `changes_requested`. The
document is the issue's spec unless `--artifact` names another, resolved as `dispatch doc-read`
resolves it. `changes_requested` needs `--reason`, and the command refuses it without one before
it sends anything. It posts `{actor, state, reason?}` to
`POST /api/v1/artifacts/{id}/versions/{number}/reviews` (`DispatchClient.reviewArtifact`), the
review route that names the version in its path, and asks no other review route. The actor names
the calling session. Dispatch takes the person and scopes from the credential, not that actor.
A Dispatch route ignores a body member it does not declare, so a version sent in the body of the older
`POST /api/v1/artifacts/{id}/reviews` would be dropped by a build that predates the guard, and
the review recorded at a version that build chooses. A build without the versioned route answers
no route instead: once the client's no-route retries are spent, the command fails `NOT_FOUND`,
says that an answer of no route records no review, and names `GET /healthz`, whose `commit`
member is the commit of the build that answers that probe where its image was stamped with one
(`null` otherwise). The no-route answer does not name the build, and while a release rolls out
the build that answers `/healthz` may not be the one that refused, so run the command again a
minute later before reading the refusal as an older Dispatch. In a rollout, a send that a newer
build took but whose answer was lost, and was then sent again to an older build, may still have
recorded the review, at the version named: `dispatch doc-read` shows the document's approval.
A review records an approval or a request for changes in the person's name.
It needs a token that names a person and holds `approve`.
The client reads `DISPATCH_TOKEN_FILE`, `DISPATCH_TOKEN` or envoy.json's `dispatch.token` before it trades a box sign-in, unless `DISPATCH_TOKEN_BROKER=1`.
When the box sign-in's token holds `approve`, the client sends the review straight to Dispatch.
Every other box sign-in uses Cipher's proxy if the broker serves the approve capability.
The client trades that sign-in for a placeholder, and the broker spends an approve-only token without releasing it to the box.
If the broker serves no approve capability, it refuses that trade with `400 invalid_request`, and no review reaches Dispatch.
The command tells the person to run `agent-secrets login --approve` and confirm the request in Dispatch.
A personal token whose owner gave it `approve` also goes straight to Dispatch.
Dispatch refuses a direct review without the required scope or sign-in with `403 OAUTH_SCOPE_REQUIRED` or `403 SIGN_IN_REQUIRED`.

`--version` is the version
the caller read, and it must be the version the review would record: the document's latest
settled version, or the version an open approval request names for the document. Dispatch
refuses any other version with `409 REVIEW_VERSION_MOVED`,
which names the version to read, and records nothing. With an approval request open, the review
answers that request and records the same verdict on every document the request names, each at
the version the request names. The output names the state, the version and the actor that
Dispatch recorded, and says when the review also answered an open request. A refusal starts with
Dispatch's code.

`dispatch artifact-rename --issue <KEY> --artifact <document> --name <name>` (or `--project
<KEY>` in place of `--issue`) corrects a document's name: it resolves the document among the
documents its owner lists, as a document write does, and sends `PATCH /api/v1/artifacts/{id}`
with `{name, actor}` (`DispatchClient.renameArtifact`). The document keeps its slug, its
`dispatch://` reference and the part it plays, and the output names the old name, the new one
and the slug. `dispatch
reopen-comment --comment <comment>`, `dispatch accept-suggestion --comment <comment>` and
`dispatch reject-suggestion --comment <comment>` read `--comment` as `dispatch resolve-comment`
reads it and send `POST /api/v1/comments/{id}/reopen`, `/accept` and `/reject` with `{actor}`
(`reopenComment`, `acceptSuggestion`, `rejectSuggestion`). An accept's output also says when its
answer's `lost` reports that the live document no longer holds the accepted text, or could not
tell. Dispatch takes each of the four from any credential that may write the owner, and records
the session as its writer. A refusal starts with Dispatch's code.

`dispatch answer --ask <id> [--option <label>]... [--text-file <path>] --edited-at <time|null>`
answers an open ask in the name of the person the credential names: what that person's answer on
the ask's card records (`answerCommand`, `src/dispatch-commands/answer.ts`). `--option` names an
option by its label, as the ask lists it, and is repeated for a multi-select ask; `--text-file`
reads the answer's own words (`-` reads stdin), and `--text` gives them inline. `--edited-at`
names the wording of the ask the caller read: the time the `Edited:` line of `dispatch read`
prints for an edited ask, or the literal `null` for an ask that `dispatch read` shows no such line
for. The command refuses a call with neither an option nor a text, with no `--edited-at`, and with
an `--ask` that is not a whole ask id or a `dispatch://` reference holding one, before any request
(exit 2). It reads the ask first (`GET /api/v1/asks/{id}`), and refuses an ask off the reference
that names it, and an approval request, before any write (exit 2): an approval's answer is a
review of a document version, and the refusal says the person reviews it on the document's page
in Dispatch, and names no command. Then it
posts `{selected, text, expected_edited_at, actor}` to `POST /api/v1/asks/{id}/answer`
(`DispatchClient.answerAsk`): the options chosen, or an empty list; the text, or null; the
`edited_at` that `--edited-at` names, null for `null`; and the session as the actor. The command's
own read never stands in for the caller's `--edited-at`, so an answer is never recorded for a
wording the caller did not read. Dispatch takes the person and the scopes from the credential,
and records the session beside the person. An ask whose `edited_at` is no longer the one named is
refused `409 ASK_EDITED`, and nothing is recorded: the command prints the code, says the ask
changed after you read it, and names the `dispatch read --ref` that reads it again (exit 1). The
route needs the `person` scope, so Dispatch refuses a credential without it
`403 OAUTH_SCOPE_REQUIRED`. Every other refusal, `400 INVALID_ANSWER`, `409 ASK_CLOSED`,
`409 ASK_RESOLVED` and `409 ISSUE_CLOSED` among them, is printed after its code (exit 1). The
output names the ask, its issue, the person and the session Dispatch recorded, and the options and
the text of the answer it holds.

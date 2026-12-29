# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener and Dispatch.
pi-envoy, pi-dispatch, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or Dispatch client.
`README.md` says how each part behaves; this package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, divided into named steps (the envelope read, the Dispatch frame, the event card, its record and the bounded encoding), the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, durable host records and the topic policy the hosts share.
  A host keeps only how it shows a card, warns and persists.
  The Oh My Pi, Codex and Claude Code plugins keep durable host records (`src/host/`).
  A Claude Code session whose Envoy id is not the id of its transcript has none, and answers a repeat from the delivery ledger.
  With records, a host adapter stores them and finds or confirms exact conversation rows, shared policy decides whether a delivery is handled, and the ledger's saved file or entries are read only to take them over.

- Dispatch access: the HTTP client, the `dispatch` command, and what a host adds to a session's context.

- Credentials: `@legion/cipher-client` exchanges a machine's identity or presents a token written by the session runtime.
  In token-file mode, each HTTP request and each new NATS connection takes its own snapshot of the file; no client-side renewal runs on a live connection.

- The Envoy tools' descriptions, one wording for every host; the Envoy skill (`skills/envoy/` at the repository root) supplies the working guidance they leave out.

It depends on `@legion/contracts` and `@legion/cipher-client`, and on no host package.

## Invariants

- Every inbound envelope renders through `renderInbound`, which never throws on a frame: a throw would fail every delivery of it.

- A host without records answers the relay `done` only once it wrote, skipped or refused a frame, or told someone it failed; otherwise it answers `nak` and the frame stays on the stream.
  The consumer redelivers what is not acknowledged, so the delivery ledger records what the host wrote and keeps a frame from showing twice.

- A host with durable records makes the effect durable, commits its completion record, then answers the relay `done`.
  A conversation effect names its original session, journal incarnation and exact saved entry or byte range.
  A side question or command names the confirmed Dispatch answer instead.
  Admission releases the next harness handoff without settling the earlier frame.
  A copy that waits for the outcome of an earlier message, such as a Retry of a question whose answer is still open, is admitted as soon as that message is, so it holds up no later one.
  A storage outage keeps the frame pending with progress and never enters delivery failure give-up.
  While the records do not answer, one hold (`createStoreHold`) stops the whole session: no other message shows, no command or side question starts, and nothing is answered `done`, since what the session handles then could not be recorded and would come again.
  One caller asks the store for all of them, so the store is not asked once per message.
  A call that the store leaves open for more than a few seconds counts as no answer too, so a lock that another process keeps, or a sync that hangs, holds the session and is told like a refusal.
  A row that changed or is gone is an answer of the store, so it holds only its own message.

- One function, `sendDispatchAnswer` (`src/host/dispatch-answer.ts`), sends the answer to a side question and the outcome of a command on every host with records.
  While Dispatch does not answer, or does not accept the session's sign-in, it sends the same text again until the session ends, and the message's frame stays open.
  Each try is one request: the function gives `post` the options of a client that sends no second one, since the client's own tries would come on top of the waits.
  Two cases are left to the client: it asks once more with a renewed sign-in, and about every three seconds, for up to 20 seconds, while Dispatch still works on a request with the same key.
  Dispatch's `reply` routes answer a repeat for the same attempt with the first reply that they stored, so sending again posts nothing twice there.
  A follow-up on a message is known by its text: Dispatch stores the same words of the same session under the same answer once.
  Claude Code and Codex save the answer to a side question and the outcome of a command before they send it, as an `owed` record with one idempotency key.
  If the process ends before Dispatch has it, the next one that gets the message sends exactly that text under that key. It asks the model nothing again, and it does not say that the outcome is not known.
  Only a copy with the same words gets that answer, and an answer that is ready waits at most five seconds for its save, since a person must not wait for the session's store.
  A direct post has only the key, which Dispatch forgets after 24 hours, so a copy that comes later than that can post its answer a second time.
  Where Dispatch refuses the answer for good, the agent gets a notice with the text, and the host records the outcome only once a kill cannot lose that notice.
  If an earlier try may have stored the answer, the notice says so and tells the agent to read the conversation first.
  After a restart, the notice for a saved answer says so too, since the earlier process can have sent it. On Oh My Pi, which saves no answer, it gives only the refusal.
  Oh My Pi writes a notice's row only after it took the notice, so there the plugin first saves the notice as an entry of the journal that also holds the record.
  A notice names the attempt that it is about and its recipient, so a restart finds its row and shows it no second time.
  The notice that an answer waits for the sign-in goes out beside the tries, since a session can take it only after a long turn, or not at all, and the answer must still go.
  A host needs no retry and no notice of its own for these answers: once the outcome is on record, a repeat of the frame sends nothing.

- Handled identities stay for the conversation's lifetime without count eviction.
  One function, `repeats` (`src/host/identity.ts`), decides whether a copy is a message that a host with records already holds: against the records, a delivery in work, a line whose record a crash lost, and a line of an earlier release.
  It compares the names of the two copies (`namesOf`), and an index only finds candidates for it.
  Event ids and eligible dedupe keys are source-bound; session mail also binds the sender and the SHA-256 of the exact words.
  The words themselves stand in the card alone: a host's file can hold the record of a message that was meant for another agent.
  The names of a session's message leave its source out, since its card does not print one.
  A session can have the name of a source, so a card that prints such a name and wants no reply fits both, and it is read as the session's: that identity also holds the words' digest, and so hides no event of the source.
  An attempt is named as Dispatch's own key names it, by the message, its recipient and the number, so a copy in another mode is the same attempt.
  The mode counts in one case: an attempt that was passed over, such as a late side question, hides only copies in its own mode, since nobody saw it and it started nothing.
  A corrected text of an attempt is a message of its own, also under the same key, and what a host keeps of the words, such as their row and input, stands under that text (`wordsKey`).
  A different attempt repeats only within 72 hours of the time when the agent saw the first one, which is the line's own time and not the time of its record.
  A copy that only the 72 hours hide gets a record of its own, so that it stays hidden after them.
  A copy that shows to nobody by rule hides only copies that show to nobody too, since the same event can also come by a route that shows it.
  A card carries one mark for each name, a short hash under the store's secret, so a line alone answers as its record would, and a pasted or forged card answers nothing.
  The names are therefore a stored form: once a build has shipped, a changed name shows each message again that only its card remembers.
  A host that waits for a message's own line asks `findRow`, and only the delivery of a new copy asks `findRepeat`: the line of a Retry hides a third copy, but it does not show that the first attempt was seen.
  A Stop's not-known outcome replaces a withdrawal saved for the same attempt, since a withdrawal that the Stop could not save in time can still reach the records first.
  A started or answered command never launches again, and no other text of its attempt launches either.

- Record projection validates an append batch before exposing any of it.
  Adapters commit the bytes before publishing the prepared projection.
  Optional unknown records remain byte-for-byte intact, and unsupported required records or unreadable initialized storage stop handling rather than become an empty history.
  A new value in a kind that an older build knows stops that build, also with `required: false`, so a session would take no mail after a rollback.
  So a build that adds an outcome, a mode or a follow operation gives that record the next `format`, and `required: false` where an older build may go on without it.
  The older build then keeps the record's bytes and knows nothing of it: it can show that message again.
  `computeLegacyTakeover` makes the records of completed legacy effects and replaces the follows at each detected older-writer takeover, and its records have new ids each time.
  An `owed` record keeps what the host still has to do for a message that nobody brings back whole: a card whose frame is already answered, or an answer on its way to Dispatch.
  It makes no message handled, and a completion of the message ends it.
  Every other save of the follows holds one process's own changes, since the server and a hook of one session each know only their own.
  A relay position holds only the follow times that its own process knows, so a topic that is still followed keeps its earlier time where a later position does not name it, and a topic that was left keeps its time until the next position, since a start finds by it a topic whose end was never saved.

- A follow that was ended, as Oh My Pi ends the topics of a role that it no longer holds, keeps its relay filter open until a frame stored past its saved end time arrives and every owed older frame completes.
  `adoptFollows` restores listener-only topics with follow time 0 so backlog before the start is not hidden, and `setFollowed` never cancels an end or drops an undrained topic; only an actual follow calls `resumeFollows`.
  An end holds for the main conversation alone: a host with subagents says with `isForSubagent` that later mail is for one of them, or the relay would answer it `done` before the host sees it.
  Same-stream `consumer_start` clears only refused debts below that start, never frames still in the host; stream recreation clears old debts and requires new-stream time evidence.
  The consumer asks only through `isForMainConversation` (`src/host/follows.ts`) whether mail is for the main conversation: one that asked only for today's follows would answer `done` to what an ended topic is still owed, and never show it.

- A refusal's class (`refused:<class>`) goes just before the `nak` it explains, and a refusal episode's summary goes on a frame's reply subject while the relay still awaits that frame: at the frame's placement, or before the first `nak` of the close, since the listener forgets a reply subject once its frame is answered.
  Neither is an answer: the client's answers, their order and its give-up after a frame's third failure are the same without them.
  The class goes with each `nak` because an episode the client closes with no frame held reaches the listener as no summary, and the listener still records each refusal of a stored message.
  The episode ends at the placement rather than at a later `done` because a host that writes a frame long after it placed it was able to take frames all that while.
  The client measures the episode because only it knows why the host refused, and only it sees past that give-up, which ends what the listener can time of one frame.

- `roleHeldBy` and `mayActOnRoleRecord` are the one role rule of every client: a lookup confirms a hold only for this session and for this process, or for a claim that names no process, and a record another process wrote is acted on only while this process holds no role.
  The listener frees on a release only the claims of the process that sent it, so a second client on a live session's id can neither renew nor release the first one's claim.

- A session process registers only through its one `registrationLane` (`src/registration-lane.ts`): one registration at a time, in the order asked for, and a session's DELETE after that session's registration in flight.
  So the outcome the lane reads last is always that of the newest registration, and the retry it keeps never has to work out which of several overlapping registrations an outcome belongs to.
  The retry it owes is one registration, never a heartbeat tick, so it does not depend on a tick having started or on the steps a tick takes before it registers.
  A visit is distinct from its session id: leaving and returning to an id cannot revive an old registration, caller or acceptance.
  A DELETE ends the current visit before the host changes its id, and a new registration of that id waits for every earlier DELETE.
  Once a session's DELETE begins, its registration on the wire sends no further attempt and no resend.
  A heartbeat's settlement drops only the extra-tick debt it began with, not a debt created later by a send already in flight.
  A host that waits before sending checks the lane's visit, DELETE fence and remaining send demand again after that wait.
  Revoking a retry stops a retry-only send, not an independent caller or state rider that still needs it.

## Decisions

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change, not an edit here; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.

- A client never leaves a topic out of a registration for being outside the stream subjects it was built with; the listener judges each topic against the deployed stream.
  During a roll that stream can capture subjects a newer build added, and a topic left out would drop out of the session's consumer filter.

- NATS connections use nats.js v3: `@nats-io/transport-node` and `@nats-io/nats-core`.
  `@nats-io/jetstream` and `@nats-io/kv` are test-only dependencies, since a session reads its frames from the listener's relay and opens no stream or bucket itself.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles (`README.md`).
`scripts/build-dispatch-cli.sh` bundles the `dispatch` command for pi-envoy, for pi-dispatch and for Envoy's Dispatch builds (`packages/envoy/scripts/build-dispatch-build.sh`); claude-envoy bundles it in its own build.
The one Bazel label for the `dispatch` command is pi-dispatch's bundle (`//plugins/pi-dispatch:dispatch_cli_bundle`), so the Dispatch merge bot's targets and the tests under `scripts/` that run the command use the same build.
Run the suite through the package's `test` script, which sets the guard; the package's `bunfig.toml` loads the row-deadline preload for every `bun test` here.

## Where to start

- `src/delivery.ts` and `src/consumer-delivery.ts`: how a frame reaches a session.

- `src/transport.ts`: the listener client and the role reads.

- `src/dispatch-command.ts`: how the `dispatch` command is derived.

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.

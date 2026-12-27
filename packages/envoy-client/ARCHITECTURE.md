# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener and Dispatch.
pi-envoy, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or Dispatch client.
`README.md` says how each part behaves; this package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, divided into named steps (the envelope read, the Dispatch frame, the event card, its record and the bounded encoding), the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, and the topic policy the hosts share.
  A host keeps only how it shows a card, warns and persists.

- Dispatch access: the HTTP client, the `dispatch` command, and what a host adds to a session's context.

- Credentials: `@legion/cipher-client` exchanges a machine's identity or presents a token written by the session runtime.
  In token-file mode, each HTTP request and each new NATS connection takes its own snapshot of the file; no client-side renewal runs on a live connection.

- Native sessions: the session API that connects directly to NATS in the session account, with no listener between.
  It accepts frames, catches up, hands copies to its host, writes presence, positions and receipts, charges the sender budget, sends, changes scope and ends a session.
  Its periods and clocks are injected, and its wire forms come only from `@legion/contracts/envoy-native`.

- The Envoy tools' descriptions, one wording for every host; the Envoy skill (`skills/envoy/` at the repository root) supplies the working guidance they leave out.

It depends on `@legion/contracts` and `@legion/cipher-client`, and on no host package.

## Invariants

- Every inbound envelope renders through `renderInbound`, which never throws on a frame: a throw would fail every delivery of it.

- A host answers the relay `done` only once it wrote, skipped or refused a frame, or told someone it failed; otherwise it answers `nak` and the frame stays on the stream.
  The consumer redelivers what is not acknowledged, so the delivery ledger records what the host wrote and keeps a frame from showing twice.

- A refusal's class (`refused:<class>`) goes just before the `nak` it explains, and a refusal episode's summary goes on a frame's reply subject while the relay still awaits that frame: at the frame's placement, or before the first `nak` of the close, since the listener forgets a reply subject once its frame is answered.
  Neither is an answer: the client's answers, their order and its give-up after a frame's third failure are the same without them.
  The class goes with each `nak` because an episode the client closes with no frame held reaches the listener as no summary, and the listener still records each refusal of a stored message.
  The episode ends at the placement rather than at a later `done` because a host that writes a frame long after it placed it was able to take frames all that while.
  The client measures the episode because only it knows why the host refused, and only it sees past that give-up, which ends what the listener can time of one frame.

- `roleHeldBy` and `mayActOnRoleRecord` are the one role rule of every client: a lookup confirms a hold only for this session and for this process, or for a claim that names no process, and a record another process wrote is acted on only while this process holds no role.
  The listener frees on a release only the claims of the process that sent it, so a second client on a live session's id can neither renew nor release the first one's claim.

- A native session acts on no read position until the stream's leader confirms it, and writes each position by compare-and-set on the revision it read.
  A session holds no role subscription: the role service publishes a held role's frames to the holder context, and only the role service moves a role mailbox's position, so a held role's receipts go through it.

- A native context has up to 16 handle calls of its own copies out at once, started in stored order, and writes their positions in stored order, a refused copy's only once its dead letter is durable.
  A host makes each copy's record durable in the order its call started and answers only once it is, so the position moves over a recorded prefix alone.
  After a `wait`, no later copy starts until the retry period, and the calls go again from the waiting copy; role receipts stay one at a time.
  A refused copy's dead letter names the copy's sequence, its frame's mailbox stream identity and its stored time to the nanosecond; `copy_not_found`, for a copy gone from the stream or under another identity, or `bad_request` ends it, counted by its code and logged as an error, and the position passes the copy at once as `accounted`, with no record of its own, since none can exist.
  Any other code that names no retry proves nothing of the copy, so the copy waits, counted and logged, and the library asks again; ending the session instead would end it again at each start.
  `retired` and `unknown` speak of the context, not the copy: no copy passes, the context registers again, and the drain meets the copy again from there.
  Once the session holds another mailbox identity than the frame's, the dead letter ends with no outcome, asks no more and takes no later answer, since catch-up keeps no record of a stream it no longer serves and the new stream's read brings the copy again.
  A terminally refused inherited copy counts as excluded in the successful read's completed contiguous prefix, so it cannot permanently block later mail in a bounded read.
  Reporting that prefix changes neither session's own position, records no handled outcome and passes no pending earlier work or unsuccessful read.
  Progress remains reportable until a successful answer acknowledges it, since a lost request may never have reached storage.

- Only the host ends a message that the agent never opened, with the answer `unopened`; the library ends no wait at any age and takes no other reason, since it cannot see whether the agent could have opened the message.
  Whether the agent acted on such a message is not known, so it counts as neither handled nor refused: its dead letter carries that reason alone, its position outcome is `gap`, and a role's message gets a refusal receipt of that reason and moves nothing itself.
  Its dead letter goes only once every earlier message is finished, and nothing later starts until it is stored; calls already out stay out, and their receipts wait.

- A native session hands its host no copy whose envelope's source the contracts' `publisherSourceAllowed` refuses from the copy's `Envoy-Origin-Subject`, and keeps no lane list of its own.
  A session publishes directly and its grant decides only the subject, so a source that only its publishers send is taken only from their subjects, never from a field the publisher writes.

- A native session replaces no recovery state before its host has reported that state's gap, or has answered `new` over a missing head for that context in this run.
  A challenge withholds the registration until then, and only the registration that acknowledges the challenge's binding replaces the state.
  An acknowledged registration whose context another registration took since is refused `registration_moved` and commits nothing, and the library registers again only after a tail check flagged `registration_set` reads the context anew, so it never takes a state its challenge no longer binds.
  A challenge over the creation record of the context's own acknowledged registration in that run takes neither the question nor a report, since a commit catch-up refused under its fence leaves that record with nothing delivered under the context.
  The library keeps none of this across runs, so a later run asks its host again.

- A native context activates only at a registration marker of its pair in force stored above the `mailbox_seq` that its last write setting `read_seq` to 0 kept and, after a mailbox restore, above `restored_through`; never at a `rebuild_complete`, a marker at or below that bound, a marker the restore kept or a marker of another pair.
  Before it activates it reads its merged view, every mailbox of its session, so a copy of another mailbox that its own mailbox has no twin of yet reaches it first.
  The write that activates it sets the record's `activated` and moves `mailbox_seq` to the marker, and a start takes that field only where the start's tail answer names the record's identity and pair, so no record of another pair or identity skips a view.
  Its view starts again, with a write of the pair a tail answer names, that answer's first watermark, `read_seq` 0 and no `activated`, and the `mailbox_seq` it held: when an activated context reads its own pair's marker again, since fan-out stores the marker again after the pair moved away and back and a copy stored for the session meanwhile has no twin in the context's mailbox; when the start's tail answer names another pair than the record; when a marker of another pair's tail check names another pair; and when a follow or unfollow commits under a registration that another process of the session made.
  A view that starts again reads each mailbox from its first copy, its own among them, and drops what the view before it queued: nothing queued under another registration moves the new view's `read_seq` past an older copy that only the new view holds.
  It passes each item of its own mailbox at or below the saved `mailbox_seq` with no host call, since a host whose conversation was put back to an older one would show a finished copy as new; a handled copy of another mailbox, or one read after a mailbox restore, goes to the host again, whose record answers for it.
  A read that ends on its page's bound is read on from only once the page's copies are handled, since the cursor that has not moved brings the same page.
  The view's read goes only once that write is durable, since catch-up reads the durable record's watermark, and an older first watermark is what makes catch-up tell a copy that expired meanwhile as a gap.
  Each installation or reset takes the current answer's first watermark; an ordinary same-identity, same-pair tail answer preserves the running view and its accounted progress.
  A sibling copy excluded after activation still reports its retention gap before later host work or completed-read accounting; excluding the payload does not exclude evidence of missing mail.

- A stored gap marker is only told: of whichever kind and in whichever mailbox of the session, it changes no stream identity, registration or view, but for a `context_unknown` marker that names the reading context itself, behind which the context takes nothing until a tail check is answered.
  The position passes a marker only once the host answered its report `applied` or `already-applied`, so a page that holds nothing else is not read again for ever; a predecessor's progress passes that session's markers by the same rule.
  A gap that a copy's frame or a read's answer carries passes nothing, since the sequence it names is a copy the host has not handled, or the next one to be stored.

- A start tells the host the highest source its saved position says was handled, before any `handle` call, and every copy of session mail names its own source.
  The host's record is durable before the position is, so a host that holds no message of that source runs an older conversation; `mailbox_seq` could not say so, since markers, refusals and withheld copies move it too and the host has no record of them.

- A fully accounted read or a quiet tail check refreshes the watermark from the service's returned time, at most once an hour.
  Its newest mailbox item can be below an earlier merged read's watermark, so that refresh keeps the higher `accounted_seq` and moves `accounted_at` alone.
  An inherited read moves neither field, since its predecessor mail does not account for this context's mailbox.

- An ordered role read asks one page at a time, bounded to fit the live buffer less a reserve that live frames keep, and releases a page only once it is whole: frames of as many sequences of its own request as its answer counts have arrived.
  A page's frames travel apart from its answer, and its gaps can come with no frame, so only that count tells a page of gaps alone from one whose frames were lost; of a page that is not whole nothing is released, no gap either, and the mailbox is asked again under a new request id.
  A live frame that finds the reserve full is discarded and read by a later page, never a frame of the page, so a backlog larger than the buffer is read in pages and never loops.
  Each role mailbox a claim gives a context at a pair it does not hold it at is read once from the claim's handled position, with no host call, since a message stored just before the claim moved the live push reaches no subject the session listens on; a reconnect and a new mailbox identity each owe such a read too.
  An owed read ends only at a whole page with no frame whose `last_seq` is not above the head it was asked from, since a page of expired copies alone sends no frame and the mailbox goes on past it; and only once that head has reached the last live frame the context discarded, since only a later page brings that one.
  An unavailable page releases no staged frames or gaps and cancels its answer wait.
  Its full retry interval is preserved across bounded timer arms and a broken connection, then the mailbox is read under a new request id from its released head at that time, so live progress made meanwhile is kept.

- Two contexts never work one role mailbox at once.
  A change of scope's new context holds a mailbox that an earlier context still works, or owes a receipt for, at once, but reads, decides and receipts nothing of it until that context has handed it over: no copy of it with the host, and each receipt it owes for it durable or ended.
  Once the new context holds the role at a newer pair, an earlier context sends no more receipts of the role, and each one it still owes ends, as at a newer hold of its own.
  Each mailbox is handed over by itself, and none waits for session mail or holds it up.

- A change of scope always ends.
  What it waits for is what the earlier contexts owe: an open host call, with no bound, since only the host can end it, and a position write, a dead letter or a role receipt for at most two heartbeats from the change's start, or not at all once their connection ended.
  An act past that bound counts as not made and may still land, which repeats at most a message the host finished and answers `already-applied`.
  A message that waits for its agent holds nothing up: the new context meets it again.
  A host call that ends in an error meanwhile counts as `wait`, so it cannot stop the change.

- A change of scope loses no session mail in silence.
  The new context takes every copy that an earlier one accepted and had not finished, and every gap report its host had not saved, since the stream may hold neither by then; `HeldMail` keeps the copies, and a context keeps its own there too when its view starts again.
  The stream still decides order and place: a copy the new view brings takes the held one's place, and a held copy goes to the host only once the view passed its place without it.
  A held copy is admitted by the same rule as its stored twin, and one whose access the library cannot tell is not handed over: only catch-up can look up a GitHub copy's repository or a project's visibility.

- The contexts of a session form one line in `scope.ts`, and the last to register takes over from every one before it, whether or not a change between them ended.
  A change back to an earlier context's access is that context again, since the access gives the context its id, so its earlier run hands over, or ends where it is still starting, before the later one reads the position: a position record has one writer.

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

- NATS connections use nats.js v3: `@nats-io/transport-node` and `@nats-io/nats-core` for connections, `@nats-io/jetstream` for JetStream.
  `@nats-io/kv` is a test-only dependency, since a native session writes its permitted keys through their subjects rather than opening the store account's bucket.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles (`README.md`).
`scripts/build-dispatch-cli.sh` bundles the `dispatch` command for pi-envoy and Envoy's Dispatch builds; claude-envoy bundles it in its own build.
The two Bazel labels for the `dispatch` command resolve to one bundle, so the daemon's test artifact and Envoy's consumers use the same build.
Run the suite through the package's `test` script, which sets the guard; the package's `bunfig.toml` loads the row-deadline preload for every `bun test` here.

## Where to start

- `src/delivery.ts` and `src/consumer-delivery.ts`: how a frame reaches a session.

- `src/native.ts`: the native session API, and `src/native/session.ts`, which drives it.

- `src/transport.ts`: the listener client and the role reads.

- `src/dispatch-command.ts`: how the `dispatch` command is derived.

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.

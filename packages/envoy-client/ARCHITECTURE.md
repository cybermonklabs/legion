# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener and Dispatch.
pi-envoy, pi-dispatch, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or Dispatch client.
`README.md` says how each part behaves; this package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, divided into named steps (the envelope read, the Dispatch frame, the event card, its record and the bounded encoding), the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, durable host records and the topic policy the hosts share.
  A host keeps only how it shows a card, warns and persists.
  No plugin keeps durable host records (`src/host/`) yet: each still answers a repeat from the delivery ledger.
  With records, a host adapter stores them and finds or confirms exact conversation rows, shared policy decides whether a delivery is handled, and the ledger's saved file or entries are read only to take them over.

- Role mail (`src/native/`): the session's side of the role service, by which a session holds a role, reads its mailbox and confirms what its host has handled.
  "Role mail" below says how it is divided.
  Nothing uses it yet, so `//packages/envoy-client:srcs`, which every plugin's build reads, leaves it out.

- Dispatch access: the HTTP client, the `dispatch` command, and what a host adds to a session's context.

- Credentials: `@legion/cipher-client` exchanges a machine's identity or presents a token written by the session runtime.
  In token-file mode, each HTTP request and each new NATS connection takes its own snapshot of the file; no client-side renewal runs on a live connection.

- The Envoy tools' descriptions, one wording for every host; the Envoy skill (`skills/envoy/` at the repository root) supplies the working guidance they leave out.

It depends on `@legion/contracts` and `@legion/cipher-client`, and on no host package.

## Invariants

- Every inbound envelope renders through `renderInbound`, which never throws on a frame: a throw would fail every delivery of it.

- A host answers the relay `done` only once it wrote, skipped or refused a frame, or told someone it failed; otherwise it answers `nak` and the frame stays on the stream.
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
  Two second requests are left to the client: one with a renewed sign-in, and one while Dispatch still works on a request with the same key.
  Dispatch's `reply` routes answer a repeat for the same attempt with the first reply that they stored, so sending again posts nothing twice there.
  Where Dispatch refuses the answer for good, the agent gets a notice with the text, and the host records the outcome only once a kill cannot lose that notice.
  If an earlier try may have stored the answer, the notice says so and tells the agent to read the conversation first.
  A notice names the attempt that it is about and its recipient, so a restart finds its row and shows it no second time.
  The notice that an answer waits for the sign-in goes out beside the tries, since a session can take it only after a long turn, or not at all, and the answer must still go.
  A host needs no retry and no notice of its own for these answers: once the outcome is on record, a repeat of the frame sends nothing.

- Handled identities stay for the conversation's lifetime without count eviction.
  One function, `repeats` (`src/host/identity.ts`), decides whether a copy is a message that a host with records already holds: against the records, a delivery in work, a line whose record a crash lost, and a line of an earlier release.
  It compares the names of the two copies (`namesOf`), and an index only finds candidates for it.
  Event ids and eligible dedupe keys are source-bound; session mail also binds the sender and exact words.
  The names of a session's message leave its source out, since its card does not print one.
  A session can have the name of a source, so a card that prints such a name and wants no reply fits both, and it is read as the session's: that identity also holds the words, and so hides no event of the source.
  An attempt is named as Dispatch's own key names it, by the message, its recipient and the number, so a copy in another mode is the same attempt.
  The mode counts in one case: an attempt that was passed over, such as a late side question, hides only copies in its own mode, since nobody saw it and it started nothing.
  A corrected text of an attempt is a message of its own, and what a host keeps of the words, such as their row and input, stands under that text (`wordsKey`).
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
  The kinds `native-session`, `notice-shown` and `operator-replay` always say `required: false`, and the projection refuses them otherwise: an older build then keeps their bytes and goes on.
  On the native path a session takes its mail straight from Envoy, without the listener's relay; no session is on it yet.
  What the native path saves in one step is one record, since a file adapter cuts a torn tail at the last newline: a crash can keep the first records of a batch and lose the later ones.
  So a step that changes what the session follows is inside its `follow-change` record.
  A store can hold one record twice, when a host appends it again after an append that got no answer.
  The projection applies it once and keeps only the bytes of the second copy, so no reader of `view.records` applies it again.
  An older build applies each copy, and could bring back a topic that was ended in between, so a host looks in its store for the id before it appends a record again.
  The projection refuses a record that names another session, whatever its kind.
  A fork copies the first session's entries, so its store leaves those out before projecting them.
  So no list, change or notice of the first session counts for the fork, and a host that lets it go on with the follows saves them in a record of the fork's own.
  `computeLegacyTakeover` makes the records of completed legacy effects and replaces the follows at each detected older-writer takeover, and its records have new ids each time.

- On the native path the first list that Envoy gives replaces the follows too, since it is the whole list.
  `native.list` keeps that list as Envoy gave it, and the follow fields of the same record hold it with the changes that have no answer yet: an older build, or a return to the relay, reads only those fields, and would otherwise follow a topic again that the agent has ended.
  The number of that list (`at`) is kept whole, also with fields that this build does not know, so the library can add one without a change here.
  Nothing here compares it: only the library can judge by it whether the list still counts.
  `projectRecord` is the library's own record of its projects: it is kept whole too, and nothing here acts on it.
  The changes that the library made itself (`libraryChanges`) stand in front of every open change of the host, although they are saved later: the last change of a topic counts, and an end that the agent made while the list was on its way has to stay the last.
  A change that is saved again while it waits replaces the earlier copy whole and keeps its place, also in `libraryChanges`, since the last change of a topic counts.
  So the save that tells the agent of a topic that was added again can take `wasFollowed` off every follow of it that waits.
  Every other save of the follows holds one process's own changes, since the server and a hook of one session each know only their own.
  A relay position holds only the follow times that its own process knows, so a topic that is still followed keeps its earlier time where a later position does not name it, and a topic that was left keeps its time until the next position, since a start finds by it a topic whose end was never saved.
  A completion names the time in Envoy's log only for mail of the session's own mailbox, and a refused message does not move `lastHandledStoredAt`: a later time would hide unread mail from the notice about missing messages (`missingSince`).
  Each completion also notes when the log stored the oldest own message that is still open (`oldestOpenStoredAt`) and when Envoy last confirmed the session's own list (`listConfirmedAt`), since nothing else can name them after a kill.
  For `oldestOpenStoredAt` only the last completion counts, and one without it says that none was open.
  For `listConfirmedAt` the newest one that any completion saved counts: the library has none from a restart until the first answer without a gap, and the one saved before is still true.
  A handled message shows that the session read its mailbox up to there, and not that its list still stood, since a direct message arrives without the list.
  So `missingSince` never goes past `listConfirmedAt`.
  It takes off five minutes, since a message that the log stored just before can still have waited for its copy when the list was lost.
  While the program runs, the host also gives it the times of the library's `status()`, for this session alone: they say nothing about the mailbox of a session that it replaced.
  The entry of a replaced session holds the facts and not the time that `missingSince` makes of them, so a later build can correct that rule for sessions that have ended already.
  Without a saved list it leaves out the time in `connectedAt`: the host saves that time before it opens the mail, so alone it does not show that the session ever reached Envoy.
  `connectedAtUnsure` says that the session can have read mail before `connectedAt`, as after a lost record: nothing later can show that it had not, so no later record takes the mark off.
  Until the session has handled its own mail, `missingSince` says "or earlier" by that mark, and for a replaced session by the one in its entry.
  Only a new session replaces another, at its own first start, so a replaced session that the record already names is the same replacement written again, and keeps its answer.

- On the native path only the library's word (`wholeList: "over"`) ends `wholeListAsked`, and a saved gap does not: the session's own gaps can come on two pages, and after a stop between them the line of the second one still has to name the topics.

- A follow that was ended, as a host ends the topics of a role that it no longer holds, keeps its relay filter open until a frame stored past its saved end time arrives and every owed older frame completes.
  `adoptFollows` restores listener-only topics with follow time 0 so backlog before the start is not hidden, and `setFollowed` never cancels an end or drops an undrained topic; only an actual follow calls `resumeFollows`.
  Same-stream `consumer_start` clears only refused debts below that start, never frames still in the host; stream recreation clears old debts and requires new-stream time evidence.
  The consumer asks only through `isForMainConversation` (`src/host/follows.ts`) whether mail is for the main conversation: one that asked only for today's follows would answer `done` to what an ended topic is still owed, and never show it.

- A refusal's class (`refused:<class>`) goes just before the `nak` it explains, and a refusal episode's summary goes on a frame's reply subject while the relay still awaits that frame: at the frame's placement, or before the first `nak` of the close, since the listener forgets a reply subject once its frame is answered.
  Neither is an answer: the client's answers, their order and its give-up after a frame's third failure are the same without them.
  The class goes with each `nak` because an episode the client closes with no frame held reaches the listener as no summary, and the listener still records each refusal of a stored message.
  The episode ends at the placement rather than at a later `done` because a host that writes a frame long after it placed it was able to take frames all that while.
  The client measures the episode because only it knows why the host refused, and only it sees past that give-up, which ends what the listener can time of one frame.

- `roleHeldBy` and `mayActOnRoleRecord` are the one role rule of every client on the listener's path: a lookup confirms a hold only for this session and for this process, or for a claim that names no process, and a record another process wrote is acted on only while this process holds no role.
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

## Role mail

`RoleMail` holds one `RoleActor` for each role of the session, and the session's heartbeat.
An actor carries out what `step` (`role.ts`) says, and `step` joins three parts: the lease (who holds the role), the hand-over (what the host has of its mail) and the wait (one open call or pause).
Each part knows only the ones after it.
`step` and what it joins get the time and the random numbers as arguments and reach nothing outside, so a test can play any order of events.
The target `native_lint` refuses them the usual globals and imports that would, by a rule in `biome.json`; its list is not complete, and it cannot name `Math.random`.
`native-lease-orders.test.ts` plays every short order of events against the lease and a small role service.
It does not ask how long the waits are, but for the first one of a pending role, nor that the mailbox is read again after the same epoch is granted once more.
`RoleWire` is the one way out to the services.
What stands behind it, the connection with its rights, is not written here yet.

`step` has nine duties towards the lease, which the lease does not check:

- It keeps one call open at most: `nextCall` says what goes while none is open, and `again` what goes in place of an open one that had no answer.

- Before that it asks `kept`, which keeps an epoch whose release has not gone out once the host wants the role again.

- It says `putOff` where the service answers `unavailable`, so that this try no longer counts as one that can still arrive.

- It asks `concluded` in each step, and at the time that the lease's `holderBy` names, since `nextCall` does not give that time.
  That says what needs no further answer: a role that is gone, or a loss of which nobody could say within 5 seconds who has the role now.

- It passes on only the answer to the call that is open now.
  An answer to an older one tells of a time before what the lease knows.
  A `superseded` ends an open soft claim that way: the lease then names no open call, and the `read` goes at once.

- It passes on no answer to a call that went out under older rights.
  New rights keep the epoch, so the epoch alone does not show it.

- It passes on an answer that names no epoch (`superseded`, `claimAgain`, `notAllowed`) only where the epoch it was asked under is the one that the lease holds now.

- It says in `settled` whether the host has answered its open calls and the service the receipts for them.
  Only the release of a role that the host lets go waits for that, also under an epoch that a late claim brings it meanwhile.
  A role that the rights refuse goes at once.

- It acts on `mail`: at `hold` it reads the mailbox from the start under the epoch of the lease, and at `lose` it gives the host nothing more.
  At `drop` it also forgets the receipts that are owed, since another session has the role.

- What is still to be asked about a role stays in its lease until a definite answer ends it.
  So no lost answer, new connection or change of rights can drop it.
  A question of the host asks for a read of its own, since a claim that is granted settles what the library wanted to know and not what the host did.

- Each word of the host is a wish of its own, also the same word again.
  Only a definite answer to a claim that went out for that wish ends it, or `not_allowed`, whichever call brings that.
  In place of a claim by force that named no epoch and had no answer goes a `read`, and that one ends the wish too where it names another holder.
  Neither the answer to an older claim, nor the word `lost`, nor new rights end it: another session can have taken the role and let it go since the older claim went out, and then nobody would have the role.

- An epoch that a `superseded` has ended never holds again, also where the answer to an older claim still brings it.
  Each new holder gets a higher one, and the host would take mail for a role that another session has.
  One that a `not_allowed` has ended holds again only where the rights come back before its release has gone out.

- After a `superseded` the `read` goes at once, also beside a soft claim that has no answer yet.
  That claim can be the one that won the role anew, and its answer can be lost: after 5 seconds the host would hear `lost`, and the role would be given back.
  Where the host has let the role go, the `read` waits up to 5 seconds for the call that is open.
  A `read` that names this session is the definite answer that ends those 5 seconds, so a claim that has no answer after it is repeated as any other.

- A claim names the session before until the role is held for the first time, whatever the host has said or heard since, and never after that.
  Else the direct mail of that session would never come to this one.

- A role that the host was told is lost counts as one that it does not want, until it asks again.
  Else a claim from before the loss, a new connection or new rights would give the session a role that its host knows as lost.

- A wait cannot be made without the time that ends it.
  A pause that the service named is never shortened, since it speaks of the service and not of the connection, the rights or the hold.
  One of more than a day counts as a day, so that no single answer can stop a role for good.

- Each call to the service counts its own time without an answer.
  An answer to another call is no progress for it: the heartbeat's `read` is answered every 90 seconds also while no mail comes and no receipt is taken.
  A role that loses its connection or its rights waits from that moment, also with no call open: the next connection has to claim it again, and until then another session can take it.

- The host's calls outlive a hold of the role, since a host can take minutes for one.
  They count among the 16 of the next hold, and a receipt for one names the epoch that is held when it goes.

- After a lost connection, a change of rights or a new hold, no message is given from memory: another session can have handled it meanwhile, so only a new read says what is unread.
  A copy that the host had put off leaves its place in the row, so that nothing stored after it is given before the read has reached it.
  A gap stays, since it speaks of the mailbox and names no message.

- Only the step for the time gives the host an item, one at most, and the actor asks for that step once it has taken in every event that has come.
  Else an item could start behind one that the host has just put off, also where it answers several from inside one call.

- The host's calls and its answers are plain function calls, and an answer is taken in before `answer` returns.
  So whatever the host is given after its "not now" was started with that answer known.
  The Go library, whose host answers from another thread, gives a number for this; here a host has nothing to compare.

- A release that goes again, and one for an epoch that a late claim brings, has the mode of the host's last word on the role.
  Else a role that the host handed back would be free for every session at once, or one that it released would be kept for this session.
  A role that the rights refuse goes by `release` whatever the host said, since a hand-back would keep it for a session that may not have it.

- A claim can reach the service a little more than 10 minutes after it was sent, since a connection of the service lives that long at most.
  Heartbeats are 90 seconds apart, so the session looks for 12 minutes, at each heartbeat, for a lease that it does not know of, and keeps or releases it.
  After a change of rights it claims again at each heartbeat for those 12 minutes, since a late claim of the old rights would send the pushes to a name on which nobody listens.

- What the host has handled is owed until its receipt is answered or an answer names another holder.
  The word that an epoch is over says nothing about a message, so its receipt goes again under the next epoch of this session.

- Nothing goes out under an epoch that is known as lost, neither a receipt nor a release.
  While a claim without an answer can have won a new one, a role on its way out asks `read` and nothing else.
  Else it is gone, and needs no release.
  An epoch that an answer then names is a full hold, so the release waits under it for the host's open calls.

- Before a role goes, each message that the host is done with has had its receipt or refusal under the epoch that goes, also where a late claim has just brought that epoch.
  Else the service gives the message to the next holder again.
  It waits 10 seconds for them at most, and not at all where the rights refuse the role.
  Behind a `read` or a claim without an answer it waits 5 seconds at most, and behind a pause that was named for another call not at all.
  On a new connection the release waits up to 5 seconds for their answers, since one that overtakes them has the same effect.

- A role that the host wants again before a release can have reached the service stays held, with no release at all.
  Else it would be free for a moment, and its messages would come again.

- A claim that follows a lost lease keeps a growing distance to the last one, so that nothing goes round without a pause.
  It counts there also where a new connection or new rights make it due at once.
  The waits for a role that another process of the session still holds have a count of their own, which goes on only while the host's last word is `pending`.

- No role call waits for the heartbeat, and a heartbeat that fails ends no role.
  While none is taken, two of them are 40 seconds apart at most: 10 for an answer and 30 of pause, also where the service names a longer one.
  A wait that the service names holds back the regular heartbeat too, up to those 30 seconds.
  The read service relies on that when it judges after an absence of its own which sessions are gone.

- A session whose sign-in states no rights makes no call for a role, and its mail stays with the listener.
  A token that comes from a file states none.

- The end of a program releases no role, so that mail that waits wakes the next start.
  The end of its presence goes last, and after it nothing.
  A presence that had no answer when the end began can still be written after that end, so the end goes once more when it is answered or its time for an answer is over.

- A message reaches the host with the envelope that the library has read, so that no host takes for mail what the library refuses.

## Decisions

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change, not an edit here; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.
  `src/dispatch-execute.ts` carries the command table, so code bundled by either Oh My Pi plugin imports a Dispatch helper from its defining module to avoid pulling that table into the extension.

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

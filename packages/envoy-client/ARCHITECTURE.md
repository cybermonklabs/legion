# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener and Dispatch.
pi-envoy, pi-dispatch, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or Dispatch client.
`README.md` says how each part behaves; this package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, divided into named steps (the envelope read, the Dispatch frame, the event card, its record and the bounded encoding), the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, and the topic policy the hosts share.
  A host keeps only how it shows a card, warns and persists.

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
An actor carries out what `step` (`role.ts`) says, and `step` joins two parts: the lease (who holds the role) and the hand-over (what the host has of its mail).
The lease imports nothing of the hand-over: `step` tells it in `Beside` whether the host is done, whether something is owed, and by when a release has to go.
An event only changes what is known, and calls go out at the next `time` event, so a second word that the host says inside a callback counts before anything is sent.
`step` and what it joins get the time and the random numbers as arguments and reach nothing outside, so a test can play any order of events.
The target `native_lint` refuses them the usual globals and imports that would, by a rule in `biome.json`; its list is not complete, and it cannot name `Math.random`.
`native-role-orders.test.ts` plays every order of two events after each of 28 starts on a real `RoleActor`, against a small role service (`test/native/role-orders/`).
Its judge sees the calls, the answers, the host's words, the clock and that service, and nothing of the state of the library, so it does not follow a change of the lease.
It ends the program with the same `endTimes` and `hasEnded` as `RoleMail`.
`LEGION_TEST_ROLE_DEPTH=3` plays the orders of three events, which take minutes.
`native-role-mail-runs.test.ts` plays the scripts and faults of `packages/contracts/fixtures/envoy-native/role-mail-runs.json`, which the Go library plays too, on a model of the role service (`test/native/role-mail-runs/`).
It judges a run by what the host is called with, what goes out and what is left in the mailbox.
Clients that break one rule each at the edge of the library (`broken-clients.ts`) show that the judge finds what it is for.
It also plays the host's words for one role in every order, as the block `words` of that file says.
`LEGION_TEST_EVERY_CALL=1 bun test --timeout 600000 src/__tests__/native-role-mail-runs.test.ts` plays each fault at every call that goes out, and not only at those that the file names, and adds the longer orders of the words.
The Bazel target does not pass that variable on, since the full set takes longer than a small test may.
The host in these runs makes one claim by force of two calls, `holder` and then `take`, so it takes nothing where the holder is its own session and process.
`RoleWire` is the one way out to the services.
What stands behind it, the connection with its rights, is not written here yet.

### The lease

The lease keeps what happened, and works out the rest in one place.
A conclusion such as "lost" or "a `read` is due" is right only until the next event, and an answer to one call must not wipe out what is known of another.

| Fact | What alone changes it |
| --- | --- |
| The host's last word, with a number | A new word. The answer to a claim that went out for that number ends it, and so does `not_allowed`, whichever call brings it |
| Each claim that is out, from the moment it is sent | Its own definite answer, or a `read` that settles it. `unavailable` is no answer: the service can have stored the claim all the same |
| Each release that is out, and that one went out for this epoch | An answer that ends the epoch, or a later claim that is answered `held` |
| Who has the role, as the service said last | An answer that counts. One with an epoch counts if none before had a higher one. One without counts only if its call went out after the library first heard of the newest epoch, and after each call that has said something of the holder since |
| The highest epoch that is over | It only rises, and no answer makes a hold of it again |
| The rights refuse the role | New rights alone. The mode of a release is a fact of its own: a refusal makes it `release`, and a hand-back after that counts again |
| Why a `read` is due: a loss, a refusal, a heartbeat, a question of the host | For each reason, a definite answer to a `read` that went out later. The answer to a claim that counts ends the loss and the heartbeat too |
| How long each kind of call pauses, and since when it has had no answer | Its own kind of call alone |
| What the host heard last, and after which of its words | A word to the host |
| The program's end, with its bounds | `close`. A second one can only shorten it. `RoleMail` keeps it, and every role reads it there |

Four functions work out the rest: `nextCall` which call goes and when to look again, `canStillWin` whether a claim can still make the session a holder, `isGivenBack` whether the role is surely gone, and `concluded` what the host hears.
The hand-over follows the epoch of the lease: a new one means that the mailbox is read from the start.
`LeaseChange.mail` says how a hold ends: at `lose` the host gets nothing more, and at `drop` what is owed is forgotten too, since another session has the role.

- One call about the holder is open at a time, for 5 seconds at most.
  A `read` goes beside it after a `superseded`, and a `read` or a release does while the program ends.
  A claim that waits behind a call has not gone out, so it cannot win and nothing waits for it.

- A claim that went out can win until it is settled: by its own answer, by a `read` that went out at least 5 seconds later (10 at the end of the program), or, where it is the only one, by a `read` that names a new epoch of this session.
  `release` answers `taken` only then.

- An epoch of this session that is not over is a whole hold, however the library heard of it.
  Where the host wants the role, it hears `held`, its mail is read, and a soft claim follows, so that the service knows where to push.
  No mail goes to the host before it has heard `held` since it last let the role go, lost it or was refused.

- A role that is let go and wanted again before a release has gone out is held all the while, so the host hears `held` at once.
  After a release has gone out, only an answer to a claim says that it is still held.

- While a release has no answer no claim goes, since a claim would renew the epoch, and the late release would then free the role.
  Where every try was told to wait, nothing can come late, so the claim goes at once and the role stays held.

- A claim by force that named no epoch does not go twice.
  A `read` goes in its place, and that one ends the wish too where it names a holder.

- After a `superseded` the host hears within 5 seconds that the role is lost, with the holder if a `read` has named one by then.

- The library's own waits end at 24 to 30 seconds, and a wait that the service named holds back its own kind of call alone.
  A new word of the host ends a wait of the library for the claim, and never one that the service named.

- A claim names the session before until the role is held for the first time, whatever the host has said or heard since, and never after that.
  Else the direct mail of that session would never come to this one.

- A role that the host was told is lost counts as one that it does not want, until it asks again.
  Else a claim from before the loss, a new connection or new rights would give the session a role that its host knows as lost.

- A wait cannot be made without the time that ends it.
  A pause that the service named is never shortened, since it speaks of the service and not of the connection, the rights or the hold.
  One of more than a day counts as a day, so that no single answer can stop a role for good.

- Each call to the service counts its own time without an answer.
  An answer to another call is no progress for it: the heartbeat's `read` is answered every 90 seconds also while no mail comes and no receipt is taken.
  A `held` is no progress for the mail either, so a role that is won again and again without a page stands still.
  Calls that have had no answer for two minutes after a named pause are an error of their own.
  A role that loses its connection or its rights waits from that moment, also with no call open: the next connection has to claim it again, and until then another session can take it.

- The host's calls outlive a hold of the role, since a host can take minutes for one.
  They count among the 16 of the next hold, and a receipt for one names the epoch that is held when it goes.
  One that is open for two minutes is a line in the log also after its hold.

- After a lost connection, a change of rights or a new hold, no message is given from memory: another session can have handled it meanwhile, so only a new read says what is unread.
  A copy that the host had put off leaves its place in the row, so that nothing stored after it is given before the read has reached it.
  A gap stays, since it speaks of the mailbox and names no message.
  It too waits for that read, since another session can have the role by then and saves it itself.

- Only the step for the time gives the host an item, one at most, and the actor asks for that step once it has taken in every event that has come.
  Else an item could start behind one that the host has just put off, also where it answers several from inside one call.
  A promise that `give` returns can have failed already and says so only later, so the next item waits for a timer of 0 ms.

- The host's calls and its answers are plain function calls, and an answer is taken in before `answer` returns.
  So whatever the host is given after its "not now" was started with that answer known.
  The Go library, whose host answers from another thread, gives a number for this; here a host has nothing to compare.

- A claim can reach the service a little more than 10 minutes after it was sent, since a connection of the service lives that long at most.
  Heartbeats are 90 seconds apart, so the session looks for 12 minutes, at each heartbeat, for a lease that it does not know of, and keeps or releases it.
  It looks on each new connection too, where no claim goes, since one that breaks every 80 seconds never comes to a regular heartbeat.
  After a change of rights it claims again at each heartbeat for those 12 minutes, since a late claim of the old rights would send the pushes to a name on which nobody listens.

- What the host has handled is owed until its receipt is answered or an answer names another holder.
  The word that an epoch is over says nothing about a message, so its receipt goes again under the next epoch of this session.
  Once the program ends, no claim goes out any more.
  Where something is owed, or the host has let the role go, a `read` goes at once and again each second, as long as the library does not know who has the role or a claim can still win.
  A receipt that has had no answer more than once goes again at once too, since its next try could come after the end.

- Nothing goes out under an epoch that is over, neither a receipt nor a release.

- Before a role goes, each message that the host is done with has had its receipt or refusal under the epoch that goes, also where a late claim has just brought that epoch.
  Else the service gives the message to the next holder again.
  It waits 10 seconds for them at most, less where the program ends sooner, and not at all where the rights refuse the role.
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

- The host's `log`, `tell` and `tellSession` can throw, and no role stops for that.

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

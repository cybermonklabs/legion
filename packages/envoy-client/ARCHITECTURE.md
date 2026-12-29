# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener and Dispatch.
pi-envoy, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or Dispatch client.
`README.md` says how each part behaves; this package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, divided into named steps (the envelope read, the Dispatch frame, the event card, its record and the bounded encoding), the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, and the topic policy the hosts share.
  A host keeps only how it shows a card, warns and persists.

- Role mail (`src/native/`): the session's side of the role service, by which a session holds a role, reads its mailbox and confirms what its host has handled.
  "Role mail" below says how it is divided.
  No host uses it yet.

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
An actor carries out what `step` (`role.ts`) says, and `step` joins three parts: the lease (who holds the role), the hand-over (what the host has of its mail) and the wait (one open call or pause).
Each part knows only the ones after it.
`step` and what it joins get the time and the random numbers as arguments and reach nothing outside, so a test can play any order of events.
A lint rule in `biome.json` refuses them the usual globals and imports that would; its list is not complete.
`RoleWire` is the one way out to the services, and `RoleLinks` is what stands behind it: one `RoleLink` at a time, which is a connection with the rights that go with it.

- What is still to be asked about a role stays in its lease until a definite answer ends it.
  So no lost answer, new connection or change of rights can drop it.
  A question of the host asks for a read of its own, since a claim that is granted settles what the library wanted to know and not what the host did.

- A wait cannot be made without the time that ends it.
  A pause that the service named is never shortened, since it speaks of the service and not of the connection, the rights or the hold.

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

- What the host asked for stays asked until a claim that went for it has a definite answer.
  Neither the answer to an older claim, nor the word `lost`, nor new rights end it: a claim by force can already have put the holder out, and then nobody would have the role.

- A claim that follows a lost lease keeps a growing distance to the last one, so that nothing goes round without a pause.
  It counts there also where a new connection or new rights make it due at once.

- A role that the host was told is lost counts as one that it does not want, until it asks again.
  Else a claim from before the loss, a new connection or new rights would give the session a role that its host knows as lost.

- No role call waits for the heartbeat, and a heartbeat that fails ends no role.
  While none is taken, two of them are 40 seconds apart at most: 10 for an answer and 30 of pause, also where the service names a longer one.
  A wait that the service names holds back the regular heartbeat too, up to those 30 seconds.
  The read service relies on that when it judges after an absence of its own which sessions are gone.

- A connection and the rights that its calls state come from one token, so no call states the rights of another.
  A renewed token with the same rights keeps the connection, which comes back with it.
  One with other rights gets a connection of its own, since the subjects of a session name its rights, and the old connection ends only after the new one stands.
  Until then only the heartbeat uses the old one: the roles stop as after a lost connection, so that the host gets nothing more that was read under rights that have ended.

- A connection that ended for good within 10 seconds counts as an attempt that failed.
  Else a server that takes each connection and ends it would be dialled without a pause.

- A role call names the address of its answer, which the role service checks.
  A call to the read service names none: that service works the address out from the call's subject and its `request_id`, since a hub that splits the accounts hides from it where a given address leads.
  The two answer below different prefixes, so each has its own `ReplyInbox`.
  A second program of the session hears the read service's answers too, so a last word that the library does not know is ignored.
  A push comes on the session's live name beside the frames of the listener, and only the header `Nats-Stream` tells them apart.

- A session whose sign-in states no rights makes no call for a role, and its mail stays with the listener.
  A token that comes from a file states none.

- The end of a program releases no role, so that mail that waits wakes the next start.
  The end of its presence goes last, and after it nothing.
  A presence that had no answer when the end began can still be written after that end, so the end goes once more when it is answered or its time for an answer is over.

- A message reaches the host with the envelope that the library has read, so that no host takes for mail what the library refuses.

- A push can be lost between two NATS servers when it follows the subscription at once.
  The role service pushes again each minute while mail waits, so the library sends nothing for that case.

`src/__tests__/native-role-cases.test.ts` has one test for each case that both client libraries agreed on, on a hub in memory and a clock that the test moves.
`src/__tests__/native-role-links.test.ts` runs all of it on a NATS server, against a stand-in of the services (`test/native/role-service.ts`).
`src/__tests__/native-roles-hub.test.ts` does so on three servers with the rights of `packages/contracts/fixtures/role-grants.json`, which `packages/envoy/natsgrant` writes and holds true.
`src/__tests__/native-role-mail-runs.test.ts` plays the scripts and faults of `packages/contracts/fixtures/envoy-native/role-mail-runs.json`, which the Go library plays too, on a model of the role service (`test/native/role-mail-runs/`).
It judges a run by what the host is called with, what goes out and what is left in the mailbox.
`src/__tests__/native-host-words.test.ts` plays short sequences of what a host can say about one role, with a lost connection or new rights among them, and wants its last word to decide.
`LEGION_TEST_EVERY_CALL=1` has the runs play each fault at every call that goes out, and not only at those that the file names, and has the host say up to four words.

## Decisions

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change, not an edit here; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.

- A client never leaves a topic out of a registration for being outside the stream subjects it was built with; the listener judges each topic against the deployed stream.
  During a roll that stream can capture subjects a newer build added, and a topic left out would drop out of the session's consumer filter.

- NATS connections use nats.js v3: `@nats-io/transport-node` and `@nats-io/nats-core`.
  `@nats-io/jetstream` and `@nats-io/kv` are test-only dependencies, since a session reads its frames from the listener's relay and opens no stream or bucket itself.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles (`README.md`).
`scripts/build-dispatch-cli.sh` bundles the `dispatch` command for pi-envoy and Envoy's Dispatch builds; claude-envoy bundles it in its own build.
The two Bazel labels for the `dispatch` command resolve to one bundle, so the daemon's test artifact and Envoy's consumers use the same build.
Run the suite through the package's `test` script, which sets the guard; the package's `bunfig.toml` loads the row-deadline preload for every `bun test` here.

## Where to start

- `src/delivery.ts` and `src/consumer-delivery.ts`: how a frame reaches a session.

- `src/transport.ts`: the listener client and the role reads.

- `src/dispatch-command.ts`: how the `dispatch` command is derived.

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.

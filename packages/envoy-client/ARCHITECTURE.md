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
An actor carries out what `step` (`role.ts`) says, and `step` joins three parts: the lease (who holds the role), the hand-over (what the host has of its mail) and the wait (one open call or pause).
Each part knows only the ones after it.
`step` and what it joins get the time and the random numbers as arguments and reach nothing outside, so a test can play any order of events.
The target `native_lint` refuses them the usual globals and imports that would, by a rule in `biome.json`; its list is not complete, and it cannot name `Math.random`.
`native-lease-orders.test.ts` plays every short order of events against the lease and a small role service.
It does not ask how long the waits are, but for the first one of a pending role, nor that the mailbox is read again after the same epoch is granted once more.
`native-role-mail-runs.test.ts` plays the scripts and faults of `packages/contracts/fixtures/envoy-native/role-mail-runs.json`, which the Go library plays too, on a model of the role service (`test/native/role-mail-runs/`).
It judges a run by what the host is called with, what goes out and what is left in the mailbox.
`LEGION_TEST_EVERY_CALL=1` has the runs play each fault at every call that goes out, and not only at those that the file names.
`RoleWire` is the one way out to the services.
What stands behind it, the connection with its rights, is not written here yet.

`step` has nine duties towards the lease, which the lease does not check:

- It keeps one call open at most: `nextCall` says what goes while none is open, and `again` what goes in place of an open one that had no answer.
  Only when the program ends does a `read` go beside a claim, and the answers to both count then.

- Before that it asks `kept`, which keeps an epoch whose release has not gone out once the host wants the role again.

- It says `putOff` where the service answers `unavailable`: that call is not open any more, cannot arrive any more, and is due again.
  It gives `nextCall` the time until which each kind of call was told to wait.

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

- The lease knows whether it is sure who has the role.
  It is not after a `superseded`, a `claim_again` or a `not_allowed`, until a `read` or the answer to a claim says it, since an older claim can have won meanwhile.
  `release` answers `taken` only once it is sure, no claim of the library goes before the `read` after a `superseded` is answered, and an ending asks.

- What is still to be asked about a role stays in its lease until a definite answer ends it.
  So no lost answer, new connection or change of rights can drop it.
  A question of the host asks for a read of its own, since a claim that is granted settles what the library wanted to know and not what the host did.

- Each word of the host is a wish of its own, also the same word again.
  Only a definite answer to a claim that went out for that wish ends it, or `not_allowed`, whichever call brings that.
  In place of a claim by force that named no epoch and had no answer goes a `read`, and that one ends the wish too where it names another holder.
  Neither the answer to an older claim, nor the word `lost`, nor new rights end it: another session can have taken the role and let it go since the older claim went out, and then nobody would have the role.

- An epoch that a `superseded`, a `claim_again` or a `no_lease` has ended never holds again, also where the answer to an older claim still brings it.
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
  Once the program ends, no claim goes out any more.
  Where something is owed, or the host has let the role go, and the library is not sure who has it, a `read` goes at once, whatever call is open.
  It can overtake a claim that is out, so until that claim is 5 seconds old `no_lease` is not the last word, and the library asks again each second.
  A `read`, a release or a receipt that has had no answer more than once goes again at once too, since its next try could come after the end.

- Nothing goes out under an epoch that is known as lost, neither a receipt nor a release.
  While a claim without an answer can have won a new one, a role on its way out asks `read` and nothing else.
  Else it is gone, and needs no release.
  An epoch that an answer then names is a full hold, so the release waits under it for the host's open calls.

- Before a role goes, each message that the host is done with has had its receipt or refusal under the epoch that goes, also where a late claim has just brought that epoch.
  Else the service gives the message to the next holder again.
  It waits 10 seconds for them at most, less where the program ends sooner, and not at all where the rights refuse the role.
  Behind a `read` or a claim without an answer it waits 5 seconds at most, and behind a pause that was named for another call not at all.
  Such a pause holds back the same kind of call alone: a claim passes a `read` that was told to wait, and a `read` such a claim.
  Only a release that was told to wait holds back the other two.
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

# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener and Dispatch.
pi-envoy, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or Dispatch client.
`README.md` says how each part behaves; this package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, and the topic policy the hosts share.
  A host keeps only how it shows a card, warns and persists.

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

- A project-refusal resend reads the host's current follows, excluding every subject refused earlier in that call.
  A host may supply `topicVersion` to identify a genuine later admission or acquisition of one subject.
  Only an advance after that subject's refusal lets it rejoin the call's next capture; another refusal excludes the new version again.
  A host without that hook retains the call's refusals until the call ends.

- A process orders each session's subscribes and unsubscribes through one shared queue, drawing an `interest_order` when a call leaves it.
  Each call's attempts carry the same number, and the next changed call draws above every number this process issued or the listener refused as superseded, up to `2^53-1`.
  An unchanged subscribe reuses its number across client instances until an unsubscribe or hand-back invalidates it; delivery resume and registration proof alone do not change that number.
  A `409 interest_order_superseded` is reported without resending the refused call.
  The next call draws above the stored floor.
  Queue time counts toward the call's deadline, and no attempt starts after that deadline.
  The stop's hand-back and deregistration bypass the queue so unanswered ordinary work cannot hold them back.


## Decisions

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change, not an edit here; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.

- A client never leaves a topic out of a registration for being outside the stream subjects it was built with; the listener judges each topic against the deployed stream.
  During a roll that stream can capture subjects a newer build added, and a topic left out would drop out of the session's consumer filter.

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

**Outcome:** once an operator ends a session's old mail path, a message to that session, or to a role it held, reaches Legion's daemon at once.

**Why:** the listener refuses the registration of such a session, but the entry of its last registration stood until it lapsed, up to an hour later. Until then a message was stored on the old path, where no program reads it, and Legion was not told. INFRA-9590.

**Change:**
- When the listener hears that a session's path has ended, it marks the session's registration entry. From then on every copy of the listener counts the session as gone.
- A direct message, a message to its role and Dispatch's question whether the session runs all get the answer of a stopped session. Legion's daemon is handed the message.
- No connection probe asks for a session that its old path no longer serves. A program from before the end stays connected until the broker cuts it, and its answer kept the message on the old path.
- The session reaper says in its log that the path has ended, at the level of information.
- The mark counts for that one registration. If the end is taken back and the session registers again, it is there again.
- Who came after a session that had gone back to the old path and was then ended is read from the record of its move again, not from its older list on the new path.

**Proven by:**
- `TestADirectMessageReachesASessionOnTheNewPath` in `cmd/listener`, with five ended sessions, among them one that never moved, one that had come back, one that was marked as served elsewhere before its end, and one whose entry the reaper has deleted. Each has a program that still answers the connection probe. Without the repair each message is answered 200, lies on the old stream, and the daemon hears nothing.
- `TestTheSuccessorsRouteGoesByTheRecordOfAMoveBeforeTheList`, with an end after the way back. Without the repair the route reads the older list.
- `TestASessionWhosePathHasEndedIsGoneUntilItsNextRegistration` in `internal/session`: the mark with and without an earlier word of another path, a next registration by a build that copies the field, and a late mark.

**Not proven:**
- No deployed stack has ended a session's path yet.
- The listener hears of the end only from the session's own program, at its next registration. If no program runs, nobody tells it, and the entry lapses after an hour as before.

## Contract change census

| Contract | Producers | Readers | What a reader needs to change |
| --- | --- | --- | --- |
| The field `ended_admission` of a registration entry in the bucket `envoy_sessions` | the listener, `internal/session` `MarkPathEnded` | the listener alone (`session.StateOf`) | Nothing. A build that does not know the field counts the entry by its age, as today. One that copies it into the next entry does no harm, since the mark names its registration |
| The state of such a session in the listener's answers: gone instead of live or unresponsive | `session.StateOf` | the listener's sends, roles, lookups and handoffs to Legion (`EntryState`, `liveSessionEntry`), and through its routes Dispatch and the agents' programs | Nothing: it is the state of any stopped session |

Searches: `grep` in `packages/envoy`, `packages/pi-envoy/src` and `packages/claude-envoy/src` for `StateOf(`, `EntryState(`, `liveSessionEntry(`, `ServedElsewhere()`, `elsewhere_admission` and `"envoy_sessions"`.

Rollout: in any order. Two builds side by side differ only in how long such an entry counts.

## Verification

- `bazel test` on the build cluster at `aad91d2ee896`: 36 of 36 tests passed. At `afb1359b1eb815595c22ff70bea0cb9086bd22c8`, which adds two test cases and one sentence of `docs/architecture.md`: 34 of 34 passed. `listener_docs_test`, which reads the changed `docs/architecture.md`: passed at the same head, in a run of its own. `changelog_fragments_test` was not run again: that difference has no fragment.
- Controls, there too. With `&& !target.away.left` taken out of `send_target.go`, `TestADirectMessageReachesASessionOnTheNewPath` fails for the three ended sessions whose program still answers the probe. With `|| ended && !entry.PathEnded()` taken out of `session_move.go`, it fails for the session that was marked as served elsewhere before its end. With `|| entry.PathEnded()` taken out of `StateOf`, it fails too.
- With the route's case turned back, `TestTheSuccessorsRouteGoesByTheRecordOfAMoveBeforeTheList` fails.
- With `ElsewhereAdmission` left out of `MarkPathEnded`, `TestASessionWhosePathHasEndedIsGoneUntilItsNextRegistration` fails at its last case.

Chain: none.

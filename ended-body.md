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
- `TestADirectMessageReachesASessionOnTheNewPath` in `cmd/listener`, with three ended sessions: one that never moved, one that had come back, and one whose entry the reaper has deleted. Each has a program that still answers the connection probe. Without the repair each message is answered 200, lies on the old stream, and the daemon hears nothing.
- `TestTheSuccessorsRouteGoesByTheRecordOfAMoveBeforeTheList`, with an end after the way back. Without the repair the route reads the older list.
- `TestASessionWhosePathHasEndedIsGoneUntilItsNextRegistration` in `internal/session`: the mark after the word of another path, a next registration by a build that copies the field, and a late mark.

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

- `bazel test` on the build cluster at `7f211602227d5c499bbe78c571c5f7c70c6da25a`, whose change is this one on the head of #22798: 48 of 48 tests passed. The labels are `listener_group1_test` to `listener_group4_test`, `listener_docs_test`, `session_test`, `session_untagged_test`, `sessionpath_test`, `roles_test`, `textcheck_test`, `cipherd_old_path_ends_test`, `cipherd_old_path_week_away_test`, `airlock_mutants_apply_test`, `go_vet_linux_tag_sets`, `gazelle_test` and `changelog_fragments_test`.
- The controls, there too: with `|| entry.PathEnded()` taken out of `StateOf`, `TestADirectMessageReachesASessionOnTheNewPath` fails for both sessions. With the route's case turned back, `TestTheSuccessorsRouteGoesByTheRecordOfAMoveBeforeTheList` fails.

Chain: none.

**Outcome:** an agent beside `envoy-agent` hears once, in a message that starts a turn, that no message from Envoy comes any more, because an operator ended its session's mail path.

**Why:** `envoy-agent` did not know the listener's reason `path_ended`. It logged the refusal and asked again, and its agent waited for messages that could not come. INFRA-9590. About 655 agents get this program with INFRA-7180.

**Change:**
- At `path_ended`, `envoy-agent` tells its agent once, with Envoy's own line, which says to start a new session in its place. It says so at once and not after 15 minutes, since nothing brings the path back by itself.
- An agent that already heard of a lost path (`path_too_old`) hears of the end too. If the earlier notice still waits for the agent, it is dropped.
- An `envoy-agent` that starts only after the end tells its agent too. The broker then names no path, only the problem `old_path_ended`.
- If the end is taken back, the agent hears that its messages come again, as today.

**Proven by:** the tests of `internal/beside` at the head below.
- `TestTheAgentHearsOnceThatItsMailIsOnAnotherPath`, with a row for `path_ended`: told once, kept over a restart, and told again when messages come again.
- `TestAnAgentWithoutMailHearsThatItsPathHasEnded`: the end after `path_too_old`, and the dropped notice.
- `TestAProgramThatStartsAfterItsPathEndedTellsTheAgent`. Without the exception in `paths.moved` the agent hears nothing.

**Not proven:** no deployed stack has ended a session's path yet, so no real agent has heard this.

## Contract change census

| Contract | Producers | Readers | What a reader needs to change |
| --- | --- | --- | --- |
| The reason `path_ended` of a refused registration, which stands on `main` with #22798 | the listener | `envoy-agent` (`internal/beside`, `pathRefusal`) | Done here. The other programs beside an agent show the refusal's own line |
| The id of a notice in `envoy-agent`'s state file: `envoy-path:lost:` and `envoy-path:ended:` before its number | `internal/beside` | `internal/beside`, at the next start | Nothing. An older release reads the id as a whole, and this one reads an older id as a lost path |

Searches: `grep` in `packages/envoy` for `PathTooOld`, `PathEnded`, `path_ended` and `envoy-path:`.

Rollout: before an operator ends the old path, every pod runs this `envoy-agent` or a later one. `packages/envoy/infra/docs/nats-hub.md` says so.

## Verification

- `bazel test` on the build cluster at `9b2fdae99501383a56907841e2fbeafe85c8abbc`: `beside_test`, `textcheck_test`, `go_vet_linux_tag_sets` and `gazelle_test` passed. At `3a6265982ce5acbdad9015a0f1522c1d1e23f261` they passed too, with `listener_docs_test` and `changelog_fragments_test`. Between the two lie only three test files of `internal/beside`.
- Control: with a program that ignores its agent's first turn, `TestLegionsRoleWaitsForTheFirstTurn` fails in `which_begins` and `which_runs_already`.

Chain: none.

**Outcome:** the operator of a deployment with two sets of NATS servers can move Envoy's message log to the new ones with one command, while agents and services go on writing and reading.

**Why:** INFRA-7055 takes Envoy off today's servers. The log and the eight stores beside it still stand there, and every program uses them. This is part 2 of its order: the command. The link between the servers, which the deployment makes, comes in its own pull request.

**Change:**
- `envoy-infra log-move copy` makes a live copy of each store on the new servers, which no program notices. `compare` compares every message of both sides, on each of the new servers.
- `envoy-infra log-move switch` holds the old stores, makes the copies the stores, sets every reader to its place, turns the log's name and ends the connections to the old servers. Senders are refused for some seconds and send again.
- A switch that fails, or that takes longer than a minute, goes back by itself. `back` goes back by hand, until a new store has taken a message. Both watch the stores that they opened for five seconds, and open again one that a late request held.
- On the new servers the log takes batches, and nobody can delete or purge a message of it. The move sets both, as INFRA-7052's trial did.
- A command that died is started again. It reads in the stores' metadata how far the last one came.
- `envoy-infra topology apply` leaves a store that the move has in hand as it is, and says so.

@PROVEN@

@NOTPROVEN@

## Contract change census

| Contract | Producers | Readers | What a reader needs to change |
| --- | --- | --- | --- |
| The metadata key `envoy_log_move` of a store | `infra/logmove` | `internal/topology` (`apply`, `check`), in `envoy-infra` and in the services that apply their own stores | Done here. An earlier release of the topology run would open a held store, so the release with this change has to run before a move |
| The grants `natsgrant.LogMoveSource` and `natsgrant.LogMoveTarget` | `natsgrant/log_move.go` | nobody yet: the accounts of INFRA-9024 take them | nothing |

Searches over the whole repository: `git grep` for `RecoveryMetadataPrefix`, `heldConfig` and `compareStream`.

Rollout: nothing runs the command until the deployment has the link and the accounts.

## Verification

@RUNS@

Checks: `dispatch results --issue INFRA-7055` at @HEAD@

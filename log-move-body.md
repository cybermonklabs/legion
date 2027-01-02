**Outcome:** the operator of a deployment with two sets of NATS servers can move Envoy's message log to the new ones with one command, while agents and services go on writing and reading.

**Why:** INFRA-7055 takes Envoy off today's servers. The log and the eight stores beside it still stand there, and every program uses them. This is part 2 of its order: the command. The link between the servers, which the deployment makes, comes in its own pull request.

**Change:**
- `envoy-infra log-move copy` makes a live copy of each store on the new servers, which no program notices. `compare` compares every message of both sides, on each of the new servers.
- `envoy-infra log-move switch` holds the old stores, makes the copies the stores, sets every reader to its place once it has read what its store holds for it, turns the log's name and ends the connections to the old servers. Senders are refused for some seconds and send again.
- At the end of a switch the command asks for a restart of the new servers, one by one. Until then a message that is sent again under an id from before the switch is stored twice, because a cluster's mirrors do not note ids.
- A switch that fails, or that takes longer than a minute, goes back by itself. `back` goes back by hand, until a new store has taken a message, also where that store is held again. Both watch the stores that they opened for five seconds, and open again one that a late request held.
- A write can be on its way for so long that the old servers store it after the hold. The switch waits three seconds for these. It looks once more at its end, names each message that only the old servers have, and then fails, with everything else done.
- The switch deletes from the copy what the old store does not have any more: a thousand messages at most, each subject only after the old store's leader has said that it has none of it. Where there are more, the switch changes nothing and asks for a new copy of that store.
- On the new servers the log takes batches, and nobody can delete or purge a message of it. The switch sets both, once its own last deletion is done.
- A command that died is started again, by hand or by its Job. It reads in the stores' metadata how far the last one came. A `switch` that died on its own way back ends that first, so no store stays held.
- Where the servers refuse the command's login a right, the command ends and names the login and the right. Before the first change nothing has happened then, and in the middle the switch goes back by itself.
- `switch` and `back` turn the log's name for every program. So `--stores` leaves out no store for them that the old servers have.
- `envoy-infra topology apply` leaves a store that the move has in hand as it is, and says so.
- The guide says which alert the switch sets off: Dispatch takes the moved copies of CI events for a new stream, once.

**Proven by:** live tests on two clusters of three servers each, with a link between them, while programs write to the log and to each store beside it and read from them:
- `TestALogMovesWhileProgramsWriteAndRead`: copy, compare and switch. Each stored message is on the new servers once, each reader gets each message, and each key has its newest value.
- `TestASwitchGoesOnAfterADeathAt…` and `TestTheWayBackGoesOnAfterADeathAt…`: the command dies after each of its changes in turn. Started again it ends the switch or goes back, and no message is lost.
- `TestAMessageSentAgainAfterTheRestartIsStoredOnce`: two ids from the old log, one from before the copy and one from after it, are sent again once the new servers were restarted one by one, with each of the three as leader in turn. Each answer names the old number and a duplicate. Without the restart the same test fails: the message gets a new number.
- `TestTheOldServersSendTheProgramsAway`: the command ends the programs' connections to the old servers, and leaves its own two and those of agents alone.
- `TestARefusedRightIsNamed` and `TestAListenerThatDoesNotStartIsNamed`: the command says what it waits for in vain. Before the repair, the first of them waited until its time was up and said only "context deadline exceeded".
- `TestASwitchEndsAWayBackThatDied`: the command dies after each change of the way back, and `switch` is started instead of `back`. The programs write to the old servers again, and the webhook listener runs.
- `TestAReaderThatOnlySeemsToHaveReadEverythingIsWaitedFor`: a server that is behind says of a reader that nothing is left to read. Without the rule for this, the switch goes on and the reader never gets those messages.
- `TestAMessageOnANewStoreThatIsHeldStays`: a new store took a message, and is held again. Neither `back` nor `switch` deletes it.
- `TestAMessageThatTheOldServersStoreLateIsNamed`: a message of the log and a value of a key, stored on the old servers after the last look. The switch names both, and nothing else.
- `TestAQuietReaderThatStartsByTimeGoesOver`: a reader that starts at a time, whose last message has left the log. The switch goes through, and the reader gets each message once.
- `TestAPurgeThatArrivesLateDeletesNothingNew` and `TestASubjectThatIsOnNoPageStays`: a purge that a server carries out after the switch, and a subject that is missing from the old servers' list.
- `TestAStoreThatOpensLate`, `TestAHoldThatArrivesLateIsTakenBack` and `TestASwitchThatTakesTooLongGoesBack`: requests that arrive after the command has looked, and the limit.
- `TestAMirrorWithManyDeletedMessagesIsMadeAnew`: more than a thousand messages of the log are deleted after the copy. The switch refuses before it changes anything, and goes through once the copy is made anew.
- Every one of these scenes has a message of the log, and a key of a bucket, that is deleted between the copy and the switch.
- `TestTheOldLeaderDiesInTheWait`: the server that leads the old log dies in the middle.
- `TestTheCommandMovesTheDeclaredStores`: the command line itself, with the nine declared stores.

**Not proven:**
- No run on staging yet. The tests' Kubernetes is a fake one, so the Deployment, its annotation and the Service have not been changed by this command on a cluster.
- The tests sign in with passwords. One platform token for both sets of servers is not tried.
- A write that really takes longer than three seconds. The test stores its message by opening the old store for a moment.
- Dispatch itself during a switch. By its code it writes down one gap, `stream_recreated`, and its reader goes on where it stood.
- The size of production's log. INFRA-7052's trial had that size, with a tool of its own that takes the same steps.

## Contract change census

| Contract | Producers | Readers | What a reader needs to change |
| --- | --- | --- | --- |
| The metadata key `envoy_log_move` of a store | `infra/logmove` | `internal/topology` (`apply`, `check`), in `envoy-infra` and in the services that apply their own stores | Done here. An earlier release of the topology run would open a held store, so the release with this change has to run before a move |
| The annotation `envoy-infra-log-move/pods` of the listener's Deployment: how many pods it had before the switch stopped it | `infra/logmove` | `infra/logmove` alone | nothing |
| The grants `natsgrant.LogMoveSource` and `natsgrant.LogMoveTarget` | `natsgrant/log_move.go` | nobody yet: the accounts of INFRA-9024 take them | nothing |

Searches over the whole repository: `git grep` for `RecoveryMetadataPrefix`, `heldConfig` and `compareStream`.

Rollout: nothing runs the command until the deployment has the link and the accounts.

## Verification

- At this head, 7 of 7 test targets pass on the build cluster: `"$LEGION_REMOTE_TEST" --ref 52129685ae01c5875178d8c244b26e26a3d8e72e` with `--bazel` for `//:gazelle_test`, `//packages/envoy/infra/logmove:logmove_test` (which also runs `logmove_deaths_test`), `//packages/envoy/infra/logmove:logmove_natslive_test`, `//packages/envoy/infra/cmd/envoy-infra:envoy-infra_test`, `//packages/envoy/internal/textcheck:textcheck_test` and `//packages/envoy:go_vet_linux_tag_sets`. CI builds the live tests and does not run them on a pull request.
- At the earlier head `43f59389f2e9`, 13 of 13 passed, among them the tests of `internal/topology` and `natsgrant`, which no later commit changes.
- Controls. Where the log's terms against deleting stand from the copy's start, `TestALogMovesWhileProgramsWriteAndRead` fails with "the switch went back: … stream purge not permitted". Where a reader counts as finished by its server's count alone, `TestAReaderThatOnlySeemsToHaveReadEverythingIsWaitedFor` fails, since the reader never gets its messages.

Checks: `dispatch results --issue INFRA-7055` at 52129685ae01c5875178d8c244b26e26a3d8e72e

Chain: none.

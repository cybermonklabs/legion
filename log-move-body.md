**Outcome:** the operator of a deployment with two sets of NATS servers can move Envoy's message log to the new ones with one command, while agents and services go on writing and reading.

**Why:** INFRA-7055 takes Envoy off today's servers. The log and the eight stores beside it still stand there, and every program uses them. This is part 2 of its order: the command. The link between the servers, which the deployment makes, comes in its own pull request.

**Change:**
- `envoy-infra log-move copy` makes a live copy of each store on the new servers, which no program notices. `compare` compares every message of both sides, on each of the new servers.
- `envoy-infra log-move switch` holds the old stores, makes the copies the stores, sets every reader to its place once it has read what its store holds for it, turns the log's name and ends the connections to the old servers. Senders are refused for some seconds and send again.
- At the end of a switch the command asks for a restart of the new servers, one by one. Until then a message that is sent again under an id from before the switch is stored twice, because a cluster's mirrors do not note ids.
- A switch that fails, or that takes longer than a minute, goes back by itself. `back` goes back by hand, until a new store has taken a message, also where that store is held again. Where one takes a message only while the old stores open, `back` does the rest, keeps that store, names the message and fails. Both watch the stores that they opened for five seconds, and open again one that a late request held.
- A write can be on its way for so long that the old servers store it after the hold. The switch waits eleven seconds for these, since no program that keeps running waits longer than ten seconds for its answer. It looks once more at its end and names each message that only the old servers have. Its sender had given up by then, and nearly all of them send again, so this is no failure. The guide names the three that do not.
- The stream of CI events does not go over. So the switch waits until ClickHouse's reader `clickhouse-ci` has read and acknowledged all of it, before it holds the first store. Where that takes longer than the limit, the switch goes back, and where the reader is more than a thousand messages behind, it does not begin.
- The exit code says whether to start the command again: 0 is done, 1 is refused or gone back, and 3 is a `switch` or a way back that did not end. A wrong flag ends with 1 too, so 2 is a crash alone. Whatever runs the command starts it again after every code but 0 and 1.
- The switch deletes from the copy what the old store does not have any more: a thousand messages at most, each subject only after the old store's leader has said that it has none of it. Where there are more, the switch changes nothing and asks for a new copy of that store.
- On the new servers the log takes batches, and nobody can delete or purge a message of it. The switch sets both, once its own last deletion is done.
- A command that died is started again, by hand or by its Job. It reads in the stores' metadata how far the last one came, and from which number on a new store's messages are its own. A `switch` that died on its own way back ends that first, so no store stays held.
- Where the servers refuse the command's login a right, the command ends and names the login and the right. Before the first change nothing has happened then, and in the middle the switch goes back by itself.
- `switch` and `back` turn the log's name for every program. So `--stores` leaves out no store for them that the old servers have.
- `envoy-infra topology apply` leaves a store that the move has in hand as it is, and says so.
- The guide names the two alerts that a switch can set off: one on a full store, and one on a gap in Dispatch's CI events, since Dispatch takes their moved copies for a new stream, once.

**Proven by:** live tests on two clusters of three servers each, with a link between them, while programs write to the log and to each store beside it and read from them:
- `TestALogMovesWhileProgramsWriteAndRead`: copy, compare and switch. Each stored message is on the new servers once, each reader gets each message, and each key has its newest value.
- `TestASwitchGoesOnAfterADeathAt…` and `TestTheWayBackGoesOnAfterADeathAt…`: the command dies after each of its changes in turn. Started again it ends the switch or goes back, and no message is lost.
- `TestAMessageSentAgainAfterTheRestartIsStoredOnce`: two ids from the old log, one from before the copy and one from after it, are sent again once the new servers were restarted one by one, with each of the three as leader in turn. Each answer names the old number and a duplicate. Without the restart the same test fails: the message gets a new number.
- `TestTheOldServersSendTheProgramsAway`: the command ends the programs' connections to the old servers, and leaves its own two and those of agents alone.
- `TestARefusedRightIsNamed` and `TestAListenerThatDoesNotStartIsNamed`: the command says what it waits for in vain. Before the repair, the first of them waited until its time was up and said only "context deadline exceeded".
- `TestASwitchEndsAWayBackThatDied`: the command dies after each change of the way back, and `switch` is started instead of `back`. The programs write to the old servers again, and the webhook listener runs.
- `TestAReaderThatOnlySeemsToHaveReadEverythingIsWaitedFor`: a server that is behind says of a reader that nothing is left to read. Without the rule for this, the switch goes on and the reader never gets those messages.
- `TestAMessageOnANewStoreThatIsHeldStays`: a new store took a message and is held again, and the old one took as many or more. Neither `back` nor `switch` nor `copy` deletes it, and each says what to do. `copy --again` then makes the copy anew.
- `TestAMessageThatTheOldServersStoreLateIsNamed`: a message of the log and a value of a key, stored on the old servers after the last look. The switch ends well and names both, and nothing else.
- `TestTheEventsAreReadToTheirEndFirst`: no old store is held before the reader of the events has acknowledged the last one. Where nobody reads, the switch goes back and says where the reader stands.
- `TestAQuietReaderThatStartsByTimeGoesOver`: a reader that starts at a time, whose last message has left the log. The switch goes through, and the reader gets each message once.
- `TestAPurgeThatArrivesLateDeletesNothingNew` and `TestASubjectThatIsOnNoPageStays`: a purge that a server carries out after the switch, and a subject that is missing from the old servers' list.
- `TestAStoreThatOpensLate`: a new store opens, and in one case takes a message, only while the way back opens the old ones. The way back ends, keeps that store and names the message.
- `TestAHoldThatArrivesLateIsTakenBack` and `TestASwitchThatTakesTooLongGoesBack`: a request that arrives after the command has looked, and the limit.
- `TestAMirrorWithManyDeletedMessagesIsMadeAnew`: more than a thousand messages of the log are deleted after the copy. The switch refuses before it changes anything, and goes through once the copy is made anew.
- Every one of these scenes has a message of the log, and a key of a bucket, that is deleted between the copy and the switch.
- `TestTheOldLeaderDiesInTheWait`: the server that leads the old log dies in the middle.
- `TestTheCommandMovesTheDeclaredStores`: the command line itself, with the nine declared stores.

**Not proven:**
- No run on staging yet. The tests' Kubernetes is a fake one, so the Deployment, its annotation and the Service have not been changed by this command on a cluster.
- The tests sign in with passwords. One platform token for both sets of servers is not tried.
- A write that really takes longer than eleven seconds. The test stores its message by opening the old store for a moment.
- Dispatch itself during a switch. By its code it writes down one gap, `stream_recreated`, and its reader goes on where it stood.
- The size of production's log. INFRA-7052's trial had that size, with a tool of its own that takes the same steps.

## Contract change census

| Contract | Producers | Readers | What a reader needs to change |
| --- | --- | --- | --- |
| The metadata key `envoy_log_move` of a store | `infra/logmove` | `internal/topology` (`apply`, `check`), in `envoy-infra` and in the services that apply their own stores | Done here. An earlier release of the topology run would open a held store, so the release with this change has to run before a move |
| The annotation `envoy-infra-log-move/pods` of the listener's Deployment: how many pods it had before the switch stopped it | `infra/logmove` | `infra/logmove` alone | nothing |
| The exit codes of `envoy-infra log-move` | `infra/logmove` | the Job of INFRA-5865 in agent-infra, not merged yet | Done there: it starts the command again after every code but 0 and 1 |
| The grants `natsgrant.LogMoveSource` and `natsgrant.LogMoveTarget` | `natsgrant/log_move.go` | nobody yet: the accounts of INFRA-9024 take them | The source's login also needs `CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci` and `STREAM.INFO.ENVOY_CI_EVENTS`. #23500 adds both |

Searches over the whole repository: `git grep` for `RecoveryMetadataPrefix`, `heldConfig` and `compareStream`.

Rollout: nothing runs the command until the deployment has the link and the accounts.

## Verification

- On the build cluster, `//:gazelle_test`, `logmove_test` with `logmove_deaths_test`, `logmove_natslive_test`, `envoy-infra_test`, `textcheck_test` and `go_vet_linux_tag_sets`: 9 of 9 passed at `94665addfeff` (run `20270102T131332Z-94665addfeff-1281`). The one commit after it makes the wait after the hold eleven seconds instead of six, and changes texts. After that comes a merge of `main`, which met this change in `packages/envoy/ARCHITECTURE.md` alone.
- The command's own scene with the real wait, at the head, with the nine stores as `main` declares them now: the new stores are ready 12.5 seconds after the switch began to stop the listener.
- At the earlier head `43f59389f2e9`, 13 of 13 passed, among them the tests of `internal/topology` and `natsgrant`, which no later commit changes.
- Controls for the newest repairs, each run against the code without the repair. With the old comparison of last numbers, all five cases of `TestAMessageOnANewStoreThatIsHeldStays` fail. Without the wait for the events' reader, `TestTheEventsAreReadToTheirEndFirst` fails, since the old stores are held before any event was read. With the code from before the late purge and the quiet reader were repaired, their tests fail with no value under the key, and with "invalid reset: below start time".
- Controls. Where the log's terms against deleting stand from the copy's start, `TestALogMovesWhileProgramsWriteAndRead` fails with "the switch went back: … stream purge not permitted". Where a reader counts as finished by its server's count alone, `TestAReaderThatOnlySeemsToHaveReadEverythingIsWaitedFor` fails, since the reader never gets its messages.

Checks: `dispatch results --issue INFRA-7055` at f03af2ab4be93fa2f0cc54424a57146f51437c69

Chain: none.

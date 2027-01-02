# The listener's test data

## dispatch-frames.json, dispatch-outbox-frames.json, dispatch-role-sends.json and dispatch-kept-copies

The listener's tests import no package of Dispatch, so the frames, events and requests that Dispatch makes of the listener come from the three files and the directory named above, which Dispatch's own tests write.
<<<<<<< HEAD
`dispatch-frames.json` holds, as Dispatch's types write them, frames and events, the actors that a test puts in a frame, and one payload of each type of an event's payload, with each member that can name a session filled in; `payload_types` names the type that each type of event has.
It also holds the message of the copy Dispatch queues for a session no store holds, the Search copy and the deliberate copy it queues for one as frames, and the requests Dispatch's envoy client makes of the listener, a Search send from a Dispatch whose gate is on and from one whose gate is off among them.
=======
The tests of `internal/beside`, `internal/catchup/copies`, `internal/roleservice/server`, `internal/visible` and `rolescenarios` read `dispatch-frames.json` too.
It holds, as Dispatch's types write them, frames and events, the actors that a test puts in a frame, and one payload of each type of an event's payload, with each member that can name a session filled in; `payload_types` names the type that each type of event has.
`fields` names each JSON key of an event and of a message's payload, with its empty value.
It also holds the message of the copy Dispatch queues for a session no store holds, and the requests Dispatch's envoy client makes of the listener.
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
`TestTheListenersDispatchFramesAreWhatDispatchWrites` (`internal/dispatch/envoy/listener_fixtures_test.go`) writes it, and fails once the types or the client write otherwise.
That test fills in the envelope of a frame on an event's route itself, with the event's type as its summary and no `in_reply_to`, so a change of what the outbox puts there does not fail it.
A frame whose name ends in `, its text left out` is the small copy that Dispatch stores of a frame too large to keep whole (`model.StandInFrame`).
`TestPublicTaskWakeSubscriptionConcealsThePrivateActor` and `TestASessionReceivesAReasonOnlyWithAccessToTheIssueItWasGivenOn` (`internal/dispatch/api/tests/sight/private_project_rig_test.go`) compare the event of each frame that the listener's tests of those names read with the event the running Dispatch publishes, without the ids and times that differ on each run.
`dispatch-outbox-frames.json` holds the frames of the tests that read more of the envelope than that: its `in_reply_to`, its `source_session`, or the words that the outbox puts in its summary.
`TestTheListenersOutboxFramesAreWhatTheOutboxWrites` (`internal/dispatch/outbox/routed_copy_hooks_test.go`) writes it with the outbox's own `Envelope`, and fails once the outbox writes otherwise.
The two files hold no frame of the same name: `dispatchFrame` reads both and refuses one.
`dispatch-kept-copies` holds one file for each test or subtest of `internal/dispatch/outbox/listener_kept_copies_test.go` that keeps copies, named after it with each `/` written as `.`: the copies Dispatch's outbox kept on a role's kept lane, handed to the role's holder, or placed with an issue's architect, with each database id, uuid and moment written as a fixed one.
The tests of the same name in `dispatch_kept_role_test.go`, `dispatch_kept_second_mention_test.go`, `dispatch_recipient_metadata_test.go`, `dispatch_kept_expiry_retention_test.go`, `controller_architect_return_test.go` and `message_id_paths_test.go` deliver those copies.
`TestPublishOrderDeliveryModelReplaysRealListenerKeptDrain` (`publish_order_delivery_model_test.go`) delivers the two copies of `TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote` too.
Each of the outbox's tests compares the bytes of its file with what it writes, so leave those files as `-update` writes them.
`TestEachKeptCopiesFileIsWrittenByATestOfThisPackage` fails on a file that no test of its list `writers` writes: add the test that writes it to the list, or, if that test is gone, delete the file with the listener's test that reads it.
`dispatch-role-sends.json` holds, by the name of each row of `TestThePassTakesEachRequestOfDispatchsSender` (`dispatch_role_sender_test.go`), the request that Dispatch's sender makes of the role service, which hands it to a listener.
`TestTheListenersRoleSendsAreWhatDispatchWrites` (`internal/dispatch/envoy/listener_role_sends_test.go`) writes it, and fails once the sender writes otherwise.
The tests of the other three files compare values, not bytes, so the formatter may lay those files out.
The commands, from `packages/envoy`, the second with a `DISPATCH_TEST_DATABASE_URL` of a Postgres server, then the formatter from the repository root:

```sh
go test -count=1 -run '^(TestTheListenersDispatchFramesAreWhatDispatchWrites|TestTheListenersRoleSendsAreWhatDispatchWrites)$' ./internal/dispatch/envoy/ -update
go test -tags testhooks -count=1 -run '^(TestTheListenersOutboxFramesAreWhatTheOutboxWrites|TestAnEventDispatchRoutedToAnUnheldRoleReachesTheRolesNextHolder|TestAKeptRoleSendsOnlyItsAddressedAnswerToAController|TestAKeptRoleRechecksControllerStatusBetweenForwards|TestNamedAnswerKeepsRefusedExpiryAfterSourceRetention|TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey|TestAKeptCopyReachingASecondMentionedHolderCarriesItsOwnMentionsKey|TestKeptRoleForwardsExposeOnlyTheReadersMentionKey|TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote|TestAStaleArchitectCopyReturnsToTheNextEligibleArchitect|TestASoleArchitectReceivesAReturnedCopyAfterRegainingScope|TestAReturnedArchitectCopyStaysWithheldWhenOldScopeReturns|TestTheActualOutboxAndKeyedListenerShareKeepAndForwardSequences|TestARealKeylessListenerExpiryMakesTheKeyedOutboxKeepTheEventAgain)$' ./internal/dispatch/outbox/ -update
bunx --package @biomejs/biome@2.5.15 biome format --write packages/envoy/cmd/listener/testdata/dispatch-frames.json packages/envoy/cmd/listener/testdata/dispatch-outbox-frames.json packages/envoy/cmd/listener/testdata/dispatch-role-sends.json
```

## send-maybe-stored-answers.json and stalled-session-read-answer.json

These hold the listener's own answers that Dispatch's tests read: the send route's 503 for a send whose publish went out and was never acknowledged, and for one that sent nothing (`TestASendWhosePublishWasNeverAcknowledgedIsReadAsMaybeStored`), and the registry route's answer to a read of a session whose record the session bucket cannot give (`TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer`).
A send's error is cut to the listener's own prefix, which names what went wrong; the stalled read's error is kept whole, with the session's id in it written as `ses_fixture_target`.
The stalled read's answer also says how long the listener waited for the bucket before it gave that answer, which Dispatch's test holds under Dispatch's own windows.
`TestASendWhosePublishWasNeverAcknowledgedIsReadAsMaybeStored` compares the whole of `send-maybe-stored-answers.json` with the answers of its rows, so a row whose subtest is gone fails it, and `-update` writes the file only when both subtests ran.
Each test fails once the listener answers otherwise, and writes its file again with `-update`, from `packages/envoy`, then the formatter from the repository root:

```sh
go test -count=1 -run '^(TestASendWhosePublishWasNeverAcknowledgedIsReadAsMaybeStored|TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer)$' ./cmd/listener/ -update
bunx --package @biomejs/biome@2.5.15 biome format --write packages/envoy/cmd/listener/testdata/send-maybe-stored-answers.json packages/envoy/cmd/listener/testdata/stalled-session-read-answer.json
```

## search-send-gate-off-answer.json and search-send-claimed-answer.json

These hold the listener's answers to Dispatch's recorded Search sends (`a Search send` and `a Search send from a Dispatch whose gate is off` in `dispatch-frames.json`): the send route's 503 with the code `controller_delivery_unavailable` to a Search from a Dispatch whose gate is off, at a listener whose gate is off (`TestSearchIntakeHandoverChecksSuccessor/gate_off_live`), and its 409 with the code `search_intake_controller` to a Search whose held write met a controller claim (`TestSearchIntakeLiveSendStopsAtControllerClaim`).
The event id in the 503's error is written as `fixture-event`.
Dispatch's tests of the same names (`internal/dispatch/api/tests/delivery/search_intake_handover_test.go`) give these answers to Dispatch; `TestSearchIntakeRetainsAnUnconfirmedStoreAfterControllerClaim` there gives it the `maybe_stored` row of `send-maybe-stored-answers.json`.
Each listener test fails once the listener answers otherwise, and writes its file again with `-update`, from `packages/envoy`, then the formatter from the repository root:

```sh
go test -count=1 -run '^(TestSearchIntakeHandoverChecksSuccessor|TestSearchIntakeLiveSendStopsAtControllerClaim)$' ./cmd/listener/ -update
bunx --package @biomejs/biome@2.5.15 biome format --write packages/envoy/cmd/listener/testdata/search-send-gate-off-answer.json packages/envoy/cmd/listener/testdata/search-send-claimed-answer.json
```

## client-exchanges

Each file holds the requests that Dispatch's client makes of the listener in one test, in their order, with the listener's own answers.
The three tests of `listener_client_contract_test.go` whose names start with `TestTheListenersClients` make those requests of the real routes with `listenerclient`, which Dispatch's client is built on, and compare the whole file with the answers.
A time, an epoch and a claim's revision differ in each run, so the file has 1 for each.
Dispatch's tests of the same names (`internal/dispatch/envoy/listener_client_contract_test.go`) give the answers to Dispatch's client, and fail for a request that is not the next one in the file.
To write the files again, from `packages/envoy`, then the formatter from the repository root:

```sh
go test $(scripts/nats-server-stamp.sh) -count=1 -run '^TestTheListenersClients' ./cmd/listener/ -update
bunx --package @biomejs/biome@2.5.15 biome format --write packages/envoy/cmd/listener/testdata/client-exchanges
```

## The recipient count's cost

`BenchmarkRecipientCountsOnBroadTopics` (`recipients_bench_test.go`) times `recipientCounts` on the topics of `broadTopics`, which 50 live sessions follow, beside 20,000 or 200,000 remembered sessions that stopped a day ago and follow neither topic, with the interest rows on 1 or 50 machines.
The count's work grows with the followers of the topic, and not with the remembered sessions that do not follow it, nor with the machines.
The bound is that, at the head, the median at 200000 sessions is at most 1.25 times the median at 20000 at each machine count, and the median at 50 machines is at most 1.25 times the median at 1 machine at each size.

One Kubernetes Job of 4 CPUs (request equal to limit) under gVisor, on Spot nodes, ran four arms, each from its own copy of a tree:

- the baseline, main at `6ca92815b54f911aedaa2c14521377f41a752a48` with this tree's `recipients_bench_test.go` copied in;

- the head, `b9f6f993afd6d7870110985c69d95af9e0473077`, whose count code this tree holds unchanged;

- a copy of the head whose count walks every record of the known-session copy in place of the topic index (`internal/session/known.go`);

- a copy of the head whose interest index walks the tree of each machine in turn (`internal/store/subject_index.go`).

Every arm ran the benchmark file with SHA-256 `b3a9255685ee7a0a8da731db0e7911694cb58939efc567a0e118655672ef7c81`, which is the file this tree holds.
The image was `golang:1.27.3-bookworm`, the CPU `Intel(R) Xeon(R) CPU @ 2.20GHz`, with `GOMAXPROCS=4` and `GOFLAGS=-p=2`; the sub-benchmarks' suffix was `-4`.
The Job ran 15 rounds, and each round ran the four arms once, in the order above, each with this command from that arm's `packages/envoy`:

```sh
go test -run '^$' -bench '^BenchmarkRecipientCountsOnBroadTopics$' -benchmem -count=1 -timeout 60m ./cmd/listener/
```

The Job wrote that schedule down before its first timed run.
Before and after each run it compared every file of the arm's copy, and the benchmark file's hash, with the tree the copy was made from; every comparison matched, and each control's copy differed from the head in its one file alone.
All 60 runs exited 0, and each gave one reading of each sub-benchmark.
The head and the machine-tree control made 79,9xx B/op in 540 allocations; the baseline made 230,8xx B/op in 3,154.
Each row gives the 15 `ns/op` readings in round order and their median:

| Arm | Sub-benchmark | ns/op, rounds 1 to 15 | Median |
| --- | --- | --- | --- |
| Baseline | `remembered=20000/machines=1` | 500530, 601302, 652090, 570223, 520225, 526243, 523460, 716873, 561385, 577255, 581526, 549718, 541109, 516881, 536223 | 549718 |
| Baseline | `remembered=20000/machines=50` | 574680, 644490, 660735, 743755, 583265, 587294, 590778, 850374, 614711, 689232, 616942, 582538, 570668, 573014, 552787 | 590778 |
| Baseline | `remembered=200000/machines=1` | 544456, 679581, 654633, 601936, 551709, 585457, 607786, 683709, 626417, 601500, 595584, 604039, 478160, 540156, 562930 | 601500 |
| Baseline | `remembered=200000/machines=50` | 529188, 592110, 679579, 630680, 542278, 562247, 594951, 622160, 756626, 684681, 545333, 521518, 533135, 555430, 557101 | 562247 |
| Head | `remembered=20000/machines=1` | 162477, 182456, 199740, 164471, 156643, 169834, 170575, 218296, 230329, 295585, 211352, 167795, 169832, 158679, 160291 | 169834 |
| Head | `remembered=20000/machines=50` | 167166, 196853, 178967, 165396, 162473, 174793, 171692, 216160, 220303, 246054, 203272, 172744, 165096, 165113, 162842 | 172744 |
| Head | `remembered=200000/machines=1` | 290120, 176856, 200478, 159448, 163618, 170665, 166895, 190193, 181454, 227518, 202264, 161446, 160504, 159429, 167672 | 170665 |
| Head | `remembered=200000/machines=50` | 154800, 181472, 175919, 163221, 150797, 158655, 155246, 194742, 180984, 197444, 289806, 154899, 164291, 157122, 165268 | 164291 |
| Walk every known-session record | `remembered=20000/machines=1` | 68003847, 91238328, 96623734, 70908795, 69656265, 79572972, 75849783, 94474280, 84408335, 84092616, 83286430, 80872353, 72848739, 73391122, 68175525 | 79572972 |
| Walk every known-session record | `remembered=20000/machines=50` | 80126004, 94111920, 106101046, 72872590, 72927320, 70261928, 76993721, 101062638, 82569913, 94153343, 85555354, 81477182, 75217683, 81521431, 77794527 | 81477182 |
| Walk every known-session record | `remembered=200000/machines=1` | 1039831959, 1051593822, 1355465381, 948128716, 845753818, 907482810, 874163434, 1134851083, 1133633294, 1128944098, 1205969562, 921099266, 849363674, 904176886, 856945222 | 948128716 |
| Walk every known-session record | `remembered=200000/machines=50` | 1042055734, 1151725318, 1219304525, 909384573, 915624941, 1025290993, 983442008, 1096193045, 1731262450, 1112322579, 1160905610, 928305354, 879089604, 862631437, 917791971 | 1025290993 |
| Walk each machine's tree | `remembered=20000/machines=1` | 247024, 173755, 193614, 166336, 168827, 173615, 175011, 192881, 205965, 179567, 177745, 159780, 159585, 161469, 167316 | 173755 |
| Walk each machine's tree | `remembered=20000/machines=50` | 315710, 226100, 264254, 219752, 203656, 221239, 335322, 249501, 251193, 223621, 226467, 214700, 211343, 209971, 218181 | 223621 |
| Walk each machine's tree | `remembered=200000/machines=1` | 211047, 176214, 174507, 172333, 150614, 157722, 190090, 182138, 190567, 184500, 327317, 159101, 151386, 162620, 167348 | 174507 |
| Walk each machine's tree | `remembered=200000/machines=50` | 239443, 231596, 250062, 199431, 205058, 198736, 231453, 227168, 215682, 244129, 230625, 199604, 200832, 201274, 219324 | 219324 |

The ratios below divide medians:

| Arm | 200000 / 20000, 1 machine | 200000 / 20000, 50 machines | 50 / 1 machines, 20000 sessions | 50 / 1 machines, 200000 sessions |
| --- | --- | --- | --- | --- |
| Baseline | 1.094 | 0.952 | 1.075 | 0.935 |
| Head | 1.005 | 0.951 | 1.017 | 0.963 |
| Walk every known-session record | 11.915 | 12.584 | 1.024 | 1.081 |
| Walk each machine's tree | 1.004 | 0.981 | 1.287 | 1.257 |

The head's four ratios are at most 1.25.
The baseline is a reading, not a pass condition.
The control that walks every known-session record grows by more than 5 at both machine counts, and the control that walks each machine's tree exceeds 1.25 at both sizes: each fails the bound it is meant to test.

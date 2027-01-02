# The listener's test data

## dispatch-frames.json, dispatch-outbox-frames.json, dispatch-role-sends.json and dispatch-kept-copies

These three files and this directory hold the frames, events and requests that Dispatch makes, and Dispatch's own tests write them.
No test of the listener reads them.
The tests of `internal/beside`, `internal/catchup/copies`, `internal/roleservice/server`, `internal/visible` and `rolescenarios` read `dispatch-frames.json`.
It holds, as Dispatch's types write them, frames and events, the actors that a test puts in a frame, and one payload of each type of an event's payload, with each member that can name a session filled in; `payload_types` names the type that each type of event has.
`fields` names each JSON key of an event and of a message's payload, with its empty value.
It also holds the message of the copy Dispatch queues for a session no store holds, and the requests Dispatch's envoy client makes of the listener.
`TestTheListenersDispatchFramesAreWhatDispatchWrites` (`internal/dispatch/envoy/listener_fixtures_test.go`) writes it, and fails once the types or the client write otherwise.
That test fills in the envelope of a frame on an event's route itself, with the event's type as its summary and no `in_reply_to`, so a change of what the outbox puts there does not fail it.
A frame whose name ends in `, its text left out` is the small copy that Dispatch stores of a frame too large to keep whole (`model.StandInFrame`).
`TestPublicTaskWakeSubscriptionConcealsThePrivateActor` and `TestASessionReceivesAReasonOnlyWithAccessToTheIssueItWasGivenOn` (`internal/dispatch/api/tests/sight/private_project_rig_test.go`) compare the event of each frame of their names with the event the running Dispatch publishes, without the ids and times that differ on each run.
`dispatch-outbox-frames.json` holds the frames of the tests that read more of the envelope than that: its `in_reply_to`, its `source_session`, or the words that the outbox puts in its summary.
`TestTheListenersOutboxFramesAreWhatTheOutboxWrites` (`internal/dispatch/outbox/routed_copy_hooks_test.go`) writes it with the outbox's own `Envelope`, and fails once the outbox writes otherwise.
`dispatch-kept-copies` holds one file for each test or subtest of `internal/dispatch/outbox/listener_kept_copies_test.go` that keeps copies, named after it with each `/` written as `.`: the copies Dispatch's outbox kept on a role's kept lane or handed to the role's holder, with each database id, uuid and moment written as a fixed one.
Each of the outbox's tests compares the bytes of its file with what it writes, so leave those files as `-update` writes them.
`TestEachKeptCopiesFileIsWrittenByATestOfThisPackage` fails on a file that no test of its list `writers` writes: add the test that writes it to the list, or, if that test is gone, delete the file.
`dispatch-role-sends.json` holds, by name, the requests that Dispatch's sender makes of the role service.
`TestTheListenersRoleSendsAreWhatDispatchWrites` (`internal/dispatch/envoy/listener_role_sends_test.go`) writes it, and fails once the sender writes otherwise.
The tests of the three files compare values, not bytes, so the formatter may lay those files out.
The commands, from `packages/envoy`, the second with a `DISPATCH_TEST_DATABASE_URL` of a Postgres server, then the formatter from the repository root:

```sh
go test -count=1 -run '^(TestTheListenersDispatchFramesAreWhatDispatchWrites|TestTheListenersRoleSendsAreWhatDispatchWrites)$' ./internal/dispatch/envoy/ -update
go test -tags testhooks -count=1 -run '^(TestTheListenersOutboxFramesAreWhatTheOutboxWrites|TestAnEventDispatchRoutedToAnUnheldRoleReachesTheRolesNextHolder|TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey|TestAKeptCopyReachingASecondMentionedHolderCarriesItsOwnMentionsKey|TestKeptRoleForwardsExposeOnlyTheReadersMentionKey|TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote|TestTheActualOutboxAndKeyedListenerShareKeepAndForwardSequences|TestARealKeylessListenerExpiryMakesTheKeyedOutboxKeepTheEventAgain)$' ./internal/dispatch/outbox/ -update
bunx --package @biomejs/biome@2.5.15 biome format --write packages/envoy/cmd/listener/testdata/dispatch-frames.json packages/envoy/cmd/listener/testdata/dispatch-outbox-frames.json packages/envoy/cmd/listener/testdata/dispatch-role-sends.json
```

## legion-daemon-writes.json

It holds the writes that the Legion daemon makes of the registry routes.
`TestTheMirrorsWritesAreTheOnesTheFixtureHolds` (`packages/daemon/internal/agenthistory/listener_contract_test.go`) fails once the daemon writes otherwise, and `TestTheLegionDaemonsRegistryWritesAreTakenByTheRealMux` (`legion_daemon_contract_test.go`) gives each write to the listener's real routes.

## send-maybe-stored-answers.json, stalled-session-read-answer.json and client-exchanges

These hold answers of the listener's retired routes, which Dispatch's tests of its client still read.
No test writes them.
`send-maybe-stored-answers.json` holds the send route's 503 for a send whose publish went out and was never acknowledged, and for one that sent nothing.
`stalled-session-read-answer.json` holds the registry route's answer to a read of a session whose record the session bucket cannot give, with the session's id in it written as `ses_fixture_target`.
Each file of `client-exchanges` holds the requests that Dispatch's client makes of the listener in one test, in their order, with the listener's answers; a time, an epoch and a claim's revision differ in each run, so the file has 1 for each.
The tests of `internal/dispatch/envoy/listener_client_contract_test.go` give the answers to Dispatch's client, and fail for a request that is not the next one in the file.

**Outcome:** the Legion daemon stores its state messages and its worker messages in Envoy's stream itself, so they no longer depend on the listener's publish route.

**Why:** INFRA-8593 deletes that route. The state lane is one of the calls INFRA-8524 names. The worker lane is another user of the same route, and the issue timeline reads it. The read and the stop of a session follow in a second pull request, because they wait for calls that part 1 adds.

**Change:**

- The daemon publishes `notifications.legion.<token>.state` and `.worker` over its own NATS connection (`publish.Publisher.Stored`) and waits for the stream's answer.
- A message that is sent again is stored once. The first claim of an outbox row writes a nonce into the new column `outbox.publish_nonce`, and the message's id ends in it. A state message's id also names its last event, because a later release can cut the same rows at another place.
- Only where the daemon's NATS login may not publish to a lane does the message go by the listener's route, with one `lane-not-stored` alert for each lane. The daemon tries the stream again with its next login, and every 15 minutes.
- A message that is too large ends its row with one alert, as the route's `413` does today, and the lane goes on with its next message. Dispatch repairs the loss of a state message by reading the whole state again.
- A message whose subject the stream does not capture stays queued, with one alert.
- Any other failure, a missing connection included, keeps the row and never uses the route, since the stream can hold the message already.

**Proven by:** the tests below, against a real NATS server and PostgreSQL, at `@HEAD@`. The daemon's whole suite: @SUITE@ (`builds/@SUITEJOB@`). The tests of the packages `record`, `store`, `notify`, `intake` and `publish`, the store check, Gazelle and the changelog: @REST@ (`builds/@RESTJOB@`).

- `TestAStateAndAWorkerRowAreStoredInTheStreamWithoutTheRoute`: both messages are in the stream, and the route got neither.
- `TestALaneRowSentAgainAfterItsFinishWasLostIsStoredOnce`: a row sent twice is one message.
- `TestALaneOutsideTheLoginsGrantGoesByTheRouteUntilTheServerTakesIt`: the fallback, its one alert, and the way back to the stream.
- `TestAStateRowSentAgainWithMoreRowsIsStoredAgain`: a state row that is sent again with more rows of its transaction is a second message, so no row is lost. Without the last row's number in the id it fails.
- `TestALaneMessageThatIsTooLargeEndsItsRowAndTheLaneGoesOn`: a message that is too large holds back neither lane. Without the rule it fails.
- `TestALaneMessageThatTheStreamDoesNotCaptureStaysQueued` and `TestALaneRowWaitsForTheConnectionAndEndsOnlyWhenNoAttemptCanStoreIt`: the other failures.
- `TestAStateOrWorkerRowKeepsTheNonceOfItsFirstClaim`: the nonce. Without the `coalesce` in the claim it fails.
- `TestABootedDaemonPublishesItsBootEventFirst`: a whole daemon, whose boot event is the first message on its state lane in the stream.
- `TestABootedDaemonTakesTheScopedIntakeAcrossAReconnect` and `TestNoDaemonHearsAReportOfAFailedRoleMessage`: a daemon with exactly the rights of its real login, which #22220 widened, and the NATS server refuses it nothing.

**Not proven:** no run against a production hub. Until the release with #22220 runs on the auth servers, every daemon uses the route as it does today, and raises one alert per lane at each start.

## Contract change census

The message's form does not change: the same subjects, the same envelope fields, and the same `dedupe_key` (`legion-outbox:<row>:<created at>`). What changes is who writes it to the stream, and its `Nats-Msg-Id`.

| Producer or reader | What it needs |
| --- | --- |
| The daemon's outbox (`publishLane` in `packages/daemon/internal/daemon/lane_publish.go`), the only producer of both lanes | This change |
| The listener's publish route | Nothing. It stays as the fallback until INFRA-8593. |
| Dispatch's reader of the state lane (`packages/envoy/internal/dispatch/legion/`) | Nothing. It takes only events above its position, so a message that arrives by both ways counts once. |
| The event store's reader of both lanes (`packages/envoy/internal/bus/clickhouse_durable.go`) | Nothing. It keeps one row for each `dedupe_key`. |
| The daemon's NATS login (`natsgrant.Daemon()`) | Nothing more. #22220 gave it the publish right to both lanes. |
| The staging exercise `scripts/e2e/agent-restart.sh`, which records what the daemon sends by the listener's routes | Nothing. It leaves worker events out of what it judges. It says UNKNOWN when it recorded no message that names the issue, and the messages to roles still go by that route. Not run with this change. |

Searches: `StateTopic`, `WorkerTopic`, `notifications.legion.` with `.state` or `.worker`, and `messages/publish` in `packages/daemon`, `packages/envoy` and `scripts/e2e`.

**Order of the rollout:** any. With the daemon first, it uses the route and raises the alert until the auth servers run #22220. With the auth servers first, nothing changes until the daemon's release.

**Migration:** `20270102034509_outbox_publish_nonce` adds one column that may be null to `outbox`, and to the two tables that keep removed outbox rows. The release before names each column that it reads and writes, so it runs on the new schema. The way back is in the migration's file.

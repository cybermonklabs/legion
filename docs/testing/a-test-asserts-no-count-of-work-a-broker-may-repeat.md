# A test asserts no count of work a broker may repeat

A message broker that gives at-least-once delivery may hand one message to a handler twice.
NATS JetStream is this repository's broker.
Four facts decide when it hands one over a second time.
The comment on `ConsumerSpec.HandlerLimit` (`packages/daemon/internal/intake/consume.go`) is where the mechanism is written whole, with the measurement behind each part.

- The intake consumer asks for one message at a time, so no pull is outstanding while a handler runs and nothing reaches the consumer then.

- The progress keeper prevents a second delivery while each of its reports reaches the server
  before the acknowledgement window lapses: each such report starts the window again.

- A late signal lets the message fall due again.
  A late report lets it fall due while the handler still runs.
  A late acknowledgement, which goes out only after the handler returns, lets it fall due after that return.

- A message that fell due is delivered again, and that redelivery races the acknowledgement or nak the handler's return sends.
  Either side can win.
  Each measurement is of one condition: with the progress keeper removed, the redelivery reached the consumer in 12 runs of 20;
  with a handler step that ignored its cancelled context and held the message past the window, the redelivery won all 15 runs on an idle machine and lost to the nak only under load.
  Neither is the rate under a keeper whose reports arrive in time, nor under a cut whose step honours its cancelled context while its reports and its nak all reach the server inside the window:
  the message then never falls due, and the nak alone decides when it comes back.
  A nak the server works first resets the redelivery timer, so the event comes one nak delay later instead.

Every counter a handling moves then moves a second time: a statement counter, a request counter, a call counter in a fake.
That second move is the broker's business and no part of what the code promises, so a test asserts no exact count of such work.
Assert the effect the handler leaves behind instead: the record written, the fact applied once, the row a repeated handling does not add.
A repeat is then invisible to the test, because the handler's effect is the same either way.

Two kinds of row keep an exact count.

- A count is sound behind a window far above the handler's own work and above the trip its acknowledgement makes.
  The window is a hang guard then, and not a bet on timing:
  a redelivery the count would see needs the whole window to pass before that acknowledgement reaches the server.
  `TestAnEventTheDaemonCannotActOnIsAcknowledgedWithNoTransaction` (`packages/daemon/internal/intake/no_transaction_test.go`) sets `spec.AckWait` to `testwait.Remaining(t)`, `testwait.DefaultSpan` or what is left of the test binary's deadline less `testwait.Margin()` where that is sooner, over a handler whose own work is about `consumerSpec`'s 200 ms on a loaded runner.
  The margin is what this carve-out rests on:
  that work, and the acknowledgement's trip to the server, which the campaign of dispatch://INFRA-1113 measured at 516.8 ms at its largest, come to about 717 ms together, far below the window.
  The window is testwait's span rather than a short bound of the test's own, because the same window bounds the handler's store reads, and a short one, a minute say, cuts a read of 61 s and lets the machine decide the count.
  The progress keeper is no part of it.
  Its period is a third of the window (`spec.AckWait/3` in `consume.go`) and that handler acknowledges in about 200 ms, so the keeper never reports for that message at all.
  The carve-out ends where the margin closes, and a reader finds that out by measuring the handler's work and the acknowledgement's trip again, not by reading this sentence.

- A row whose subject is the broker's own delivery behaviour must count deliveries, because the count is what it proves.
  Such a row needs a window above the measured distribution of the first report of the progress keeper, the goroutine that reports a running handler in progress so that the server does not make its message due again.
  A window above the handler's own work is not enough.
  Until the keeper has reported once, the window alone stands between the held message and the server making it due again, and the count sees whatever repeat follows.
  `TestAFactHeldPastItsAcknowledgementWindowIsDeliveredOnceAndPreparedOnce` and its control `TestAFactHeldPastItsAcknowledgementWindowIsDeliveredTwiceWithNoProgressSignal` (`packages/daemon/internal/intake/ackprogress_test.go`) are of this kind.
  This carve-out rests on the row's subject being the broker's delivery behaviour:
  the count is the claim, so it needs the sized window whatever it is read from.
  A delivery count the daemon records is no way out of that, since such a count moves with the same late signals, and the daemon logs one:
  `delivered`, on `an intake fact outlived its acknowledgement window and was held
  in progress while it ran` and on `an intake fact was delivered again and dropped as already
  applied` beside it.
  The carve-out would end only where that behaviour can be seen through an effect that does not itself move with delivery timing.
  There is no such effect today, those two lines included.

- `TestTheListenerAnswersTheRepeatOfAnAnsweredMessage` (`packages/envoy/cmd/listener/relay_answered_test.go`) is of the second kind: its claim is that the listener answers the one repeat of a message with one acknowledgement.
  It sets the consumer's acknowledgement window to 5 s.
  The whole test took 5.39 s on a build machine with 8 processors, beside the other tests of its rule, so all that is not the one window took about 0.4 s.

- `TestAMessageOnAProjectAgentSubjectIsHandedOver` (`packages/envoy/cmd/listener/project_agent_subject_test.go`) is of the first kind: its two rows that hand mail to a connected session count one receipt of each message.
  The window is `bus.SessionConsumerAckWait`, 60 s.
  The relay's own wait for a receipt, 3 s, never ends there, because that wait reads a clock that the test never moves.
  In five runs on a build machine with 16 processors, each of the two rows took 0.50 s or less, with its server's start and every acknowledgement in it.

- Two tests of a reader whose connection breaks are of the first kind: `TestAReaderHandlesOneMessageAtATimeHoweverOftenItsConnectionBreaks` and `TestAMessageThatArrivedBeforeTheBreakIsHandledOnceAtItsFirstDelivery` (`packages/daemon/internal/intake/one_open_pull_test.go`).
  Each sets the consumer's acknowledgement window to one minute.
  With the race detector on a build machine with 8 processors, the longest of 200 runs of the first took 1.73 s, and the longest of 3,000 runs of the second took 0.36 s, so no message of theirs falls due.
  The hub also delivers a message again at once, whatever the window, when it finds no listener at the moment it sends the message.
  The hub counts a message as delivered before it sends it, so `NumAckPending` does not show that the client has the message.
  The second test therefore breaks the connection only after the client's own count of received messages has grown.

- The three tests of `packages/daemon/internal/intake/event_lines_test.go` that compare the intake's answer lines are of the first kind:
  `TestTheIntakeWritesOneLineForEachAnswerItSends`, `TestAScopedIntakeWritesOneLineForAnEventItSkipsAndForAPrivateOne` and `TestAnEventForTheIssueWorkerWritesOneLineForEachAnswer`.
  Each answer writes one line, so a message that the broker repeats would write one more.
  They set `spec.AckWait` to `testwait.Remaining(t)`: 5 minutes, or what is left of the test binary's deadline less `testwait.Margin()` where that is sooner.
  Each second delivery that they count follows a nak that the intake sent.
  In five runs of the three on a pod with 2 processors that built Go beside them, the slowest took 20.8 s and most took less than 3 s, far below the window.

- `TestAHeldMessageIsNeitherAckedNorNakedAndItsCopyIsSkipped` (`packages/envoy/internal/dispatch/delivery/ci_event_intake_held_test.go`) is of the second kind in its row "with in-progress acknowledgements": its claim is that the server delivers no copy of a held message while the message's work acknowledges progress, so it asserts that the durable counts no redelivery.
  The window is the consumer's acknowledgement wait, 3 s.
  The work acknowledges progress once when it starts and then every 500 ms, for 5 s, so each report reaches the server far inside the window.
  With 0, 16 and 64 busy loops beside it on 4 processors, no copy came in 24 of 24 rows.
  With 80 busy loops, a copy came in 7 of 24.

- `TestOldWakesReadAgainTakeNoFactLock` and `TestOnlyTheCopyThatAppliedAKeptRoleWakeAsksForItsReload` (`packages/daemon/internal/intake/own_wakes_test.go`) are of the first kind: one counts how often old wakes that are read again take the fact lock, the other counts the reloads and the duplicate lines of a wake's two copies.
  Both set `spec.AckWait` to `testwait.Remaining(t)`, as the first row above does.
  Over 2,000 old wakes read again on a machine with 2 processors, one took 2.7 ms on average with its acknowledgement in the slowest of three runs, and each row of the two tests took 18 s or less with its server's start in it.

A new row of either kind names its window, and the measurement that sized it, on this page, as the row of the first kind does above.
A later reader changes the window, the handler or the keeper's period, and this page is what tells the reader which number the count rests on.

The rule is measured.
`TestAnEventTheDaemonCannotActOnIsAcknowledgedWithNoTransaction` asserted an exact running total of the statements that take the fact lock.
It failed in CI with `after its
checks settlement the fact lock was taken 3 times, want 2: once for each event a record takes` (job 126264090148 of run 41723103641, 2026-11-03).
`ApplyFact` (`packages/daemon/internal/intake/facts.go`) takes the fact lock before `record.Store.MarkProcessed` deduplicates the event, so a second handling of a message whose fact is already applied costs one more lock statement.
It writes no `processed_events` row and runs no handler.
JetStream gives at-least-once delivery and the intake gives exactly-once application.
The row asserted the first.

The second handling happened because the progress keeper was starved.
`keepInProgress` (`packages/daemon/internal/intake/ackprogress.go`) reports the handler in progress on a `time.Ticker` that ticks every third of the acknowledgement window.
A ticker drops a tick its goroutine was not scheduled for, and by its own documentation it sends only after each tick, so the keeper reports nothing during the first period of a window (Go 1.27.3).
Measured at a 200 ms window, whose period is 66.7 ms:
the largest interval from the keeper's start to its first report was 403.7 ms, which is 6.06 times the period, and the 99th percentile of that interval was 276.8 ms.
That late first report is the late signal above.
At the 200 ms window the row failed 2 of 1000 runs in one campaign and 7 of about 2274 in another, which is 0.2 and 0.31 per cent.
At the committed one-minute window it passed 800 of 800.

Four issues record the same fault.
dispatch://INFRA-456 was the daemon preparing one Dispatch issue event's repository more than once under redelivery, which is why `keepInProgress` exists.
dispatch://INFRA-1471 was two rows of the intake counting work the broker repeats.
dispatch://INFRA-1530 built the keeper itself.
dispatch://INFRA-1113 measured the mechanism above and wrote this rule.

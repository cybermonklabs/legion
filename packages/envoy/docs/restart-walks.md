# The walks of the restart count

Two tests play every short order of the calls and faults that reach the count of consumer restarts ("Consumers and restarts" in [the architecture](architecture.md)).
They run in process, with no server, timer or wait.

- **The listener's walk** (`cmd/listener/restart_walk_test.go` and the files beside it) plays the listener's calls on one session, its relays, the session's record, the machine's binding and one other process.
  `restart_walk_world_test.go` is the world: it knows who made each consumer and what each call read.
  `restart_walk_oracle_test.go` says from the world alone what is right.
  `restart_walk_product_test.go` hands each answer of the bus to the listener's own code.
  `restart_walk_rows_test.go` holds named orders, some of them longer than the walk plays.

- **The names' walk** (`consumernames/names_found_none_walk_test.go`) plays one call of the fresh names and one other process that acts between any two of its requests.
  It judges what the call tells of each consumer that it reads, and of a missing one.
  The call must tell of each current that it reads or adopts, before it says "none", and must tell nothing of a current that an open operation takes away, unless it is the delete that deletes it.
  It groups the orders by what the call could see: the call must say "none" where there was none in every order that looks the same to it, and must not where there was none in no such order.

When an order is found that a walk does not play, add its event to the walk, and correct the tables below.
They list each thing that a walk leaves out, and why no fault can hide there or which test holds it, and for each limit of size what it cuts off.

## What the listener's walk leaves out

### Events that wait for a condition

| Condition | Why, or what holds it |
|---|---|
| An event "follows" where nothing has to go wrong for it, such as a pass's look, the end of a stopped run or the hearing of a change | It costs no choice, so each order plays it at every later moment |
| A call waits while another call holds the session's lock | The lock is the listener's own, and one mutex orders the looks. `TestARestartLooksBeforeItLetsTheSessionsLockGo` |
| Only the newest run of a relay begins a pass, once the run before it returned | `sessionRelays.start` waits for that run, and for the session's last stopped run where a new relay begins. The walk plays a run of another relay beside it all the same, which is more than the listener does |
| A pass, a registration's own create and a repair after a registration do not start while a create is in flight | The code skips each (`inFlight`). A registration that joins the create, a delete, the repair after it and a start on the gain's list are played. A repair made again after its connection was lost does not ask: with fixed names either create can then be the maker, and the oracle allows both |
| Only a registration with fixed names answers before its create ends | With fresh names the call holds the names' reservation until its create ends |
| A create with no answer can land late only while the session has no consumer | Where it has one, the server refuses the create or answers with that consumer. Once a look found a later consumer, the listener has let the create go, and its consumer is another process's to it: "another process makes the consumer" |
| A delete with no answer can land late only on the consumer it was sent for | On a later consumer of the same name it is "the consumer vanishes" |
| The relay loop reads the binding before it reads a session | One pass of the loop does so (`sessionRelays.loop`). `TestTheRestartCountBetweenTwoPassesOfTheLoop` |
| A start on a list that `KeepListed` does not keep plays nothing where an operation is open, a start is kept or another process's restart was cut before its create | An ordinary pass follows, and the walk plays each way that one can end |
| A list of the binding's gain is made only where the session has a consumer | Without one the list says nothing of the session, and the start is an ordinary pass |

### Steps and answers that are left out or joined

| Left out | Why, or what holds it |
|---|---|
| When the bus says that a replacement began, that a create was sent, and how it ended | The walk writes these steps itself. Each call that the tests on `landedCreateRig` make on a real server must also occur in an order of two choices or in a named order (`playsWhatTheWalkPlays`), and `TestTheRestartCountInEachOrderOfTheLooks` holds a delete and a create that no server took. `TestARequestTellsWhetherItsPublishWasTaken` holds which requests those are |
| The order in which a registration, a slow create, its landing, a repair and a delete call the count | The walk calls the count in that order itself. `TestARegistrationWhoseEntryWriteFailsMakesNoLook`, `TestARegistrationsSlowCreateIsKnownBeforeItLands`, `TestARefusedSlowCreateLeavesNoReadingBehind`, `TestARegistrationReplaysNoReadFromBeforeItLetTheLockGo`, `TestADeleteReportsTheRecreationItFinds` |
| A registration, a repair and a delete are one event each | A move or a change of the binding in the middle of such a call changes nothing that the call reads after it, so it is the same as one before or after the call. An act of another process in the middle is part of the event: it is how a create ends, or what a delete finds at its next read. A relay's pass is told to end in the middle, so it is three events |
| The next try of a repair after a delete whose first try lost its connection before it read the consumer | The walk plays the first try, and then other calls. `TestALookThatReadNothingLeavesAnEndedSessionAsItWas`, and a row of `TestTheRestartCountInEachOrderOfTheLooks` cuts the connection at that repair |
| An unsubscribe's filter write | With fixed names it changes the filter alone. With fresh names it first settles an open operation, which to the count is "another process finishes the open operation" or "gives it up". A start on the gain's list compares the filter (`KeepListed`) and also hears of the call |
| `RestartAtFloorDroppingRequests`, `RestartAtFloorDroppingUnfollowed` | Each is the same call with one more reason to replace, so its steps are those of a replacement |
| A replacement with nothing awaiting is played with an answered create alone | Whether messages await sets the cause when the replacement begins, and nothing reads it later |
| With fixed names, a replacement of a consumer that another process made again during the restart is played with a create that is answered or refused, or a delete that gets no answer | From there on its steps are those of any replacement |
| With fresh names, a consumer that another process makes again under its name | No process gives a fresh name to a second consumer |
| A restart whose consumer another process makes again more than once | The restart goes on with the consumer that its last update names, so it is "another process makes the consumer" and then the restart |
| A restart that keeps the consumer and reads a delivered position above the stream's last sequence it read | The walk gives such a start no delivered position. `TestWhichStartsRaiseARelaysBoundary` |
| With fixed names, the resume record of a cut restart once anyone has made the consumer | The walk closes the record then. Where a registration made the consumer, the record stays open, and a restart makes the consumer from it again once that one goes. That is "another process deletes the consumer to make it again, and stops" at that moment |
| The second try of a restart whose create was refused because another process was first, where it does not keep the consumer that it finds | The count takes the steps of one answer in turn, so they are those of the refused try and then those of a pass on that consumer |
| With fresh names, another process's replacement that deleted the old consumer and is still open | To the listener it is "the consumer vanishes", before or after "another process begins an operation and stops". The names' walk plays the difference |
| Two calls of this listener at the same time | The lock orders them. The race build runs every test on a real server |
| The cache of the session's records and the bucket always agree | The listener acts on its cache, and a move that the cache has not seen is one that comes later. Two reads of the bucket leave the cache as it was: one that a new watch has made obsolete, and one that finds no record at all. After either, a delete can count nothing for a consumer that it reads, which the list of wrong cases allows at a move or an end |
| A second listener that counts | It counts from its own looks. `TestARecreationIsReportedByOneProcess`, and the cases `between-listeners` and `two-listeners` |
| A stream that is made again | `TestTheReadOfTheStreamAfterACreateLeavesTheRelayItsStart`, `TestALandedCreateRaisesTheBoundaryOfTheStreamItsConsumerIsFoundOn`, `TestALandedCreateKeepsItsFactsForTheRelaysNextStart`, `TestARecordKeepsTheReadingZeroOfACreateOnAnEmptyStream` |
| A session bucket that is made again | Where the new bucket does not hold the session, the registry reports its record as gone, so it is "the session ends". Where it does, the registry reports the new record in place of the old one, and the relay runs on. Each change has its place among the registry's own (`session.Change.Order`, `TestChangesKeepTheirOrderInABucketMadeAgain`). `TestTheRestartCountInEachOrderOfTheLooks` makes one again |
| The time that an ended session is kept | The walk's timed drop always comes late enough. `TestTheRestartCountInEachOrderOfTheLooks` plays both sides of it |
| A process that stands still past the create's bound once its reservation is written | To the listener it is "its delete never comes, since the reservation got no answer", whichever call finishes the replacement. The docs list it as `unknown-begin` |

### Limits of size

| Limit | What it cuts off |
|---|---|
| Three choices in an order. A choice is a call, a fault, a move or an act of another process | An order that goes wrong only at four choices or more, unless it is a named order. `WALK_DEPTH=4` plays one more |
| Two creates in one call | A call that sends three or more. The names do so at the consumer limit, where the first ones are refused and make nothing, and where the write that records an answered create conflicts, where each round begins as a call of its own does |
| An order that goes wrong ends there | What comes after the first wrong count. A repair makes the walk go on from there, so run it again after each |
| The 256 creates with no answer that the listener and each relay keep | An order that sends more: no order sends as many. "Consumers and restarts" says what goes wrong past them. `TestAnAnsweredCreateOutlastsTheOpenCreatesThatTheListenerKeeps` and `TestAnOlderCreatePastTheKeptOnesIsForgotten` send more |
| One session whose calls are played | A fault that needs calls on two sessions. A second session looks once and keeps a relay, and every event must leave it as it was |
| Two states that differ only in what the walk's key leaves out are one | An order that goes wrong only by what the key leaves out. `TestTheWalksStatesWithFixedNamesGoOnAlike` and its fresh twin compare what can follow two orders that meet in one state |

### Facts that are not compared

| Fact | What holds it |
|---|---|
| The delivered position of the consumer that a create replaced (`PriorDelivered`, `PriorSent`, `PriorCreated`) | `TestALandedCreateKeepsItsFactsForTheRelaysNextStart` |
| The delivered position of a consumer that another process's one replaced during a restart (`LostDelivered`) | `TestTheLostConsumersDeliveredPositionOutlivesAnotherProcesssConsumer` |
| That a frame which carries the gap ends the relay's hold on it | `TestAStartsGapIsHeldUntilAFrameCarriesIt` |
| The gauge of sessions without a consumer | `TestARelayThatFindsNoConsumerCountsTheSessionWithoutOneUntilItsRegistration`, `TestAMissingConsumerDiscoveryCannotRestoreAStoppedRelaysGauge`, `TestASessionLeavesTheGaugeOnceARestartFindsItsConsumer`, `TestARestartThatFindsTheConsumerAgainCountsNoSessionWithoutOne`, `TestARestartThatDeletesTheFoundConsumerLeavesTheSessionCounted` |
| The records of a relay's start and end, and the move that a start judges | `TestTheRelayLogRecordsSplitByListenerRelayAndRun`, `TestAGainStartKeepsItsBindAfterTheProcessRebinds` |

## What the names' walk leaves out

| Left out | Why, or what holds it |
|---|---|
| Whether a `Delete` should have said "none" | One that deleted no consumer says so by its answer. One that failed is made again, and reads again. One that meets a consumer that another process made meanwhile counts `other`, as the architecture says of a loss that another process repairs between two reads |
| A consumer that the call read as the candidate of an open operation, and that another process adopted first, need not be told | It was no current when it was read. The call starts over from the new record, and tells of the current once it reads it |
| A third process | The call sees only the record and the consumers, so two others look to it like one that acts twice |
| What the call says of a consumer that it replaced or created | `TestTheRestartCountInEachOrderOfTheLooks`, on a real server with another process. That the call tells of each current that it reads, and before a later "none", is judged in every order. The same test also plays one ordinary replacement between the two reads of a call, which here is excused: an order with one more change can look the same |
| A cutover that begins while the call runs | It begins before any record names a current consumer. The walk plays a call that meets one that is open |
| `Select` with a create, `Resolve` and `RecordLastFloor` | They read the record and the consumer with the code that `Ensure`, the restart, `Select` and `Delete` run in the walk |

### Limits of size of the names' walk

| Limit | What it cuts off |
|---|---|
| Two changes in an order. A change is an act of the other process or a request that fails. One act is a whole call of the other process, or that call stopped after any of its writes, creates and deletes | An order that goes wrong only with three changes or more |
| Whether the call should have said "none" is judged in orders of one change | A call that fails to say "none" only after two changes. An order that looks the same can need one change more, and past two the walk has none to give. Whether it said "none" wrongly is judged in orders of two |

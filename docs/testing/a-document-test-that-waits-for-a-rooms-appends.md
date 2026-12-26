# A document test that waits for a room's appends

`settleCurrentGeneration` (`packages/envoy/internal/dispatch/docs/service_test.go`) waits for a room's live updates to reach its persistence and land, and then settles the room.
That wait is a queue.
A room's appends go through the service's room-appends pool of 8 connections, and a test whose subtests run in parallel drives one room per CPU on a single service.
So the wait is as long as that queue, which grows with the machine's CPU count, its load and the other tests running beside it.
A fixed 10 s clock on it failed `TestSetAskBlockTextRefusalOfEveryBrokenBodyLeadsToAValidDecision` (2026-11-16, 288 CPUs).
At the timeout all 8 connections were in use, with 1449 s of acquire waiting in total, and the same wait issued again returned at once.

`awaitRoomAppends` therefore waits on the room's idle signal and sets no span of its own, so the bound is a signal rather than a clock.
It fails when the appends have stopped: no append lands anywhere in the service, and the room's own counts do not change, for `appendStall`.
That bound is 16 s, three times the longest such stall measured: with it lifted to 10 min, the package as CI runs it (`GODEBUG=checkfinalizers=1 go test -v -count=1`, 288 CPUs, load 230 when it began, 2026-11-16) had 927 of these waits go more than 1 s with no append landing and the room's counts unchanged, 231 more than 3 s and 22 for 5 s or more, and the longest went 5.363 s.
The 9 s of `ShutdownDrainBudget` it was before, the time Shutdown gives the rooms' appends to land, was 1.7 times that stall.
It also fails 30 s before the run's own deadline, so that the failure names the wait.
Two scratch tests checked it, each with the 10 s clock and with this wait:

- 24 rooms whose appends were each held 4 s on their connection settled in about 12 s.
  The clock failed 8 of the rooms in each of 2 runs, and this wait passed 3 of 3 with the 9 s bound and 1 of 1 with the 16 s one.

- An append that another transaction's hold on the document's lock kept from landing failed both: the clock at 10 s, and this wait at 9.1 s with the 9 s bound and at 16.0 and 16.2 s with the 16 s one, naming the stall and the room's counts.

The wait counts only the updates the room has counted for its store (`queueUpdateClass`), which the room's update observer does.
ygo fires a transaction's update observers once the transaction has released the document, so a read of the room, its rendering (`residentRoomMarkdown`) or its state vector, can find an update before it is counted, and the wait then returns without that update.
A test that sends a browser's edit and needs it stored first waits for the room to count it: `editAsBrowser` and `typeOverRecorded` do, on an observer of their own that runs after the room's for the same commit (`observeBrowserUpdate`), which needs an edit that inserts, since a deletion moves no clock.
For any other update on a browser's socket, a deletion among them, the wait is the room's answer to that browser's next message (`requireRoomAnswers`): the room takes a connection's messages one at a time, and runs each one's observers before it reads the next.
A test that must not ask the room, or has no socket to ask on, delivers the room's update log itself (`observeRoomDoc`), which counts every update committed by then.
A browser's socket ending does not prove that its room has finished closing: the close ends the sockets, flushes persistence, then removes the room.
`waitForRoomGone` (`packages/envoy/internal/dispatch/docs/issue_open_test.go`) waits for the original document instance to leave before a test reconnects against stored text.
It permits a replacement room loaded by the departing browser's settlement, rather than waiting for every room to disappear.

A test of the close margin sets the times the append gate compares, never waits on the wall clock around them.
`queueAKeystrokeEachSideOfTheClose` (`issue_open_test.go`), which `past-the-close-cut` (`dropped_update_answer_test.go`) also calls, holds the room's appends until the flush and types the second keystroke only once the room has counted the first.
Before moving either observation, it checks each original timestamp against Go-clock readings taken before its send and after the room has counted it, and checks that the observations are set and ordered.
These inclusive brackets add no duration limit: scheduling delays widen them, so they may contain a small timestamp offset.
The helper then moves the first keystroke's observed time an hour back.
These four close-cut cases configure a one-hour margin through `Deps.CloseMargin` and close the issue half that margin before the first observation; other fixtures keep the default margin.
The append gate admits an update while its age on Go's clock plus the margin is at least the time since the close on the database's clock (`observedBeforeClose`, `append_gate.go`), and it reads those two clocks a moment apart.
The first keystroke stands 30 minutes after the close and needs the configured margin; the second stands 90 minutes after the close and is refused.
Passing twice the configured margin through either the joined or asynchronous append caller admits the second update and fails the integration's refusal checks.
This arrangement tolerates about 30 minutes of difference between the database sample and Go's age read; that separation is a fixture choice, not a timeout or acceptance limit.
The helper moves the first time back, never the second forward, because the room's linger waits for a time in the future (`roomBatchThrough`).
It writes the time under the room's state lock and before it releases the hold.
The room reads it under that lock while it lingers, and its asynchronous appender reads it outside the lock only after the hold is released.
Joined flushes and ask-state writes read it synchronously after the helper returns and before release, so those reads also follow the timestamp write.
`TestTheCloseMarginAdmitsAnUpdateAtItsEdgeAndRefusesOneAMicrosecondPastIt` (`append_gate_test.go`) checks the margin's edge with no clock at all.
`TestTheAppendGateAdmitsOnlyTheUpdateAtTheCloseMarginsEdge` checks the same boundary through `gateAppend` with `testing/synctest` holding Go's clock and a fixed `closedFor`.

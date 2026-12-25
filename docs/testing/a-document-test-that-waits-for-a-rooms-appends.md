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

A test of the close margin sets the issue's `closed_at` from the times the room observed its keystrokes, never from the wall clock around them.
`queueAKeystrokeEachSideOfTheClose` (`issue_open_test.go`) and `past-the-close-cut` (`dropped_update_answer_test.go`) hold the room's appends until the flush, type the second keystroke only once the room has counted the first, and close the issue a close margin before the moment between the two observed times.
The append gate admits an update while its age on Go's clock plus the margin is at least the time since the close on the database's clock (`observedBeforeClose`, `append_gate.go`), and it reads those two clocks a moment apart.
A keystroke typed after the close is refused only while that moment is shorter than half the time between the two keystrokes, so the test types the second one half a close margin after the first.

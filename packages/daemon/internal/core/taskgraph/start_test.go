package taskgraph

import "testing"

// TestNextStartNamesOneStep holds a row for a step or for a fact that a start waits for. Each row changes
// the smallest set of facts from a worker that is queued and has never run, and a row of left the smallest
// set from a worker with one launch and nothing left to settle.
func TestNextStartNamesOneStep(t *testing.T) {
	t.Parallel()
	free := StartWorker{State: WorkerFree, Process: ProcessRuns, Session: "kept"}
	ended := StartWorker{State: WorkerQueued, Process: ProcessEnded, Session: "kept"}
	kept := StartWorker{State: WorkerQueued, Session: "kept"}
	held := StartWorker{State: WorkerQueued, Session: "kept", HoldsSession: true}
	left := func(set func(*StartFacts)) func(*StartFacts) {
		return func(f *StartFacts) {
			f.Left = StartLeft{FormerAgents: Yes, Exists: true, Found: true, FollowsTree: Yes, OthersEnded: Yes}
			set(f)
		}
	}
	for _, tc := range []struct {
		name string
		set  func(*StartFacts)
		want StartStep
	}{
		{"the former agents of the task end first", left(func(f *StartFacts) { f.Left.FormerAgents = Unread }), StartStep{Do: EndFormerAgents}},
		{"a busy slot of another team may run no tasks", left(func(f *StartFacts) { f.Left.Found, f.Left.Slot, f.Left.SlotBusy = false, true, true }), StartStep{Do: ReadSlotTasks}},
		{"a new task lifts an older stop", left(func(f *StartFacts) { f.Left.Found, f.Left.StopHolds = false, true }), StartStep{Do: LiftStop}},
		{"a newer stop holds a new task", left(func(f *StartFacts) { f.Left.Found, f.Left.StopHolds, f.Left.StopNewer = false, true, true }), StartStep{Do: StartWaits, Missing: MissingStopEnd}},
		{"a stop holds a launch that it found", left(func(f *StartFacts) { f.Left.StopHolds = true }), StartStep{Do: StartWaits, Missing: MissingStopEnd}},
		{"a start that nobody finished is looked for once", left(func(f *StartFacts) { f.Left.StartUnfinished = true }), StartStep{Do: RecoverStart}},
		{"the end of the process is recorded", left(func(f *StartFacts) { f.Left.EndUnrecorded = true }), StartStep{Do: RecordEnd}},
		{"a process that only the launch names is looked for", left(func(f *StartFacts) { f.Left.ProcessLeft = true }), StartStep{Do: ReadLeftProcess}},
		{"a failed worker is told once", left(func(f *StartFacts) { f.Worker.State = WorkerGone }), StartStep{Do: TellFailure}},
		{"a worker whose work is over starts nothing", left(func(f *StartFacts) { f.Left.Over = true }), StartStep{Do: StartWaits, Missing: MissingReopen}},
		{"a lost session ends its launch", left(func(f *StartFacts) { f.Left.SessionLost = true }), StartStep{Do: EndLostSession}},
		{"the message of another launch is looked up", left(func(f *StartFacts) { f.Left.Message = LeftMessageUnread }), StartStep{Do: ReadMessageLaunch}},
		{"the message of a launch that goes on stays", left(func(f *StartFacts) { f.Left.Message = LeftMessageOpen }), StartStep{Do: StartWaits, Missing: MissingMessageEnd}},
		{"the message of a reported task goes after its turn", left(func(f *StartFacts) {
			f.Left.Message, f.Worker.State = LeftMessageReported, WorkerInTurn
		}), StartStep{Do: StartWaits, Missing: MissingTurnEnd}},
		{"another launch keeps the worker", left(func(f *StartFacts) { f.Left.OthersEnded = No }), StartStep{Do: StartWaits, Missing: MissingOtherEnd}},
		{"a merge asks for its gates", left(func(f *StartFacts) { f.Left.Merges = true }), StartStep{Do: ReadMergeGate}},
		{"Dispatch hears of the end before the next launch", left(func(f *StartFacts) { f.Launch.Ended = true }), StartStep{Do: TellLaunchEnd}},
		{"an end waits for the reports on their way", left(func(f *StartFacts) { f.Launch.Ended, f.Left.ReportsOwed = true, true }), StartStep{Do: StartWaits, Missing: MissingReports}},
		{"the next launch is reserved", left(func(f *StartFacts) { f.Launch.Ended, f.Left.EndTold = true, true }), StartStep{Do: ReserveLaunch}},
		{"an old failure is not one of the launch just reserved", left(func(f *StartFacts) { f.Worker.State, f.Left.Reserved = WorkerGone, true }), StartStep{Do: HoldWorker}},
		{"a worker that nobody knows is admitted", left(func(f *StartFacts) { f.Left.Exists = false }), StartStep{Do: AdmitWorker}},
		{"a worker with nothing left is held", left(func(*StartFacts) {}), StartStep{Do: HoldWorker}},
		{"a worker in a turn is left alone", func(f *StartFacts) { f.Worker.State = WorkerInTurn }, StartStep{Do: StartWaits, Missing: MissingTurnEnd}},
		{"a pod without the slot waits for its round", func(f *StartFacts) { f.AwaitsPod = true }, StartStep{Do: StartWaits, Missing: MissingPodRound}},
		{"a pod place is refused where there are no pods", func(f *StartFacts) { f.PodPlaceOnly = true }, StartStep{Do: RefusePodPlace}},
		{"the place of a live session is read first", func(f *StartFacts) { f.Worker = free }, StartStep{Do: ReadPlace}},
		{"a task that is read by command needs no relaunch sentence", func(f *StartFacts) { f.StartsByCommand, f.Message = true, MessageRelaunch }, StartStep{Do: DropMessage}},
		{"a task that is read by command needs no message of its launch", func(f *StartFacts) { f.StartsByCommand, f.Message = true, MessageOfLaunch }, StartStep{Do: DropMessage}},
		{"the message of a launch that started goes on", func(f *StartFacts) { f.Launch.Generation, f.Message = 2, MessageOfLaunch }, StartStep{Do: SendMessage}},
		{"a worker starts for a message of no launch", func(f *StartFacts) { f.StartsForMessage, f.Message = true, MessageOther }, StartStep{Do: StartForMessage}},
		{"a message of something else blocks a task that is read by command", func(f *StartFacts) { f.StartsByCommand, f.Message = true, MessageOther }, StartStep{Do: StartWaits, Missing: MissingMessageEnd, Reason: messageOfOther}},
		{"a relaunch sentence is matched with the process it speaks of", func(f *StartFacts) { f.Launch.Number, f.Message = 2, MessageRelaunch }, StartStep{Do: ReadPredecessor}},
		{"no place can be named", func(f *StartFacts) { f.Unbound = true }, StartStep{Do: RefusePlacement}},
		{"a pull request without a commit may be imported work", func(f *StartFacts) { f.RevisionMissing = true }, StartStep{Do: ReadImportedPull}},
		{"a pull request without a commit is refused", func(f *StartFacts) { f.RevisionMissing, f.ImportedPull = true, No }, StartStep{Do: RefuseRevision}},
		{"a session is checked against the role before it is kept", func(f *StartFacts) { f.Worker = ended }, StartStep{Do: ReadSessionFit}},
		{"a session that an end kept is checked against the role too", func(f *StartFacts) { f.Worker = kept }, StartStep{Do: ReadSessionFit}},
		{"the recovery notice for a session of another role goes before that session", func(f *StartFacts) {
			f.Worker, f.Fit, f.Confirmed = ended, SessionFit{Read: true, Mismatch: "another role"}, true
			f.Message, f.Launch.Number, f.Predecessor = MessageRelaunch, 2, PredecessorMatches
		}, StartStep{Do: DropMessage}},
		{"a kept session of another role is replaced", func(f *StartFacts) {
			f.Worker, f.Fit, f.Confirmed = kept, SessionFit{Read: true, Mismatch: "another role"}, true
		}, StartStep{Do: ReplaceSession, Reason: "another role"}},
		{"a pod made ready for the launch keeps the session it was made for", func(f *StartFacts) {
			f.Worker, f.Launch.Prepared, f.Confirmed = kept, true, true
		}, StartStep{Do: StartProcess}},
		{"two sessions for one launch start nothing", func(f *StartFacts) { f.Launch.Session, f.Dispatch.Session = "kept", "other" }, StartStep{Do: StartWaits, Missing: MissingSession}},
		{"a launch whose session its worker lost starts nothing", func(f *StartFacts) { f.Launch.Session = "lost" }, StartStep{Do: StartWaits, Missing: MissingSession}},
		{"an ended process that served the launch is recorded", func(f *StartFacts) {
			f.Worker, f.Dispatch = ended, DispatchLaunch{Session: "kept", Open: true}
			f.Worker.HoldsSession = true
		}, StartStep{Do: RecordProcess}},
		{"a process that reports itself is awaited", func(f *StartFacts) { f.Launch.Generation, f.Dispatch.ReportRoute = 2, true }, StartStep{Do: StartWaits, Missing: MissingRegistration}},
		{"a closed pull request starts no review", func(f *StartFacts) { f.Confirmed, f.PullClosed = true, true }, StartStep{Do: StartWaits, Missing: MissingOpenPull}},
		{"a launch is confirmed before it starts", func(*StartFacts) {}, StartStep{Do: ConfirmLaunch, Way: StartProcess}},
		{"a confirmed launch starts a process", func(f *StartFacts) { f.Confirmed = true }, StartStep{Do: StartProcess}},
		{"a confirmed launch goes on in its session", func(f *StartFacts) { f.Worker, f.Launch.Session, f.Confirmed = held, "kept", true }, StartStep{Do: ResumeSession}},
		{"a live session takes the task", func(f *StartFacts) {
			f.Worker, f.Place, f.Fit.Read, f.Confirmed = free, PlaceMatches, true, true
		}, StartStep{Do: AttachProcess}},
		{"a live session in another place is replaced", func(f *StartFacts) { f.Worker, f.Place, f.Confirmed = free, PlaceDiffers, true }, StartStep{Do: ReplaceSession, Reason: otherWorkspace}},
		{"a live session starts again at the commit of the task", func(f *StartFacts) {
			f.Worker, f.Place, f.Fit.Read, f.NeedsNewProcess, f.Confirmed = free, PlaceMatches, true, true, true
		}, StartStep{Do: RestartProcess}},
		{"a refused launch is settled", func(f *StartFacts) { f.Failure = FailureRefused }, StartStep{Do: RefuseLaunch}},
		{"a failure that nothing explains is given back", func(f *StartFacts) { f.Failure = FailureOther }, StartStep{Do: ReturnFailure}},
		{"a start behind a pod round waits for it", func(f *StartFacts) { f.Failure = FailurePodRound }, StartStep{Do: StartWaits, Missing: MissingPodRound}},
		{"a copy without the commit ends its launch", func(f *StartFacts) { f.Failure = FailureCheckout }, StartStep{Do: EndMismatch}},
		{"a session with a copy without the commit is kept", func(f *StartFacts) { f.Failure, f.Launch.Session = FailureCheckout, "kept" }, StartStep{Do: StartWaits, Missing: MissingCheckout}},
		{"a started process names its session itself", func(f *StartFacts) { f.Launch.Generation, f.Confirmed = 2, true }, StartStep{Do: AwaitSession}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := StartFacts{Left: StartLeft{Settled: true}, Launch: StartLaunch{Number: 1}, Worker: StartWorker{State: WorkerQueued}}
			tc.set(&facts)
			if got := NextStart(facts); got != tc.want {
				t.Errorf("NextStart(%+v) = %+v, want %+v", facts, got, tc.want)
			}
		})
	}
}

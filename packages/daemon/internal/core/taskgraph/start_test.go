package taskgraph

import (
	"slices"
	"testing"
)

// TestNextStartNamesOneStep holds a row for a step or for a fact that a start waits for. Each row changes
// the smallest set of facts from a worker that is queued and has never run, and a row of left the smallest
// set from a worker with one launch and nothing left to settle.
func TestNextStartNamesOneStep(t *testing.T) {
	t.Parallel()
	free := StartWorker{State: WorkerFree, Process: ProcessRuns, Session: "kept"}
	ended := StartWorker{State: WorkerQueued, Process: ProcessEnded, Session: "kept"}
	kept := StartWorker{State: WorkerQueued, Session: "kept"}
	held := StartWorker{State: WorkerQueued, Session: "kept", HoldsSession: true}
	keyed := func(set func(*StartFacts)) func(*StartFacts) {
		return func(f *StartFacts) {
			f.Worker, f.Place, f.Fit.Read, f.RunsByCommand, f.RunsWithKey = free, PlaceMatches, true, true, true
			f.Worker.Generation, f.Worker.KeyRegistered = 3, true
			set(f)
		}
	}
	leaves := func(set func(*StartFacts)) func(*StartFacts) {
		return func(f *StartFacts) {
			f.Worker, f.Left.OthersOver, f.Confirmed = free, true, true
			set(f)
		}
	}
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
		{"a free worker leaves the launches of tasks that are over", left(func(f *StartFacts) {
			f.Worker, f.Left.OthersEnded, f.Left.OthersOver = free, No, true
		}), StartStep{Do: HoldWorker}},
		{"a worker in its turn keeps the launches of tasks that are over", left(func(f *StartFacts) {
			f.Worker, f.Worker.State, f.Left.OthersEnded, f.Left.OthersOver = free, WorkerInTurn, No, true
		}), StartStep{Do: StartWaits, Missing: MissingOtherEnd}},
		{"a merger that is typed its tasks ends its turn first", left(func(f *StartFacts) { f.Left.Merges, f.Worker.State = true, WorkerInTurn }), StartStep{Do: StartWaits, Missing: MissingTurnEnd}},
		{"a merger that reads its tasks by command asks for its gates in its turn", left(func(f *StartFacts) {
			f.Left.Merges, f.Worker.State, f.RunsByCommand = true, WorkerInTurn, true
		}), StartStep{Do: ReadMergeGate}},
		{"a closed gate holds a merger in its turn", left(func(f *StartFacts) {
			f.Left.Merges, f.Left.MayMerge, f.Worker.State, f.RunsByCommand = true, No, WorkerInTurn, true
		}), StartStep{Do: StartWaits, Missing: MissingMergeGate}},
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
		{"a live process is confirmed by its key", keyed(func(*StartFacts) {}), StartStep{Do: ConfirmLaunch, Way: AttachProcess, ByCommand: true, Keyed: true}},
		{"a live process waits until its key is registered", keyed(func(f *StartFacts) { f.Worker.KeyRegistered = false }), StartStep{Do: StartWaits, Missing: MissingKey}},
		{"a worker in its turn is given its next task by its key", keyed(func(f *StartFacts) { f.Worker.State = WorkerInTurn }), StartStep{Do: ConfirmLaunch, Way: AttachProcess, ByCommand: true, Keyed: true}},
		{"a worker in its first turn is given the task that its process was started for", keyed(func(f *StartFacts) {
			f.Worker.State, f.Worker.OwnsLaunch = WorkerInTurn, true
			f.Launch.Generation, f.Launch.Process, f.Launch.Prepared = 3, true, true
		}), StartStep{Do: ConfirmLaunch, Way: AttachProcess, ByCommand: true, Keyed: true}},
		{"a worker in its turn is not given the task of another process", keyed(func(f *StartFacts) {
			f.Worker.State = WorkerInTurn
			f.Launch.Generation, f.Launch.Process, f.Launch.Prepared = 3, true, true
		}), StartStep{Do: StartWaits, Missing: MissingTurnEnd}},
		{"a worker in its turn without a registered key is given no task", keyed(func(f *StartFacts) { f.Worker.State, f.Worker.KeyRegistered = WorkerInTurn, false }), StartStep{Do: StartWaits, Missing: MissingTurnEnd}},
		{"a launch bound to a key waits for that key", keyed(func(f *StartFacts) {
			f.RunsWithKey, f.Worker.KeyRegistered, f.Dispatch = false, false, DispatchLaunch{Session: "kept", ReportRoute: true, KeyBound: true}
		}), StartStep{Do: StartWaits, Missing: MissingKey}},
		{"a process that Dispatch knows by its session needs no key", keyed(func(f *StartFacts) {
			f.Worker.KeyRegistered, f.Dispatch = false, DispatchLaunch{Session: "kept", ReportRoute: true}
		}), StartStep{Do: ConfirmLaunch, Way: AttachProcess, ByCommand: true}},
		{"a launch of an earlier process does not go to a later one by its key", keyed(func(f *StartFacts) { f.Launch.Generation = 2 }), StartStep{Do: StartWaits, Missing: MissingSession}},
		{"a launch that holds another process does not go to this one by its key", keyed(func(f *StartFacts) { f.Launch.Generation, f.Launch.Process = 3, true }), StartStep{Do: StartWaits, Missing: MissingSession}},
		{"a launch that holds its process is confirmed again by its key", keyed(func(f *StartFacts) {
			f.Launch.Generation, f.Launch.Process, f.Worker.OwnsLaunch = 3, true, true
			f.Dispatch = DispatchLaunch{Session: "kept", ReportRoute: true, KeyBound: true}
		}), StartStep{Do: ConfirmLaunch, Way: AttachProcess, ByCommand: true, Keyed: true}},
		{"a launch bound to a key gets no second process", func(f *StartFacts) {
			f.Worker, f.Dispatch = held, DispatchLaunch{Session: "kept", Open: true, ReportRoute: true, KeyBound: true}
		}, StartStep{Do: StartWaits, Missing: MissingSession, Unbound: true}},
		{"a kept session is told to Dispatch only with the key of its new process", func(f *StartFacts) {
			f.Worker, f.Launch.Session, f.StartsByCommand, f.StartsWithKey = held, "kept", true, true
		}, StartStep{Do: ConfirmLaunch, Way: ResumeSession, ByCommand: true, SessionUntold: true}},
		{"a live session in another place is replaced", func(f *StartFacts) { f.Worker, f.Place, f.Confirmed = free, PlaceDiffers, true }, StartStep{Do: ReplaceSession, Reason: otherWorkspace}},
		{"a free session whose other tasks are over is replaced for a taken task", leaves(func(f *StartFacts) { f.Outside = true }), StartStep{Do: ReplaceSession, Reason: otherTaskOver}},
		{"a free session whose other tasks are over is replaced for a task of the team", leaves(func(*StartFacts) {}), StartStep{Do: ReplaceSession, Reason: otherTaskOver}},
		{"the launch is confirmed before such a session is replaced", leaves(func(f *StartFacts) { f.Outside, f.Confirmed = true, false }), StartStep{Do: ConfirmLaunch, Way: ReplaceSession}},
		{"such a session keeps the message that it holds", leaves(func(f *StartFacts) { f.Outside, f.Message = true, MessageOther }), StartStep{Do: StartWaits, Missing: MissingMessageEnd}},
		{"such a session in its turn is not replaced", leaves(func(f *StartFacts) { f.Outside, f.Worker.State = true, WorkerInTurn }), StartStep{Do: StartWaits, Missing: MissingTurnEnd}},
		{"a launch that has another process does not replace such a session", leaves(func(f *StartFacts) { f.Outside, f.Launch.Generation = true, 2 }), StartStep{Do: StartWaits, Missing: MissingSession}},
		{"a free session with another task that goes on is not replaced", leaves(func(f *StartFacts) { f.Outside, f.Left.OthersOver, f.Place = true, false, PlaceMatches }), StartStep{Do: StartWaits, Missing: MissingSession}},
		{"a live session starts again at the commit of the task", func(f *StartFacts) {
			f.Worker, f.Place, f.Fit.Read, f.NeedsNewProcess, f.Confirmed = free, PlaceMatches, true, true, true
		}, StartStep{Do: RestartProcess}},
		{"a live session starts again only after the update of its pod", func(f *StartFacts) {
			f.Worker, f.Place, f.Fit.Read, f.NeedsNewProcess, f.Confirmed = free, PlaceMatches, true, true, true
			f.Worker.InPodRound = true
		}, StartStep{Do: StartWaits, Missing: MissingPodRound}},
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

// TestNextStartLeavesAWorkerInItsTurnItsProcess walks the facts of a start that are read after everything left is
// settled. It changes up to four facts of a worker that is given its next task in its open turn. No change gives a
// step that starts, stops or replaces a process, that sends a message or refuses the launch. The one message that goes is
// the sentence about a relaunch, which an agent that reads its tasks by command never needs. The same walk for a worker
// that is free, queued or ended finds each of those steps.
func TestNextStartLeavesAWorkerInItsTurnItsProcess(t *testing.T) {
	t.Parallel()
	given := StartFacts{Left: StartLeft{Settled: true}, RunsByCommand: true, Launch: StartLaunch{Number: 1}, Place: PlaceMatches, Confirmed: true,
		Worker: StartWorker{State: WorkerInTurn, Process: ProcessRuns, Session: "kept"}, Fit: SessionFit{Read: true}}
	changes := []func(*StartFacts){
		func(f *StartFacts) { f.Outside = true },
		func(f *StartFacts) { f.Left.OthersOver = true },
		func(f *StartFacts) { f.RunsByCommand = false },
		func(f *StartFacts) { f.StartsByCommand = true },
		func(f *StartFacts) { f.StartsForMessage = true },
		func(f *StartFacts) { f.RunsWithKey = true },
		func(f *StartFacts) { f.StartsWithKey = true },
		func(f *StartFacts) { f.AwaitsPod = true },
		func(f *StartFacts) { f.PodPlaceOnly = true },
		func(f *StartFacts) { f.Launch.Number = 2 },
		func(f *StartFacts) { f.Launch.Outside = true },
		func(f *StartFacts) { f.Launch.Ended = true },
		func(f *StartFacts) { f.Launch.Session = "kept" },
		func(f *StartFacts) { f.Launch.Session = "other" },
		func(f *StartFacts) { f.Launch.Generation = 2 },
		func(f *StartFacts) { f.Launch.Process = true },
		func(f *StartFacts) { f.Launch.Prepared = true },
		func(f *StartFacts) { f.Launch.NoticeDiffers = true },
		func(f *StartFacts) { f.Worker.Process = ProcessNone },
		func(f *StartFacts) { f.Worker.Process = ProcessEnded },
		func(f *StartFacts) { f.Worker.Session = "" },
		func(f *StartFacts) { f.Worker.OwnsLaunch = true },
		func(f *StartFacts) { f.Worker.HoldsSession = true },
		func(f *StartFacts) { f.Worker.InPodRound = true },
		func(f *StartFacts) { f.Worker.Generation = 2 },
		func(f *StartFacts) { f.Worker.KeyRegistered = true },
		func(f *StartFacts) { f.Dispatch.Session = "kept" },
		func(f *StartFacts) { f.Dispatch.Session = "other" },
		func(f *StartFacts) { f.Dispatch.Open = true },
		func(f *StartFacts) { f.Dispatch.ReportRoute = true },
		func(f *StartFacts) { f.Dispatch.KeyBound = true },
		func(f *StartFacts) { f.Message = MessageOfLaunch },
		func(f *StartFacts) { f.Message = MessageOfOtherLaunch },
		func(f *StartFacts) { f.Message = MessageRelaunch },
		func(f *StartFacts) { f.Message = MessageImported },
		func(f *StartFacts) { f.Message = MessageOther },
		func(f *StartFacts) { f.Predecessor = PredecessorMatches },
		func(f *StartFacts) { f.Predecessor = PredecessorDiffers },
		func(f *StartFacts) { f.Predecessor = PredecessorUnknown },
		func(f *StartFacts) { f.Place = PlaceUnread },
		func(f *StartFacts) { f.Place = PlaceDiffers },
		func(f *StartFacts) { f.Fit = SessionFit{} },
		func(f *StartFacts) { f.Fit.Mismatch = "another model" },
		func(f *StartFacts) { f.Unbound = true },
		func(f *StartFacts) { f.RevisionMissing = true },
		func(f *StartFacts) { f.ImportedPull = Yes },
		func(f *StartFacts) { f.ImportedPull = No },
		func(f *StartFacts) { f.NeedsNewProcess = true },
		func(f *StartFacts) { f.Confirmed = false },
		func(f *StartFacts) { f.PullClosed = true },
	}
	walk := func(state WorkerState, visit func(StartFacts, StartStep)) {
		var change func(StartFacts, int, int)
		change = func(f StartFacts, from, more int) {
			visit(f, NextStart(f))
			for i := from; i < len(changes) && more > 0; i++ {
				changed := f
				changes[i](&changed)
				change(changed, i+1, more-1)
			}
		}
		first := given
		first.Worker.State = state
		change(first, 0, 4)
	}

	elsewhere := map[StartAction]bool{}
	for _, state := range []WorkerState{WorkerFree, WorkerQueued} {
		walk(state, func(_ StartFacts, step StartStep) { elsewhere[step.Do] = true })
	}
	for _, do := range []StartAction{DropMessage, SendMessage, StartForMessage, RefusePlacement, RefuseRevision, RefusePodPlace, RecordProcess,
		ReadPredecessor, ResumeSession, StartProcess, ReplaceSession, RestartProcess, AwaitSession} {
		if !elsewhere[do] {
			t.Errorf("the walk finds no step %d for a worker outside a turn, so it cannot show that a turn gives none", do)
		}
	}

	if got := NextStart(given); got != (StartStep{Do: AttachProcess, ByCommand: true}) {
		t.Fatalf("NextStart(%+v) = %+v, want the task given to the worker in its turn", given, got)
	}
	walk(WorkerInTurn, func(f StartFacts, step StartStep) {
		attaches := step.Do == AttachProcess || step.Do == ConfirmLaunch && step.Way == AttachProcess
		unbound := f.Launch.Session == "" && f.Launch.Generation == 0 && !f.Launch.Process && !f.Launch.Prepared
		knownBySession := f.Dispatch.ReportRoute && f.Dispatch.Session == f.Worker.Session
		byKey := f.Dispatch.KeyBound || f.RunsWithKey && !knownBySession
		rightKey := step.Keyed == byKey && (!byKey || f.Worker.KeyRegistered)
		own := f.Launch.Session == "" && f.Worker.OwnsLaunch
		// A session that Dispatch already bound to the launch was found to fit before it was bound, and a process that
		// was started for the launch fits it.
		fits := f.Dispatch.Session == f.Worker.Session || f.Dispatch.Session == "" &&
			(own && f.Launch.Generation != 0 || f.Fit.Mismatch == "" && !f.NeedsNewProcess && !f.Worker.InPodRound)
		switch {
		case step == startWaits(MissingTurnEnd), slices.Contains([]StartAction{ReadPlace, ReadImportedPull, ReadSessionFit}, step.Do):
		case step.Do == DropMessage && f.Message == MessageRelaunch:
		case attaches && (unbound || own) && fits && rightKey && f.RunsByCommand && f.Worker.Process == ProcessRuns && f.Message == MessageNone && f.Place == PlaceMatches &&
			!f.Outside:
		default:
			t.Errorf("NextStart(%+v) = %+v for a worker in its turn", f, step)
		}
	})
}

package taskgraph

import "testing"

// TestNextStartNamesOneStep holds one row for each step and for each fact that a start waits for. Each row
// changes the smallest set of facts from a worker that is queued and has never run.
func TestNextStartNamesOneStep(t *testing.T) {
	t.Parallel()
	free := StartWorker{State: WorkerFree, Process: ProcessRuns, Session: "kept"}
	ended := StartWorker{State: WorkerQueued, Process: ProcessEnded, Session: "kept"}
	held := StartWorker{State: WorkerQueued, Session: "kept", HoldsSession: true}
	for _, tc := range []struct {
		name string
		set  func(*StartFacts)
		want StartStep
	}{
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
		{"a started process names its session itself", func(f *StartFacts) { f.Launch.Generation, f.Confirmed = 2, true }, StartStep{Do: AwaitSession}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := StartFacts{Launch: StartLaunch{Number: 1}, Worker: StartWorker{State: WorkerQueued}}
			tc.set(&facts)
			if got := NextStart(facts); got != tc.want {
				t.Errorf("NextStart(%+v) = %+v, want %+v", facts, got, tc.want)
			}
		})
	}
}

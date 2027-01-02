package taskgraph

// LeftMessage is what became of the launch that a message of the worker still belongs to.
type LeftMessage uint8

const (
	LeftMessageNone LeftMessage = iota
	LeftMessageUnread
	// LeftMessageOpen belongs to a launch that goes on.
	LeftMessageOpen
	// LeftMessageReported belongs to a task with a report, whose agent may still be in its turn.
	LeftMessageReported
	LeftMessageEnded
	// LeftMessageStays was asked to go and is still there.
	LeftMessageStays
)

// StartLeft is what earlier launches, stops and moves left for a start. All of it is settled before the
// start chooses a process, because each of them can change the worker or the launch.
type StartLeft struct {
	// Settled says that nothing is left, and that the worker stays as it is for the rest of the pass.
	Settled bool

	// FormerAgents says if the earlier agents of this task have ended.
	FormerAgents Answer
	// Exists says that the worker is known, Found that the attempt has a launch, and Imported that an earlier
	// release queued the task.
	Exists, Found, Imported bool

	// Slot says that the worker is the pod slot of another team, and SlotBusy that it does something now.
	Slot, SlotBusy bool
	SlotHoldsTasks Answer

	// StopHolds says that a stop holds the worker, and StopNewer that the stop came after this task was taken.
	StopHolds, StopNewer bool
	// Over says that the work of the worker's issue is over for this task.
	Over bool

	// SessionPassed says that the session of the launch went on in a later process.
	SessionPassed, SessionFollowed bool
	// StartUnfinished says that nobody knows what became of the last start.
	StartUnfinished, StartRecovered bool
	// EndUnrecorded says that the process of the launch ended and the launch does not say so.
	EndUnrecorded bool
	// ProcessLeft says that the launch names a process that the worker no longer runs.
	ProcessLeft, ProcessLeftRead bool
	// OwnProcess says that the worker's last process is the one of this launch.
	OwnProcess bool
	Failed     bool
	Requeued   Answer
	// FailedOwner says whether the failed worker is its child issue's own architect.
	FailedOwner Answer
	// RetiredSettled says that the ended launches of another team's slot are closed.
	RetiredSettled bool
	SessionLost    bool

	// MessageUnbound says that the held message belongs to no launch, and MessagePassed if an earlier launch
	// already had it.
	MessageUnbound bool
	MessagePassed  Answer
	Message        LeftMessage

	FollowsTree Answer
	// OthersEnded says if the other launches of this worker let it take the task.
	OthersEnded Answer

	// Merges says that the task merges its issue, and MayMerge if the gates of a merge are open.
	Merges   bool
	MayMerge Answer
	// ImportOpen says that an earlier release's launch of the merge is still open in Dispatch.
	ImportOpen bool

	// Reserved says that this pass reserved the launch. What the worker did before is settled then: an old
	// failure is no failure of the new launch, and a new attempt or a re-admission queues the worker again.
	Reserved bool
	// EndTold says that Dispatch has the end of the launch, and ReportsOwed that its launcher still sends a report.
	EndTold, ReportsOwed bool
	Moves                bool
}

func settles(do StartAction) (StartStep, bool) { return StartStep{Do: do}, true }
func blocks(missing Missing) (StartStep, bool) { return startWaits(missing), true }
func answers(a Answer, read StartAction, no Missing) (StartStep, bool) {
	switch a {
	case Unread:
		return settles(read)
	case No:
		return blocks(no)
	}
	return StartStep{}, false
}

// nextSettle names the first thing that is still left. It answers false when nothing is.
func nextSettle(f StartFacts) (StartStep, bool) {
	l := f.Left
	if l.Settled {
		return StartStep{}, false
	}
	if step, left := answers(l.FormerAgents, EndFormerAgents, MissingFormerEnd); left && !f.Outside {
		return step, true
	}
	if l.Exists && !l.Reserved {
		if step, left := leftByWorker(f); left {
			return step, true
		}
	}
	if step, left := answers(l.OthersEnded, EndOtherLaunches, MissingOtherEnd); left {
		return step, true
	}
	if l.Merges {
		if l.Exists && f.Worker.State == WorkerInTurn && !f.RunsByCommand {
			return blocks(MissingTurnEnd)
		}
		if step, left := answers(l.MayMerge, ReadMergeGate, MissingMergeGate); left {
			return step, true
		}
	}
	switch {
	case l.Found && f.Launch.Ended && l.ReportsOwed:
		return blocks(MissingReports)
	case l.Found && f.Launch.Ended && !l.EndTold:
		return settles(TellLaunchEnd)
	case l.FailedOwner == Yes:
		return blocks(MissingChildArchitectRetry)
	case !l.Found && l.ImportOpen:
		return blocks(MissingOtherEnd)
	case !l.Found || f.Launch.Ended:
		return settles(ReserveLaunch)
	case !l.Exists:
		return settles(AdmitWorker)
	case l.FollowsTree == No:
		return blocks(MissingTree)
	case l.Moves:
		return blocks(MissingMoveEnd)
	}
	return settles(HoldWorker)
}

func leftByWorker(f StartFacts) (StartStep, bool) {
	l, gone := f.Left, f.Worker.State == WorkerGone
	switch {
	case l.Failed && l.FailedOwner == Unread:
		return settles(ReadFailedOwner)
	case l.FailedOwner == Yes && !l.Found:
		return blocks(MissingChildArchitectRetry)
	case !l.Found && l.SlotBusy && l.SlotHoldsTasks != Yes:
		return answers(l.SlotHoldsTasks, ReadSlotTasks, MissingSlot)
	case !l.Found && !l.Imported && l.StopHolds && l.StopNewer:
		return blocks(MissingStopEnd)
	case !l.Found && !l.Imported && l.StopHolds:
		return settles(LiftStop)
	case !l.Found && l.Slot:
		return settles(ReserveSlot)
	case l.SessionPassed && !l.SessionFollowed:
		return settles(FollowSession)
	case l.StartUnfinished && !l.StartRecovered:
		return settles(RecoverStart)
	case l.EndUnrecorded:
		return settles(RecordEnd)
	case l.ProcessLeft && !l.ProcessLeftRead:
		return settles(ReadLeftProcess)
	case l.Failed && l.Found && !f.Outside && l.Requeued == Unread:
		return settles(RequeueFailed)
	case l.FailedOwner == Yes && !f.Outside && l.Found && !f.Launch.Ended &&
		f.Worker.Process == ProcessNone && !f.Launch.Process && f.Launch.Session == "":
		return settles(EndUnstartedLaunch)
	case gone && l.Found && l.FailedOwner != Yes && (!f.Outside || l.OwnProcess):
		return settles(TellFailure)
	case l.Over || f.Outside && gone:
		return blocks(MissingReopen)
	case f.Outside && f.Worker.Process == ProcessEnded && !l.RetiredSettled:
		return settles(SettleRetired)
	case (l.Found || l.Imported) && l.StopHolds:
		return blocks(MissingStopEnd)
	case l.SessionLost:
		return settles(EndLostSession)
	case l.Found && l.MessageUnbound && l.MessagePassed == Unread:
		return settles(DropPassedMessage)
	case l.Message == LeftMessageUnread:
		return settles(ReadMessageLaunch)
	case l.Message == LeftMessageReported && f.Worker.State == WorkerInTurn:
		return blocks(MissingTurnEnd)
	case l.Message == LeftMessageReported || l.Message == LeftMessageEnded:
		return settles(DropLeftMessage)
	case l.Message != LeftMessageNone:
		return blocks(MissingMessageEnd)
	case f.Outside:
		return StartStep{}, false
	}
	return answers(l.FollowsTree, FollowTree, MissingTree)
}

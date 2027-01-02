package taskgraph

// Process is what the daemon's receipts say of the process of a worker.
type Process uint8

const (
	ProcessNone Process = iota
	ProcessRuns
	ProcessEnded
)

// WorkerState is what a worker can do with a task now.
type WorkerState uint8

const (
	WorkerQueued WorkerState = iota + 1
	WorkerStarting
	// WorkerFree is between two turns.
	WorkerFree
	WorkerInTurn
	WorkerGone
)

// Message is the message that the daemon holds for a worker, named by what it belongs to.
type Message uint8

const (
	MessageNone Message = iota
	// MessageOfLaunch brings the task of this launch.
	MessageOfLaunch
	MessageOfOtherLaunch
	// MessageRelaunch is the daemon's own sentence about what a relaunch ended.
	MessageRelaunch
	// MessageImported is the undelivered task that an earlier release queued for this attempt.
	MessageImported
	// MessageOther belongs to no launch.
	MessageOther
)

// Place says if the live process works where the task is bound to work.
type Place uint8

const (
	PlaceUnread Place = iota
	PlaceMatches
	PlaceDiffers
	// PlaceUnproved says that the live process cannot yet be identified with the task's workspace.
	PlaceUnproved
	// PlaceRestarts requires a new process in the task's copy, but does not require a new session.
	PlaceRestarts
)

// Predecessor says if the process that a relaunch sentence speaks of is the one whose end is recorded.
type Predecessor uint8

const (
	PredecessorUnread Predecessor = iota
	PredecessorMatches
	PredecessorDiffers
	PredecessorUnknown
)

// Answer is a fact that is read only when a decision asks for it.
type Answer uint8

const (
	Unread Answer = iota
	Yes
	No
)

// StartLaunch is the daemon's saved launch of the attempt.
type StartLaunch struct {
	Number     uint64
	Outside    bool
	Ended      bool
	Session    string
	Generation uint64
	// Process says that the launch names a process, Prepared that it names a pod made ready for one.
	Process  bool
	Prepared bool
	// NoticeDiffers says that the launch was reserved for another relaunch sentence than the one held now.
	NoticeDiffers bool
}

// StartWorker is the worker that the launch names.
type StartWorker struct {
	State   WorkerState
	Process Process
	Session string
	// OwnsLaunch says that the live process is the one that the launch names.
	OwnsLaunch bool
	// HoldsSession says that the worker can go on in the session that the launch holds.
	HoldsSession bool
	// InPodRound says that an open update round replaces the worker's pod.
	InPodRound bool
	// Generation numbers the worker's last process.
	Generation uint64
	// KeyRegistered says that the broker confirmed the key of the live process.
	KeyRegistered bool
}

// DispatchLaunch is the same launch as Dispatch records it.
type DispatchLaunch struct {
	// Session is the session that Dispatch bound to the launch, and Open says that this binding still stands.
	Session string
	Open    bool
	// ReportRoute says that the agent reports to Dispatch itself.
	ReportRoute bool
	// KeyBound says that only the process with the key that Dispatch bound may serve the launch.
	KeyBound bool
}

// SessionFit says if the worker's session can serve the role and the model of the task.
type SessionFit struct {
	Read     bool
	Mismatch string
}

// StartFailure is how a start of a process failed.
type StartFailure uint8

const (
	FailureNone StartFailure = iota
	// FailureOther is an error that no later fact explains.
	FailureOther
	FailureRefused
	FailureStopHolds
	// FailureProcessStays says that the worker's last process left something that still runs.
	FailureProcessStays
	// FailurePodRound says that the pod has to be replaced first, and FailureFailedPod that its replacement is asked for.
	FailurePodRound
	FailureFailedPod
	FailureOldLauncher
	FailurePreparation
	FailurePodHeld
	FailurePaced
	// FailureCheckout says that the working copy lacks the commit of the task.
	FailureCheckout
	// FailureRetrospectiveCheckout cannot be repaired by opening another launch for the same reviewed input.
	FailureRetrospectiveCheckout
)

// StartFacts is everything that one decision about the start of an eligible task reads: what the snapshot of
// Dispatch says of the attempt, and what the daemon's own receipts say of its launch and worker. It holds
// values of one moment only, so the same facts always give the same step.
type StartFacts struct {
	// Outside says that the worker's team belongs to another issue than the task does.
	Outside bool
	// RunsByCommand says that the living process reads its tasks from Dispatch, StartsByCommand that the
	// next one would.
	RunsByCommand   bool
	StartsByCommand bool
	// RunsWithKey says that Dispatch knows the living process by a key that the daemon registers for its pod,
	// StartsWithKey that it would know the next one so.
	RunsWithKey   bool
	StartsWithKey bool
	// StartsForMessage says that a worker of this role starts for a message that belongs to no launch.
	StartsForMessage bool
	// AwaitsPod says that the issue's present pod already refused this start for want of its slot.
	AwaitsPod bool
	// PodPlaceOnly says that the task is bound to a pod of its own, which this runtime cannot provide.
	PodPlaceOnly bool

	// Left is what has to be settled first. The facts below are read after that.
	Left StartLeft

	Launch      StartLaunch
	Worker      StartWorker
	Dispatch    DispatchLaunch
	Message     Message
	Predecessor Predecessor
	Place       Place
	Fit         SessionFit

	// Unbound says that no commit or pull request can be named for the task.
	Unbound bool
	// RevisionMissing says that the named pull request has no commit to start at, and ImportedPull if a
	// workspace from before the import holds the work.
	RevisionMissing bool
	ImportedPull    Answer
	// NeedsNewProcess says that only the start of a process gives the agent the commits to work on.
	NeedsNewProcess bool

	// Confirmed says that Dispatch confirmed this launch with this binding in this pass, and PullClosed
	// that its review has a pull request that closed without a merge.
	Confirmed  bool
	PullClosed bool

	// Failure is how the start of this pass failed.
	Failure StartFailure
}

// StartAction is what the daemon does next for an eligible task.
type StartAction uint8

const (
	// StartWaits does nothing before the missing fact that the step names arrives.
	StartWaits StartAction = iota + 1

	// EndFormerAgents ends what an earlier agent of the task still runs.
	EndFormerAgents
	// ReadSlotTasks asks if the busy pod slot of another team runs tasks at all.
	ReadSlotTasks
	// LiftStop ends a stop that came before this task was taken.
	LiftStop
	// ReserveSlot saves the first launch early, so that the wait for a pod slot is seen.
	ReserveSlot
	// FollowSession moves the launch to the process in which its session went on.
	FollowSession
	RecoverStart
	RecordEnd
	// ReadLeftProcess asks the runtime for the process that only the launch names, and records its end.
	ReadLeftProcess
	// RequeueFailed gives a worker that an earlier release failed at this launch another start.
	RequeueFailed
	TellFailure
	SettleRetired
	EndLostSession
	// DropPassedMessage retires an imported message that an earlier launch already had.
	DropPassedMessage
	ReadMessageLaunch
	DropLeftMessage
	FollowTree
	EndOtherLaunches
	ReadMergeGate
	// TellLaunchEnd ends the launch in Dispatch.
	TellLaunchEnd
	ReserveLaunch
	AdmitWorker
	// HoldWorker keeps the worker from a move to another tree until the pass is over.
	HoldWorker

	ReadPlace
	ReadPredecessor
	ReadImportedPull
	ReadSessionFit
	// DropMessage retires a message that the agent does not need, because it reads its task from Dispatch, or
	// because a new session replaces the one that the recovery notice is for.
	DropMessage
	// SendMessage lets the held message of this launch go on.
	SendMessage
	// StartForMessage starts the worker for the message it holds, with no task bound.
	StartForMessage
	RefusePlacement
	RefuseRevision
	RefusePodPlace
	// RecordProcess names the ended process that served the launch, so that its end can be recorded.
	RecordProcess
	// ConfirmLaunch asks Dispatch to confirm the launch for the step's Way.
	ConfirmLaunch
	// AttachProcess gives the task to the live session.
	AttachProcess
	// ResumeSession starts a process that goes on in the session of the launch.
	ResumeSession
	StartProcess
	// ReplaceSession ends a session that cannot serve the task, for the step's Reason, and starts another.
	ReplaceSession
	// RestartProcess starts the same session again at the commit of the task.
	RestartProcess
	// AwaitSession leaves a launch whose process has not named its session yet.
	AwaitSession

	// RefuseLaunch settles a launch that Dispatch or the runtime refused for good.
	RefuseLaunch
	// EndMismatch ends a launch whose working copy lacks its commit, so that the next one gets a new copy.
	EndMismatch
	// ReturnFailure gives the error back, and the issue is read again for it.
	ReturnFailure
)

// Missing names the fact that a waiting task needs.
type Missing uint8

const (
	MissingTurnEnd Missing = iota + 1
	MissingPodRound
	// MissingMessageEnd waits until the held message of something else is gone.
	MissingMessageEnd
	// MissingSession waits until the worker and the launch name one session.
	MissingSession
	MissingRegistration
	// MissingKey waits until the broker confirms the key of the live process.
	MissingKey
	MissingOpenPull
	MissingFormerEnd
	MissingSlot
	MissingStopEnd
	MissingReopen
	MissingTree
	MissingOtherEnd
	MissingMergeGate
	// MissingReports waits for the answers to the reports that a launcher still sends.
	MissingReports
	MissingMoveEnd
	MissingProcessEnd
	MissingFailedPodEnd
	MissingLauncher
	MissingPreparation
	MissingFreePod
	MissingPace
	MissingCheckout
)

// StartStep is the one next step for an eligible task.
type StartStep struct {
	Do      StartAction
	Missing Missing
	// Way is what a confirmation is asked for: AttachProcess to AwaitSession.
	Way StartAction
	// Reason says why a session is replaced, or why a held message blocks a task that is read by command.
	Reason string
	// ByCommand says that the process of this step reads its task from Dispatch.
	ByCommand bool
	// Adopt says that the held message becomes the message of this launch.
	Adopt bool
	// Notice says that the start tells the agent what the relaunch ended, NoticeOnly that the live process
	// already has that sentence and only its session is recorded.
	Notice     bool
	NoticeOnly bool
	// Unbound says that Dispatch holds a session for a launch whose process is not recorded.
	Unbound bool
	// Keyed says that the launch is confirmed for the key of the live process, SessionUntold that the session
	// which the start resumes is told only with the key of its new process.
	Keyed         bool
	SessionUntold bool
}

func startWaits(missing Missing) StartStep { return StartStep{Do: StartWaits, Missing: missing} }

// NextStart names the next step for a task that Decide launches. A step that reads, records or confirms
// something brings a new fact, and the decision is then taken again; a refused or failed step does too.
func NextStart(f StartFacts) StartStep {
	if f.Failure != FailureNone {
		return afterFailure(f)
	}
	if step, left := nextSettle(f); left {
		return step
	}
	w, l := f.Worker, f.Launch
	runs := w.Process == ProcessRuns
	byCommand := f.StartsByCommand
	if runs {
		byCommand = f.RunsByCommand
	}
	free := runs && w.State == WorkerFree
	switch {
	case byCommand && f.Message == MessageRelaunch:
		return StartStep{Do: DropMessage}
	case w.State == WorkerInTurn:
		return inTurn(f)
	case f.AwaitsPod:
		return startWaits(MissingPodRound)
	case f.PodPlaceOnly:
		return StartStep{Do: RefusePodPlace}
	case free && f.Place == PlaceUnread:
		return StartStep{Do: ReadPlace}
	case free && f.Place == PlaceUnproved:
		return StartStep{Do: StartWaits, Missing: MissingSession, Unbound: true}
	}
	step, decided := heldMessage(f, free, byCommand)
	if decided {
		return step
	}
	sessionOwed := free && l.Session == ""
	switch {
	case f.Unbound:
		return StartStep{Do: RefusePlacement}
	case f.RevisionMissing && f.ImportedPull == Unread:
		return StartStep{Do: ReadImportedPull}
	case f.RevisionMissing && f.ImportedPull == No && l.Generation != 0 && !sessionOwed:
		return startWaits(MissingRegistration)
	case f.RevisionMissing && f.ImportedPull == No:
		return StartStep{Do: RefuseRevision}
	}
	way := servingWay(f, step, free)
	switch {
	case way.Do < AttachProcess:
		return way
	case !f.Confirmed:
		way.Do, way.Way = ConfirmLaunch, way.Do
	case f.PullClosed && way.Do != AttachProcess && way.Do != AwaitSession:
		return startWaits(MissingOpenPull)
	}
	return way
}

// inTurn is the step for a worker in its turn. A worker that reads its tasks by command takes a launch of its own
// issue as a free worker does, where its process and its session can stay as they are. That launch is bound to
// nothing yet, or the worker's process was started for it. Every other step waits for the end of the turn.
func inTurn(f StartFacts) StartStep {
	l := f.Launch
	unbound := l.Generation == 0 && !l.Process && !l.Prepared
	if f.Worker.Process == ProcessRuns && f.RunsByCommand && !f.Outside && f.Message == MessageNone && l.Session == "" &&
		(unbound || f.Worker.OwnsLaunch) {
		f.Worker.State = WorkerFree
		step := NextStart(f)
		switch {
		case step.Do == ReadPlace, step.Do == ReadImportedPull, step.Do == ReadSessionFit,
			step.Do == ConfirmLaunch && step.Way == AttachProcess, step.Do == AttachProcess:
			return step
		}
	}
	return startWaits(MissingTurnEnd)
}

// afterFailure says what a failed start of a process waits for, or how its launch ends.
func afterFailure(f StartFacts) StartStep {
	switch f.Failure {
	case FailureRefused:
		return StartStep{Do: RefuseLaunch}
	case FailureStopHolds:
		return startWaits(MissingStopEnd)
	case FailureProcessStays:
		return startWaits(MissingProcessEnd)
	case FailurePodRound:
		return startWaits(MissingPodRound)
	case FailureFailedPod:
		return startWaits(MissingFailedPodEnd)
	case FailureOldLauncher:
		return startWaits(MissingLauncher)
	case FailurePreparation:
		return startWaits(MissingPreparation)
	case FailurePodHeld:
		return startWaits(MissingFreePod)
	case FailurePaced:
		return startWaits(MissingPace)
	case FailureCheckout:
		if f.Launch.Session != "" {
			return startWaits(MissingCheckout)
		}
		return StartStep{Do: EndMismatch}
	case FailureRetrospectiveCheckout:
		return startWaits(MissingCheckout)
	}
	return StartStep{Do: ReturnFailure}
}

const (
	messageOfOther      = "the held message is not the recovery notice of this unbound launch"
	messageOfOtherStart = "the recovery notice does not match the recorded predecessor process"
	otherWorkspace      = "the live session is not in this task's bound workspace"
)

// heldMessage decides what becomes of the message that the worker holds. It answers false when the start
// goes on, with what the start does with the message.
func heldMessage(f StartFacts, free, byCommand bool) (step StartStep, decided bool) {
	w, l := f.Worker, f.Launch
	runs := w.Process == ProcessRuns
	sessionOwed := free && l.Session == ""
	waits := func(reason string) (StartStep, bool) {
		step := startWaits(MissingMessageEnd)
		if byCommand {
			step.Reason = reason
		}
		return step, true
	}
	resumesImport := l.Session != "" && l.Generation == 0 && w.Session == l.Session &&
		w.State == WorkerQueued && w.Process == ProcessNone
	switch message := f.Message; {
	case message == MessageNone:
		return StartStep{}, false
	case message == MessageImported:
		return StartStep{Adopt: true}, false
	case resumesImport && (message == MessageOther || message == MessageRelaunch):
		return StartStep{}, false
	case message == MessageOfLaunch && byCommand:
		return StartStep{Do: DropMessage}, true
	case message == MessageOfLaunch && !sessionOwed && (runs || l.Generation != 0):
		return StartStep{Do: SendMessage}, true
	case message == MessageOfLaunch:
		return StartStep{Adopt: true}, false
	case message == MessageOther && !byCommand && !runs && f.StartsForMessage:
		return StartStep{Do: StartForMessage}, true
	case f.Outside || l.Outside || message != MessageRelaunch || l.Number <= 1 || l.Ended:
		return waits(messageOfOther)
	case sessionOwed && w.Session != "" && w.OwnsLaunch:
		return StartStep{NoticeOnly: true}, false
	case l.Generation != 0 || l.Process || l.Session != "" || l.NoticeDiffers:
		return waits(messageOfOther)
	}
	switch f.Predecessor {
	case PredecessorUnread:
		return StartStep{Do: ReadPredecessor}, true
	case PredecessorUnknown:
		return startWaits(MissingMessageEnd), true
	case PredecessorDiffers:
		return waits(messageOfOtherStart)
	}
	return StartStep{Notice: true}, false
}

// servingWay decides which process and which session serve the task. Its answer is a wait, a read or a
// record to make first, or one of the ways from AttachProcess on.
func servingWay(f StartFacts, step StartStep, free bool) StartStep {
	w, l := f.Worker, f.Launch
	runs := w.Process == ProcessRuns
	waits := startWaits(MissingSession)
	held := l.Session
	if f.Dispatch.Session != "" {
		if held != "" && held != f.Dispatch.Session {
			return waits
		}
		held = f.Dispatch.Session
	}
	endedQueued := w.State == WorkerQueued && w.Process == ProcessEnded
	kept := w.State == WorkerQueued && w.Process == ProcessNone && !l.Prepared
	unbound := l.Generation == 0 && held == ""
	if free && f.Outside && (!w.OwnsLaunch || f.Place == PlaceDiffers) {
		return waits
	}
	var replace string
	switch {
	case free && f.Place == PlaceDiffers:
		replace = otherWorkspace
	case !f.Outside && unbound && w.Session != "" && (free || endedQueued || kept):
		if !f.Fit.Read {
			return StartStep{Do: ReadSessionFit}
		}
		replace = f.Fit.Mismatch
	}
	restart := free && !f.Outside && replace == "" && unbound && (f.NeedsNewProcess || f.Place == PlaceRestarts)
	attach := free && replace == "" && !restart && w.Session != ""
	if f.Outside && !attach && (l.Generation != 0 || runs) {
		return waits
	}
	dispatchOnly := !f.Outside && f.Dispatch.Session != "" && f.Dispatch.Open && l.Session == "" && l.Generation == 0 &&
		!l.Process && !l.Prepared && !l.Ended
	resume := !f.Outside && w.State == WorkerQueued && w.Process == ProcessNone && !l.Prepared && l.Generation == 0 &&
		!l.Process && held != "" && (l.Session == held || dispatchOnly) && w.HoldsSession && !f.Dispatch.KeyBound
	if held != "" && !resume && !(attach && w.Session == held) {
		if dispatchOnly && endedQueued && w.HoldsSession {
			return StartStep{Do: RecordProcess}
		}
		waits.Unbound = dispatchOnly
		return waits
	}
	if (attach || restart) && unbound && w.InPodRound {
		return startWaits(MissingPodRound)
	}
	if (step.Notice || step.NoticeOnly) && replace != "" {
		return StartStep{Do: DropMessage}
	}
	boundSession := f.Dispatch.ReportRoute && f.Dispatch.Session == w.Session
	keyed := attach && (f.Dispatch.KeyBound || f.RunsWithKey && !boundSession)
	switch {
	case keyed && (l.Generation != 0 && l.Generation != w.Generation || l.Process && !w.OwnsLaunch):
		return waits
	case keyed && !w.KeyRegistered:
		return startWaits(MissingKey)
	}
	awaits := l.Generation != 0 || replace == "" && !restart && runs
	if !attach && !resume && awaits && f.Dispatch.ReportRoute {
		return startWaits(MissingRegistration)
	}
	step.ByCommand = f.StartsByCommand
	switch {
	case attach:
		step.Do, step.ByCommand, step.Keyed = AttachProcess, f.RunsByCommand, keyed
	case awaits:
		step.Do, step.ByCommand = AwaitSession, f.RunsByCommand
	case resume:
		step.Do, step.SessionUntold = ResumeSession, f.StartsWithKey && f.Dispatch.Session == ""
	case replace != "":
		step.Do, step.Reason = ReplaceSession, replace
	case restart:
		step.Do = RestartProcess
	default:
		step.Do = StartProcess
	}
	return step
}

package texts

// This file is the one list. It holds the kind constants and the list of entries, and nothing
// else. A script reads each quoted lower-case word of this file as a kind. So the file has no
// import, no struct tag, and no quoted word that is not the name of a kind. The entry type, the
// forms, the readers, the urgencies and the rules are in the other files of the package.

// The tasks: the prompts that the daemon sends a session.
const (
	PhaseAssignment Kind = "phase-assignment"
	PhaseResume     Kind = "phase-resume"
	RootResume      Kind = "root-resume"
	CheckLook       Kind = "check-look"
	ArchitectStart  Kind = "architect-start"
	KeptDecisions   Kind = "kept-decisions"
	PodWake         Kind = "pod-wake"
	ControllerStart Kind = "controller-start"
	DesignNews      Kind = "design-news"
	ChildrenMerged  Kind = "children-merged"
	RestingRoots    Kind = "resting-roots"
)

// The parts that a start puts before a task. Each is a task too.
const (
	RelaunchNote         Kind = "relaunch-note"
	CutTurnNote          Kind = "cut-turn-note"
	AbandonedSessionNote Kind = "abandoned-session-note"
	OutOfMemoryNote      Kind = "out-of-memory-note"
	ProviderErrorNote    Kind = "provider-error-note"
	SentAgainNote        Kind = "sent-again-note"
	BranchStartNote      Kind = "branch-start-note"
)

// The notices to the architect that owns an issue.
const (
	PhaseFinished           Kind = "phase-finished"
	WorkerDied              Kind = "worker-died"
	WorkerStalled           Kind = "worker-stalled"
	WorkerSilent            Kind = "worker-silent"
	WorkerBackgroundStalled Kind = "worker-background-stalled"
	Held                    Kind = "held"
	PRBlocked               Kind = "pr-blocked"
	PRMerged                Kind = "pr-merged"
	PRMergedIntoBase        Kind = "pr-merged-into-base"
	PRClosedUnmerged        Kind = "pr-closed-unmerged"
	PullRequestMissing      Kind = "pull-request-missing"
	MessageRefused          Kind = "message-refused"
	DesignApproved          Kind = "design-approved"
	DesignChangesRequested  Kind = "design-changes-requested"
	CarriedGateOpened       Kind = "carried-gate-opened"
	ChildClosed             Kind = "child-closed"
	ChildStatus             Kind = "child-status"
	ChildrenFirst           Kind = "children-first"
	ChildReleaseStalled     Kind = "child-release-stalled"
	ChildNotRecorded        Kind = "child-not-recorded"
	CatchUp                 Kind = "catch-up"
	ChecksRed               Kind = "checks-red"
	ReviewStuck             Kind = "review-stuck"
	StatusReasserted        Kind = "status-reasserted"
	VolumeNearFull          Kind = "volume-near-full"
	SessionLost             Kind = "session-lost"
	SessionForgotten        Kind = "session-forgotten"
	SessionStoreFault       Kind = "session-store-fault"
	TaskStopped             Kind = "task-stopped"
	PlanNotTaken            Kind = "plan-not-taken"
	RetroHeld               Kind = "retro-held"
	AwaitingChildren        Kind = "awaiting-children"
	BasisEnded              Kind = "basis-ended"
	BasisChangesRequested   Kind = "basis-changes-requested"
	RestingRoot             Kind = "resting-root"
	HookPromptUndelivered   Kind = "hook-prompt-undelivered"
	WorkspaceKept           Kind = "workspace-kept"
	WorkspaceTaken          Kind = "workspace-taken"
	ProviderErrors          Kind = "provider-errors"
	ClaimWriteRefused       Kind = "claim-write-refused"
	OwnerStep               Kind = "owner-step"
	BaseMerged              Kind = "base-merged"
	CloseWaits              Kind = "close-waits"
	CheckFailed             Kind = "check-failed"
	CheckUnknown            Kind = "check-unknown"
	CloseWaitNoResult       Kind = "close-wait-no-result"
	CloseWaitStanding       Kind = "close-wait-standing"
	ChecksUnapproved        Kind = "checks-unapproved"
	DefectReported          Kind = "defect-reported"
	NextChange              Kind = "next-change"
	NextChangeCount         Kind = "next-change-count"
	NextChangeWorkspace     Kind = "next-change-workspace"
	BranchRefused           Kind = "branch-refused"
	PRClosedOthersOpen      Kind = "pr-closed-others-open"
	PRHoldsClose            Kind = "pr-holds-close"
	PRLinkRefused           Kind = "pr-link-refused"
	WorkspaceNoReader       Kind = "workspace-no-reader"
)

// The notices to the controller.
const (
	Triage              Kind = "triage"
	SlotFree            Kind = "slot-free"
	Todo                Kind = "todo"
	Tick                Kind = "tick"
	KeptDecisionNotice  Kind = "parked-decision"
	UpdateStalled       Kind = "update-stalled"
	TreeStalled         Kind = "tree-stalled"
	ArchitectStalled    Kind = "architect-stalled"
	PodWaitHeld         Kind = "pod-wait-held"
	MemoryGuardKill     Kind = "memory-guard-kill"
	ProjectPaused       Kind = "project-paused"
	ProjectResumed      Kind = "project-resumed"
	IntakeGaveUp        Kind = "intake-gave-up"
	ClosedCheckFailed   Kind = "closed-check-failed"
	ArchitectEscalation Kind = "architect-escalation"
	StallStopped        Kind = "stall-stopped"
)

// The role messages: the messages that the daemon publishes to a role.
const (
	CISettled             Kind = "ci-settled"
	GateMoved             Kind = "gate-moved"
	ApprovedRoundStuck    Kind = "approved-round-stuck"
	MemoryKill            Kind = "memory-kill"
	HookPrompt            Kind = "hook-prompt"
	CapPrompt             Kind = "cap-prompt"
	UpdateAsk             Kind = "update-ask"
	MergeQueueRemoval     Kind = "merge-queue-removal"
	MergeForwardAsk       Kind = "merge-forward-ask"
	MergeForwardHold      Kind = "merge-forward-hold"
	MergeForwardLanded    Kind = "merge-forward-landed"
	MergeForwardReview    Kind = "merge-forward-review"
	IdleReleaseDeclined   Kind = "idle-release-declined"
	PodKept               Kind = "pod-kept"
	PhaseEnded            Kind = "phase-ended"
	MergeForwardDropped   Kind = "merge-forward-dropped"
	MergeForwardWithdrawn Kind = "merge-forward-withdrawn"
	ConflictNotice        Kind = "conflict-notice"
	ClosedTurn            Kind = "closed-turn"
)

// list is the one list: one entry for each kind, in the order of the constants above.
var list = []Entry{
	{Kind: PhaseAssignment, Form: Task, Record: PhaseAssignmentRecord{}, Readers: toPhaseWorkers, DeploymentReaders: true},
	{Kind: PhaseResume, Form: Task, Record: PhaseResumeRecord{}, Readers: toPhaseWorkers, DeploymentReaders: true},
	{Kind: RootResume, Form: Task, Record: RootResumeRecord{}, Readers: toArchitect},
	{Kind: CheckLook, Form: Task, Record: CheckLookRecord{}, Readers: toCheckRoles, DeploymentReaders: true},
	{Kind: ArchitectStart, Form: Task, Record: ArchitectStartRecord{}, Readers: toArchitect},
	{Kind: KeptDecisions, Form: Task, Record: KeptDecisionsRecord{}, Readers: toArchitect},
	{Kind: PodWake, Form: Task, Record: PodWakeRecord{}, Readers: toPodRoles, DeploymentReaders: true},
	{Kind: ControllerStart, Form: Task, Record: ControllerStartRecord{}, Readers: toController},
	{Kind: DesignNews, Form: Task, Record: DesignNewsRecord{}, Readers: toPodRoles, DeploymentReaders: true},
	{Kind: ChildrenMerged, Form: Task, Record: ChildrenMergedRecord{}, Readers: toHeldPhaseWorkers, DeploymentReaders: true},
	{Kind: RestingRoots, Form: Task, Record: RestingRootsRecord{}, Readers: toArchitect},

	{Kind: RelaunchNote, Form: Task, Record: RelaunchNoteRecord{}, Readers: toEveryRole, DeploymentReaders: true},
	{Kind: CutTurnNote, Form: Task, Record: CutTurnNoteRecord{}, Readers: toEveryRole, DeploymentReaders: true},
	{Kind: AbandonedSessionNote, Form: Task, Record: AbandonedSessionNoteRecord{}, Readers: toEveryRole, DeploymentReaders: true},
	{Kind: OutOfMemoryNote, Form: Task, Record: OutOfMemoryNoteRecord{}, Readers: toPodRoles, DeploymentReaders: true},
	{Kind: ProviderErrorNote, Form: Task, Record: ProviderErrorNoteRecord{}, Readers: toEveryRole, DeploymentReaders: true},
	{Kind: SentAgainNote, Form: Task, Record: SentAgainNoteRecord{}, Readers: toEveryRole, DeploymentReaders: true},
	{Kind: BranchStartNote, Form: Task, Record: BranchStartNoteRecord{}, Readers: toPhaseWorkers, DeploymentReaders: true},

	{Kind: PhaseFinished, Form: Notice, Record: PhaseFinishedRecord{}, Readers: toArchitect, Urgency: phaseFinishedUrgency},
	{Kind: WorkerDied, Form: Notice, Record: WorkerDiedRecord{}, Readers: toArchitectAndController},
	{Kind: WorkerStalled, Form: Notice, Record: WorkerStalledRecord{}, Readers: toArchitectAndController},
	{Kind: WorkerSilent, Form: Notice, Record: WorkerSilentRecord{}, Readers: toArchitect},
	{Kind: WorkerBackgroundStalled, Form: Notice, Record: WorkerBackgroundStalledRecord{}, Readers: toArchitect},
	{Kind: Held, Form: Notice, Record: HeldRecord{}, Readers: toArchitectAndController, Urgency: heldUrgency},
	{Kind: PRBlocked, Form: Notice, Record: PRBlockedRecord{}, Readers: toArchitect},
	{Kind: PRMerged, Form: Notice, Record: PRMergedRecord{}, Readers: toArchitect, Urgency: lowToArchitect},
	{Kind: PRMergedIntoBase, Form: Notice, Record: PRMergedIntoBaseRecord{}, Readers: toArchitect},
	{Kind: PRClosedUnmerged, Form: Notice, Record: PRClosedUnmergedRecord{}, Readers: toArchitect},
	{Kind: PullRequestMissing, Form: Notice, Record: PullRequestMissingRecord{}, Readers: toArchitect},
	{Kind: MessageRefused, Form: Notice, Record: MessageRefusedRecord{}, Readers: toArchitect},
	{Kind: DesignApproved, Form: Notice, Record: DesignApprovedRecord{}, Readers: toArchitect},
	{Kind: DesignChangesRequested, Form: Notice, Record: DesignChangesRequestedRecord{}, Readers: toArchitect},
	{Kind: CarriedGateOpened, Form: Notice, Record: CarriedGateOpenedRecord{}, Readers: toArchitect},
	{Kind: ChildClosed, Form: Notice, Record: ChildClosedRecord{}, Readers: toArchitect},
	{Kind: ChildStatus, Form: Notice, Record: ChildStatusRecord{}, Readers: toArchitect, Urgency: childStatusUrgency},
	{Kind: ChildrenFirst, Form: Notice, Record: ChildrenFirstRecord{}, Readers: toArchitect},
	{Kind: ChildReleaseStalled, Form: Notice, Record: ChildReleaseStalledRecord{}, Readers: toArchitect},
	{Kind: ChildNotRecorded, Form: Notice, Record: ChildNotRecordedRecord{}, Readers: toArchitect},
	{Kind: CatchUp, Form: Notice, Record: CatchUpRecord{}, Readers: toArchitect},
	{Kind: ChecksRed, Form: Notice, Record: ChecksRedRecord{}, Readers: toArchitect, Urgency: checksRedUrgency},
	{Kind: ReviewStuck, Form: Notice, Record: ReviewStuckRecord{}, Readers: toArchitect},
	{Kind: StatusReasserted, Form: Notice, Record: StatusReassertedRecord{}, Readers: toArchitect},
	{Kind: VolumeNearFull, Form: Notice, Record: VolumeNearFullRecord{}, Readers: toArchitect},
	{Kind: SessionLost, Form: Notice, Record: SessionLostRecord{}, Readers: toArchitect},
	{Kind: SessionForgotten, Form: Notice, Record: SessionForgottenRecord{}, Readers: toArchitect},
	{Kind: SessionStoreFault, Form: Notice, Record: SessionStoreFaultRecord{}, Readers: toController},
	{Kind: TaskStopped, Form: Notice, Record: TaskStoppedRecord{}, Readers: toArchitect},
	{Kind: PlanNotTaken, Form: Notice, Record: PlanNotTakenRecord{}, Readers: toArchitect, Urgency: lowToArchitect},
	{Kind: RetroHeld, Form: Notice, Record: RetroHeldRecord{}, Readers: toArchitect, Urgency: lowToArchitect},
	{Kind: AwaitingChildren, Form: Notice, Record: AwaitingChildrenRecord{}, Readers: toArchitect},
	{Kind: BasisEnded, Form: Notice, Record: BasisEndedRecord{}, Readers: toArchitect},
	{Kind: BasisChangesRequested, Form: Notice, Record: BasisChangesRequestedRecord{}, Readers: toArchitect},
	{Kind: RestingRoot, Form: Notice, Record: RestingRootRecord{}, Readers: toArchitect, Urgency: restingRootUrgency},
	{Kind: HookPromptUndelivered, Form: Notice, Record: HookPromptUndeliveredRecord{}, Readers: toArchitect},
	{Kind: WorkspaceKept, Form: Notice, Record: WorkspaceKeptRecord{}, Readers: toArchitectAndController},
	{Kind: WorkspaceTaken, Form: Notice, Record: WorkspaceTakenRecord{}, Readers: toArchitectAndController},
	{Kind: ProviderErrors, Form: Notice, Record: ProviderErrorsRecord{}, Readers: toArchitectAndController},
	{Kind: ClaimWriteRefused, Form: Notice, Record: ClaimWriteRefusedRecord{}, Readers: toArchitectAndController},
	{Kind: OwnerStep, Form: Notice, Record: OwnerStepRecord{}, Readers: toArchitect},
	{Kind: BaseMerged, Form: Notice, Record: BaseMergedRecord{}, Readers: toArchitect},
	{Kind: CloseWaits, Form: Notice, Record: CloseWaitsRecord{}, Readers: toArchitect},
	{Kind: CheckFailed, Form: Notice, Record: CheckFailedRecord{}, Readers: toArchitect},
	{Kind: CheckUnknown, Form: Notice, Record: CheckUnknownRecord{}, Readers: toArchitect},
	{Kind: CloseWaitNoResult, Form: Notice, Record: CloseWaitNoResultRecord{}, Readers: toArchitect},
	{Kind: CloseWaitStanding, Form: Notice, Record: CloseWaitStandingRecord{}, Readers: toArchitect},
	{Kind: ChecksUnapproved, Form: Notice, Record: ChecksUnapprovedRecord{}, Readers: toArchitect},
	{Kind: DefectReported, Form: Notice, Record: DefectReportedRecord{}, Readers: toArchitect},
	{Kind: NextChange, Form: Notice, Record: NextChangeRecord{}, Readers: toArchitect},
	{Kind: NextChangeCount, Form: Notice, Record: NextChangeCountRecord{}, Readers: toArchitectAndController},
	{Kind: NextChangeWorkspace, Form: Notice, Record: NextChangeWorkspaceRecord{}, Readers: toArchitect},
	{Kind: BranchRefused, Form: Notice, Record: BranchRefusedRecord{}, Readers: toArchitect},
	{Kind: PRClosedOthersOpen, Form: Notice, Record: PRClosedOthersOpenRecord{}, Readers: toArchitect},
	{Kind: PRHoldsClose, Form: Notice, Record: PRHoldsCloseRecord{}, Readers: toArchitect},
	{Kind: PRLinkRefused, Form: Notice, Record: PRLinkRefusedRecord{}, Readers: toArchitect},
	{Kind: WorkspaceNoReader, Form: Notice, Record: WorkspaceNoReaderRecord{}, Readers: toArchitectAndController},

	{Kind: Triage, Form: ControllerNotice, Record: TriageRecord{}, Readers: toController},
	{Kind: SlotFree, Form: ControllerNotice, Record: SlotFreeRecord{}, Readers: toController},
	{Kind: Todo, Form: ControllerNotice, Record: TodoRecord{}, Readers: toController},
	{Kind: Tick, Form: ControllerNotice, Record: TickRecord{}, Readers: toController},
	{Kind: KeptDecisionNotice, Form: ControllerNotice, Record: KeptDecisionRecord{}, Readers: toController},
	{Kind: UpdateStalled, Form: ControllerNotice, Record: UpdateStalledRecord{}, Readers: toController},
	{Kind: TreeStalled, Form: ControllerNotice, Record: TreeStalledRecord{}, Readers: toController},
	{Kind: ArchitectStalled, Form: ControllerNotice, Record: ArchitectStalledRecord{}, Readers: toController},
	{Kind: PodWaitHeld, Form: ControllerNotice, Record: PodWaitHeldRecord{}, Readers: toController},
	{Kind: MemoryGuardKill, Form: ControllerNotice, Record: MemoryGuardKillRecord{}, Readers: toController},
	{Kind: ProjectPaused, Form: ControllerNotice, Record: ProjectPausedRecord{}, Readers: toController},
	{Kind: ProjectResumed, Form: ControllerNotice, Record: ProjectResumedRecord{}, Readers: toController},
	{Kind: IntakeGaveUp, Form: ControllerNotice, Record: IntakeGaveUpRecord{}, Readers: toController},
	{Kind: ClosedCheckFailed, Form: ControllerNotice, Record: ClosedCheckFailedRecord{}, Readers: toController},
	{Kind: ArchitectEscalation, Form: ControllerNotice, Record: ArchitectEscalationRecord{}, Readers: toController},
	{Kind: StallStopped, Form: ControllerNotice, Record: StallStoppedRecord{}, Readers: toController},

	{Kind: CISettled, Form: RoleMessage, Record: CISettledRecord{}, Readers: toPodRoles, DeploymentReaders: true, Urgency: ciSettledUrgency},
	{Kind: GateMoved, Form: RoleMessage, Record: GateMovedRecord{}, Readers: toPodRoles, DeploymentReaders: true},
	{Kind: ApprovedRoundStuck, Form: RoleMessage, Record: ApprovedRoundStuckRecord{}, Readers: toReviewer},
	{Kind: MemoryKill, Form: RoleMessage, Record: MemoryKillRecord{}, Readers: toPodRoles, DeploymentReaders: true},
	{Kind: HookPrompt, Form: RoleMessage, Record: HookPromptRecord{}, Readers: toPhaseWorkers, DeploymentReaders: true},
	{Kind: CapPrompt, Form: RoleMessage, Record: CapPromptRecord{}, Readers: toTaskAgents, DeploymentReaders: true},
	{Kind: UpdateAsk, Form: RoleMessage, Record: UpdateAskRecord{}, Readers: toPodRoles, DeploymentReaders: true},
	{Kind: MergeQueueRemoval, Form: RoleMessage, Record: MergeQueueRemovalRecord{}, Readers: toMerger},
	{Kind: MergeForwardAsk, Form: RoleMessage, Record: MergeForwardAskRecord{}, Readers: toMergeForwardAskers, DeploymentReaders: true},
	{Kind: MergeForwardHold, Form: RoleMessage, Record: MergeForwardHoldRecord{}, Readers: toHoldingWorkers, DeploymentReaders: true},
	{Kind: MergeForwardLanded, Form: RoleMessage, Record: MergeForwardLandedRecord{}, Readers: toHoldingWorkers, DeploymentReaders: true},
	{Kind: MergeForwardReview, Form: RoleMessage, Record: MergeForwardReviewRecord{}, Readers: toReviewer},
	{Kind: IdleReleaseDeclined, Form: RoleMessage, Record: IdleReleaseDeclinedRecord{}, Readers: toPodRoles, DeploymentReaders: true},
	{Kind: PodKept, Form: RoleMessage, Record: PodKeptRecord{}, Readers: toPhaseWorkers, DeploymentReaders: true},
	{Kind: PhaseEnded, Form: RoleMessage, Record: PhaseEndedRecord{}, Readers: toHeldPhaseWorkers, DeploymentReaders: true},
	{Kind: MergeForwardDropped, Form: RoleMessage, Record: MergeForwardDroppedRecord{}, Readers: toMergeForwardAskers, DeploymentReaders: true},
	{Kind: MergeForwardWithdrawn, Form: RoleMessage, Record: MergeForwardWithdrawnRecord{}, Readers: toImplementer, DeploymentReaders: true},
	{Kind: ConflictNotice, Form: RoleMessage, Record: ConflictNoticeRecord{}, Readers: toPodRoles, DeploymentReaders: true},
	{Kind: ClosedTurn, Form: RoleMessage, Record: ClosedTurnRecord{}, Readers: toPodRoles, DeploymentReaders: true},
}

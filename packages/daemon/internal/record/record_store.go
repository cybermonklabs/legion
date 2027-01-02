package record

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type Store interface {
	InitFlowBoot(ctx context.Context, tx pgx.Tx, project string, at time.Time) error
	FlowReadingsTx(ctx context.Context, tx pgx.Tx, project string, at time.Time, unknown map[string][]string) ([]FlowRun, []FlowReading, error)
	OpenFlowRun(ctx context.Context, tx pgx.Tx, issue Issue, at time.Time, by string, holdsSlot bool) error
	EndFlowRun(ctx context.Context, tx pgx.Tx, issue Issue, at time.Time, by string) error
	EndTreeFlowRuns(ctx context.Context, tx pgx.Tx, root Issue, at time.Time, by string) error
	OpenFlowRunOf(ctx context.Context, tx pgx.Tx, issue Issue) (*FlowRun, error)
	ObserveFlowMerge(ctx context.Context, tx pgx.Tx, project string, pr PullRequest, at time.Time) error
	FlowMergeObservation(ctx context.Context, tx pgx.Tx, project string, pr PullRequest, beganAt time.Time, otherRepo string) (legacy, observedInRun bool, err error)
	DeliverFlowRun(ctx context.Context, tx pgx.Tx, id int64, issue Issue, pr PullRequest, at time.Time, otherRepo string) (bool, error)
	MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (fresh bool, err error)

	Processed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error)
	PreparedTaskBrief(ctx context.Context, tx pgx.Tx, binding string) (string, error)
	Issue(ctx context.Context, tx pgx.Tx, key string) (*Issue, error)
	GoalCheckOf(ctx context.Context, tx pgx.Tx, issue string) (*GoalCheck, error)
	GoalChecks(ctx context.Context, tx pgx.Tx, project string) (map[string]GoalCheck, error)
	GoalChecksOfIssue(ctx context.Context, tx pgx.Tx, project, issue string) (map[string]GoalCheck, error)
	PutGoalCheck(ctx context.Context, tx pgx.Tx, goal GoalCheck) error
	EndGoalCheck(ctx context.Context, tx pgx.Tx, issue string) ([]DroppedGoalNotice, error)
	EndGoalChecksOfProject(ctx context.Context, tx pgx.Tx, project string) ([]DroppedGoalNotice, error)
	GoalCheckNoticePending(ctx context.Context, tx pgx.Tx, issue, opening string) (bool, error)
	Issues(ctx context.Context, tx pgx.Tx) ([]Issue, error)
	ProjectIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)
	LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)

	PublicationIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)

	IssuesOf(ctx context.Context, tx pgx.Tx, project string, keys []string) ([]Issue, error)

	IssuesByKey(ctx context.Context, tx pgx.Tx, keys []string) ([]Issue, error)

	AncestorsOf(ctx context.Context, tx pgx.Tx, project string, keys []string) ([]Issue, error)

	RootsBeneath(ctx context.Context, tx pgx.Tx, project, key string) ([]Issue, error)

	QueuedRootsUnder(ctx context.Context, tx pgx.Tx, key string) ([]Issue, error)

	QueuedConflictNotice(ctx context.Context, tx pgx.Tx, issue string, owner claim.Token, conflict ConflictDelivery) (bool, error)

	PutConflictNotice(ctx context.Context, tx pgx.Tx, issue, repo string, number int, notice ConflictNoticeState) error

	SlottedIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)

	PutStanding(ctx context.Context, tx pgx.Tx, issue Issue, stands PhaseCopy) error

	PutStandingNotingGatewayClass(ctx context.Context, tx pgx.Tx, issue Issue, stands PhaseCopy) (StandingWrite, error)
	BindSlot(ctx context.Context, tx pgx.Tx, issue string, binding SlotBinding) error
	ClearSlotBinding(ctx context.Context, tx pgx.Tx, issue string) error
	ClearSlotOwed(ctx context.Context, tx pgx.Tx, issue string) error

	MarkIssueMoved(ctx context.Context, tx pgx.Tx, key string, at time.Time) error
	ForgetTodoMove(ctx context.Context, tx pgx.Tx, key string) error
	ConfirmPriority(ctx context.Context, tx pgx.Tx, shown Issue) (bool, error)
	LockCurrentIssue(ctx context.Context, tx pgx.Tx, copied Issue) (bool, error)
	KeepIssue(ctx context.Context, tx pgx.Tx, copied Issue) error

	MarkStopped(ctx context.Context, tx pgx.Tx, keys []string, by string) ([]string, error)
	MarkStoppedBy(ctx context.Context, tx pgx.Tx, keys []string, by, actor string) ([]string, error)
	ClaimStopSeen(ctx context.Context, tx pgx.Tx, issue, by string, seq int64, at time.Time) (bool, error)
	ResumeStopped(ctx context.Context, tx pgx.Tx, key string) ([]string, error)
	ResumeOwnStop(ctx context.Context, tx pgx.Tx, key, actor string, seq int64) ([]string, error)
	IssueStop(ctx context.Context, tx pgx.Tx, key string) (by, actor string, err error)
	HoldStopSeq(ctx context.Context, tx pgx.Tx, key, by string, seq int64) (bool, error)

	MarkHoldBegan(ctx context.Context, tx pgx.Tx, key string, at time.Time) error

	UnfilledIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)
	FillIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, defaultBranch, githubRepo string) error

	UnnamedIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error)
	NameIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, githubRepo string) error

	CorrectIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, defaultBranch, githubRepo string, at time.Time) (bool, error)

	MarkPullRequestEndedWhileLeft(ctx context.Context, tx pgx.Tx, repo string, number int) error

	ReopenPullRequestsEndedWhileLeft(ctx context.Context, tx pgx.Tx, issue, repo string) (reopened, open []int, err error)

	ReopenPullRequestEndedWhileLeft(ctx context.Context, tx pgx.Tx, repo string, number int, reopenedAt *time.Time) (bool, error)
	MarkPullRequestMergeStateUnread(ctx context.Context, tx pgx.Tx, repo string, number int) error

	NoteIssueRepositoryChange(ctx context.Context, tx pgx.Tx, key string, change *RepositoryChange) error

	HandedOffWithoutOpenOrMergedPullRequest(ctx context.Context, tx pgx.Tx, project string) ([]HandedOff, error)

	RepoNote(ctx context.Context, tx pgx.Tx, issue string) (*RepoNote, error)
	PutRepoNote(ctx context.Context, tx pgx.Tx, note RepoNote) error

	PutDispatchIssue(ctx context.Context, tx pgx.Tx, reading DispatchReading) error
	PutDispatchIssues(ctx context.Context, tx pgx.Tx, readings []DispatchReading) error
	BeginDispatchRecovery(ctx context.Context, tx pgx.Tx, project, listing string) (int64, error)
	StageDispatchRecovery(ctx context.Context, tx pgx.Tx, generation int64, readings []DispatchReading) error
	PublishDispatchRecovery(ctx context.Context, tx pgx.Tx, generation int64) error
	AbandonDispatchRecovery(ctx context.Context, tx pgx.Tx, project string) error
	ReclaimDispatchRecovery(ctx context.Context, tx pgx.Tx, project string, limit int) (bool, error)

	TakeDispatchRefill(ctx context.Context, tx pgx.Tx, project string, listed map[string]int64) (removed []string, refilled bool, err error)

	ForgetDispatchIssue(ctx context.Context, tx pgx.Tx, project, key string) error

	PutDispatchClaim(ctx context.Context, tx pgx.Tx, key, holder string, seq int64) error
	DispatchIssues(ctx context.Context, tx pgx.Tx, project string) ([]DispatchIssueRow, error)

	DispatchIssuesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]DispatchIssueRow, error)

	DispatchChildren(ctx context.Context, tx pgx.Tx, parents []string) (map[string][]DispatchIssueRow, error)

	HasDispatchChildren(ctx context.Context, tx pgx.Tx, parent string) (bool, error)

	DispatchClaim(ctx context.Context, tx pgx.Tx, key string) (string, error)

	DispatchIssueApplied(ctx context.Context, tx pgx.Tx, key string) (int64, error)
	DispatchIssuesApplied(ctx context.Context, tx pgx.Tx, keys []string) (map[string]int64, error)
	Phases(ctx context.Context, tx pgx.Tx, issue string) ([]PhaseRow, error)

	AllPhases(ctx context.Context, tx pgx.Tx, project string) (map[string][]PhaseRow, error)
	ListedPhasesOfIssue(ctx context.Context, tx pgx.Tx, issue string) (map[string][]PhaseRow, error)

	ArchitectEntries(ctx context.Context, tx pgx.Tx, issues []string) (map[string]PhaseEntry, error)
	PhasesOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PhaseRow, error)

	PutPhase(ctx context.Context, tx pgx.Tx, phase PhaseRow) error

	MovePhaseToStep(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, task string, place int) error

	PullRequestOfTask(ctx context.Context, tx pgx.Tx, task TaskID) (*PullRequest, error)
	PullRequestOfRun(ctx context.Context, tx pgx.Tx, ref StepRef) (*PullRequest, error)

	PullRequestOfLatestRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*PullRequest, bool, error)

	LatestRunPullRequest(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*RunPullRequest, bool, error)

	MergePullRequest(ctx context.Context, tx pgx.Tx, issue string) (*PullRequest, error)

	TaskPullRequests(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error)
	PullRequestOnBranch(ctx context.Context, tx pgx.Tx, issue, branch string) (*PullRequest, error)
	PullRequestByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*PullRequest, error)

	OpenPullRequestsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]PullRequest, error)

	PullRequestRowOfTask(ctx context.Context, tx pgx.Tx, task TaskID) (*PullRequest, error)
	PullRequestRowOfRun(ctx context.Context, tx pgx.Tx, ref StepRef) (*PullRequest, error)
	PullRequestRowOfLatestRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*PullRequest, bool, error)
	MergePullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*PullRequest, error)
	PullRequestsOfCommit(ctx context.Context, tx pgx.Tx, issue, task string, generation uint64, commit string) ([]CommitPullRequest, error)

	MergeRunPullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*PullRequest, error)
	MergeRunPullRequestRowOfTask(ctx context.Context, tx pgx.Tx, issue, task string) (*PullRequest, error)
	MergeRunPullRequestRows(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error)
	TaskPullRequestRows(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error)

	TaskPullRequestRowsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PullRequest, error)

	LeftPullRequests(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error)
	PullRequestRowOnBranch(ctx context.Context, tx pgx.Tx, issue, branch string) (*PullRequest, error)
	PullRequestRowByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*PullRequest, error)

	PullRequestRepositoriesOfNumber(ctx context.Context, tx pgx.Tx, issue string, number int) ([]string, error)
	OpenPullRequestRowsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]PullRequest, error)
	ClearedPullRequestClock(ctx context.Context, tx pgx.Tx, repo string, number int) (time.Time, error)
	OpenPullRequests(ctx context.Context, tx pgx.Tx, project string) ([]PullRequest, error)

	OpenPullRequestRepositories(ctx context.Context, tx pgx.Tx, project string) ([]string, error)

	OpenPullRequestsOnBase(ctx context.Context, tx pgx.Tx, repo, base string) ([]PullRequest, error)
	PullRequestsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string]PullRequest, error)

	PullRequestSetsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PullRequest, error)

	PutPullRequest(ctx context.Context, tx pgx.Tx, pr PullRequest) error
	CompletePullRequestMerge(ctx context.Context, tx pgx.Tx, issue string, generation uint64, merge Merge) error

	SetPullRequestDraft(ctx context.Context, tx pgx.Tx, repo string, number int, draft bool, at, recordedAt time.Time) (changed bool, err error)
	SetPullRequestBaseMoved(ctx context.Context, tx pgx.Tx, repo string, number int, after string, at time.Time) error

	MovePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int, to string) error

	DeletePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int) error

	ClearEarlierRunPullRequest(ctx context.Context, tx pgx.Tx, issue, repo string, number int) error

	ReplacePullRequestLinks(ctx context.Context, tx pgx.Tx, issue string, links []PullRequestLink) error
	ClaimLinksSeq(ctx context.Context, tx pgx.Tx, key string, seq int64) (bool, error)
	ClaimOwnRowLinks(ctx context.Context, tx pgx.Tx, key string, seq int64) (bool, error)
	NoteLinksOwed(ctx context.Context, tx pgx.Tx, key string, seq int64) (bool, error)
	NoteListedLinksOwed(ctx context.Context, pool pg.BeginPool, project string, revisions map[string]int64) (int, error)
	LinksOwed(ctx context.Context, tx pgx.Tx, project string) ([]OwedLinks, error)
	LinkReadTicket(ctx context.Context, tx pgx.Tx) (int64, error)
	LockPullRequestLinkWrites(ctx context.Context, tx pgx.Tx, key string, desired []int) error
	ReplaceOwnPullRequestLinks(ctx context.Context, tx pgx.Tx, key string, links []PullRequestLink, partner func(string) (string, bool), ticket int64) (OwnLinkWrite, error)

	PullRequestLinksOf(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequestLink, error)
	PullRequestLinksWithRows(ctx context.Context, tx pgx.Tx) ([]LinkWithRow, error)

	PullRequestLinkOf(ctx context.Context, tx pgx.Tx, repo string, number int) (*PullRequestLink, error)

	SetPullRequestLinkTold(ctx context.Context, tx pgx.Tx, repo string, number int, at *time.Time) error
	SetPullRequestLinkRefused(ctx context.Context, tx pgx.Tx, repo string, number int, refused LinkRefusal) error

	MarkPullRequestLinkClearedRead(ctx context.Context, tx pgx.Tx, repo string, number int) error

	PutReviewAssignment(ctx context.Context, tx pgx.Tx, assigned ReviewAssignment) error
	ReviewAssignmentOf(ctx context.Context, tx pgx.Tx, issue string) (*ReviewAssignment, error)
	CompleteReviewAssignment(ctx context.Context, tx pgx.Tx, assigned ReviewAssignment) error

	ProductionCheckAt(ctx context.Context, tx pgx.Tx, issue string, openedAt time.Time) (*ProductionCheck, error)

	NewestProductionCheck(ctx context.Context, tx pgx.Tx, issue string) (*ProductionCheck, error)
	NewestOpenProductionCheck(ctx context.Context, tx pgx.Tx, issue string) (*ProductionCheck, error)
	ProductionChecksOf(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]ProductionCheck, error)
	ProductionChecksOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]ProductionCheck, error)
	OpenProductionChecksOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]ProductionCheck, error)
	SparedThroughLinger(ctx context.Context, tx pgx.Tx, root Issue) (map[string]bool, error)
	PutProductionCheck(ctx context.Context, tx pgx.Tx, check ProductionCheck) error

	CarryProductionChecks(ctx context.Context, tx pgx.Tx, issue, tree string, from, to uint64) error

	OpenProductionChecks(ctx context.Context, tx pgx.Tx) ([]ProductionCheck, error)
	OpenProductionChecksOfTree(ctx context.Context, tx pgx.Tx, tree string) ([]ProductionCheck, error)

	MarkRunStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string, at time.Time, besideMerge bool) error
	MarkRetroStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, at time.Time) error

	OpenRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string,
		openedAt time.Time, agent claim.Token, entry int64) error
	EndRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string, generation uint64,
		endedAt time.Time, outcome RetroOutcome, cause RetroEndCause) (RunRetro, bool, error)

	RunRetro(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*RunRetro, error)
	OpenTaskRetro(ctx context.Context, tx pgx.Tx, key TaskRetroKey, tree string, startedAt, openedAt time.Time, agent claim.Token, entry int64) error
	EndTaskRetro(ctx context.Context, tx pgx.Tx, key TaskRetroKey, endedAt time.Time, outcome RetroOutcome, cause RetroEndCause) (RunRetro, bool, error)
	DropTaskRetroQueued(ctx context.Context, tx pgx.Tx, key TaskRetroKey) error
	RetroOfTask(ctx context.Context, tx pgx.Tx, key TaskRetroKey) (*RunRetro, error)
	RetroOfAgent(ctx context.Context, tx pgx.Tx, issue string, generation uint64, agent claim.Token) (*RunRetro, error)
	RetrosOfRun(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]RunRetro, error)
	OpenRetrosOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]RunRetro, error)

	NewestRunRetro(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error)
	RunBeganAfter(ctx context.Context, tx pgx.Tx, issue Issue, newest *RunRetro, at time.Time) (bool, error)
	NewestRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error)

	OpenRetroOfIssue(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error)
	OpenRetrosOfTree(ctx context.Context, tx pgx.Tx, tree string) ([]RunRetro, error)
	ServesTask(ctx context.Context, tx pgx.Tx, issue string, worker claim.Token) (bool, error)
	ServesRetroTask(ctx context.Context, tx pgx.Tx, issue string, worker claim.Token) (bool, error)
	FailedRetroAgents(ctx context.Context, tx pgx.Tx, project string) ([]FailedRetroAgent, error)

	TreeTakesRetroWake(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error)
	RetrosOfTreeEndedSince(ctx context.Context, tx pgx.Tx, tree string, since time.Time) ([]RunRetro, error)

	CarryRunRetro(ctx context.Context, tx pgx.Tx, issue string, fromGen, toGen uint64, toTree string) error
	CarryRunRules(ctx context.Context, tx pgx.Tx, issue string, from, to uint64) error
	SessionClaimsTree(ctx context.Context, tx pgx.Tx, tree, session string) (bool, error)

	ArchitectIssueOfSession(ctx context.Context, tx pgx.Tx, tree, session string) (string, bool, error)

	SessionOfTree(ctx context.Context, tx pgx.Tx, tree, session string) (bool, error)

	SessionClaim(ctx context.Context, tx pgx.Tx, project, session string) (SessionClaim, bool, error)

	ProjectReleasedClaims(ctx context.Context, tx pgx.Tx, project string) ([]SuspendedClaim, error)

	HolderClaims(ctx context.Context, tx pgx.Tx, projectToken, projectKey string) ([]HolderClaim, error)

	HolderClaimsOfIssue(ctx context.Context, tx pgx.Tx, projectToken, projectKey, issue string) ([]HolderClaim, error)

	AddParkedDecision(ctx context.Context, tx pgx.Tx, decision ParkedDecision) error

	OweDecisionAgain(ctx context.Context, tx pgx.Tx, decision ParkedDecision) error

	ParkedDecisions(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, error)

	UnclaimedKept(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, KeptApproval, error)

	ClaimKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) error

	ReleaseKeptClaims(ctx context.Context, tx pgx.Tx, row int64) ([]string, error)

	ReleaseNoticeClaims(ctx context.Context, tx pgx.Tx, issue string, source int64, named KeptDecisions) error

	ReleaseHeldDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string, marks []DecisionMark) ([]string, error)

	ReleaseHeldApproval(ctx context.Context, tx pgx.Tx, token claim.Token, delivery, tree string, approval KeptApproval) error

	HeldKeptRefs(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) ([]string, error)

	ArchitectLaunches(ctx context.Context, tx pgx.Tx, project string, trees []string) (map[string]uint64, error)

	ArchitectServed(ctx context.Context, tx pgx.Tx, project, tree string) (uint64, int64, error)

	TreeMembersRun(ctx context.Context, tx pgx.Tx, tree string) (bool, error)

	KeepReadmittedApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error
	OweApprovalAgain(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error

	DropReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) error

	DropReadmittedApprovalOf(ctx context.Context, tx pgx.Tx, root string, steps []DesignStep) error

	ForgetClaimedApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval, row int64) (bool, error)
	ReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) (approved, latest int, err error)

	TellChildrenFirst(ctx context.Context, tx pgx.Tx, issue, tree string, generation uint64, at time.Time) (bool, error)

	ForgetKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) (KeptDecisions, error)

	ClaimSession(ctx context.Context, tx pgx.Tx, token claim.Token) (string, plan.AgentID, error)
	ClaimGeneration(ctx context.Context, tx pgx.Tx, token claim.Token) (uint64, error)

	StartSubmittedReview(ctx context.Context, tx pgx.Tx, submitted SubmittedReview) (SubmittedReview, error)
	SetSubmittedReviewAttempt(ctx context.Context, tx pgx.Tx, submitted SubmittedReview) error
	PutSubmittedReview(ctx context.Context, tx pgx.Tx, submitted SubmittedReview) error
	CompletedSubmittedReviewID(ctx context.Context, tx pgx.Tx, issue, request string) (int64, error)
	CompletedReviewsForPull(ctx context.Context, tx pgx.Tx, review SubmittedReview) ([]SubmittedReview, error)
	SubmittedReviewOf(ctx context.Context, tx pgx.Tx, repo string, id int64) (*SubmittedReview, error)

	IssueClaims(ctx context.Context, tx pgx.Tx, project, issue string) ([]IssueClaim, error)

	ClearGeneration(ctx context.Context, tx pgx.Tx, issue Issue, forget KeptForget) ([]string, error)

	ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64, forget KeptForget) ([]string, error)

	ClearChangeGeneration(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error

	PutMergeSnapshot(ctx context.Context, tx pgx.Tx, issue string, merge Merge) (bool, error)

	PutNextChangeStart(ctx context.Context, tx pgx.Tx, issue string, start Merge) error

	FillNextChangeStartHead(ctx context.Context, tx pgx.Tx, issue string, number int, head string) (bool, error)

	CompleteMergeSnapshot(ctx context.Context, tx pgx.Tx, issue string, merge Merge) (Merge, bool, error)
	CompleteMergeSnapshotFromGitHub(ctx context.Context, tx pgx.Tx, issue string, merge Merge) (Merge, bool, error)

	MergeHistoryOf(ctx context.Context, tx pgx.Tx, key string) (MergeHistoryRow, error)

	MergeHistoryRows(ctx context.Context, tx pgx.Tx, project string, repos []string) ([]MergeHistoryRow, error)

	ConfirmNeverMerged(ctx context.Context, tx pgx.Tx, key string) error

	ConsumeNeverMergedConfirmation(ctx context.Context, tx pgx.Tx, key string) (bool, error)

	RecordOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker OwnWriteAsker) (OwnWriteAsker, bool, error)

	DropOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker OwnWriteAsker) error

	LandOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker OwnWriteAsker, landedSeq int64) error

	OwnWriteAskersBelow(ctx context.Context, tx pgx.Tx, issue string, seq int64) ([]OwnWriteAsker, error)

	OwnWriteAskerIssues(ctx context.Context, tx pgx.Tx) ([]string, error)

	TakeOwnWriteAsker(ctx context.Context, tx pgx.Tx, issue string, seq int64) (*OwnWriteAsker, error)
	PutDefect(ctx context.Context, tx pgx.Tx, defect Defect) (int64, error)

	OpenDefects(ctx context.Context, tx pgx.Tx, issue string) ([]Defect, error)
	LiveDefects(ctx context.Context, tx pgx.Tx, issue string) ([]Defect, error)
	CarriedUnmergedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]UnmergedHead, error)
	ProveCarriedUnmergedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64, heads []string, at time.Time) error

	Defects(ctx context.Context, tx pgx.Tx, issue string) ([]Defect, error)

	Defect(ctx context.Context, tx pgx.Tx, issue string, id int64) (*Defect, error)

	ClearWaitShown(ctx context.Context, tx pgx.Tx, issue string, shown StoredWait) error

	WithdrawDefect(ctx context.Context, tx pgx.Tx, issue string, id int64, reason string, at time.Time) (bool, error)
	RetractCheckResultDefect(ctx context.Context, tx pgx.Tx, issue, check, result, head string, at time.Time) error

	CarryDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, ids []int64) error
	CarryNextChangeDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, ids []int64) ([]Defect, error)
	MergeDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, at time.Time) error

	CloseDefectsAtClose(ctx context.Context, tx pgx.Tx, issue, person, reason string, at time.Time) ([]int64, []Defect, error)

	PutCheckRead(ctx context.Context, tx pgx.Tx, read CheckRead) (bool, error)
	NewestCheckRead(ctx context.Context, tx pgx.Tx, issue string) (*CheckRead, error)

	StartRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, start RunStart) (Run, error)
	Run(ctx context.Context, tx pgx.Tx, ref StepRef) (Run, bool, error)
	PutRunWait(ctx context.Context, tx pgx.Tx, ref StepRef, token claim.Token, wait RunWait) error
	EndRunWait(ctx context.Context, tx pgx.Tx, ref StepRef, id, cause, by string, at time.Time) (bool, error)
	MarkDeclaredWaitRelease(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error
	DeclaredWaitReleases(ctx context.Context, tx pgx.Tx, issues []string) (map[string]struct{}, error)
	RunOfWait(ctx context.Context, tx pgx.Tx, issue, id string) (Run, bool, error)

	RunOfClaimWait(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, id string) (Run, bool, error)
	WaitingRuns(ctx context.Context, tx pgx.Tx, project string) ([]Run, error)
	WaitEndCauses(ctx context.Context, tx pgx.Tx, project string, runs []Run) (map[StepRef]string, map[string]*Issue, error)
	RunOfNotice(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) (Run, bool, error)

	LatestRun(ctx context.Context, tx pgx.Tx, issue string, place StepPlace) (Run, bool, error)

	EntryRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error)
	ProjectionEntryRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]ProjectedRun, error)

	EntryRaisedAt(ctx context.Context, tx pgx.Tx, run Run) (time.Time, error)

	MarkSignedOff(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, at time.Time) error

	TakeSignOff(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (SignOffTaken, error)
	UnprovedSignOffs(ctx context.Context, tx pgx.Tx, project string) (int64, error)

	QueueOpenAttestations(ctx context.Context, tx pgx.Tx, project string) (int, error)

	OpenStep(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (StepEntry, error)

	EndRun(ctx context.Context, tx pgx.Tx, ref StepRef, endCommit string) (Run, bool, error)
	MarkRunEnded(ctx context.Context, tx pgx.Tx, ref StepRef, at time.Time) error

	OpenUncountedStep(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, start RunStart) (bool, error)

	OpenRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error)
	TaskRunMovements(ctx context.Context, tx pgx.Tx, issues []string) (map[string]map[string]time.Time, error)
	ImportedTaskWorkflows(ctx context.Context, tx pgx.Tx, issues []string) (map[string]bool, error)

	Runs(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error)

	LastRunOfRole(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, role claim.Role) (Run, bool, error)

	RunOfClaim(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) (Run, bool, error)

	RunOfEntry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, role claim.Role, entry int64) (Run, bool, error)

	TasksOfClaim(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) ([]string, error)
	StepStands(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, at phase.Phase, task string) (bool, error)

	MarkOwnerStepTold(ctx context.Context, tx pgx.Tx, ref StepRef, told OwnerTold) error

	MarkOwnerStepEnded(ctx context.Context, tx pgx.Tx, ref StepRef, at time.Time) error

	ForgetOwnerStepTold(ctx context.Context, tx pgx.Tx, ref StepRef) error

	OwnerStepPending(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) (bool, error)

	KeepStartTotals(ctx context.Context, tx pgx.Tx, ref StepRef, totals StartTotals) error
	KeepPendingStartTotals(ctx context.Context, tx pgx.Tx, ref StepRef, totals StartTotals, boundary time.Time) error
	KeepModelEndBoundary(ctx context.Context, tx pgx.Tx, ref StepRef, boundary time.Time) error
	LatestModelEndBoundary(ctx context.Context, tx pgx.Tx, issue string, agent claim.Token) (time.Time, error)
	KeepLaunch(ctx context.Context, tx pgx.Tx, key LaunchKey, profile string) error

	AgentLaunches(ctx context.Context, tx pgx.Tx, agent claim.Token, since uint64) (AgentLaunches, error)

	AgentLaunchNow(ctx context.Context, tx pgx.Tx, agent claim.Token) (AgentLaunches, error)

	KeepRead(ctx context.Context, tx pgx.Tx, key LaunchKey, read LaunchRead) error

	KeepFinal(ctx context.Context, tx pgx.Tx, key LaunchKey, final LaunchRead, profile string) error

	KeepLateCount(ctx context.Context, tx pgx.Tx, count LateCount) error
	LateCountOfRun(ctx context.Context, tx pgx.Tx, project string, ref StepRef, id string, agent claim.Token) (LateCount, bool, error)

	DropStaleLateCounts(ctx context.Context, tx pgx.Tx, project string, keepLegacy bool) ([]LateCount, error)

	PendingLateCounts(ctx context.Context, tx pgx.Tx, project string) ([]LateCount, error)
	DropLateCount(ctx context.Context, tx pgx.Tx, id string) error

	StepAgentClaims(ctx context.Context, tx pgx.Tx, issue string) ([]claim.Token, error)

	PutPlan(ctx context.Context, tx pgx.Tx, v PlanVersion, tasks []PlanTask, steps []PlanStep) error
	PutTaskSteps(ctx context.Context, tx pgx.Tx, task TaskID, steps []PlanStep) error
	TaskRan(ctx context.Context, tx pgx.Tx, task TaskID) (bool, error)

	PutPlanRoles(ctx context.Context, tx pgx.Tx, issue string, generation uint64, version int, roles []PlanRole) error

	Plan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*StoredPlan, error)
	HasPlan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (bool, error)
	PlanVersionsInUse(ctx context.Context, tx pgx.Tx, keys []string) (map[string]PlanVersion, error)

	PlansOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string]*StoredPlan, error)

	PlanRoleOf(ctx context.Context, tx pgx.Tx, issue, role string) (PlanRole, bool, error)

	PlanRoleDefinitions(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]plan.PlanRole, error)

	PlanStepsOf(ctx context.Context, tx pgx.Tx, issue string) ([]PlanStep, error)

	KeyNames(ctx context.Context, tx pgx.Tx, issue string) ([]KeyName, error)

	PlansInForce(ctx context.Context, tx pgx.Tx, issue string) ([]PlanVersion, error)

	AddPlanGiver(ctx context.Context, tx pgx.Tx, issue string, generation uint64, version int, giver claim.Token, at time.Time) (bool, error)

	PlanAdded(ctx context.Context, tx pgx.Tx, issue string, generation uint64, artifactID string, version int) ([]string, error)

	TasksAdded(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (map[string]int, error)
	EarlierPlanTasks(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]PlanTask, error)

	CarryPlan(ctx context.Context, tx pgx.Tx, issue string, from, to uint64, carried bool) error
	MarkEndedUnmerged(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tasks []string) error
	MarkVerifyingOver(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) error
	DeletePlan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error

	DeleteTasks(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tasks []string) error

	RunningSteps(ctx context.Context, tx pgx.Tx, issue Issue, stands PhaseCopy) ([]RunningStep, error)

	StoppedStep(ctx context.Context, tx pgx.Tx, issue Issue, task string) (step RunningStep, ok bool, err error)

	MoveTask(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, state TaskState) error

	StopTask(ctx context.Context, tx pgx.Tx, task TaskID, reason string) error

	ReleaseTask(ctx context.Context, tx pgx.Tx, task TaskID) error

	SetStepWait(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, wait StepWait, at *time.Time) error
	AdvanceJoinAttempt(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (int, error)
	KeepWaitedStart(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, start WaitedStart) error

	ReportJoinedStep(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, place, returnTo int) error

	RetractJoinedReport(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, place, returnTo int) error

	KeepStartAtNoAct(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, reason string, r *Readmission) error

	AgentWaiters(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]RunningStep, error)

	IssuesWithAgentWaiters(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error)
	IssuesTheNativeImportOwns(ctx context.Context, tx pgx.Tx, project string, keys []string) ([]string, error)

	AssignTaskBranch(ctx context.Context, tx pgx.Tx, task TaskID) (string, error)

	SetPassedHead(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string) error
	SetJoinedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string, inputs map[string]string) error
	PutAttestation(ctx context.Context, tx pgx.Tx, evidence Attestation) error
	Attestations(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]Attestation, error)
	AddSharedReturnReport(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string, place int64, report string, version int, body string) (bool, error)
	SharedReturnReports(ctx context.Context, tx pgx.Tx, run StepRef, head string) ([]string, error)

	ReturnCounts(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (ReturnCounts, error)

	PutReturnCounts(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, c ReturnCounts) error

	PlanTasksOf(ctx context.Context, tx pgx.Tx, project string) ([]PlanTask, error)
	PlanTasksOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]PlanTask, error)
	TaskActsOf(ctx context.Context, tx pgx.Tx, project string) (map[string]map[string]RunningStep, error)
	TaskActsOfIssue(ctx context.Context, tx pgx.Tx, issue string) (map[string]map[string]RunningStep, error)

	GatesOf(ctx context.Context, tx pgx.Tx, issue string) (map[DesignStep]DesignGate, error)

	Gates(ctx context.Context, tx pgx.Tx, issues []string) (map[string]map[DesignStep]DesignGate, error)

	GatedIssues(ctx context.Context, tx pgx.Tx, project string) ([]string, error)

	GatesForArtifact(ctx context.Context, tx pgx.Tx, artifactID string) ([]DesignGate, error)

	GatesForBasisArtifact(ctx context.Context, tx pgx.Tx, artifactID string) ([]DesignGate, error)

	GatesByPendingAsk(ctx context.Context, tx pgx.Tx, ask string) ([]DesignGate, error)

	GatesOnBasisOfOtherProjects(ctx context.Context, tx pgx.Tx, project string) ([]DesignGate, error)

	QueuedSeedSteps(ctx context.Context, tx pgx.Tx, project string) (map[SeedStep]struct{}, error)

	GatesRestingOn(ctx context.Context, tx pgx.Tx, ancestors ...string) ([]DesignGate, error)

	PutGate(ctx context.Context, tx pgx.Tx, gate DesignGate) error

	TreeTold(ctx context.Context, tx pgx.Tx, tree string) ([]DesignTold, error)

	BaselineTold(ctx context.Context, tx pgx.Tx, issue, root string, at time.Time) error

	BaselineAgentTold(ctx context.Context, tx pgx.Tx, issue string, agent ToldAgent, root string, at time.Time) error

	RaiseTold(ctx context.Context, tx pgx.Tx, issue string, audience DesignAudience, agent claim.Agent, items []NewsItem, at time.Time) error

	SettleOpening(ctx context.Context, tx pgx.Tx, issue string, audience DesignAudience, agent claim.Agent, owed bool) error

	CloseOpenings(ctx context.Context, tx pgx.Tx, tree string) error

	FillTold(ctx context.Context, tx pgx.Tx, issue string, audience DesignAudience, agent claim.Agent, versions map[DesignStep]int, at time.Time) error

	DesignNewsPending(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error)

	DesignNewsWaiting(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error)
	DesignChangesOf(ctx context.Context, tx pgx.Tx, pairs []VersionPair) (map[VersionPair]DesignChanges, error)

	PutDesignChanges(ctx context.Context, tx pgx.Tx, changes DesignChanges) error

	DesignHistoryUnreadOf(ctx context.Context, tx pgx.Tx, questions []DesignHistoryQuestion) (map[DesignHistoryQuestion]DesignHistoryUnread, error)

	PutDesignHistoryUnread(ctx context.Context, tx pgx.Tx, unread DesignHistoryUnread) error

	ClearDesignHistoryUnread(ctx context.Context, tx pgx.Tx, question DesignHistoryQuestion) error
	RootAsk(ctx context.Context, tx pgx.Tx, issue, ask string) (*RootAsk, error)

	PutRootAsk(ctx context.Context, tx pgx.Tx, ask RootAsk) error
	RootAsks(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]RootAsk, error)

	StartHandout(ctx context.Context, tx pgx.Tx, issue string) error

	TakeInThrough(ctx context.Context, tx pgx.Tx, issue string, seq int64) error

	Declare(ctx context.Context, tx pgx.Tx, issue string, mark EventMark) error
	ClearDeclared(ctx context.Context, tx pgx.Tx, issue string) error

	CaughtUpSeq(ctx context.Context, tx pgx.Tx, issue string) (int64, bool, error)
	SetCaughtUp(ctx context.Context, tx pgx.Tx, issue string, seq int64) error

	RestartCaughtUp(ctx context.Context, tx pgx.Tx, issue string) error

	PutAssignments(ctx context.Context, tx pgx.Tx, issue string, rows []Assignment) (int, error)

	CarryAssignments(ctx context.Context, tx pgx.Tx, project, key, from string, settled []DeclaredExperiment) (int, error)
	MarkOwnerPlanSelected(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error

	AssignmentsFor(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]Assignment, error)

	Assignments(ctx context.Context, tx pgx.Tx, project string) (map[string][]Assignment, error)
	AssignmentsOfIssues(ctx context.Context, tx pgx.Tx, project string, issues []string) (map[string][]Assignment, error)
	Slots(ctx context.Context, tx pgx.Tx) ([]Slot, error)
	PutSlot(ctx context.Context, tx pgx.Tx, slot Slot) error
	ReleaseSlot(ctx context.Context, tx pgx.Tx, issue string) error
	SlotReservations(ctx context.Context, tx pgx.Tx) ([]SlotReservation, error)
	ReserveAdmissionSlot(ctx context.Context, tx pgx.Tx, issue Issue, slot Slot, revision int64, moveToActive bool) (SlotReservation, error)
	ReleaseAdmissionReservation(ctx context.Context, tx pgx.Tx, reservation SlotReservation) error
	ReleaseStaleAdmissionReservations(ctx context.Context, tx pgx.Tx, project string) error

	MarkSlotWait(ctx context.Context, tx pgx.Tx, issue string, waits bool, at time.Time) error

	ReleaseSlotForWait(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error

	ClearReleasedForWait(ctx context.Context, tx pgx.Tx, issue string) error

	ReleaseTreeSlots(ctx context.Context, tx pgx.Tx, tree string) ([]string, error)

	OweMembers(ctx context.Context, tx pgx.Tx, key string) error

	ClearMembersOwed(ctx context.Context, tx pgx.Tx, key string) error

	RecordClaimLeft(ctx context.Context, tx pgx.Tx, key string, left *ClaimLeft) error

	OpenTreeLifecycle(ctx context.Context, tx pgx.Tx, project, tree string, authority treelifecycle.Authority) (treelifecycle.Lifecycle, error)

	TreeLifecycle(ctx context.Context, tx pgx.Tx, project, tree string) (treelifecycle.Lifecycle, bool, error)

	TreeLifecycles(ctx context.Context, tx pgx.Tx, project string, trees []string) (map[string]treelifecycle.Lifecycle, error)

	ControllerSession(ctx context.Context, tx pgx.Tx, project string) (string, error)

	PersonHandoverPending(ctx context.Context, tx pgx.Tx, issue string) (bool, error)

	EnqueueGatedSteps(ctx context.Context, tx pgx.Tx, publish GatedStepsPublish, nextAt time.Time) error

	EnqueueProjectController(ctx context.Context, tx pgx.Tx, project string, nextAt time.Time) error

	EnqueueDesignGates(ctx context.Context, tx pgx.Tx, publish DesignGatesPublish, nextAt time.Time) error

	RoleHolders(ctx context.Context, tx pgx.Tx, issue string) ([]RoleHolder, error)
	RecentClaimIssues(ctx context.Context, tx pgx.Tx, dispatchProject string, since, now time.Time) ([]string, error)

	StatePublished() bool

	JudgedWrites(ctx context.Context, tx pgx.Tx) (count int64, ok bool, err error)

	QueueAdmissionBlock(ctx context.Context, tx pgx.Tx, project string, block AdmissionBlock) (bool, error)
	RankState(ctx context.Context, tx pgx.Tx, project string) (RankState, error)
	PutRankState(ctx context.Context, tx pgx.Tx, project string, state RankState) error
	VisibleBlockers(ctx context.Context, tx pgx.Tx, project string) (map[string]VisibleBlockers, error)
	VisibleBlockersForIssue(ctx context.Context, tx pgx.Tx, project, issue string) (VisibleBlockers, error)
	PutVisibleBlockers(ctx context.Context, tx pgx.Tx, project string, seen map[string]VisibleBlockers) error
	Enqueue(ctx context.Context, tx pgx.Tx, row OutboxRow) error

	EnqueueID(ctx context.Context, tx pgx.Tx, row OutboxRow) (int64, error)

	EnqueueUnder(ctx context.Context, tx pgx.Tx, id int64, row OutboxRow) (bool, error)

	DropOlderUnattemptedSuspensions(ctx context.Context, tx pgx.Tx, row OutboxRow, newerID int64) error

	EnqueueStart(ctx context.Context, tx pgx.Tx, row OutboxRow) error

	OwedStarts(ctx context.Context, tx pgx.Tx, project string) ([]OwedStart, error)

	DueRows(ctx context.Context, tx pgx.Tx, project, issue string, kinds []OutboxKind, now time.Time) ([]OutboxRow, error)

	ClaimRow(ctx context.Context, tx pgx.Tx, id int64, now time.Time, leaseFor time.Duration) (OutboxRow, bool, error)

	RenewOutboxLease(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, until time.Time) (renewed, gone bool, err error)

	NextDue(ctx context.Context, tx pgx.Tx, issue string, kinds []OutboxKind, now time.Time) (time.Time, bool, error)

	OutboxQueued(ctx context.Context, tx pgx.Tx, issue string, kind OutboxKind) (bool, error)

	OlderRoleMessageQueued(ctx context.Context, tx pgx.Tx, issue, role string, check *TaskCheckFailure, id int64, session string) (bool, error)

	OldestRoleMessage(ctx context.Context, tx pgx.Tx, issue, role string, except int64) (OutboxRow, bool, error)

	OutboxWaiting(ctx context.Context, tx pgx.Tx, issue string, kind OutboxKind) (OutboxRow, bool, error)
	CloseRequestQueued(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (bool, error)
	NewestCloseRequest(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*QueuedCloseRequest, error)
	CloseRequestBeside(ctx context.Context, tx pgx.Tx, row OutboxRow, generation uint64) (bool, error)
	DropCloseRequestsBeside(ctx context.Context, tx pgx.Tx, row OutboxRow) error
	UnfinishedLanes(ctx context.Context, tx pgx.Tx, project string) ([]LaneKey, error)

	HeldRows(ctx context.Context, tx pgx.Tx, project, issue string, now time.Time) ([]HeldRow, error)

	StartsWaitingForPodSince(ctx context.Context, tx pgx.Tx, project string) (map[string][]WaitingStart, error)
	StartsOfIssueWaitingForPod(ctx context.Context, tx pgx.Tx, project, issue string) (map[string][]WaitingStart, error)

	OpenIntakeGiveUps(ctx context.Context, tx pgx.Tx, project string, newest int) (IntakeGiveUps, error)

	GiveUpGoneKeptReview(ctx context.Context, tx pgx.Tx, id int64, lastError string, now time.Time) (IntakeFailure, bool, error)

	FinishOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error

	FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error

	KeepFirstPublish(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, first FirstPublish, withholding *Withholding) (FirstPublish, error)

	KeepFirstReading(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, reading int64) (int64, error)

	StateRowsAfter(ctx context.Context, tx pgx.Tx, head OutboxRow) ([]OutboxRow, error)

	FinishStateRows(ctx context.Context, tx pgx.Tx, head OutboxRow, through int64) error

	PublishedStateSeq(ctx context.Context, tx pgx.Tx, project string) (int64, error)

	RefreshQueuedTick(ctx context.Context, tx pgx.Tx, project string, seq int64, at time.Time) (bool, error)

	NameUndeliveredHookPrompt(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, paragraph string, now time.Time, window time.Duration) (posts time.Time, opened bool, err error)
	RetryOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string, awaitsPodAt *time.Time) error
	RetryLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string, awaitsPodAt *time.Time) (bool, error)
	FreeTaskFinishedClose(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (bool, error)

	NoteOutboxRefusal(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, undecidedBefore bool) error
	DeliveryRecorded(ctx context.Context, tx pgx.Tx, id int64) (bool, error)
	UndecidedBefore(ctx context.Context, tx pgx.Tx, id int64) (bool, error)
	SettleSendFault(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, met *SendFault) error
	SendFaults(ctx context.Context, tx pgx.Tx, project string) ([]WaitingFault, error)
	DropSendFaults(ctx context.Context, tx pgx.Tx, project string, faults []string) error
	HoldOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string) error
	ExpediteReleaseHeldStarts(ctx context.Context, tx pgx.Tx, project, held string, now time.Time) (int64, error)
	RecordLiveStartFailure(ctx context.Context, tx pgx.Tx, token claim.Token, identity supervise.StartObligation, launchGeneration uint64, lastErr string) (bool, error)
	RecordRefusedStart(ctx context.Context, tx pgx.Tx, project, issue string, generation uint64, owedEffect int64, why string) (bool, error)
	StartFailure(ctx context.Context, tx pgx.Tx, project, issue string, generation, owedEffect int64) (string, bool, error)
	ClearStartFailure(ctx context.Context, tx pgx.Tx, project, issue string, generation, owedEffect int64) error
	PendingStatusWrites(ctx context.Context, tx pgx.Tx, project string) ([]OutboxRow, error)

	StatePublication(ctx context.Context, tx pgx.Tx, project string) (StatePublication, error)
	Handover(ctx context.Context, tx pgx.Tx, issue string) (*Handover, error)
	PutHandover(ctx context.Context, tx pgx.Tx, handover Handover) error
	CancelTreeHandovers(ctx context.Context, tx pgx.Tx, tree string, generation uint64) error
	DeleteHandover(ctx context.Context, tx pgx.Tx, issue string) error

	DeleteHandoverAt(ctx context.Context, tx pgx.Tx, issue, tree string, generation uint64) error

	HandedOverRoot(ctx context.Context, tx pgx.Tx, issue string) (*HandedOverRoot, error)
	PutHandedOverRoot(ctx context.Context, tx pgx.Tx, root HandedOverRoot) error
	WaitingNotices(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]OutboxRow, error)
	WaitingNoticesOfIssue(ctx context.Context, tx pgx.Tx, project, issue string, now time.Time) ([]OutboxRow, error)

	ExpediteOutbox(ctx context.Context, tx pgx.Tx, row OutboxRow, now time.Time) (bool, error)
	ExpediteLingerClosesPastLinger(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]string, error)
	ExpediteLingerCloseOf(ctx context.Context, tx pgx.Tx, root string, now time.Time) (moved, saved bool, err error)

	DropCatchUps(ctx context.Context, tx pgx.Tx, issue string) ([]int64, error)

	DropStatusWrites(ctx context.Context, tx pgx.Tx, issue string) error
	DropStatusWritesBesideClose(ctx context.Context, tx pgx.Tx, issue string) error
	DropStatusWritesOfKinds(ctx context.Context, tx pgx.Tx, issue string, kinds ...StatusRowKind) error

	DropOutboxRow(ctx context.Context, tx pgx.Tx, row OutboxRow) (bool, error)

	DropOutboxRows(ctx context.Context, tx pgx.Tx, rows []int64) error

	LockCheckWakeLease(ctx context.Context, tx pgx.Tx, issue string, id int64, leaseToken string, now time.Time) error

	OutboxLeased(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (bool, error)
	TreeIssues(ctx context.Context, tx pgx.Tx, tree string) ([]Issue, error)

	EarlierNotices(ctx context.Context, tx pgx.Tx, tree string, id int64) ([]OutboxRow, map[int64]bool, error)

	MarkNoticeFailsForItself(ctx context.Context, tx pgx.Tx, id int64) (bool, error)

	TreeCloses(ctx context.Context, tx pgx.Tx, tree string) ([]OutboxRow, error)

	RoleRun(ctx context.Context, tx pgx.Tx, token claim.Token, issue Issue, role claim.Role) (RoleRun, error)

	RoleRuns(ctx context.Context, tx pgx.Tx, keys []RoleRunKey) (map[claim.Token]RoleRun, error)

	RoleClaims(ctx context.Context, tx pgx.Tx, tokens []claim.Token) (map[claim.Token]*RoleClaim, error)

	QueuedLookStarts(ctx context.Context, tx pgx.Tx, issue string, role claim.Role) ([]SuperviseRequest, error)
}

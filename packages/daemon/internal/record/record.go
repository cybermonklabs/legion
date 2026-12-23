// Package record owns the durable Postgres-backed facts of Legion's issue workflow.
package record

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// Issue is one durable workflow record. Status is the issue's lifecycle status as the daemon holds
// it: set when the daemon queues a status write, and set again from each Dispatch event or boot
// listing that changes the status Dispatch shows, the daemon's own echoes included, except a
// session's write the daemon sets back (sessionStatusWrite), which leaves it. While a chain of
// writes is queued, it can briefly hold an earlier write's echo.
type Issue struct {
	Key                   string
	Tree                  string
	Project               string
	Title                 string
	Parent                *string
	Phase                 phase.Phase
	Generation            uint64
	Status                string
	Rank                  string
	LingerUntil           *time.Time
	Hold                  *Hold
	LastDispatchSeq       int64
	OwnState              IssueState
	HandedOver            bool
	TakenBack             bool
	DispatchStatus        string
	Priority              Priority
	Resolved              Resolved
	Repo                  string
	DefaultBranch         string
	GitHubRepo            string
	RepoCorrection        *RepositoryCorrection
	RepoChange            *RepositoryChange
	Ancestry              []string
	HandedOverFrom        string
	ToldParent            string
	Awaiting              *Awaiting
	HandoutSeq            int64
	DeclaredSeq           int64
	DeclaredAt            time.Time
	ReleasedForWaitAt     *time.Time
	SlotBinding           *SlotBinding `json:"-"`
	MovedAt               time.Time
	TreeStalledToldAt     *time.Time
	ViewOf                string
	ChildrenWait          *ChildrenWait
	ChildrenWaitedAt      *time.Time
	MembersOwed           bool
	FlowRestartOwed       bool
	TreeGeneration        uint64
	ReadmittedGeneration  uint64
	ReadmittedSeq         int64
	Merge                 Merge
	CloseWaitSince        *time.Time
	CloseWait             json.RawMessage
	ClosedOnChecksAt      *time.Time
	NextChange            uint64
	NextChangeFollows     int
	NextChangeFollowsRepo string
	NextChangeStart       Merge
	NextChanges           int
	MergerCompletionOwed  bool
	StandingToldAt        *time.Time
	Running               []RunningStep
	JoinedReviewTasks     []string
	ObservedStepRole      claim.Role
	ClaimLeft             *ClaimLeft
	MergeReadWaits        bool
}

// IssueState is the state of its own an issue was last moved into that no task row and no
// Dispatch fact holds (Issue.OwnState, issues.issue_state): the one record of whether an issue
// whose tasks have not started, or whose generation has no plan rows, is admitted or done, and of
// whether one whose tasks are done waits in verifying for its close. The issue's wait on a person
// (Awaiting), its wait on its open children (ChildrenWait) and a hold (its tasks' rows) each have
// a record of their own, and none is written here.
type IssueState string

const (
	// IssueStateNone is no state of the issue's own: it stands where its tasks put it.
	IssueStateNone IssueState = ""
	// IssueAdmitted is an issue admitted at its generation, whose tasks have not started: a new
	// record, a re-admission, a next change, a child entered into its tree.
	IssueAdmitted IssueState = "admitted"
	// IssueVerifying is an issue whose merged work's close waits for the checks of its goal
	// (workflow's enterVerifying, endChange), over the done of its tasks.
	IssueVerifying IssueState = "verifying"
	// IssueDone is an issue out of the workflow: closed, left, or parked at done at a generation no
	// task of which runs (workflow's moveIntoTree).
	IssueDone IssueState = "done"
)

// PhaseCopy is where an issue stands as the workflow's one function computed it (workflow's
// derivedStanding, over the issue's plan rows and its own states): its phase and its hold, nil
// where it is not held. It is what PutStanding writes into issues.phase, held_from and hold_reason,
// the copy for Dispatch's status and Dispatch's API, and only the workflow's one writer hands it
// (workflow's putStanding). A hold's Since is no part of it: issue_holds keeps it
// (MarkHoldBegan).
type PhaseCopy struct {
	Phase phase.Phase
	Hold  *Hold
}

// Merge is one merge of an issue's work as the record keeps it: the pull request's number, the
// final head that was reviewed (Head), the merge commit (SHA), the base branch the pull request
// merged into, the repository the merge fact named, and GitHub's merged_at of that pull request.
// A field that was not read is empty, and no reader invents it: an older issue's snapshot that a
// door saved from a retained row can know its number and not its commit, its base or its time.
type Merge struct {
	Number   int
	Head     string
	SHA      string
	Base     string
	Repo     string
	MergedAt time.Time
}

// Merged says whether the snapshot records a merge at all: it names the pull request that merged.
func (m Merge) Merged() bool { return m.Number > 0 }

// Complete says whether the snapshot names every field the close's reads of a merge need: the pull
// request, its final head, which the read of a check at the merge head takes
// (CloseFacts.checkAtMergeHead), and the merge commit, the base and the repository, which the
// basis of a check on the merge's branch takes (CloseFacts.mergeBranchBasis). A snapshot that
// lacks one leaves those reads uncounted, so the close of its issue never comes. MergedAt is not
// among them: a merge whose time is unknown is still read at its commit.
func (m Merge) Complete() bool {
	return m.Number > 0 && m.Head != "" && m.SHA != "" && m.Base != "" && m.Repo != ""
}

// TreeRun is the tree's run of the issue's record: TreeGeneration as the record holds it, and on a
// record that names none, one built and not read back, the issue's own generation, which is what
// PutStanding's insert writes for it. Every reader of the tree's run reads it here, so a root built in
// a transaction reads the run the record will hold.
func (i Issue) TreeRun() uint64 {
	if i.TreeGeneration == 0 {
		return i.Generation
	}
	return i.TreeGeneration
}

// Readmission names a person's re-admission of an issue, a move of it back to todo: the issue, a
// tree's root or a child, and the sequence of that move in the issue's Dispatch event log
// (intake.DispatchIssue.Seq). Dispatch numbers each issue's events from 1 in the order it appends
// them, so each move names a re-admission of its own, newer than every earlier move of that issue —
// the second move back to todo of a held root that opens no generation among them (workflow's
// releaseHeldRoot) — and an event the daemon applies again names the same one. The starts the
// re-admission produces carry it (SuperviseRequest.Readmission), and each claim they reach takes it
// once, where it is newer than every re-admission of its issue the claim took, which starts the hour
// of the claim's failed launches over once for each re-admission (supervise.Claim.Readmissions).
// A start the re-admission leaves to a later fact keeps it on the wait
// that holds it (ChildrenWait.Readmission, WaitedStart.Readmission).
type Readmission struct {
	Issue string `json:"issue"`
	Seq   int64  `json:"seq"`
}

func readmissionColumn(r *Readmission) []byte {
	if r == nil {
		return nil
	}
	encoded, _ := json.Marshal(r)
	return encoded
}

func readmissionFrom(raw []byte) (*Readmission, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var r Readmission
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("decode a re-admission %s: %w", raw, err)
	}
	return &r, nil
}

// Readmitted is the re-admission that opened the issue's generation (ReadmittedGeneration,
// ReadmittedSeq), nil for a generation no re-admission opened: an issue never re-admitted, one
// admitted for the first time, and one whose generation a next change or an adoption has raised
// since.
func (i Issue) Readmitted() *Readmission {
	if i.ReadmittedGeneration == 0 || i.ReadmittedGeneration != i.Generation {
		return nil
	}
	return &Readmission{Issue: i.Key, Seq: i.ReadmittedSeq}
}

// ArchitectGeneration is the generation the issue's architect runs on, and its design gate's
// rows with it: the tree's run (TreeRun) on a tree root, whose architect is the tree's, and the
// issue's own generation on a child, whose own architect runs on the child's run. A root's next
// change raises its Generation alone, so it ends no run of its tree's architect.
func (i Issue) ArchitectGeneration() uint64 {
	return claim.StartGeneration(claim.RoleArchitect, i.Key, i.Tree, i.Generation, i.TreeGeneration)
}

// GenerationOf is the generation of the issue that a supervise row of op for role serves, the one
// the outbox's fence holds the row to (internal/daemon's supervise): a start of the architect
// serves the architect's run (ArchitectGeneration), which a tree root's next change leaves, and
// every other row serves the issue's own generation. The rule for a start is claim.StartGeneration,
// which the store reads too; every writer of a start, the fence and every reader of a role's run
// (RunKey) read it, so they agree.
func (i Issue) GenerationOf(op SuperviseOp, role claim.Role) uint64 {
	if op == "start" {
		return claim.StartGeneration(role, i.Key, i.Tree, i.Generation, i.TreeGeneration)
	}
	return i.Generation
}

// Repository is the repository the record names (Repo) in the spelling the record keeps: what
// every repository-dependent action of the issue works and mints for its owner.
func (i Issue) Repository() (ghrepo.Repository, error) {
	return ghrepo.Parse("the repository of "+i.Key, i.Repo)
}

// Unfilled says whether the record holds no repository: one written before records carried their
// repository, which the daemon's backfill has not filled yet (Store.UnfilledIssues). Nothing
// corrects such a record onto the repository Dispatch resolves it to (workflow's
// ApplyRepositoryChange), and no preparation reads GitHub for it, because a correction is no fill.
// The backfill fills it (the daemon's fillRepositories), and makes the checks a correction makes
// none of: what names the repository the issue worked in, and the spelling its workspace was made
// under.
func (i Issue) Unfilled() bool { return i.Repo == "" }

// SeqKind is what the Dispatch sequence a fact carries stands for, which decides whether a record
// at that same sequence already holds what the fact says (Issue.Outdates).
type SeqKind uint8

const (
	// EventSeq is a live Dispatch event's own sequence: the event is the issue as Dispatch held it
	// when the issue's log reached that sequence.
	EventSeq SeqKind = iota
	// ReadSeq is the sequence a read of Dispatch carried, a listing's summary or an issue's
	// detail (dispatch.IssueSummary.LastSeq, dispatch.Issue.LastSeq): how far the issue's log had
	// run when Dispatch answered. The read is the issue as Dispatch held it at that answer, which
	// is at or after the sequence it carries.
	ReadSeq
)

// Outdates says whether the record already holds what Dispatch said of the issue in a fact of
// kind at sequence seq, or something newer, so the fact is older than the record and moves
// nothing of it. A seq of 0 is a fact nothing read a sequence for, which is never older.
//
// The two kinds part at the record's own sequence. An event the record applied left its
// sequence on the record, so an event at that sequence is that event delivered again, through a
// second door to it (a route's own status write and its echo, intake.OwnStatusWrite): the record
// outdates it. Acting on it again would undo what was written since without moving the
// sequence, such as a follow's correction of the repository after the project's default
// repository moved, which Dispatch sends no event of the issue for (Store.CorrectIssueRepository
// writes no sequence). A read at the record's own sequence says only that the issue's log has
// run no further: what Dispatch resolves the issue's repository to can move with no event of the
// issue (an ancestor's repository or the project's default, dispatch.IssueSummary.ResolvedRepo),
// so the read carries that resolution as of the read, and the record does not outdate it. A read
// is older only below the record's sequence, where the record took a later event since.
func (i Issue) Outdates(kind SeqKind, seq int64) bool {
	return Outdated(kind, i.LastDispatchSeq, seq)
}

// Outdated is the rule Issue.Outdates keeps, for an issue that took Dispatch's issue facts up to
// sequence took: whether a fact of kind at sequence seq is older than what it took, so the fact
// moves nothing of it. An event at took or below is outdated, a read only below took, and a seq of
// 0 never is. A recorded issue's took is its record's sequence (Issue.LastDispatchSeq); an issue
// the workflow records nothing of has the sequence of the newest issue fact of it the daemon
// applied (Store.DispatchIssueApplied), which intake's settleObserved and admission's
// unrecordedSummaryStale read it by.
func Outdated(kind SeqKind, took, seq int64) bool {
	if seq == 0 {
		return false
	}
	if kind == EventSeq {
		return seq <= took
	}
	return seq < took
}

// Behind says whether Dispatch's log of the issue had run past the record's sequence where a fact
// carries seq: the fact shows at least one event the record has not applied. It asks where the
// record stands against the log, not whether the fact moves the record (Outdates). For every seq
// but 0 it is the opposite of Outdates as of an event; a seq of 0, a fact nothing read a sequence
// for, is neither ahead of the record nor older than it.
func (i Issue) Behind(seq int64) bool { return seq > i.LastDispatchSeq }

// RepositoryCorrection is what a correction of an issue's repository left on its record: the
// repository the record held before it (Before) and the moment the daemon applied it (At). The
// two are one value because neither says anything alone, so a record holds a correction or nil.
type RepositoryCorrection struct {
	Before string
	At     time.Time
}

// HoldsPullRequest says whether pr, a pull request row of issue, is its issue's by its own
// repository, so that a GitHub fact of it applies to it (workflow's ownPullRequest): the issue
// links it, in any repository (PullRequest.Linked, dispatch://INFRA-5910 D2), or it is in the
// issue's own repository (Issue.GitHubRepo), same saying whether two names are one repository
// under the deployment's configured renames. issue may be nil for a row the issue links, and is
// nil where the record holds no such issue. A row of another repository that the issue does not
// link is none of the issue's (LeftBehind).
func HoldsPullRequest(issue *Issue, pr *PullRequest, same func(a, b string) bool) bool {
	return pr.Linked || issue != nil && same(issue.GitHubRepo, pr.Repo)
}

// LeftBehind says whether pr, a pull request row of issue, is one issue left behind on another
// repository: the issue's record carries its repository (Issue.GitHubRepo) and does not hold pr
// (HoldsPullRequest). A correction that moved the issue leaves such rows (RepoCorrection), and so
// does a record that came to carry its repository after the row was written; a record that carries
// none yet left nothing behind, as the boot has still to name its repository. No GitHub fact of
// such a row applies to its issue but its close or merge, written on the row alone (workflow's
// writeLeftRow), and a reopen that undoes such a close (workflow's reopenLeftRow). No reader of the
// issue's work takes it as the issue's: the start's reads, the engine's and the workflow core's
// reading of a run that names it, and the API's completion, owed read and review of the task whose
// run names it. A nil issue left nothing behind.
func LeftBehind(issue *Issue, pr *PullRequest, same func(a, b string) bool) bool {
	return issue != nil && issue.GitHubRepo != "" && !HoldsPullRequest(issue, pr, same)
}

// RepositoryChange is a repository Dispatch has named for an issue that the daemon has not
// applied to the record (Pending), and why it has not (Reason). The two are one value because a
// change waits with its reason or not at all.
type RepositoryChange struct {
	Pending string
	Reason  string
}

// Lingers says whether the root lingers after its close: its linger deadline is set, and a
// re-admission or a request on the root clears it (admit's readmit and continueChange). A request
// on a closed root whose merge the record does not know waits for its merge read first, and clears
// the linger only when the read's answer starts the root's next change (admit's applyMergeRead).
func (i Issue) Lingers() bool { return i.LingerUntil != nil }

// Lingering says whether the root's linger is still running at now: its deadline is set and now
// is before it. It is not Lingers, which answers whether a deadline was ever armed and stays
// true for ever after: nothing clears LingerUntil but a re-admission or a request on the root
// (admit's readmit and continueChange, the latter after the request's merge read where it waits
// for one), so a tree whose linger expired long ago, and a root a person parked, each still answer
// Lingers.
// Where a rule asks whether the tree is being torn down now, rather than whether it ever left
// the workflow, it asks this: the held list's tree_closed word (HeldReasonOf), which reads a
// parked root's member as tree_parked once that root's linger has run out, and the route that
// takes a closed or a parked tree's member into a live tree (workflow's AdoptionRefusal), which
// opens only once no linger is left to run.
//
// The zero moment reads every armed linger as still running, which is the conservative answer: a
// reader with no clock of its own leaves the member where it stands rather than reading its tree
// as torn down already.
func Lingering(issue Issue, now time.Time) bool {
	return issue.LingerUntil != nil && now.Before(*issue.LingerUntil)
}

// ParkedPastLinger says whether root, the record of a tree's root, has its tree parked at now: the
// root stands in backlog or icebox, the two statuses of OutOfWorkflowStatuses that stop work
// without finishing it, and its linger has run out (Lingering), so nothing of the tree runs and
// nothing will before the root is re-admitted. The held list reads a member of such a tree
// tree_parked (HeldReasonOf), and a release takes such a member, with every record of its tree
// beneath it, into the tree whose architect releases it (workflow's AdoptionRefusal): both read
// this, so the word and the release agree about one root. Status is the daemon's own status field,
// which OutOfWorkflow reads, never DispatchStatus. It is not ParkedTree, the parked-decision
// relay's rule, which reads a root in done as parked too and a root still in its linger as well.
func ParkedPastLinger(root Issue, now time.Time) bool {
	return (root.Status == "backlog" || root.Status == "icebox") && !Lingering(root, now)
}

// NextLingerEnd is the earliest linger deadline after now among issues and roots, the zero time
// where none lies ahead: the next moment Lingering answers false for a record it answers true for
// at now. An admission block is judged from a pass's live records and the tree roots that read
// leaves out (LineFacts.Roots, where a lingering root stands, since its phase is done), and the
// held list's tree_closed word reads such a root's linger against the pass's clock (HeldReasonOf),
// so this is the next moment the block can change with no write: the daemon runs an admission pass
// then (admit's queueAdmissionBlock tells it, internal/daemon's wakeAtLingerDeadlines). A record
// whose linger is not a tree root's is read too, which can only add a wake whose pass finds nothing
// changed.
func NextLingerEnd(issues []Issue, roots map[string]Issue, now time.Time) time.Time {
	var next time.Time
	earlier := func(issue Issue) {
		if Lingering(issue, now) && (next.IsZero() || issue.LingerUntil.Before(next)) {
			next = *issue.LingerUntil
		}
	}
	for _, issue := range issues {
		earlier(issue)
	}
	for _, root := range roots {
		earlier(root)
	}
	return next
}

// LingersAt says whether the root lingers after the close of its generation: it lingers, and
// re-admission has not moved it to a later generation. A row a linger's expiry wrote acts in that
// linger only, not in the tree's next run nor in a later linger of it.
func (i Issue) LingersAt(generation uint64) bool {
	return i.Lingers() && i.Generation == generation
}

// Readmittable says whether a todo on this record starts a new generation of its tree: it is a
// root whose tree lingers after its close (Lingers), or a root that is done. A child's done is
// only the child's.
//
// It is the one definition of that question, because two readers decide opposite ways on it and
// neither may fire where the other does: admission re-admits such a todo at a new generation
// (admit's readmit), and the workflow releases a held root's hold on a todo that is not this one
// (workflow's releaseHeldRoot, whose branch reads `!issue.Readmittable()`). A case added to one
// expression and not to the other would let one todo do both.
func (i Issue) Readmittable() bool {
	return claim.IsTreeRoot(i.Key, i.Tree) && (i.Lingers() || i.Phase == phase.Done)
}

// Standing is where the issue stands for the gate every path that acts on an idle or released
// pod reads (pods.InWorkflowNotLingering).
func (i Issue) Standing() pods.Standing {
	return pods.Standing{Phase: i.Phase, Status: i.Status, Lingers: i.Lingers()}
}

// CarriesRun says whether the issue carries a run: it started a phase, and its tree neither left
// it admitted nor finished or parked it (phase done). It is one reading with two uses, and the
// only definition of it.
//
// A child moving to a root of its own carries its run there when it has one: a child still
// admitted never started under its old tree's gate, and a finished one (set back to todo during
// its tree's linger, say) has no run to carry — carried at done, its new root would take a slot
// and start an architect with nothing to run. Every path that moves a child to a tree of its own
// asks it: a hand-over's event, the outbox's direct consumption, and a person's labelling of an
// orphan. And the promotion never holds a candidate that carries a run by its links, whatever
// they say (blockers.Exempt); once it holds a slot, blockers.waitsOf reads its links like any
// other issue's.
//
// A record no read has computed a phase for, a new root built before its first write (admit's
// putNewRoot), carries no Phase: it stands nowhere yet, which is admitted, so it carries no run.
func (i Issue) CarriesRun() bool {
	return i.Phase != "" && i.Phase != phase.Admitted && i.Phase != phase.Done
}

// TaskHolds says whether a task queued for token, a claim of role, for phase queuedFor on run
// generation, is still the work of issue, read from the issue alone. An issue the record does not
// hold holds it. Otherwise the issue stands in queuedFor (at phase.Step with a running step of role
// there, since every role the issue's plan defines runs as that one phase) on the task's run
// (generation 0 for a task of no run); and, for the roles a join takes (the tester and the
// reviewer, plan.Supported), that claim's step still runs at that phase: the running step whose
// claim (RunningStep.RunsAsAgent) is the agent token names, or role's own agent where it names
// none. The steps of a join stand at the phase of its first step while the join runs, so a role
// whose step has reported (PlanTask.JoinReported) would hold a task of that phase until the other
// step reports too: a send of a task that a provider error took back would then hand the role the
// work it has reported. Every other role's task holds on the issue's phase and run alone. It reads
// no run: a reader that holds the claim's run reads where that run stands (Store.StepStands).
func TaskHolds(issue *Issue, role claim.Role, token claim.Token, queuedFor phase.Phase, generation uint64) bool {
	if issue == nil {
		return true
	}
	if issue.Phase != queuedFor || generation != 0 && generation != issue.Generation ||
		queuedFor == phase.Step && !issue.RunsAt(phase.Step, role) {
		return false
	}
	if role != claim.RoleTester && role != claim.RoleReviewer {
		return true
	}
	agent := claim.Agent(role)
	if _, named, ok := token.Cut(); ok {
		agent = named
	}
	for _, step := range issue.Running {
		if step.RunsAsAgent == agent {
			return step.Role == role && step.Phase == queuedFor
		}
	}
	return false
}

// ParentOf is an observed parent key as a record holds it: nil for none. Dispatch says "no parent"
// with an empty string, and the record says it with a nil pointer.
func ParentOf(key string) *string {
	if key == "" {
		return nil
	}
	return &key
}

var stepPhases = append([]phase.Phase{phase.Step}, phase.Order...)

// TodaysSteps is the steps of the task default of a run with no plan rows, which walks today's
// line, phase.Order: the default steps of a project that names none (plan.DefaultSteps), each with
// the type of its role among Legion's own (BuiltinDeployment), at its place from 1, never the
// configured project's, so such a run walks today's line whatever `default_steps` says, and its
// places, and the ids of its records, stay where the release before put them. It is read once, and
// read only.
var TodaysSteps = func() []PlanStep {
	defaults := plan.DefaultSteps()
	steps := make([]PlanStep, len(defaults))
	for i, step := range defaults {
		steps[i] = PlanStep{Task: plan.DefaultTask, Position: i + 1, Role: step.Role, Type: BuiltinDeployment.Roles[step.Role].Type, AgentKey: step.Key}
	}
	return steps
}()

var implementationMoveStates = []PullRequestState{PullRequestOpen, PullRequestMerged}

// DesignSteps is every step, in the order a deployment that gates both takes them: the criteria
// first, then the spec they judge. The `decisions` step is gone, since a person's decisions are
// nodes of the spec (`gates.design` refuses it by name, config's readDesignSteps).
var DesignSteps = []DesignStep{DesignStepCriteria, DesignStepSpec}

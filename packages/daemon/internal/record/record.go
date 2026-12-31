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
	ViewOf                string
	ChildrenWait          *ChildrenWait
	ChildrenWaitedAt      *time.Time
	MembersOwed           bool
	TreeGeneration        uint64
	ReadmittedGeneration  uint64
	ReadmittedSeq         int64
	TodoMoveSeq           int64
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
	StoppedBy             string
	StopSeq               int64
}

type IssueState string

const (
	IssueStateNone IssueState = ""
	IssueAdmitted  IssueState = "admitted"
	IssueVerifying IssueState = "verifying"
	IssueDone      IssueState = "done"
)

type PhaseCopy struct {
	Phase phase.Phase
	Hold  *Hold
}

type Merge struct {
	Number        int
	Head          string
	HeadConfirmed bool
	SHA           string
	Base          string
	Repo          string
	MergedAt      time.Time
}

func (m Merge) Merged() bool { return m.Number > 0 }

func (m Merge) Complete() bool {
	return m.Number > 0 && m.Head != "" && m.SHA != "" && m.Base != "" && m.Repo != ""
}

func (i Issue) TreeRun() uint64 {
	if i.TreeGeneration == 0 {
		return i.Generation
	}
	return i.TreeGeneration
}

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

func (i Issue) Readmitted() *Readmission {
	if i.ReadmittedGeneration == 0 || i.ReadmittedGeneration != i.Generation {
		return nil
	}
	return &Readmission{Issue: i.Key, Seq: i.ReadmittedSeq}
}

func (i Issue) ArchitectGeneration() uint64 {
	return claim.StartGeneration(claim.RoleArchitect, i.Key, i.Tree, i.Generation, i.TreeGeneration)
}

func (i Issue) GenerationOf(op SuperviseOp, role claim.Role) uint64 {
	if op == "start" {
		return claim.StartGeneration(role, i.Key, i.Tree, i.Generation, i.TreeGeneration)
	}
	return i.Generation
}

func (i Issue) Repository() (ghrepo.Repository, error) {
	return ghrepo.Parse("the repository of "+i.Key, i.Repo)
}

func (i Issue) Unfilled() bool { return i.Repo == "" }

type SeqKind uint8

const (
	EventSeq SeqKind = iota
	ReadSeq
)

func (i Issue) Outdates(kind SeqKind, seq int64) bool {
	return Outdated(kind, i.LastDispatchSeq, seq)
}

func Outdated(kind SeqKind, took, seq int64) bool {
	if seq == 0 {
		return false
	}
	if kind == EventSeq {
		return seq <= took
	}
	return seq < took
}

func (i Issue) Behind(seq int64) bool { return seq > i.LastDispatchSeq }

type RepositoryCorrection struct {
	Before string
	At     time.Time
}

func HoldsPullRequest(issue *Issue, pr *PullRequest, same func(a, b string) bool) bool {
	return pr.Linked || issue != nil && same(issue.GitHubRepo, pr.Repo)
}

func LeftBehind(issue *Issue, pr *PullRequest, same func(a, b string) bool) bool {
	return issue != nil && issue.GitHubRepo != "" && !HoldsPullRequest(issue, pr, same)
}

type RepositoryChange struct {
	Pending string
	Reason  string
}

func (i Issue) Lingers() bool { return i.LingerUntil != nil }

func Lingering(issue Issue, now time.Time) bool {
	return issue.LingerUntil != nil && now.Before(*issue.LingerUntil)
}

func ParkedPastLinger(root Issue, now time.Time) bool {
	return (root.Status == "backlog" || root.Status == "icebox") && !Lingering(root, now)
}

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

func (i Issue) LingersAt(generation uint64) bool {
	return i.Lingers() && i.Generation == generation
}

// TaskRootNeedsHistory reports whether a newer status could pass an unseen close of a previously admitted root.
func (i Issue) TaskRootNeedsHistory(revision int64) bool {
	began := i.HandoutSeq > 0 || i.CarriesRun() || i.Status == "in_progress" || i.DispatchStatus == "in_progress"
	return i.HandedOver && i.Parent == nil && claim.IsTreeRoot(i.Key, i.Tree) && i.Status != DoneStatus &&
		i.LastDispatchSeq > 0 && i.Behind(revision) && began
}

// VerifiedClosedRoot reports whether the root still stands at its verified close.
func (i Issue) VerifiedClosedRoot() bool {
	return claim.IsTreeRoot(i.Key, i.Tree) && i.Parent == nil && i.ClosedOnChecksAt != nil && i.Status == DoneStatus
}

// StrandedTodo says the issue is a child left at done with status todo while its tree was not live.
// TodoClearsHold says a todo at seq, in the issue's own Dispatch event log, is later than the event
// that holds the issue (StopSeq), so it was made after the stop. A hold whose event is not applied
// yet (StopSeq 0) clears on no todo.
func (i Issue) TodoClearsHold(seq int64) bool {
	return i.StopSeq > 0 && seq > i.StopSeq
}

// SupersedesTodo says the record holds a status move of the issue newer than its todo at seq: the
// record is past seq and shows another status, or it holds a later move back to todo. Only the
// newest own status move decides a stopped issue, so such a todo clears no stop.
func (i Issue) SupersedesTodo(seq int64) bool {
	return i.Outdates(EventSeq, seq) && (i.DispatchStatus != "todo" || i.TodoMoveSeq > seq)
}

func (i Issue) StrandedTodo() bool {
	return !claim.IsTreeRoot(i.Key, i.Tree) && i.Status == "todo" && i.Phase == phase.Done && i.StoppedBy == ""
}

func (i Issue) Readmittable() bool {
	return claim.IsTreeRoot(i.Key, i.Tree) && (i.Lingers() || i.Phase == phase.Done)
}

func (i Issue) Standing() pods.Standing {
	return pods.Standing{Phase: i.Phase, Status: i.Status, Lingers: i.Lingers()}
}

func (i Issue) CarriesRun() bool {
	return i.Phase != "" && i.Phase != phase.Admitted && i.Phase != phase.Done
}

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

func ParentOf(key string) *string {
	if key == "" {
		return nil
	}
	return &key
}

var stepPhases = append([]phase.Phase{phase.Step}, phase.Order...)

var TodaysSteps = func() []PlanStep {
	defaults := plan.DefaultSteps()
	steps := make([]PlanStep, len(defaults))
	for i, step := range defaults {
		steps[i] = PlanStep{Task: plan.DefaultTask, Position: i + 1, Role: step.Role, Type: BuiltinDeployment.Roles[step.Role].Type, AgentKey: step.Key}
	}
	return steps
}()

var implementationMoveStates = []PullRequestState{PullRequestOpen, PullRequestMerged}

// DesignSteps is every design-gate step, in one fixed order: the criteria first, then the spec
// they judge. A tree is gated in its deployment's order instead (TreeSteps). There is no
// `decisions` step: a person's decisions are nodes of the spec, and the spec step's approval
// covers them (`gates.design` refuses the name, config's readDesignSteps).
func DesignSteps() []DesignStep { return []DesignStep{DesignStepCriteria, DesignStepSpec} }

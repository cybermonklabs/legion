package record

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type ClaimLeftReason string

const (
	ClaimLeftUnread       ClaimLeftReason = "unread"
	ClaimLeftPerson       ClaimLeftReason = "person"
	ClaimLeftDaemon       ClaimLeftReason = "daemon"
	ClaimLeftController   ClaimLeftReason = "controller"
	ClaimLeftOtherTree    ClaimLeftReason = "other-tree"
	ClaimLeftUnattributed ClaimLeftReason = "unattributed"
	ClaimLeftOperatorTree ClaimLeftReason = "operator-tree"
	ClaimLeftIssueRuns    ClaimLeftReason = "issue-runs"
	ClaimLeftWorksNow     ClaimLeftReason = "works-now"
	ClaimLeftHeldAnHour   ClaimLeftReason = "held-an-hour"
	ClaimLeftRefused      ClaimLeftReason = "refused"
)

func ClaimLeftReasons() []ClaimLeftReason {
	return []ClaimLeftReason{ClaimLeftUnread, ClaimLeftPerson, ClaimLeftDaemon, ClaimLeftController, ClaimLeftOtherTree,
		ClaimLeftUnattributed, ClaimLeftOperatorTree, ClaimLeftIssueRuns, ClaimLeftWorksNow, ClaimLeftHeldAnHour, ClaimLeftRefused}
}

type ClaimLeft struct {
	Holder string          `json:"holder,omitempty"`
	Reason ClaimLeftReason `json:"reason"`
	At     time.Time       `json:"at"`
}

type SessionClaim struct {
	Token   string
	Tree    string
	Issue   string
	Role    claim.Role
	Session string
}

type SuspendedClaim struct {
	Token claim.Token
	Issue string
	Role  claim.Role
}

type WaitingStart struct {
	Role  claim.Role
	Token claim.Token
	Slot  claim.Agent
	Since time.Time
}

type RoleRunKey struct {
	token  claim.Token
	issue  string
	role   claim.Role
	starts uint64
	others uint64
}

func RunKey(token claim.Token, issue Issue, role claim.Role) RoleRunKey {
	return RoleRunKey{token: token, issue: issue.Key, role: role, starts: issue.GenerationOf("start", role), others: issue.Generation}
}

func (k RoleRunKey) Token() claim.Token { return k.token }

type RoleRun struct {
	Queued []QueuedSupervise
	Claim  *RoleClaim
}

type QueuedSupervise struct {
	ID       int64
	Request  SuperviseRequest
	Attempts int
	Running  bool
	Age      time.Duration
	QueuedAt time.Time
}

type RoleClaim struct {
	State                   supervise.ClaimState
	Launch                  uint64
	Tree                    string
	Session                 string
	CompletedPhase          supervise.PhaseCompletion
	WorkRevision            supervise.WorkRevision
	SuspendedBy             supervise.SuspendSource
	LastStartRow            int64
	UpdateRound             string
	Step                    supervise.StepRecord
	ActivityAt              time.Time
	ActivityBackground      bool
	ActivityBackgroundSince time.Time
	ActivityNextReminderAt  time.Time
	RetiredAtWriteMark      int64
	Role                    claim.Role
	GivenEntry              int64
	RoleEntries             supervise.RoleEntries
	LastReady               time.Time
	Handshake               supervise.EntryHandshake
	ServingRetroRun         supervise.RetroRun
	ServingCheckLook        supervise.CheckLook
	Pending                 *supervise.Delivery
	PendingHasText          bool
}

func (c RoleClaim) GivenEntryOf(role claim.Role) int64 {
	return supervise.GivenEntryOf(c.Role, c.GivenEntry, c.RoleEntries, role)
}

func (c *RoleClaim) ProjectReleased() bool {
	return c != nil && c.State == supervise.StateSuspended && c.SuspendedBy == supervise.SuspendedByProjectRelease
}

func TreeLingers(ctx context.Context, store Store, tx pgx.Tx, tree string) (bool, error) {
	root, err := store.Issue(ctx, tx, tree)
	return root != nil && root.Lingers(), err
}

func ArchitectOfTree(ctx context.Context, store Store, tx pgx.Tx, architect claim.Token, issue Issue) (bool, error) {
	return architectOfTree(architect, issue, func() ([]Issue, error) { return store.TreeIssues(ctx, tx, issue.Tree) })
}

func ArchitectOfTreeIn(architect claim.Token, issue Issue, members []Issue) (bool, error) {
	return architectOfTree(architect, issue, func() ([]Issue, error) { return members, nil })
}

func architectOfTree(architect claim.Token, issue Issue, members func() ([]Issue, error)) (bool, error) {
	if _, agent, ok := architect.Cut(); !ok || agent != claim.Agent(claim.RoleArchitect) {
		return false, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, fmt.Errorf("the architects of the tree of %s: %w", issue.Key, err)
	}
	architectOf := func(key string) bool {
		token, err := claim.NewToken(project, key, claim.RoleArchitect)
		return err == nil && token == architect
	}
	if architectOf(issue.Tree) {
		return true, nil
	}
	tree, err := members()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(tree, func(member Issue) bool { return architectOf(member.Key) }), nil
}

type OwnerRule int

const (
	OwnerOfTree OwnerRule = iota
	OwnerAbove
)

func ArchitectAbove(ctx context.Context, store Store, tx pgx.Tx, architect claim.Token, issue Issue) (bool, error) {
	if _, agent, ok := architect.Cut(); !ok || agent != claim.Agent(claim.RoleArchitect) {
		return false, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, fmt.Errorf("the architects above %s: %w", issue.Key, err)
	}
	architectOf := func(key string) bool {
		token, err := claim.NewToken(project, key, claim.RoleArchitect)
		return err == nil && token == architect
	}
	seen := map[string]bool{}
	for current := &issue; ; {
		if architectOf(current.Key) {
			return true, nil
		}
		if current.Parent == nil || claim.IsTreeRoot(current.Key, current.Tree) || seen[current.Key] {
			return architectOf(issue.Tree), nil
		}
		seen[current.Key] = true
		parent, err := store.Issue(ctx, tx, *current.Parent)
		if err != nil {
			return false, err
		}
		if parent == nil || parent.Tree != issue.Tree {
			return architectOf(issue.Tree), nil
		}
		current = parent
	}
}

func FillIdleClaims(ctx context.Context, store Store, tx pgx.Tx, key string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error {
	return FillIdleClaimsAt(ctx, store, tx, key, generation, standing.Phase, claims)
}

func FillIdleClaimsAt(ctx context.Context, store Store, tx pgx.Tx, key string, generation uint64, at phase.Phase, claims []pods.IdleClaim) error {
	rows, err := store.Phases(ctx, tx, key)
	if err != nil {
		return err
	}
	entries, err := store.EntryRuns(ctx, tx, []string{key})
	if err != nil {
		return err
	}
	open, err := store.OpenRuns(ctx, tx, []string{key})
	if err != nil {
		return err
	}
	var waitIssue *Issue
	waitIssueRead := false
	var plan *StoredPlan
	planRead := false
	for i := range claims {
		var run Run
		found := false
		claims[i].WorkTask, claims[i].WorkRole, claims[i].WorkPhase = "", "", ""
		claims[i].WaitStanding = false
		for _, candidate := range open {
			if candidate.Claim == claims[i].Token && candidate.Ref.Generation() == generation {
				run, found = candidate, true
				if current, ok := run.Phase(); ok {
					claims[i].WorkTask, claims[i].WorkRole, claims[i].WorkPhase = run.Ref.Task().String(), run.Role, current
				}
				break
			}
		}
		if !found {
			for _, candidate := range entries {
				if candidate.Claim == claims[i].Token && (!found || candidate.StartedAt.After(run.StartedAt) ||
					candidate.StartedAt.Equal(run.StartedAt) && candidate.Entry.Entry > run.Entry.Entry) {
					run, found = candidate, true
				}
			}
		}
		if found && run.Wait != nil && run.Wait.EndedAt == nil {
			if !waitIssueRead {
				waitIssue, err = store.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				waitIssueRead = true
			}
			if waitIssue != nil {
				cause, err := WaitEndCause(ctx, store, tx, *waitIssue, run)
				if err != nil {
					return err
				}
				claims[i].WaitStanding = cause == ""
			}
		}
		if claims[i].Role == claim.RoleArchitect {
			row := ArchitectRow(rows)
			claims[i].RowEntry, claims[i].RowCompleted = row.Entry, row.Completed()
		} else if found {
			row, _ := StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Place().Place)
			claims[i].RowEntry, claims[i].RowCompleted = run.Entry.Entry, row.Completed()
		}
		claims[i].MergedInMerging = false
		if found && run.Role == claim.RoleMerger && run.Ref.Generation() == generation && run.Ref.Kind() == PlaceMerge {
			merge, err := store.PullRequestRowOfRun(ctx, tx, run.Ref)
			if err != nil {
				return err
			}
			claims[i].MergedInMerging = MergedInMerging(merge, phase.Merging)
		} else if !found && at == phase.Merging && claims[i].Role == claim.RoleMerger {
			merge, err := store.MergeRunPullRequestRow(ctx, tx, key)
			if err != nil {
				return err
			}
			claims[i].MergedInMerging = MergedInMerging(merge, at)
		} else if at == phase.Merging && found && run.Ref.Generation() == generation && run.Ref.Kind() == PlaceStep && run.Mark != RunOpen {
			if !planRead {
				plan, err = store.Plan(ctx, tx, key, generation)
				if err != nil {
					return err
				}
				planRead = true
			}
			task, ok := plan.TaskOf(run.Ref.Task().String())
			if !ok || task.Place.Kind != PlaceMerge {
				continue
			}
			merge, err := store.MergeRunPullRequestRowOfTask(ctx, tx, key, task.Task)
			if err != nil {
				return err
			}
			claims[i].MergedInMerging = MergedInMerging(merge, at)
		}
	}
	return nil
}

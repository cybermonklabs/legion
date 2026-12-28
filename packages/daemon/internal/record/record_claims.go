package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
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

func (r RoleRun) StartQueued() bool {
	for _, queued := range r.Queued {
		if queued.Request.StartsWork() {
			return true
		}
	}
	return false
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
	LastStartRow            int64
	StoppedStartRow         int64
	UpdateRound             string
	Step                    supervise.StepRecord
	ActivityAt              time.Time
	ActivityBackground      bool
	ActivityBackgroundSince time.Time
	ActivityNextReminderAt  time.Time
	Role                    claim.Role
	GivenEntry              int64
	RoleEntries             supervise.RoleEntries
	LastReady               time.Time
	Handshake               supervise.EntryHandshake
	ServingRetroRun         supervise.RetroRun
	ServingCheckLook        supervise.CheckLook
	Pending                 *supervise.Delivery
	ProjectReleaseStopped   bool
	PendingHasText          bool
}

func (c RoleClaim) RunsNothing() bool { return supervise.RunsNothingState(c.State) }

func (c RoleClaim) GivenEntryOf(role claim.Role) int64 {
	return supervise.GivenEntryOf(c.Role, c.GivenEntry, c.RoleEntries, role)
}

// StopFenced answers whether a stop released the claim's session and no start has been handed to it since
// (supervise.Claim.StopFenced).
func (c RoleClaim) StopFenced() bool {
	return supervise.Claim{LastStartRow: c.LastStartRow, StoppedStartRow: c.StoppedStartRow}.StopFenced()
}

// StopFencedTx reads the start rows of the claim that holds token and answers whether its stop fences it
// (supervise.Claim.StopFenced). A token no claim holds is not fenced.
func StopFencedTx(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, bool, error) {
	var held supervise.Claim
	err := tx.QueryRow(ctx, `select last_start_row, stopped_start_row from claims where token = $1`, string(token)).
		Scan(&held.LastStartRow, &held.StoppedStartRow)
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.Claim{}, false, nil
	}
	if err != nil {
		return supervise.Claim{}, false, fmt.Errorf("read whether a stop fences claim %s: %w", token, err)
	}
	return held, held.StopFenced(), nil
}

// StopOutlivesOwedStart answers whether the stop of the claim that holds token fences it
// (StopFencedTx) and outlives the owed start of effect owedEffect of the issue at generation: the
// start row its refusal drew (RecordRefusedStart) is at or below the stop's row
// (supervise.Claim.StopOutlives). A start with no refusal, or one whose refusal drew no row, stays
// fenced while the claim is.
func StopOutlivesOwedStart(ctx context.Context, tx pgx.Tx, token claim.Token, project, issue string, generation uint64,
	owedEffect int64,
) (supervise.Claim, bool, error) {
	held, fenced, err := StopFencedTx(ctx, tx, token)
	if err != nil || !fenced || owedEffect <= 0 {
		return held, fenced, err
	}
	var row int64
	if err := tx.QueryRow(ctx, `select coalesce(max(start_row), 0) from core_start_errors
		where project = $1 and issue = $2 and generation = $3 and owed_effect = $4`,
		project, issue, int64(generation), owedEffect).Scan(&row); err != nil {
		return held, false, fmt.Errorf("read the start row of the refused start of %s effect %d: %w", issue, owedEffect, err)
	}
	return held, held.StopOutlives(row), nil
}

func (c *RoleClaim) ProjectReleased() bool {
	return c != nil && c.State == supervise.StateQueued && c.ProjectReleaseStopped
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

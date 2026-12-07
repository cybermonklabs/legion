package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// roleRecipient is one role a message is addressed to: issue, whose role it is - an architect's is
// the issue it is the architect of, its tree's root for the tree's own - role, and row, the issue
// whose outbox the message is written to, which differs from issue only for an architect told of
// an issue below its own. agent is the agent of the running step the recipient works, where the
// sender names one (tellGateMoved, whose opening each agent's own record of the news settles), ""
// otherwise. claim is the claim the message reaches where its caller read it, the agent of a task's
// step of role (ScopeWorker, or record.StepWorkerOfRunning over a running step), and "" for the claim of
// the worker on role's step as the phases rows name it, which addressRoles reads.
type roleRecipient struct {
	issue string
	role  claim.Role
	row   string
	agent claim.Agent
	claim claim.Token
}

// ownerRecipient is the owner of task, the task of issue's run a role message is about, as the
// recipient of that message, over stored, the plan of issue's run the caller read: the owner
// record.OwnerClaim answers, on its own claim, where its role is claim.RoleSubOwner, the sub-owner
// of a part's task; otherwise the architect of issue itself where ownIssue, and else the architect
// the owner walk from issue ends at (owningArchitect), each on the claim addressRoles reads. An
// issue whose key claim.IsIssueKey refuses (recordsSteps) spells no claim of a sub-owner, so its
// owner is the architect, with no owner read. An owner read that fails is an error, which fails the
// caller's transaction. It is the one body of the owner told of a settlement (tellChecks) and of a
// confirmed conflict at a phase the architect works (tellConfirmedConflict).
func (e *Engine) ownerRecipient(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task string, ownIssue bool) (roleRecipient, error) {
	to := roleRecipient{issue: issue.Key, role: claim.RoleArchitect, row: issue.Key}
	if recordsSteps(issue) {
		owner, role, err := record.OwnerClaim(issue, stored, task)
		if err != nil {
			return roleRecipient{}, err
		}
		if role == claim.RoleSubOwner {
			to.role, to.claim = role, owner
			return to, nil
		}
	}
	if !ownIssue {
		var err error
		if to.issue, err = e.owningArchitect(ctx, tx, issue); err != nil {
			return roleRecipient{}, err
		}
	}
	return to, nil
}

// addressedRole is a recipient the daemon can name: the claim token whose role topic the message
// is published to, the role and the agent of the recipient that named it first, and the issue its
// outbox row belongs to. The role is the recipient's and never read off the token, which names the
// claim's agent: the worker on a role's step need not be the role's own claim.
type addressedRole struct {
	token claim.Token
	role  claim.Role
	agent claim.Agent
	issue string
}

// addressRoles resolves the claim token of each recipient: the claim the recipient carries where
// its caller read one, and otherwise the claim of the worker on the recipient's role's step
// (record.WorkerClaimOf over the recipients' issues' phases rows, read in tx in one statement), in
// the given order and without duplicates, so a role named twice, or two roles one agent works, is
// told once. A recipient with no role is a phase no worker holds, and is skipped. workers is the
// phases rows of one issue where the caller read them in this fact (a ready's, claimReady), nil for
// none: the recipients of that issue are resolved from them, and only the rows of the other
// recipients' issues are read.
//
// A nil unnamable policy aborts the transaction if a token cannot be built. The conflict
// and gate notices use logUnnamable so an invalid recipient does not roll back the record. A
// failed read of the rows is the transaction's failure under either policy.
func (e *Engine) addressRoles(ctx context.Context, tx pgx.Tx, project string, recipients []roleRecipient, unnamable func(roleRecipient, error) error,
	workers *stepWorkers) ([]addressedRole, error) {
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		return nil, err
	}
	read := func(issue string) bool { return workers != nil && issue == workers.issue }
	issues := make([]string, 0, len(recipients))
	for _, recipient := range recipients {
		if recipient.role != "" && recipient.claim == "" && !read(recipient.issue) && !slices.Contains(issues, recipient.issue) {
			issues = append(issues, recipient.issue)
		}
	}
	var entries map[record.PhaseRole]record.PhaseEntry
	if len(issues) > 0 {
		if entries, err = e.store.PhaseEntries(ctx, tx, issues); err != nil {
			return nil, err
		}
	}
	addressed := make([]addressedRole, 0, len(recipients))
	for _, recipient := range recipients {
		if recipient.role == "" {
			continue
		}
		var token claim.Token
		switch {
		case recipient.claim != "":
			token, err = recipient.claim, nil
		case read(recipient.issue):
			token, err = workers.of(recipient.role)
		default:
			token, err = record.WorkerClaimOf(projectToken, recipient.issue, recipient.role, entries)
		}
		if err != nil {
			if unnamable == nil {
				return nil, err
			}
			if err := unnamable(recipient, err); err != nil {
				return nil, err
			}
			continue
		}
		if slices.ContainsFunc(addressed, func(a addressedRole) bool { return a.token == token }) {
			continue
		}
		addressed = append(addressed, addressedRole{token: token, role: recipient.role, agent: recipient.agent, issue: recipient.row})
	}
	return addressed, nil
}

// logUnnamable is the unnamable policy of a sender whose message is secondary to the record its
// transaction writes: the holder is logged, on the commit, with what the message was about, and
// the rest are told.
func (e *Engine) logUnnamable(ctx context.Context, what string, attributes ...any) func(roleRecipient, error) error {
	return func(recipient roleRecipient, err error) error {
		e.logOnCommit(ctx, what, append(slices.Clone(attributes), "issue", recipient.issue, "role", recipient.role, "error", err)...)
		return nil
	}
}

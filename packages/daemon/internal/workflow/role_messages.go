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
// its caller read one (the claim of the open run of the recipient's own task), and otherwise the
// claim of the worker on the recipient's role's step (RoleWorker: the claim of the open run the
// role works, over the recipients' issues' open runs, read in tx in one statement, and the role's
// own claim where it works none, as the architect but at the owner's acceptance and a role whose
// step is over do), in the given order and without duplicates, so a role named twice, or two roles
// one agent works, is told once. A recipient with no role is a phase no worker holds, and is
// skipped.
//
// A nil unnamable policy aborts the transaction if a token cannot be built. The conflict
// and gate notices use logUnnamable so an invalid recipient does not roll back the record. A
// failed read of the runs is the transaction's failure under either policy. runs is the open runs
// a caller already read in tx for every recipient's issue, so the rows are read once; nil reads
// them here.
func (e *Engine) addressRoles(ctx context.Context, tx pgx.Tx, project string, recipients []roleRecipient, unnamable func(roleRecipient, error) error, runs []record.Run) ([]addressedRole, error) {
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		return nil, err
	}
	if runs == nil {
		issues := make([]string, 0, len(recipients))
		for _, recipient := range recipients {
			if recipient.role != "" && recipient.claim == "" && !slices.Contains(issues, recipient.issue) {
				issues = append(issues, recipient.issue)
			}
		}
		if runs, err = e.store.OpenRuns(ctx, tx, issues); err != nil {
			return nil, err
		}
	}
	addressed := make([]addressedRole, 0, len(recipients))
	for _, recipient := range recipients {
		if recipient.role == "" {
			continue
		}
		token := recipient.claim
		var err error
		if token == "" {
			token, err = RoleWorker(projectToken, recipient.issue, recipient.role, runs)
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

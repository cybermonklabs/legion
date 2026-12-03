package workflow

import (
	"context"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// roleRecipient is one role a message is addressed to: issue, whose role it is - an architect's is
// the issue it is the architect of, its tree's root for the tree's own - role, and row, the issue
// whose outbox the message is written to, which differs from issue only for an architect told of
// an issue below its own. agent is the agent of the running step the recipient works, where the
// sender names one (tellGateMoved, whose opening each agent's own record of the news settles), ""
// otherwise.
type roleRecipient struct {
	issue string
	role  claim.Role
	row   string
	agent claim.Agent
}

// addressedRole is a recipient the daemon can name: the claim token whose role topic the message
// is published to, the role it holds, which a kind's urgency rule reads (texts.UrgencyOf), the
// agent of the recipient that named it first, and the issue its outbox row belongs to.
type addressedRole struct {
	token claim.Token
	role  claim.Role
	agent claim.Agent
	issue string
}

// addressRoles resolves the claim token of each recipient, in the given order and without
// duplicates. A recipient with no role is a phase no worker holds, and is skipped.
//
// A nil unnamable policy aborts the transaction if a token cannot be built. The conflict
// and gate notices use logUnnamable so an invalid recipient does not roll back the record.
func (e *Engine) addressRoles(project string, recipients []roleRecipient, unnamable func(roleRecipient, error) error) ([]addressedRole, error) {
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		return nil, err
	}
	addressed := make([]addressedRole, 0, len(recipients))
	for _, recipient := range recipients {
		if recipient.role == "" {
			continue
		}
		token, err := claim.NewToken(projectToken, recipient.issue, recipient.role)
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

package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type roleRecipient struct {
	issue  string
	role   claim.Role
	row    string
	agent  claim.Agent
	worker claim.Token
}

type addressedRole struct {
	token claim.Token
	role  claim.Role
	agent claim.Agent
	issue string
}

func (e *Engine) addressRoles(ctx context.Context, tx pgx.Tx, project string, recipients []roleRecipient, unnamable func(roleRecipient, error) error, runs []record.Run) ([]addressedRole, error) {
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		return nil, err
	}
	if runs == nil {
		issues := make([]string, 0, len(recipients))
		for _, recipient := range recipients {
			if recipient.role != "" && recipient.worker == "" && !slices.Contains(issues, recipient.issue) {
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
		var err error
		token := recipient.worker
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

func (e *Engine) logUnnamable(ctx context.Context, what string, attributes ...any) func(roleRecipient, error) error {
	return func(recipient roleRecipient, err error) error {
		e.logOnCommit(ctx, what, append(slices.Clone(attributes), "issue", recipient.issue, "role", recipient.role, "error", err)...)
		return nil
	}
}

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
// an issue below its own. task is the plan task of the step the message is about, which names the
// recipient's claim (stepWorkers.ofPullRequestTask): the task of the running step the recipient
// works, or of the pull request the message is about (record.PullRequest.Task). The zero task
// names none, including an architect and every role of a run with no plan rows: its recipient's
// claim is the role's own (stepWorkers.ofNamingNoTask). agent is the agent of
// the running step the recipient works, where the sender names one (tellGateMoved, whose opening
// each agent's own record of the news settles), "" otherwise.
type roleRecipient struct {
	issue string
	role  claim.Role
	row   string
	task  record.TaskID
	agent claim.Agent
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

// addressRoles resolves the claim token of each recipient, the claim of the worker on the
// recipient's role's step of its task (stepWorkers.ofPullRequestTask over the recipients' issues'
// phases rows, read in tx in one statement, record.Store.PhasesOfIssues), or the role's own claim
// for a recipient whose task is zero (stepWorkers.ofNamingNoTask), in the given order and
// without duplicates, so a role named twice, or two roles one agent works, is told once. A
// recipient with no role is a phase no worker holds, and is skipped. workers is the phases rows of
// one issue where the caller read them in this fact (a ready's, claimReady), nil for none: the
// recipients of that issue are resolved from them, and only the rows of the other recipients'
// issues are read.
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
	read := func(issue string) bool { return workers != nil && issue == workers.issue.Key }
	issues := make([]string, 0, len(recipients))
	for _, recipient := range recipients {
		if recipient.role != "" && !read(recipient.issue) && !slices.Contains(issues, recipient.issue) {
			issues = append(issues, recipient.issue)
		}
	}
	var phases map[string][]record.PhaseRow
	if len(issues) > 0 {
		if phases, err = e.store.PhasesOfIssues(ctx, tx, issues); err != nil {
			return nil, err
		}
	}
	addressed := make([]addressedRole, 0, len(recipients))
	for _, recipient := range recipients {
		if recipient.role == "" {
			continue
		}
		of := stepWorkers{issue: record.Issue{Key: recipient.issue}, project: projectToken, rows: phases[recipient.issue]}
		if read(recipient.issue) {
			of = *workers
		}
		var token claim.Token
		var err error
		if recipient.task == (record.TaskID{}) {
			token, err = of.ofNamingNoTask(recipient.role)
		} else {
			token, err = of.ofPullRequestTask(recipient.role, recipient.task)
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

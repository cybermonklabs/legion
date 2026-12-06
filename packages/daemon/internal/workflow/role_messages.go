package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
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
// is published to, the agent of the recipient that named it first, every role of the recipients
// that resolved to that token in the given order and without duplicates (the first, role, is that
// recipient's), and the issue its outbox row belongs to. Each role is the recipient's and never
// read off the token, which names the claim's agent: the worker on a role's step need not be the
// role's own claim. Where more than one role resolves to one token, the one copy it gets takes the
// highest urgency any of those roles gets (urgency).
type addressedRole struct {
	token claim.Token
	roles []claim.Role
	agent claim.Agent
	issue string
}

// role is the role of the recipient that named a's token first.
func (a addressedRole) role() claim.Role { return a.roles[0] }

// urgency is the highest urgency kind gets across every role that resolved to a's token, with
// variantOf choosing the variant for each role (texts.Med beats texts.Low). A nil variantOf passes
// the zero variant for every role.
func (a addressedRole) urgency(kind texts.Kind, variantOf func(claim.Role) texts.Variant) texts.Urgency {
	var highest texts.Urgency
	for _, role := range a.roles {
		var variant texts.Variant
		if variantOf != nil {
			variant = variantOf(role)
		}
		got := texts.UrgencyOf(kind, role, variant)
		if got == texts.Med {
			return texts.Med
		}
		if highest == "" {
			highest = got
		}
	}
	return highest
}

// addressRoles resolves the claim token of each recipient, the claim of the worker on the
// recipient's role's step (record.WorkerClaimOf over the recipients' issues' phases rows, read in
// tx in one statement), in the given order and without duplicates, so a role named twice, or two
// roles one agent works, is told once. A recipient with no role is a phase no worker holds, and is
// skipped. workers is the phases rows of one issue where the caller read them in this fact (a
// ready's, claimReady), nil for none: the recipients of that issue are resolved from them, and only
// the rows of the other recipients' issues are read.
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
		if recipient.role != "" && !read(recipient.issue) && !slices.Contains(issues, recipient.issue) {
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
		if read(recipient.issue) {
			token, err = workers.of(recipient.role)
		} else {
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
		if i := slices.IndexFunc(addressed, func(a addressedRole) bool { return a.token == token }); i >= 0 {
			if !slices.Contains(addressed[i].roles, recipient.role) {
				addressed[i].roles = append(addressed[i].roles, recipient.role)
			}
			continue
		}
		addressed = append(addressed, addressedRole{token: token, roles: []claim.Role{recipient.role}, agent: recipient.agent, issue: recipient.row})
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

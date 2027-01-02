package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const rootRanOutAskedLine = "workflow: a root architect whose claim ended with a failure budget spent is not started again automatically; the root's assignee is asked what to do"

// askRootRanOut asks a person what to do with a tree root whose architect's claim ended with a failure budget spent,
// which the daemon does not start again automatically (restartFailedOwner answers ownerRanOut). A root has no architect above it,
// so a worker-died notice would go to the failed architect itself and end undelivered, and the root's end would reach
// no one. The question goes to the root issue's assignee, or the project's default assignee where the root has none,
// as an issue message with notify_assignee (record.AssigneeMessageDelivery.RootRanOut), and no worker-died notice goes
// beside it.
//
// One question goes out for each ended claim. It is queued in the transaction that applies the claim's failed fact,
// which intake.ApplyFact records under the fact's event id, the claim token with its generation and state
// (terminalEventID in the daemon): a boot that replays the claim's terminal fact finds it applied and queues nothing.
// The outbox sends the question under its row's Dispatch idempotency key, so a send run again after its answer was
// lost gets the answer Dispatch recorded, not a second message.
//
// On the join no failure budget ends an architect (supervise's exhausts: INFRA-3570's hour hold holds its launch at
// the limit), so the question is asked only of a claim that a release before the join ended so, whose failed fact the
// boot applies.
func (e *Engine) askRootRanOut(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.ClaimFailed) error {
	token, err := claimOf(issue, fact.Role, fact.Claim)
	if err != nil {
		return err
	}
	ask := record.MessagePost{Body: rootRanOutQuestion(issue.Key, token, deathReason(fact, false)),
		AssigneeDelivery: &record.AssigneeMessageDelivery{RootRanOut: token}}
	if err := e.enqueue(ctx, tx, issue.Key, ask); err != nil {
		return err
	}
	e.logOnCommit(ctx, rootRanOutAskedLine, "issue", issue.Key, "claim", token, "failure", fact.Reason)
	return nil
}

// rootRanOutQuestion is the question to the person who answers for root: it names the claim, the cause that ended
// it, what starts the architect again (an asked retry, the person's or the project controller's, or a re-admission
// of the root after a park: the outbox launches the claim for no other start), and the two things the person can do.
func rootRanOutQuestion(root string, token claim.Token, cause string) string {
	return fmt.Sprintf("The architect of %[1]s stopped, and the daemon does not start it again automatically: its claim spent a failure budget. "+
		"It starts again only when you or the project's controller agent retry the claim, or when %[1]s moves back to todo after a park. "+
		"Choose one of these two:\n\n"+
		"- Retry the claim after you fix the cause: `legion claims retry --claim %[2]s`\n"+
		"- Park the root: move %[1]s to backlog or icebox, for example `dispatch issue-update --issue %[1]s --status backlog`\n\n"+
		"Claim: `%[2]s`\n\n"+
		"Cause: %[3]s", root, token, cause)
}

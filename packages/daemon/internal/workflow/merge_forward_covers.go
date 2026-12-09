package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// mergeForwardSend is one message one event of a merge forward sends: its step and the recipient
// it is addressed to.
type mergeForwardSend struct {
	step record.MergeForwardStep
	to   roleRecipient
}

// addressMergeForward addresses the messages one event of a merge forward sends (sends), each as
// every role message of the daemon is addressed (addressRoles, over runs, the issue's open runs its
// caller read, or read here where it read none), and completes each from template, the event's
// message with its heads, base, phase, pull request and why: its role, claim and step are its
// send's. It gives each claim one message for the event: of two messages whose recipients one claim
// holds and of which one covers the other (record.MergeForwardCovers), the claim gets the covering
// one alone, whichever of the two sends names first, and it carries in Covers the step of the one it
// stands in for, so the agent gets each thing it is asked for, once. A pair no cover joins is sent
// whole. A message skip refuses for its claim is not sent and is covered by none. Covers are decided
// on the claim each recipient resolves to, before the sender narrows the claim a row names to none
// for the role's own token (record.SuperviseClaimNamed). It answers the messages in the order of
// sends, a covering message in the place of the first of its two, for its sender to queue.
func (e *Engine) addressMergeForward(ctx context.Context, tx pgx.Tx, project string, template record.MergeForwardMessage,
	sends []mergeForwardSend, skip func(record.MergeForwardStep, claim.Token) (bool, error), runs []record.Run) ([]record.MergeForwardMessage, error) {
	var messages []record.MergeForwardMessage
	for _, send := range sends {
		addressed, err := e.addressRoles(ctx, tx, project, []roleRecipient{send.to}, nil, runs)
		if err != nil {
			return nil, err
		}
		if len(addressed) == 0 {
			continue
		}
		to := addressed[0]
		if skip != nil {
			if skipped, err := skip(send.step, to.token); err != nil {
				return nil, err
			} else if skipped {
				continue
			}
		}
		message := template
		message.Role, message.Claim, message.Step, message.Covers = to.role, to.token, send.step, ""
		at := slices.IndexFunc(messages, func(other record.MergeForwardMessage) bool {
			return other.Claim == to.token && (record.MergeForwardCovers(other.Step, send.step) || record.MergeForwardCovers(send.step, other.Step))
		})
		switch {
		case at < 0:
			messages = append(messages, message)
		case record.MergeForwardCovers(messages[at].Step, send.step):
			messages[at].Covers = send.step
		default:
			message.Covers = messages[at].Step
			messages[at] = message
		}
	}
	return messages, nil
}

// askAgainCover is the cover of an ask of asked sent again to token (queueAsk), the ask of pr's
// merge forward: the hold (record.MergeForwardHold) where token, the claim the ask reaches, is the
// worker of the step issue's task stands at, whom the hold of that ask reaches
// (record.MergeForwardWorker over the issue's open runs, record.RunWorker), so the ask sent again
// covers the hold as the first ask did (addressMergeForward) and the held step is told once; and
// none where another claim works that step, where no hold goes: where that worker's role is the
// role asked (record.MergeForward.Asked), as the merger is in merging, to which mergeForward sends
// no hold, and for an ask made at the implementation step (record.MergeForward.Own), whose agent's
// own step and completion stand.
func askAgainCover(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, pr record.PullRequest, asked record.MergeForward, token claim.Token) (record.MergeForwardStep, error) {
	if asked.Own {
		return "", nil
	}
	runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return "", err
	}
	worker, held := record.MergeForwardWorker(record.MergeForwardHold, issue, runs, pr.Task, record.StandsAt(issue))
	if !held || worker == asked.Asked() {
		return "", nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	var selected record.Run
	found := false
	for _, run := range runs {
		if run.Ref.Generation() == issue.Generation && (pr.Task == "" || run.Ref.Task().String() == pr.Task) && run.WorksRole(worker) {
			selected, found = run, true
			break
		}
	}
	holder, err := record.RunWorker(project, issue.Key, worker, selected, found)
	if err != nil || holder != token {
		return "", err
	}
	return record.MergeForwardHold, nil
}

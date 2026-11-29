package workflow

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	conflictNoticeQueued = "pr-conflict-notice-queued"
	conflictNoticeOwner  = "pr-conflict-notice-owner"
	conflictNoticeTold   = "pr-conflict-notice-delivered"
)

func conflictNoticePayload(issue record.Issue, pr *record.PullRequest) record.ConflictDelivery {
	return record.ConflictDelivery{Generation: issue.Generation, Phase: record.StandsAt(issue),
		Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA}
}

func conflictNoticeHead(issue string, notice record.ConflictDelivery) string {
	return fmt.Sprintf("%s:%d:%s:%d:%s", issue, notice.Generation, notice.Repo, notice.Number, notice.Head)
}

func conflictNoticeAssignment(issue string, notice record.ConflictDelivery, token claim.Token) string {
	return conflictNoticeHead(issue, notice) + ":" + string(notice.Phase) + ":" + string(token)
}

func conflictNoticeLaunch(assignment string, launch uint64) string {
	return assignment + ":" + strconv.FormatUint(launch, 10)
}

func conflictNoticeOwed(issue record.Issue, pr *record.PullRequest) bool {
	if pr == nil || pr.State != record.PullRequestOpen || !record.InWorkflow(issue) || !classify.ConflictRound(*pr) {
		return false
	}
	_, asked := record.OwedMergeForward(*pr, record.StandsAt(issue))
	return !asked
}

// carryConflictNotice gives an undelivered notice to the owner of the phase just entered.
func (e *Engine) carryConflictNotice(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest) error {
	if !conflictNoticeOwed(issue, pr) {
		return nil
	}
	head := conflictNoticeHead(issue.Key, conflictNoticePayload(issue, pr))
	if queued, err := e.store.Processed(ctx, tx, conflictNoticeQueued, head); err != nil || !queued {
		return err
	}
	return e.tellConfirmedConflict(ctx, tx, issue, pr)
}

// A notice assigned during a phase move cannot be delivered after the old phase's notice
// reaches its recipient. A later launch of the same assignment can still receive its notice.
func conflictNoticeMayDeliver(ctx context.Context, records record.Store, tx pgx.Tx, key string, notice record.ConflictDelivery, assignment string) (bool, error) {
	told, err := records.Processed(ctx, tx, conflictNoticeTold, conflictNoticeHead(key, notice))
	if err != nil || !told {
		return !told, err
	}
	return records.Processed(ctx, tx, conflictNoticeTold, assignment)
}

// ConflictNoticeAt fences a queued notice against the issue and pull request on each attempt.
func ConflictNoticeAt(ctx context.Context, records record.Store, tx pgx.Tx, key string, notice record.ConflictDelivery, token claim.Token) (*record.Issue, *record.PullRequest, error) {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil || !record.InWorkflow(*issue) || issue.Generation != notice.Generation || record.StandsAt(*issue) != notice.Phase {
		return nil, nil, err
	}
	pr, err := records.PullRequestRow(ctx, tx, key)
	if err != nil || !conflictNoticeOwed(*issue, pr) || pr.Repo != notice.Repo || pr.Number != notice.Number || pr.HeadSHA != notice.Head {
		return nil, nil, err
	}
	if lingers, err := record.TreeLingers(ctx, records, tx, issue.Tree); err != nil || lingers {
		return nil, nil, err
	}
	if deliver, err := conflictNoticeMayDeliver(ctx, records, tx, key, notice, conflictNoticeAssignment(key, notice, token)); err != nil || !deliver {
		return nil, nil, err
	}
	return issue, pr, nil
}

// replayConflictNotice queues an assigned notice for a later launch only if a pending row or a
// delivery to that launch does not already cover it.
func replayConflictNotice(ctx context.Context, records record.Store, tx pgx.Tx, issue string, pr *record.PullRequest,
	notice record.ConflictDelivery, token claim.Token, launch uint64, now time.Time,
) error {
	assignment := conflictNoticeAssignment(issue, notice, token)
	if assigned, err := records.Processed(ctx, tx, conflictNoticeOwner, assignment); err != nil || !assigned {
		return err
	}
	if deliver, err := conflictNoticeMayDeliver(ctx, records, tx, issue, notice, assignment); err != nil || !deliver {
		return err
	}
	if told, err := records.Processed(ctx, tx, conflictNoticeTold, conflictNoticeLaunch(assignment, launch)); err != nil || told {
		return err
	}
	if queued, err := records.QueuedConflictNotice(ctx, tx, issue, token, notice); err != nil || queued {
		return err
	}
	row, err := record.NewOutboxRow(issue, record.RoleMessage{Role: string(token), Body: record.ConflictNotice(pr), Conflict: &notice}, now)
	if err != nil {
		return err
	}
	return records.Enqueue(ctx, tx, row)
}

func (e *Engine) conflictNoticesAtLaunch(ctx context.Context, tx pgx.Tx, owner record.Issue, fact intake.ClaimReady) error {
	if fact.Launch == 0 || !record.InWorkflow(owner) {
		return nil
	}
	project, err := claim.ProjectToken(owner.Project)
	if err != nil {
		return err
	}
	token, err := claim.NewToken(project, owner.Key, fact.Role)
	if err != nil {
		return err
	}
	if fact.Role != claim.RoleArchitect {
		pr, err := e.store.PullRequestRow(ctx, tx, owner.Key)
		if err != nil || !conflictNoticeOwed(owner, pr) {
			return err
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, owner.Tree); err != nil || lingers {
			return err
		}
		return replayConflictNotice(ctx, e.store, tx, owner.Key, pr, conflictNoticePayload(owner, pr), token, fact.Launch, e.now())
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, owner.Tree); err != nil || lingers {
		return err
	}
	// The claim can own notices about other issues in its tree. Read their pull requests together.
	members, err := e.store.TreeIssues(ctx, tx, owner.Tree)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(members))
	for _, issue := range members {
		if record.InWorkflow(issue) {
			keys = append(keys, issue.Key)
		}
	}
	pulls, err := e.store.PullRequestsOf(ctx, tx, keys)
	if err != nil {
		return err
	}
	for _, issue := range members {
		if pr, ok := pulls[issue.Key]; ok && conflictNoticeOwed(issue, &pr) {
			if err := replayConflictNotice(ctx, e.store, tx, issue.Key, &pr, conflictNoticePayload(issue, &pr), token, fact.Launch, e.now()); err != nil {
				return err
			}
		}
	}
	return nil
}

// ConflictNoticeEnded records the confirmed recipient and catches a ready that arrived while
// the old row was still queued. The caller finishes the leased row under the same fact lock.
func ConflictNoticeEnded(ctx context.Context, records record.Store, tx pgx.Tx, key string, notice record.ConflictDelivery,
	token claim.Token, delivered bool, told, current uint64, now time.Time,
) error {
	if delivered {
		assignment := conflictNoticeAssignment(key, notice, token)
		for _, id := range []string{conflictNoticeHead(key, notice), assignment} {
			if _, err := records.MarkProcessed(ctx, tx, conflictNoticeTold, id); err != nil {
				return err
			}
		}
		if told != 0 {
			if _, err := records.MarkProcessed(ctx, tx, conflictNoticeTold, conflictNoticeLaunch(assignment, told)); err != nil {
				return err
			}
		}
	}
	if current == 0 || current <= told || delivered && told == 0 {
		return nil
	}
	issue, pr, err := ConflictNoticeAt(ctx, records, tx, key, notice, token)
	if err != nil || issue == nil {
		return err
	}
	return replayConflictNotice(ctx, records, tx, key, pr, notice, token, current, now)
}

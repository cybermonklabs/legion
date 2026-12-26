package activityoverview

import (
	"context"
	"fmt"
	"sort"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// HeadSource is the owner's read of the pull request heads attributed to one issue, open ones
// among them. It is delivery.(*Attributor).HeadsAttributedTo in the server.
type HeadSource interface {
	HeadsAttributedTo(ctx context.Context, q store.Queryer, issueKey string, answers delivery.HeadAnswers,
		proposed *delivery.ProposedHeadBasis, sharedCommits *[2]string) ([]delivery.AttributedHead, error)
}

// Open answers the Not merged groups from Dispatch's own rows.
type Open struct {
	Pool   *store.Pool
	Source HeadSource
	Tables *Tables
}

// The reasons this build can tell apart. The others - a failing check, a requested change, a
// removal from the merge queue, a draft, an approval with no merge - are decided by rows
// (pull_request_reviews, pull_request_window_checks, pull_request_closes) that their owner
// exports no read of, so a pull request this build cannot place reads reason_not_known with
// why, never a group it might not belong to.
const (
	reasonWaitsForIssue NotMergedReason = "waits_for_issue"
	reasonNotKnown      NotMergedReason = "reason_not_known"
)

// reasonUnreadable is why a pull request has no group of its own here. It names the rows and
// that no read of them is exported, so a reader can tell "Dispatch cannot know" from "this build
// does not read it".
const reasonUnreadable = "not read here yet: the review decisions, the check results and the merge-queue " +
	"removals are rows of delivery (pull_request_reviews, pull_request_window_checks, pull_request_closes) " +
	"that it exports no read of, so this build cannot tell a failing check from a requested change"

// labels are each group's words on the card.
var labels = map[NotMergedReason]string{
	reasonWaitsForIssue: "Waits for another issue",
	reasonNotKnown:      "Reason not known",
}

// Open is the open pull requests of the selection's issues, grouped by why each is not merged.
// The groups sum to the total, because every open pull request lands in exactly one: the one its
// rows support, or reason_not_known.
func (o *Open) Open(ctx context.Context, selection Selection) (NotMerged, error) {
	keys, err := o.Tables.issueKeys(ctx, selection)
	if err != nil {
		return NotMerged{}, err
	}
	blocked, err := o.Tables.blockedIssues(ctx, selection)
	if err != nil {
		return NotMerged{}, err
	}
	groups := map[NotMergedReason][]OpenPull{}
	total := 0
	for _, key := range keys {
		heads, err := o.Source.HeadsAttributedTo(ctx, o.Pool, key, delivery.HeadAnswers{}, nil, nil)
		if err != nil {
			return NotMerged{}, fmt.Errorf("read the pull request heads of %s: %w", key, err)
		}
		seen := map[string]bool{}
		for _, head := range heads {
			if !head.Open {
				continue
			}
			at := fmt.Sprintf("%s#%d", head.Repo, head.Number)
			if seen[at] {
				continue
			}
			seen[at] = true
			// A pull request whose issue waits on an open prerequisite is in that group, which
			// is the one reason these rows decide; every other open one is not known here.
			reason, hold := reasonNotKnown, reasonUnreadable
			if blocked[key] {
				reason, hold = reasonWaitsForIssue, key+" waits on an open prerequisite"
			}
			groups[reason] = append(groups[reason], OpenPull{
				Repository: head.Repo,
				Number:     head.Number,
				Href:       fmt.Sprintf("https://github.com/%s/pull/%d", head.Repo, head.Number),
				Reason:     reason,
				Hold:       &hold,
			})
			total++
		}
	}
	return NotMerged{Total: total, Groups: groupsOf(groups)}, nil
}

// groupsOf is each group the open pull requests fall into, the largest first, then by reason, so
// the order does not depend on the map's.
func groupsOf(byReason map[NotMergedReason][]OpenPull) []NotMergedGroup {
	groups := make([]NotMergedGroup, 0, len(byReason))
	for reason, rows := range byReason {
		groups = append(groups, NotMergedGroup{
			Reason: reason, Label: labels[reason], Count: len(rows), Rows: rows,
		})
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Count != groups[j].Count {
			return groups[i].Count > groups[j].Count
		}
		return groups[i].Reason < groups[j].Reason
	})
	return groups
}

// blockedIssues are the selection's issues that wait on an open prerequisite, from this module's
// own rows, which the pass derives from Dispatch's blockers.
func (t *Tables) blockedIssues(ctx context.Context, selection Selection) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	rows, err := t.Pool.Query(ctx, `select issue_key from activity_overview_issue
		where project_key = $1 and filed_at < $2 and blocked`, selection.Project, selection.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	blocked := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		blocked[key] = true
	}
	return blocked, rows.Err()
}

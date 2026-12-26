package activityoverview

import (
	"context"
	"fmt"
	"sort"
	"strings"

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
	// Held answers why each open pull request is not merged; nil leaves every one of them
	// reason_not_known with why, as this card read before delivery exported the set-read.
	Held heldSource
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

// heldSource answers why each pull request of a set is not merged, from delivery's own rows.
// It is delivery.HeldReasons in the server.
type heldSource func(ctx context.Context, q store.Queryer, pulls []delivery.PullRequestRef) (map[delivery.PullRequestRef]delivery.Held, error)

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
	NotMergedReason(delivery.HeldByFailingCheck):     "Failing check",
	NotMergedReason(delivery.HeldByChangesRequested): "Changes requested",
	NotMergedReason(delivery.HeldOutOfQueue):         "Out of the merge queue",
	NotMergedReason(delivery.HeldAsDraft):            "Draft",
	NotMergedReason(delivery.HeldApprovedNotMerged):  "Approved, not merged yet",
	NotMergedReason(delivery.HeldNoApproval):         "No approval recorded",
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
	// Every open pull request of the selection, so delivery answers them in one read rather than
	// one read per issue.
	// One pull request is counted once over the whole selection, not once per issue it is
	// linked to. The owner's read answers the pulls attributed to an issue and the ones linked
	// to it from elsewhere, so a pull linked to two selected issues comes back twice; a seen set
	// held per issue would count it twice and let the last issue overwrite its association.
	// The key is the canonical repository and number, because a repository's name differs only
	// in case between two rows of the same pull request.
	var refs []delivery.PullRequestRef
	byIssue := map[delivery.PullRequestRef]string{}
	for _, key := range keys {
		heads, err := o.Source.HeadsAttributedTo(ctx, o.Tables.queryer(), key, delivery.HeadAnswers{}, nil, nil)
		if err != nil {
			return NotMerged{}, fmt.Errorf("read the pull request heads of %s: %w", key, err)
		}
		for _, head := range heads {
			if !head.Open {
				continue
			}
			ref := delivery.PullRequestRef{Repo: strings.ToLower(head.Repo), Number: head.Number}
			if _, counted := byIssue[ref]; counted {
				// Already counted under the first issue of the selection that names it, which is
				// the association its reason keeps: the issue that waits on it.
				continue
			}
			refs = append(refs, ref)
			byIssue[ref] = key
			total++
		}
	}
	var reasons map[delivery.PullRequestRef]delivery.Held
	if o.Held != nil {
		if reasons, err = o.Held(ctx, o.Tables.queryer(), refs); err != nil {
			return NotMerged{}, fmt.Errorf("read what holds the open pull requests: %w", err)
		}
	}
	for _, ref := range refs {
		reason, hold := o.reasonOf(ref, byIssue[ref], blocked, reasons)
		groups[reason] = append(groups[reason], OpenPull{
			Repository: ref.Repo,
			Number:     ref.Number,
			Href:       fmt.Sprintf("https://github.com/%s/pull/%d", ref.Repo, ref.Number),
			Reason:     reason,
			Hold:       &hold,
		})
	}
	return NotMerged{Total: total, Groups: groupsOf(groups)}, nil
}

// reasonOf is the one reason a pull request is not merged, in the order the card decides it: the
// open prerequisite of its issue, which these rows hold and delivery's do not, then what
// delivery's rows say holds the pull request itself. One that neither answers is not known, with
// why, rather than a group it might not belong to.
func (o *Open) reasonOf(ref delivery.PullRequestRef, issue string, blocked map[string]bool,
	reasons map[delivery.PullRequestRef]delivery.Held) (NotMergedReason, string) {
	if blocked[issue] {
		return reasonWaitsForIssue, issue + " waits on an open prerequisite"
	}
	if o.Held == nil {
		return reasonNotKnown, reasonUnreadable
	}
	held, found := reasons[ref]
	if !found {
		return reasonNotKnown, "delivery holds no open row of this pull request, so nothing of it says what holds it"
	}
	return NotMergedReason(held.Reason), held.Detail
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
	all, sees := selection.sees()
	rows, err := t.queryer().Query(ctx, `select issue_key from activity_overview_issue a
		where project_key = $1 and filed_at < $2
			-- read, not stored: a link changes without its issue changing (store.go's counts)
			and exists (
			select 1 from issue_links l join issues t on t.key = l.target_key
			where l.issue_key = a.issue_key and l.kind = 'blocked_by'
				and (t.status is null or t.status not in ('done', 'canceled', 'duplicate', 'rejected'))
		)
			-- the caller's access, inside the selection
			and ($3::boolean or project_key = any($4::text[]))`,
		selection.Project, selection.To, all, sees)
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

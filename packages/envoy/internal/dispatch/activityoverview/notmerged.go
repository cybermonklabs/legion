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
	// Held may be nil when no reader of delivery's facts is configured.
	Held heldSource
}

// The issue blocker takes precedence over reasons owned by delivery.
const (
	reasonWaitsForIssue NotMergedReason = "waits_for_issue"
	reasonNotKnown      NotMergedReason = NotMergedReason(delivery.HeldReasonUnknown)
)

// heldSource answers why each pull request of a set is not merged, from delivery's own rows.
// It is delivery.HeldReasons in the server.
type heldSource func(ctx context.Context, q store.Queryer, pulls []delivery.PullRequestRef) (map[delivery.PullRequestRef]delivery.Held, error)

const reasonUnreadable = "the reason is not read here yet because no reader is configured for delivery's review " +
	"decisions (pull_request_reviews) or check records (pull_request_window_checks)"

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
	// A pull can be attributed to one issue and linked from another whose prerequisite
	// still blocks it. Keep both associations while counting the pull once.
	var refs []delivery.PullRequestRef
	type pullEvidence struct {
		issues []string
		title  *string
	}
	evidence := map[delivery.PullRequestRef]*pullEvidence{}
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
			pull := evidence[ref]
			if pull == nil {
				pull = &pullEvidence{title: pullTitle(head.Title)}
				evidence[ref] = pull
				refs = append(refs, ref)
			}
			pull.issues = append(pull.issues, key)
		}
	}
	var reasons map[delivery.PullRequestRef]delivery.Held
	if o.Held != nil {
		if reasons, err = o.Held(ctx, o.Tables.queryer(), refs); err != nil {
			return NotMerged{}, fmt.Errorf("read what holds the open pull requests: %w", err)
		}
	}
	for _, ref := range refs {
		pull := evidence[ref]
		reason, hold := o.reasonOf(ref, pull.issues, blocked, reasons)
		groups[reason] = append(groups[reason], OpenPull{
			Repository: ref.Repo,
			Number:     ref.Number,
			Title:      pull.title,
			Href:       fmt.Sprintf("https://github.com/%s/pull/%d", ref.Repo, ref.Number),
			Reason:     reason,
			Hold:       &hold,
		})
	}
	return NotMerged{Total: len(refs), Groups: groupsOf(groups)}, nil
}

func (o *Open) reasonOf(ref delivery.PullRequestRef, issues []string, blocked map[string]bool,
	reasons map[delivery.PullRequestRef]delivery.Held) (NotMergedReason, string) {
	for _, issue := range issues {
		if blocked[issue] {
			return reasonWaitsForIssue, issue + " waits on an open prerequisite"
		}
	}
	if o.Held == nil {
		return reasonNotKnown, reasonUnreadable
	}
	held, found := reasons[ref]
	if !found {
		return reasonNotKnown, "delivery has no open row it can use to tell what holds this pull request"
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

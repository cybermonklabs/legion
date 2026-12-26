package activityoverview

import (
	"context"
	"fmt"
	"time"
)

// The card's rule: the unclaimed issues of priority 0 or 1, open (not done and not closed for
// another reason), waiting on no open prerequisite, that nothing has moved since the checkpoint.
// The claim decides, never the assignee: Dispatch sets an assignee on nearly every issue, and
// `issues.claimed_by` is the session or person working it now.
const shouldMoveTopPriority = 1

// inheritedPriorityGap is the one limit of this read. The Activity rule reads the resolved
// priority - the one an issue inherits where its own row sets none - and Dispatch carries that
// only in its events (`issue.updated`'s moved fields), not as a column of `issues`. So an issue
// whose priority is inherited rather than set on its own row is not counted here.
const inheritedPriorityGap = "An issue counts by the priority its own row holds. Dispatch carries the " +
	"resolved priority, the one an issue inherits where its row sets none, in its events and not as a column, " +
	"so an issue of inherited priority 0 or 1 is not counted here."

// retentionRefusal is why the card shows no count when the checkpoint reaches back past the rows.
// A zero at the edge of the data reads as "nothing is ignored" exactly where the instrument sees
// least, so the card shows nothing and names the oldest change it holds.
func retentionRefusal(oldest time.Time) string {
	return fmt.Sprintf("The checkpoint is before %s, the oldest change these rows hold, so an issue that has not "+
		"moved since the checkpoint cannot be told from one whose last change is not recorded here.",
		moment(oldest))
}

// ShouldMoveReader answers the card from this module's own rows.
type ShouldMoveReader struct{ Tables *Tables }

// shouldMove is the card's two counts and the refusal, if the checkpoint reaches past the rows.
type shouldMove struct {
	card    ShouldMove
	refusal string
}

// read counts the issues on the card and the wider unclaimed set, and refuses both where the
// checkpoint is older than the oldest change the rows hold.
func (s *ShouldMoveReader) read(ctx context.Context, selection Selection) (shouldMove, error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	all, sees := selection.sees()
	var oldest *time.Time
	if err := s.Tables.queryer().QueryRow(ctx,
		`select min(changed_at_source) from activity_overview_issue a where project_key = $1
			-- the caller's access, inside the selection and before min() aggregates
			and ($2::boolean or project_key = any($3::text[]))`,
		selection.Project, all, sees).Scan(&oldest); err != nil {
		return shouldMove{}, fmt.Errorf("read the oldest change the overview rows hold: %w", err)
	}
	if oldest == nil {
		// No row carries a last change, so no issue can be said to have not moved.
		return shouldMove{refusal: "These rows hold no issue's last change, so no issue can be said to have " +
			"not moved since the checkpoint."}, nil
	}
	if selection.Checkpoint.Before(*oldest) {
		return shouldMove{refusal: retentionRefusal(*oldest)}, nil
	}
	var card ShouldMove
	err := s.Tables.queryer().QueryRow(ctx, `select
			count(*) filter (where changed_at_source <= $3), count(*)
		from activity_overview_issue a
		where project_key = $1 and filed_at < $2 and state = 'open' and not claimed
			-- read, not stored: a link changes without its issue changing (store.go's counts)
			and not exists (
			select 1 from issue_links l join issues t on t.key = l.target_key
			where l.issue_key = a.issue_key and l.kind = 'blocked_by'
				and (t.status is null or t.status not in ('done', 'canceled', 'duplicate', 'rejected'))
		)
			and priority is not null and priority <= $4
			-- the caller's access, inside the selection and before the two counts aggregate
			and ($5::boolean or project_key = any($6::text[]))`,
		selection.Project, selection.To, selection.Checkpoint, shouldMoveTopPriority, all, sees).
		Scan(&card.Count, &card.Unclaimed)
	if err != nil {
		return shouldMove{}, fmt.Errorf("read the issues that should move: %w", err)
	}
	return shouldMove{card: card}, nil
}

// ShouldMove is the card and its claim: the counts with the gap they carry, or no count at all
// with the reason, which is never a zero.
func (s *ShouldMoveReader) ShouldMove(ctx context.Context, selection Selection) (*ShouldMove, string, string, error) {
	read, err := s.read(ctx, selection)
	if err != nil {
		return nil, "", err.Error(), nil
	}
	if read.refusal != "" {
		return nil, "", read.refusal, nil
	}
	card := read.card
	return &card, inheritedPriorityGap, "", nil
}

package activityoverview

import (
	"context"
	"fmt"
)

// The card's rule: the unclaimed issues of priority 0 or 1, open (not done and not closed for
// another reason), waiting on no open prerequisite, that nothing has moved since the checkpoint.
// The claim decides, never the assignee: Dispatch sets an assignee on nearly every issue, and
// `issues.claimed_by` is the session or person working it now.
const shouldMoveTopPriority = 1

const inheritedPriorityGap = "An issue that inherits its priority is not counted under Should move."

// ShouldMoveReader answers the card from this module's own rows.
type ShouldMoveReader struct{ Tables *Tables }

func (s *ShouldMoveReader) ShouldMove(ctx context.Context, selection Selection) (*ShouldMove, string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	all, sees := selection.sees()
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
		return nil, "", "", fmt.Errorf("read the issues that should move: %w", err)
	}
	return &card, inheritedPriorityGap, "", nil
}

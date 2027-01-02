package conversationkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func replyReopensRoot(root model.Comment) bool {
	decided := root.Suggestion != nil && root.Suggestion.Accepted != nil
	return root.Resolved && !decided
}

// QueueReopen queues on ledger the write that reopens comment, and reopens it in place.
func QueueReopen(ledger *docs.Ledger, comment *model.Comment) error {
	if err := core.QueueExec(ledger, `
		update comments
		set resolved = false, resolved_by = null, resolved_at = null
		where id = $1
	`, comment.ID); err != nil {
		return err
	}
	comment.Resolved, comment.ResolvedBy, comment.ResolvedAt = false, nil, nil
	return nil
}

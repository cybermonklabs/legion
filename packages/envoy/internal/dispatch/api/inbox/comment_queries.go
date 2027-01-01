package inbox

import (
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func addCommentSideRow(row pgx.Row, kindColumn, fields int, sides map[string]conversationkit.CommentSideRows) error {
	var isMention bool
	kind := make([]any, fields)
	kind[kindColumn] = &isMention
	if err := row.Scan(kind...); err != nil {
		return err
	}
	if isMention {
		var commentID string
		var mention model.Mention
		if err := row.Scan(&commentID, &mention.Target, nil, &mention.Delivery, &mention.SessionID,
			nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
			return err
		}
		side := sides[commentID]
		side.Mentions = append(side.Mentions, mention)
		sides[commentID] = side
		return nil
	}
	delivery, err := conversationkit.ScanCommentDelivery(row, nil)
	if err != nil {
		return err
	}
	side := sides[delivery.CommentID]
	side.Deliveries = append(side.Deliveries, delivery)
	sides[delivery.CommentID] = side
	return nil
}

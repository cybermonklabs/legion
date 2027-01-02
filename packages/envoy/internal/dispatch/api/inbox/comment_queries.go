package inbox

import (
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func addCommentSideRow(row pgx.Row, kindColumn, fields int, sides map[string]conversationkit.CommentSideRows) error {
	if kindColumn < 0 {
		return errors.New("read comment side tables: no column is named mention")
	}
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
			nil, nil, nil, nil, nil, nil, &mention.AddedAt, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
			return err
		}
		side := sides[commentID]
		side.Mentions = append(side.Mentions, mention)
		sides[commentID] = side
		return nil
	}
	delivery, err := attempts.Scan(row, nil)
	if err != nil {
		return err
	}
	side := sides[delivery.CommentID]
	side.Deliveries = append(side.Deliveries, delivery)
	sides[delivery.CommentID] = side
	return nil
}

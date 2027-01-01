package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// CommentIndexRefusal is what refuses the block index of a new comment with the body.
func CommentIndexRefusal(body string, origins text.Origins) error {
	_, err := refs.PlanItemIndex(refs.ItemIndex{}, refs.ItemComment, "", body, origins, time.Time{}, nil, nil)
	return err
}

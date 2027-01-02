package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ServerCommentsState struct {
	SettleNotices *SettleNotices `json:"-" dispatch:"private"`
	// commentLists keeps each comment list a read built, so the next build reads only the comments
	// written since (comment_list_rows.go).
	CommentLists *CommentListCache `json:"-" dispatch:"private"`
	// PostsOfTree is the TreePosts of a request r that writes node operations on issue as writer:
	// api/conversations gives it when the server is registered.
	PostsOfTree func(r *http.Request, issue string, writer model.Actor) TreePosts `json:"-" dispatch:"private"`
}

// TreePosts makes and takes away the asks and the comments of the change_kind ops of a request
// (conversationnodes.Posts), and names the events those writes appended, for the request to publish
// once its transaction commits.
type TreePosts interface {
	conversationnodes.Posts
	Appended() []model.Event
}

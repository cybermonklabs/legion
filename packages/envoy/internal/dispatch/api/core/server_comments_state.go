package core

type ServerCommentsState struct {
	SettleNotices *SettleNotices `json:"-" dispatch:"private"`
	// commentLists keeps each comment list a read built, so the next build reads only the comments
	// written since (comment_list_rows.go).
	CommentLists *CommentListCache `json:"-" dispatch:"private"`
}

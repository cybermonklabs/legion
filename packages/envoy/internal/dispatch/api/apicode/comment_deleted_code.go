package apicode

import "net/http"

var CommentDeleted = v2Only("COMMENT_DELETED", http.StatusGone, "The comment was deleted, and the write needs its text. Nothing is written. The comment can still be read, without its text.")

// CommentWithdrawn is a write that needs the text of a comment which its author deleted.
var CommentWithdrawn = shared("comment deleted", CommentDeleted)

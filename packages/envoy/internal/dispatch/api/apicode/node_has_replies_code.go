package apicode

import "net/http"

// NodeHasReplies refuses a change of kind of a post that has a reply, or of a question that has a reply or an answer: a reply cannot move to another thread, and nothing was written.
var NodeHasReplies = v2Only("NODE_HAS_REPLIES", http.StatusConflict, "The post or the question has a reply, or the question has an answer, and a reply cannot move to another thread, so the row keeps its kind; nothing was written.")

// NodeHeldReplies is a change of kind of an ask or a comment that has a reply every reader of the issue sees, or of an answered ask.
var NodeHeldReplies = Condition{"change of kind of an ask or a comment with a reply or an answer"}

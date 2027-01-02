package goingkit

// GoingCommentWords names, in the command bar's words, the fields of a comment write.
var GoingCommentWords = map[string]string{
	"body": "comment", "reply_to": "in reply to", "ask_id": "ask", "after": "after", "delivery": "delivery", "occurrence": "occurrence",
	"quote": "quote", "reply_to_block": "part replied to", "responds_to": "responds to", "turn": "turn", "under": "under",
}

// GoingFollowWords names, in the command bar's words, the field of a write that makes an agent session follow
// a thread or stop following it.
var GoingFollowWords = map[string]string{"session_id": "agent session"}

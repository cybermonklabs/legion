package sightkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var OwnMessageMarkPrior = `select read_through from user_threads where login = user_threads_login($1) and thread_id = $2::uuid and ` + store.ProjectThreadPartSQL("user_threads")

// OwnAgentReplyMarks marks the replies under the post $4, a conversation of the person $1 with an agent, as read where the
// request of the person's own reply may read them. $1 and $2 both hold their canonical login, and $3 is null.
func OwnAgentReplyMarks(viewer string) string {
	shown := "true"
	if viewer != "" {
		shown = inboxsql.ReplyRead("reply", "root.session_id", viewer)
	}
	return marks.ReadConversationsSQL(inboxsql.ConversationReads(
		`array(select c.id from comments c where c.id = $4 and `+inboxsql.MyAgentRootFilter("c")+`)`, shown, viewer))
}

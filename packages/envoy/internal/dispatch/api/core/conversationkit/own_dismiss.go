package conversationkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ownAgentReplyLogin(direct *DirectPost, actor model.Actor, root *model.Comment) string {
	if direct == nil || root == nil || root.Author.Kind != "user" {
		return ""
	}
	login := threads.DirectLogin(actor)
	if login == "" || login != model.CanonicalLogin(root.Author.ID) {
		return ""
	}
	return login
}

const ownAgentReplyLockRoot = `select 1 from comments where id = $1 for update`

func queueOwnAgentReplyRootLock(b *store.WriteBatch, root string) {
	b.QueueLockWait("lock the Agent thread root", ownAgentReplyLockRoot, root)
}

var ownAgentReplyMarksRead, seenOwnAgentReplyMarksRead = core.OwnAgentReplyMarks(""), core.OwnAgentReplyMarks("$5")

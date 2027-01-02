package conversationkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

const ownAgentReplyLockRoot = `select 1 from messages where id = $1 for update`

func queueOwnAgentReplyRootLock(b *store.WriteBatch, root string) {
	b.QueueLockWait("lock the Agent thread root", ownAgentReplyLockRoot, root)
}

var ownAgentReplyMarksRead, seenOwnAgentReplyMarksRead = core.OwnAgentReplyMarks(""), core.OwnAgentReplyMarks("$5")

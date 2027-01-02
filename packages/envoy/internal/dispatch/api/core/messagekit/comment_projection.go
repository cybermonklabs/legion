package messagekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type CommentWriteResponse struct {
	displaymodel.ShapedComment
	AskWaitingOn string   `json:"ask_waiting_on,omitempty"`
	People       []string `json:"people,omitempty"`
	JoinedThread string   `json:"joined_thread,omitempty" description:"The first comment of a thread this write made the calling session follow, so a person's later replies there reach it: the new comment where it starts a thread, else the thread's first comment where the session had neither written in it nor followed it, or had left it since. Absent otherwise, on a reply to an ask, on the answer to a mention's delivery and for a person's write."`
	Under        string   `json:"under,omitempty" description:"The canonical dispatch:// address of the node of the issue's conversation tree the comment was written under; absent when the write named no under, and on a comment under an ask or a comment, which is the reply to it."`
}

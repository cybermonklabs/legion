package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type issueMessageResponse struct {
	core.ShapedMessage `dispatch:"private"`
	People             []string `json:"people,omitempty"`
	NotifyAssignee     bool     `json:"notify_assignee,omitempty" description:"True if this write recorded an unread thread for the issue assignee or the project default assignee."`
}

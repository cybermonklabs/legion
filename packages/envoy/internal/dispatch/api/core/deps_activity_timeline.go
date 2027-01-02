package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/activitytimeline"
)

// ActivityTimelineDeps are the readers of the Timeline that the session detail and the rows
// builder take. ActivitySessions reads the store's session views for one session's detail; the
// rows builder adds its own RowViews member to this struct. The session ties both of them read
// come from ActivityDeps.ActivityStore.
type ActivityTimelineDeps struct {
	ActivitySessions activitytimeline.SessionViews
}

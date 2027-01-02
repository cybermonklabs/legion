package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/activitytimeline"
)

// ActivityTimelineDeps are the readers of the Timeline that the session detail and the rows
// builder take. ActivitySessions reads the store's session views for one session's detail; the
// rows builder adds its own RowViews member to this struct. ActivityStore reads the session ties
// of the scope's issues, the one store both the rows and the session reads take; it moves to
// core.ActivityDeps.ActivityStore when that commit lands, a one-line change of timelineStore.
type ActivityTimelineDeps struct {
	ActivitySessions activitytimeline.SessionViews
	ActivityStore    activity.Store
}

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/activitytimeline"
)

// ActivityDeps are what GET /api/v2/activity reads beside Dispatch's own PostgreSQL.
// ActivityStore reads the store's public row views of sessions and transcripts; nil means the
// deployment sets no telemetry reader, which the answer states as telemetry not_configured, with
// every figure only the store gives null beside its reason and never 0.
// ContentStore reads the store's content views, which stand in a migration of their own; nil
// means the deployment is not granted them, and a figure that needs message or argument text is
// null beside the reason not_granted.
// ActivityHours reads the store's hour rows of the span sessions of issues for view=hours; nil
// means the deployment sets no telemetry reader, and every agent figure of that view is null
// beside the reason not_configured.
// ActivityExperiments serves by=experiment, with ActivityExperimentReader as its reader. False,
// the default, leaves that reader unregistered: the route answers 404 for by=experiment and reads
// nothing. The experiment reads stay off until the store's access proof is finished.
// ActivitySpans reads the store's spans for the detail reads of a session and of an issue's agents;
// nil reads them through Telemetry, the store's read login, and where that is nil too the detail
// reads answer every figure of work unknown beside the reason not_configured.
type ActivityDeps struct {
	ActivityStore            activity.Store
	ContentStore             activity.ContentStore
	ActivityExperiments      bool
	ActivityExperimentReader activity.IssueReader
	ActivitySpans            activitytimeline.SpanSource
	ActivityHours            activity.HoursStore
}

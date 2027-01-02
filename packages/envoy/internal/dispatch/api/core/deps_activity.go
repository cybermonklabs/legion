package core

import "github.com/sjawhar/envoy/internal/dispatch/activity"

// ActivityDeps are what GET /api/v2/activity reads beside Dispatch's own PostgreSQL. Each is nil
// in a deployment that is granted nothing of the store, and then every figure only that source
// gives is null beside an Unknown that says why, never 0.
type ActivityDeps struct {
	// ActivityStore reads the store's public row views of sessions and transcripts. Nil means the
	// deployment sets no telemetry reader, which the answer states as telemetry not_configured.
	ActivityStore activity.Store
	// ContentStore reads the store's content views, which stand in a migration of their own. Nil
	// means the deployment is not granted them, and a figure that needs message or argument text
	// is null beside the reason not_granted.
	ContentStore activity.ContentStore
	// ActivityExperiments serves by=experiment. False, the default, leaves that reader
	// unregistered: the route answers 404 for by=experiment and reads nothing. The experiment
	// reads stay off until the store's access proof is finished.
	ActivityExperiments bool
}

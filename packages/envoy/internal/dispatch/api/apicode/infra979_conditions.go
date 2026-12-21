package apicode

// The conditions of the delivery and Legion routes of the INFRA-979 tree (OfINFRA979), whose
// handlers read their own query and body, so each row declares what its handler refuses.
var (
	// DeliveryWindowInvalid is a delivery read's from or to that is no RFC3339 time, a window whose
	// from is not before its to, or one that spans more than 84 days: GET /api/v2/delivery/timeline
	// and /delivery/measures.
	DeliveryWindowInvalid = Condition{"delivery window invalid"}
	// DeliveryAtInvalid is the Pipeline read's at that is no RFC3339 time: GET
	// /api/v2/delivery/pipeline.
	DeliveryAtInvalid = Condition{"delivery at invalid"}
	// DeliverySettingsInvalid is delivery settings with a blank workflow path, no population
	// author, or no production job name, a blank one or one named twice.
	DeliverySettingsInvalid = Condition{"delivery settings input invalid"}
	// DeliveryRepositoryUnreadable is a deploy repository the GitHub App cannot read: no App key,
	// no installation, or no contents read.
	DeliveryRepositoryUnreadable = Condition{"delivery deploy repository unreadable"}
	// PathProjectMalformed is a project the path's {key} names that is no project key: the Legion
	// routes of a project.
	PathProjectMalformed = Condition{"path project malformed"}
	// LegionUnconfigured is a read of the Legion board of a project that names no daemon.
	LegionUnconfigured = Condition{"legion daemon unconfigured"}
	// LegionStateURLInvalid is a Legion daemon's state_url that is blank, no absolute http(s) URL
	// with a host and no path, or one that carries a user, password, query or fragment.
	LegionStateURLInvalid = Condition{"legion state url invalid"}
	// LegionDaemonUnset is the removal of the Legion daemon of a project that names none.
	LegionDaemonUnset = Condition{"legion daemon unset"}
	// BearerNamesNoSession is a write from a bearer credential that proves no session, to a route
	// whose request has no body to name one in: DELETE /api/v2/projects/{key}/legion/daemon.
	BearerNamesNoSession = Condition{"bearer naming no session"}
	// JSONBodyNotJSON is a body sent under a Content-Type that is not JSON, to a route whose
	// handler reads its own JSON body.
	JSONBodyNotJSON = Condition{"json body under another content type"}
	// JSONBodyInvalid is a body that is no single JSON value, or whose members do not decode.
	JSONBodyInvalid = Condition{"json body invalid"}
	// JSONBodyTooLarge is a JSON body past the bound its handler reads.
	JSONBodyTooLarge = Condition{"json body too large"}
	// JSONBodyHoldsNUL is a JSON body with a string that holds U+0000, which Dispatch cannot store.
	JSONBodyHoldsNUL = Condition{"json body holds a nul character"}
)

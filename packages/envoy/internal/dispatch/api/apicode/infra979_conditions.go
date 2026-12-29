package apicode

var (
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
	// BearerNamesNoSession is a write from a bearer credential that proves no session and whose
	// optional body names none: DELETE /api/v2/projects/{key}/legion/daemon.
	BearerNamesNoSession = Condition{"bearer naming no session"}
	// JSONBodyHoldsNUL is a JSON body with a string that holds U+0000, which Dispatch cannot store.
	JSONBodyHoldsNUL = Condition{"json body holds a nul character"}
)

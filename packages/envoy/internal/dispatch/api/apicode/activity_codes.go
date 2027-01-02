package apicode

var (
	// ActivityWindowInvalid is a window of an activity detail read that names no from or to, whose to
	// is not after its from, or that is longer than the route takes, or a cut after the request.
	ActivityWindowInvalid = Condition{"activity window invalid"}
	// ActivitySessionMissing is a session no issue of the project the viewer reads reaches: one that
	// does not exist, one of another project, and one tied only to issues the viewer cannot see, all
	// in the same words.
	ActivitySessionMissing = Condition{"activity session not reached through the project"}
)

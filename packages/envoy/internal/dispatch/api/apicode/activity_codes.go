package apicode

var (
	// ActivitySessionMissing is a session no issue of the project the viewer reads reaches: one that
	// does not exist, one of another project, and one tied only to issues the viewer cannot see, all
	// in the same words.
	ActivitySessionMissing = Condition{"activity session not reached through the project"}
)

package apicode

var (
	// SourceMissing is a repository a request names as an architecture source or a spec source of a
	// project that has no such source, before the route acts or while it runs.
	SourceMissing = shared("source missing", SourceNotFound)
)

var (
	// ProjectHasNoSource is a read or a sync of every architecture source of a project that has
	// none.
	ProjectHasNoSource = Condition{"project has no architecture source"}
	// SourceInputInvalid is a repository that is no owner/name, or a blank branch, that a route
	// of an architecture source or of a spec source names.
	SourceInputInvalid = Condition{"source input invalid"}
	// SourceUnreadable is a repository, or a branch of it, the GitHub App cannot read: no App
	// key, no installation, no contents read, or no such branch.
	SourceUnreadable = Condition{"source unreadable"}
)

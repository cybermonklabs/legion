package apicode

var (
	// ArchitectureSourceMissing is a repository a route names as one of a project's architecture
	// sources (the {owner}/{repo} of DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo},
	// a member of POST /api/v2/projects/{key}/architecture-syncs's repos) that the project has no
	// source from, before the route acts or while it runs.
	ArchitectureSourceMissing = Condition{"architecture source missing"}
	// SpecSourceMissing is a removal of a repository that is no spec source of the project.
	SpecSourceMissing = Condition{"spec source missing"}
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

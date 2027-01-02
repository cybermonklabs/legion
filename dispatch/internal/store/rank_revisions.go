package store

// CutArgument is the time of a read at a past moment, for a statement that must know it: null in a read of the
// present, and asof.Bind writes the cut in its place.
const CutArgument = "nullif('dispatch_read_cut', 'dispatch_read_cut')::timestamptz"

const (
	readsStoredProjectRevision = "not (select public.dispatch_request_role())"
	readsStoredIssueRevision   = readsStoredProjectRevision + " or " + CutArgument + " is not null"
)

// IssueRankRevisionOf is the delivery-rank revision of the issue that the SQL value key names, for the reader of the
// statement: null where a request does not see the issue's project. At a cut the shadow of the table answers, which a
// function does not read.
func IssueRankRevisionOf(key string) string {
	return "(case when " + readsStoredIssueRevision + " then " + StoredIssueRankRevision(key) +
		" else public.dispatch_issue_rank_revision(" + key + ") end)"
}

// IssueRankRevisionColumn answers as IssueRankRevisionOf does, in a list that holds IssueRankRevisionJoin.
func IssueRankRevisionColumn(key string) string {
	return "(case when " + readsStoredIssueRevision + " then " + StoredIssueRankRevision(key) + " else rank_scalars.revision end)"
}

// IssueRankRevisionJoin reads the revisions of every key of the relation listed in one call, and joins that of key.
func IssueRankRevisionJoin(key, listed string) string {
	return " left join public.dispatch_issue_rank_revisions((select array_agg(listed.key) from " + listed +
		" listed where not (" + readsStoredIssueRevision + "))) rank_scalars on rank_scalars.issue_key = " + key
}

// ProjectRankRevisionOf is the delivery-rank revision of the project that the SQL value key names, for the reader of the
// statement: null where a request does not see the project. A read at a cut answers the present revision too.
func ProjectRankRevisionOf(key string) string {
	return "(case when " + readsStoredProjectRevision + " then " + StoredProjectRankRevision(key) +
		" else public.dispatch_project_rank_revision(" + key + ") end)"
}

// StoredIssueRankRevision is the stored revision, whoever reads it. An event records it: its writer may append to an
// issue that it does not see, and a null would make the event's whole payload null.
func StoredIssueRankRevision(key string) string {
	return "coalesce((select revision from delivery_rank_issue_revisions where issue_key = " + key + "), 0)"
}

// StoredProjectRankRevision is the stored revision, whoever reads it. An event records it: while a project is private,
// the one who creates another project does not see that project yet, and a null would make the event's payload null.
func StoredProjectRankRevision(key string) string {
	return "coalesce((select revision from delivery_rank_project_revisions where project_key = " + key + "), 0)"
}

// ProjectRankRevisionJoin joins the stored revision of each project p of a list of every project. The list names those
// that its reader does not see too, and ProjectRankRevisionOf is null for them.
const ProjectRankRevisionJoin = " left join delivery_rank_project_revisions rank_revision on rank_revision.project_key = p.key"

// ProjectRankRevisionColumn is the revision that ProjectRankRevisionJoin joins.
const ProjectRankRevisionColumn = "coalesce(rank_revision.revision, 0)"

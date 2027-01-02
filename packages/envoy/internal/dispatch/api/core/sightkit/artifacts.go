package sightkit

type ArtifactTarget struct {
	IssueKey *string
	Project  string
	Session  string
}

func (target ArtifactTarget) RefPrefix() string {
	if target.Session != "" {
		return agentOwnerKey(target.Session)
	}
	if target.IssueKey != nil {
		return *target.IssueKey
	}
	return target.Project
}

// Owned is the condition, with owner as its $1, that an artifact is the target's. A project's also
// says that issue_key is null, because an issue's artifacts hold their project's key too, and that
// session_id is null, because the planner reads the indexes of a project's own artifacts
// (artifacts_project_own_created_order, artifacts_project_documents) only for a condition that
// states their whole predicate.
func (target ArtifactTarget) Owned() (where, owner string) {
	switch {
	case target.Session != "":
		return `session_id = $1`, target.Session
	case target.IssueKey != nil:
		return `issue_key = $1`, *target.IssueKey
	}
	return `project_key = $1 and issue_key is null and session_id is null`, target.Project
}

func (target ArtifactTarget) AtSlug(slug string) (where string, args []any) {
	refKey := target.RefPrefix() + "/" + slug
	switch {
	case target.Session != "":
		return `ref_key = $1 and session_id = $2`, []any{refKey, target.Session}
	case target.IssueKey != nil:
		return `ref_key = $1 and issue_key = $2`, []any{refKey, *target.IssueKey}
	}
	return `ref_key = $1 and issue_key is null and project_key = $2`, []any{refKey, target.Project}
}

func Deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

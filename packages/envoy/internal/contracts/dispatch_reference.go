package contracts

import "strings"

// DispatchReference identifies one counted item and its recorded projection placement.
// Project nil permits historical address inference; an explicit empty project requires an item read.
type DispatchReference struct {
	Kind       string  `json:"kind"`
	ID         string  `json:"id"`
	IssueKey   *string `json:"issue_key,omitempty"`
	ArtifactID *string `json:"artifact_id,omitempty"`
	Ref        string  `json:"ref,omitempty"`
	Project    *string `json:"project,omitempty"`
}

// NamedProject returns a project the entry records or its historical address establishes.
func (reference DispatchReference) NamedProject() string {
	if reference.Project != nil {
		return *reference.Project
	}
	if reference.Kind == "issue" {
		if project, valid := IssueProject(reference.ID); valid {
			return project
		}
	}
	if reference.IssueKey != nil {
		if project, valid := IssueProject(*reference.IssueKey); valid {
			return project
		}
	}
	address, dispatch := strings.CutPrefix(reference.Ref, "dispatch://")
	if !dispatch && reference.Kind == "block" {
		address = reference.ID
	}
	owner, path, found := strings.Cut(address, "/")
	if !found || owner == "agent" {
		return ""
	}
	if project, valid := IssueProject(owner); valid {
		return project
	}
	if strings.HasPrefix(path, "artifact/") && projectKey.MatchString(owner) {
		return owner
	}
	return ""
}

// Item returns the canonical ask or artifact identity used for a current-reader lookup.
func (reference DispatchReference) Item() (kind, id string) {
	switch reference.Kind {
	case "ask", "artifact":
		return reference.Kind, reference.ID
	case "block":
		if reference.ArtifactID != nil {
			return "artifact", *reference.ArtifactID
		}
		key, _, _ := strings.Cut(reference.ID, "#")
		return "artifact_ref", key
	default:
		return reference.Kind, reference.ID
	}
}

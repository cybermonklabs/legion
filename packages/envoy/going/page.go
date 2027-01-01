package going

import "strings"

// Page is the page of the command bar when the person typed: its path, and the project, the issue,
// the selected block and the agent session shown that the bar names with it.
type Page struct {
	Path, Project, Issue, Block, Session string
}

// Words says the page as a typed decision reads it: the home page, a project's page or its issue
// list, an issue's page, one of an issue's documents, the list of agent sessions or one session's
// page, with the selected block and the agent session shown when there is one, which is the
// session that words such as this agent mean.
func (p Page) Words() string {
	parts := strings.Split(strings.Trim(p.Path, "/"), "/")
	var said string
	switch {
	case p.Path == "" && p.Issue != "":
		said = "the page of issue " + p.Issue
	case p.Path == "" && p.Project != "":
		said = "the page of project " + p.Project
	case p.Path == "" || p.Path == "/":
		said = "the home page"
	case len(parts) == 1 && parts[0] == "agents":
		said = "the list of agent sessions"
	case len(parts) >= 2 && parts[0] == "agents" && parts[1] == p.Session:
		return "the page of agent session " + p.Session + ", the agent that words such as this agent mean"
	case len(parts) == 2 && parts[0] == "projects":
		said = "the page of project " + parts[1]
	case len(parts) == 3 && parts[0] == "projects" && parts[2] == "issues":
		said = "the issue list of project " + parts[1]
	case len(parts) == 2 && parts[0] == "issues":
		said = "the page of issue " + parts[1]
	case len(parts) == 4 && parts[0] == "issues" && parts[2] == "artifacts":
		said = "the document " + parts[3] + " of issue " + parts[1]
	default:
		said = "the page " + p.Path
	}
	if p.Block != "" {
		said += ", with its block " + p.Block + " selected"
	}
	if p.Session != "" {
		said += ", showing agent session " + p.Session + ", the agent that words such as this agent mean"
	}
	return said
}

// ShowsDocument says that the page is one document's own page: the spec, a document or a handoff
// of an issue, or a document of a project. A query or a fragment of the path, such as the version
// or the block it points at, does not change that.
func (p Page) ShowsDocument() bool {
	path, _, _ := strings.Cut(p.Path, "?")
	path, _, _ = strings.Cut(path, "#")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case len(parts) == 3 && parts[0] == "issues" && parts[2] == "spec":
		return true
	case len(parts) == 4 && parts[0] == "issues" && (parts[2] == "artifacts" || parts[2] == "artifact" || parts[2] == "handoffs"):
		return true
	case len(parts) == 4 && parts[0] == "projects" && parts[2] == "documents":
		return true
	}
	return false
}

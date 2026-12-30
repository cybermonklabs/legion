package going

import "strings"

// Page is the page of the command bar when the person typed: its path, and the project, the issue
// and the selected block that the bar names with it.
type Page struct {
	Path, Project, Issue, Block string
}

// Words says the page as a typed decision reads it: the home page, a project's page or its issue
// list, an issue's page, one of an issue's documents, or the list of agent sessions, with the
// selected block when there is one.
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
	return said
}

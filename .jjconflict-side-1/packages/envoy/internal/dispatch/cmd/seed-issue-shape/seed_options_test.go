package seedissueshape

import (
	"fmt"
	"slices"
	"strings"
)

// checkedProjects are the projects the check seeds, one copy of the small shape each: two of
// them, so a statement that writes a project's key rather than binding it, and a read-back that
// reads another copy's rows, fail here. The shape is small, so the second copy costs CI's leg a
// moment.
var checkedProjects = []string{"SHAPEA", "SHAPEB"}

// seededProjects is the projects a seed writes a copy of a one-object file's shape into, one
// transaction and one read-back each: those ISSUE_SHAPE_PROJECTS names, or fallback where it names
// none. A project the database would refuse is refused here, before anything is written, and so is
// a project named twice, whose second copy would write the first copy's issues again.
func seededProjects(value string, fallback []string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return fallback, nil
	}
	projects := []string{}
	for _, named := range strings.Split(value, ",") {
		project := strings.TrimSpace(named)
		if !projectKeyPattern.MatchString(project) {
			return nil, fmt.Errorf("%s names the project %q, which is no project key (%s)",
				projectsEnv, project, projectKeyPattern)
		}
		if slices.Contains(projects, project) {
			return nil, fmt.Errorf("%s names the project %s twice, and each project holds one copy of the shape",
				projectsEnv, project)
		}
		projects = append(projects, project)
	}
	return projects, nil
}

// asProjectCopies is the shape of a one-object file as the seed writes it into each of projects:
// the issue <project>-1 with its other issues in the same project, as the seed of the one project
// SHAPE writes SHAPE-1 (asOneObjectFile).
func asProjectCopies(shape Shape, projects []string) []Shape {
	copies := make([]Shape, 0, len(projects))
	for _, project := range projects {
		copied := shape
		copied.Key, copied.SourcesProject = project+"-1", project
		copies = append(copies, copied)
	}
	return copies
}

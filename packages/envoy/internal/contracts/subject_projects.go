package contracts

import (
	"slices"
	"strings"
)

// SubjectProjects is every project a subject or a topic pattern names: the one SubjectProject reads,
// the one of an issue key behind a wildcard, and, for a role subject, the one its role's claim works
// for, which can differ from the project token before it. It names no NoProject.
func SubjectProjects(topic string) []string {
	var named []string
	add := func(project string) {
		if project != "" && project != NoProject && !slices.Contains(named, project) {
			named = append(named, project)
		}
	}
	if project, _, ok := SubjectProject(topic); ok {
		add(project)
	}
	if rest, isIssue := strings.CutPrefix(topic, DispatchIssueTopicPrefix); isIssue {
		if first, after, found := strings.Cut(rest, "."); found && first == "*" {
			key, _, _ := strings.Cut(after, ".")
			if project, isKey := IssueProject(key); isKey {
				add(project)
			}
		}
	}
	if lane, isRole := strings.CutPrefix(topic, RoleTopicPrefix); isRole && !strings.ContainsAny(lane, "*>") {
		claim, _ := RoleClaimOf(lane)
		add(claim.Project)
	}
	return named
}

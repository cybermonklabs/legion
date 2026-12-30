package contracts

import "strings"

const TaskDependencyChangedEvent = "workflow.task.dependency_changed"

func DispatchTaskDependencySubjectParts(subject string) (project, issue string, ok bool) {
	wrapper, plain, private := SplitPrivate(subject)
	if strings.HasPrefix(subject, PrivatePrefix) && !private {
		return "", "", false
	}
	if !private {
		plain = subject
	}
	rest, found := strings.CutPrefix(plain, DispatchIssueTopicPrefix)
	if !found {
		return "", "", false
	}
	project, rest, found = strings.Cut(rest, ".")
	if !found {
		return "", "", false
	}
	issue, kind, found := strings.Cut(rest, ".")
	keyProject, valid := IssueProject(issue)
	if !found || !valid || project != keyProject || kind != TaskDependencyChangedEvent || private && wrapper != project {
		return "", "", false
	}
	return project, issue, true
}

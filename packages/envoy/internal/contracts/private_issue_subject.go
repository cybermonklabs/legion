package contracts

import "strings"

const PrivateDispatchIssueSubjects = "private.*.notifications.dispatch.issue.>"

func PrivateDispatchIssueSubjectParts(subject string) (project, issue, kind string, ok bool) {
	project, plain, private := SplitPrivate(subject)
	if !private || strings.ContainsAny(plain, "*> \t\r\n") {
		return "", "", "", false
	}
	rest, found := strings.CutPrefix(plain, DispatchIssueTopicPrefix)
	if !found {
		return "", "", "", false
	}
	first, rest, found := strings.Cut(rest, ".")
	if !found {
		return "", "", "", false
	}
	issue, kind = first, rest
	if projectKey.MatchString(first) {
		if first != project {
			return "", "", "", false
		}
		issue, kind, found = strings.Cut(rest, ".")
	}
	if _, valid := IssueProject(issue); !found || !valid || kind == "" || strings.Contains(kind, "..") || strings.HasPrefix(kind, ".") || strings.HasSuffix(kind, ".") {
		return "", "", "", false
	}
	return project, issue, kind, true
}

func PrivateDispatchIssueFilter(topic string) (string, bool) {
	parts := strings.Split(topic, ".")
	family := [...]string{"notifications", "dispatch", "issue"}
	for index, literal := range family {
		if index >= len(parts) {
			return "", false
		}
		if parts[index] == ">" && index == len(parts)-1 {
			return "private.*." + DispatchIssueTopicPrefix + ">", true
		}
		if parts[index] != literal && parts[index] != "*" {
			return "", false
		}
	}
	if len(parts) == len(family) {
		return "", false
	}
	for index, part := range parts[3:] {
		if part == "" || strings.ContainsAny(part, " \t\r\n") || strings.Contains(part, "*") && part != "*" || strings.Contains(part, ">") && (part != ">" || index+4 != len(parts)) {
			return "", false
		}
	}
	project := parts[3]
	if _, legacy := IssueProject(project); legacy {
		return "private.*." + DispatchIssueTopicPrefix + strings.Join(parts[3:], "."), true
	}
	if project == ">" {
		project = "*"
	}
	if project != "*" && !projectKey.MatchString(project) {
		return "", false
	}
	return "private." + project + "." + DispatchIssueTopicPrefix + strings.Join(parts[3:], "."), true
}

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

func privateDispatchIssueFilterParts(topic string) (project, rest string, valid bool) {
	rest, more := topic, true
	for _, literal := range [...]string{"notifications", "dispatch", "issue"} {
		if !more {
			return "", "", false
		}
		var token string
		token, rest, more = strings.Cut(rest, ".")
		if token == ">" && !more {
			return "*", ">", true
		}
		if token != literal && token != "*" {
			return "", "", false
		}
	}
	if !more {
		return "", "", false
	}
	for remaining := rest; more; {
		var token string
		token, remaining, more = strings.Cut(remaining, ".")
		if token == "" || strings.ContainsAny(token, " \t\r\n") || strings.Contains(token, "*") && token != "*" || strings.Contains(token, ">") && (token != ">" || more) {
			return "", "", false
		}
	}
	project, _, _ = strings.Cut(rest, ".")
	if _, legacy := IssueProject(project); legacy || project == ">" {
		return "*", rest, true
	}
	if project != "*" && !projectKey.MatchString(project) {
		return "", "", false
	}
	return project, rest, true
}

func PrivateDispatchIssueFilter(topic string) (string, bool) {
	project, rest, valid := privateDispatchIssueFilterParts(topic)
	if !valid {
		return "", false
	}
	return PrivatePrefix + project + "." + DispatchIssueTopicPrefix + rest, true
}

// AppendPrivateDispatchIssueFilter appends to dst the filter PrivateDispatchIssueFilter gives for
// topic and reports true. For a topic that has none, it returns dst as it was and false.
func AppendPrivateDispatchIssueFilter(dst []byte, topic string) ([]byte, bool) {
	project, rest, valid := privateDispatchIssueFilterParts(topic)
	if !valid {
		return dst, false
	}
	dst = append(append(append(dst, PrivatePrefix...), project...), '.')
	return append(append(dst, DispatchIssueTopicPrefix...), rest...), true
}

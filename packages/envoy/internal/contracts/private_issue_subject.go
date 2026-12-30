package contracts

import "strings"

const (
	PrivateDispatchIssueSubjects  = PrivatePrefix + "*." + DispatchIssueTopicPrefix + ">"
	PrivateDispatchRecordSubjects = PrivatePrefix + "*." + DispatchRecordTopicPrefix + ">"
)

func PrivateDispatchIssueSubjectParts(subject string) (project, issue, kind string, ok bool) {
	project, plain, private := SplitPrivate(subject)
	if !private || strings.ContainsAny(plain, "*> \t\r\n") {
		return "", "", "", false
	}
	rest, found := strings.CutPrefix(plain, DispatchIssueTopicPrefix)
	owner, rest, _ := strings.Cut(rest, ".")
	issue, kind, _ = strings.Cut(rest, ".")
	if _, valid := IssueProject(issue); !found || owner != project || !valid || kind == "" || strings.Contains(kind, "..") || strings.HasPrefix(kind, ".") || strings.HasSuffix(kind, ".") {
		return "", "", "", false
	}
	return project, issue, kind, true
}

func issueFilterRest(topic string) (rest string, valid bool) {
	rest, more := topic, true
	for _, literal := range [...]string{"notifications", "dispatch", "issue"} {
		if !more {
			return "", false
		}
		var token string
		token, rest, more = strings.Cut(rest, ".")
		if token == ">" && !more {
			return ">", true
		}
		if token != literal && token != "*" {
			return "", false
		}
	}
	if !more {
		return "", false
	}
	for remaining := rest; more; {
		var token string
		token, remaining, more = strings.Cut(remaining, ".")
		if token == "" || strings.ContainsAny(token, " \t\r\n") || strings.Contains(token, "*") && token != "*" || strings.Contains(token, ">") && (token != ">" || more) {
			return "", false
		}
	}
	return rest, true
}

func takesIssues(tail string) bool {
	issue, kind, _ := strings.Cut(tail, ".")
	_, named := IssueProject(issue)
	return tail == ">" || (named || issue == "*") && takesIssueKinds(kind)
}

func takesIssueKinds(kind string) bool { return kind != "" && issueTypeToken(kind) }

func appendPrivateIssueFilter(dst []byte, ends []int, project, issues string) ([]byte, []int) {
	dst = append(append(append(dst, PrivatePrefix...), project...), '.')
	dst = append(append(append(dst, DispatchIssueTopicPrefix...), project...), '.')
	dst = append(dst, issues...)
	return dst, append(ends, len(dst))
}

// PrivateDispatchIssueFilters is the filters AppendPrivateDispatchIssueFilters appends for topic.
func PrivateDispatchIssueFilters(topic string) []string {
	text, ends := AppendPrivateDispatchIssueFilters(nil, nil, topic)
	var filters []string
	start := 0
	for _, end := range ends {
		filters = append(filters, string(text[start:end]))
		start = end
	}
	return filters
}

// AppendPrivateDispatchIssueFilters appends to dst the filters that together take a private
// project's issue event exactly when topic takes that event on one of the two subjects a public
// project's events have, and appends to ends where each filter ends in dst. A topic that takes no
// issue event appends nothing.
//
// A `*` in the first place stands for an issue key on one of those subjects and for a project on
// the other, so such a topic can need a filter for each. An event type holds no `-`, so a token
// with one is an issue key alone.
func AppendPrivateDispatchIssueFilters(dst []byte, ends []int, topic string) ([]byte, []int) {
	rest, valid := issueFilterRest(topic)
	if !valid {
		return dst, ends
	}
	if rest == ">" {
		dst = append(dst, PrivateDispatchIssueSubjects...)
		return dst, append(ends, len(dst))
	}
	first, tail, _ := strings.Cut(rest, ".")
	if (first == "*" || projectKey.MatchString(first)) && takesIssues(tail) {
		dst, ends = appendPrivateIssueFilter(dst, ends, first, tail)
	}
	project, keyed := IssueProject(first)
	if first == "*" && strings.TrimLeft(tail, "*.") != ">" {
		project, keyed = "*", true
	}
	if keyed && takesIssueKinds(tail) {
		dst, ends = appendPrivateIssueFilter(dst, ends, project, rest)
	}
	return dst, ends
}

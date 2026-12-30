package contracts

import "strings"

const (
	PrivateDispatchProjectSubjects  = "private.*." + dispatchProjectTopicPrefix + ">"
	PrivateDispatchDocumentSubjects = "private.*." + dispatchDocumentTopicPrefix + ">"
)

const (
	dispatchProjectTopicPrefix  = "notifications.dispatch.project."
	dispatchDocumentTopicPrefix = "notifications.dispatch.document."
)

// PrivateDispatchProjectSubjectParts reads the one subject of a private project's project event. It
// refuses a subject whose wrapper names another project than its own.
func PrivateDispatchProjectSubjectParts(subject string) (project, kind string, ok bool) {
	project, kind, ok = privateOwnedRest(subject, dispatchProjectTopicPrefix)
	if !ok || !literalTokens(kind) {
		return "", "", false
	}
	return project, kind, true
}

// PrivateDispatchDocumentSubjectParts reads the one subject of a private project's document event.
// It refuses a subject whose wrapper names another project than its own.
func PrivateDispatchDocumentSubjectParts(subject string) (project, slug, kind string, ok bool) {
	project, rest, ok := privateOwnedRest(subject, dispatchDocumentTopicPrefix)
	slug, kind, _ = strings.Cut(rest, ".")
	if !ok || slug == "" || !literalTokens(kind) {
		return "", "", "", false
	}
	return project, slug, kind, true
}

func privateOwnedRest(subject, family string) (project, rest string, ok bool) {
	project, plain, private := SplitPrivate(subject)
	if !private || strings.ContainsAny(plain, "*> \t\r\n") {
		return "", "", false
	}
	rest, found := strings.CutPrefix(plain, family)
	owner, rest, _ := strings.Cut(rest, ".")
	return project, rest, found && owner == project
}

func literalTokens(rest string) bool {
	return rest != "" && !strings.HasPrefix(rest, ".") && !strings.HasSuffix(rest, ".") && !strings.Contains(rest, "..")
}

// IsPrivateDispatchEventSubject reports whether subject is the one subject of an issue, project or
// document event, or of a Legion record, of a private project.
func IsPrivateDispatchEventSubject(subject string) bool {
	if !strings.HasPrefix(subject, PrivatePrefix) {
		return false
	}
	if _, _, _, issue := PrivateDispatchIssueSubjectParts(subject); issue {
		return true
	}
	if _, _, project := PrivateDispatchProjectSubjectParts(subject); project {
		return true
	}
	if _, _, _, document := PrivateDispatchDocumentSubjectParts(subject); document {
		return true
	}
	_, _, _, record := DispatchRecordSubjectParts(subject)
	return record
}

// PrivateDispatchFilters is the filters AppendPrivateDispatchFilters appends for topic.
func PrivateDispatchFilters(topic string) []string {
	return splitFilters(AppendPrivateDispatchFilters(nil, nil, topic))
}

// AppendPrivateDispatchFilters appends to dst the filters that together take a private project's
// issue, project or document event or Legion record exactly when topic takes it on a subject a
// public project's events and records have, and appends to ends where each filter ends in dst.
func AppendPrivateDispatchFilters(dst []byte, ends []int, topic string) ([]byte, []int) {
	dst, ends = AppendPrivateDispatchIssueFilters(dst, ends, topic)
	if rest, valid := eventFilterRest(topic, "project"); valid {
		dst, ends = appendPrivateOwnedFilter(dst, ends, dispatchProjectTopicPrefix, rest, 1)
	}
	if rest, valid := eventFilterRest(topic, "document"); valid {
		dst, ends = appendPrivateOwnedFilter(dst, ends, dispatchDocumentTopicPrefix, rest, 2)
	}
	return appendPrivateRecordFilter(dst, ends, topic)
}

func appendPrivateRecordFilter(dst []byte, ends []int, topic string) ([]byte, []int) {
	rest, valid := eventFilterRest(topic, "record")
	if !valid {
		return dst, ends
	}
	return appendPrivateOwnedFilter(dst, ends, DispatchRecordTopicPrefix, rest, 3)
}

func appendPrivateOwnedFilter(dst []byte, ends []int, family, rest string, tokensPastProject int) ([]byte, []int) {
	project, tail, _ := strings.Cut(rest, ".")
	owner := project
	if rest == ">" {
		project, tail = "*", rest
	}
	if project != "*" && !projectKey.MatchString(project) {
		return dst, ends
	}
	if !strings.HasSuffix(tail, ">") && (tail == "" || strings.Count(tail, ".")+1 < tokensPastProject) {
		return dst, ends
	}
	dst = append(append(append(dst, PrivatePrefix...), project...), '.')
	dst = append(dst, family...)
	if owner != ">" {
		dst = append(append(dst, owner...), '.')
	}
	dst = append(dst, tail...)
	return dst, append(ends, len(dst))
}

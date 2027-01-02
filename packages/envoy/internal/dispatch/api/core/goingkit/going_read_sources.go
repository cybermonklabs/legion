package goingkit

import "strings"

// GoingReadRows says what an answer from one read the agent may make is made from: the kind and the
// key of the rows it names, or that it names none, or that it reads only what is open or the reader's own.
type GoingReadRows struct {
	Kind       string            `json:"-" dispatch:"private"`
	ID         string            `json:"-" dispatch:"private"`
	Replies    string            `json:"-" dispatch:"private"`
	Item       string            `json:"-" dispatch:"private"`
	IssueQuery string            `json:"-" dispatch:"private"`
	Nothing    bool              `json:"-" dispatch:"private"`
	Events     bool              `json:"-" dispatch:"private"`
	Unheld     bool              `json:"-" dispatch:"private"`
	Open       bool              `json:"-" dispatch:"private"`
	Own        bool              `json:"-" dispatch:"private"`
	Projects   bool              `json:"-" dispatch:"private"`
	Members    *GoingReadMembers `json:"-" dispatch:"private"`
}

// GoingReadMembers names the single reads whose answers a read that answers many at once holds, and what
// each of them is made from.
type GoingReadMembers struct {
	Patterns []string                 `json:"-" dispatch:"private"`
	Rows     map[string]GoingReadRows `json:"-" dispatch:"private"`
}

// Match gives the pattern of the single read that answers path, or "" where none does.
func (m *GoingReadMembers) Match(path string) string {
	named := strings.Split(path, "/")
	for _, pattern := range m.Patterns {
		segments := strings.Split(pattern, "/")
		if len(segments) != len(named) {
			continue
		}
		matched := true
		for at, segment := range segments {
			matched = matched && (segment == named[at] || strings.HasPrefix(segment, "{") && named[at] != "")
		}
		if matched {
			return pattern
		}
	}
	return ""
}

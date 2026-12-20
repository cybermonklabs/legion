package hooks

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// exactMatcher is a matcher Claude Code compares as a list of exact names: letters, digits, _, -,
// spaces, commas and |. Any other character makes it a regular expression.
var exactMatcher = regexp.MustCompile(`^[A-Za-z0-9_\- ,|]*$`)

// matcher is a compiled matcher: nil matches every subject.
type matcher func(name string) bool

// compileMatcher reads m as Claude Code does
// (https://code.claude.com/docs/en/hooks.md#matcher-patterns): "", "*" or none match all, a list
// of exact names split on | or , matches any of them, and anything else is a regular expression
// that matches anywhere in the name. Claude Code runs JavaScript's RegExp; Go's RE2 lacks
// lookaround and backreferences, so such a matcher is refused here rather than read some other way.
func compileMatcher(m string) (matcher, error) {
	switch {
	case m == "" || m == "*":
		return nil, nil
	case exactMatcher.MatchString(m):
		names := map[string]bool{}
		for _, part := range strings.FieldsFunc(m, func(r rune) bool { return r == '|' || r == ',' }) {
			if part = strings.TrimSpace(part); part != "" {
				names[part] = true
			}
		}
		return func(name string) bool { return names[name] }, nil
	}
	re, err := regexp.Compile(m)
	if err != nil {
		return nil, fmt.Errorf("matcher %q is no regular expression Go can run: %v", m, err)
	}
	return re.MatchString, nil
}

// compiled holds each matcher compileMatcher has read, so a hook point compiles none again.
var compiled sync.Map

type compiledEntry struct {
	f   matcher
	err error
}

func cachedMatcher(m string) (matcher, error) {
	if e, ok := compiled.Load(m); ok {
		return e.(compiledEntry).f, e.(compiledEntry).err
	}
	f, err := compileMatcher(m)
	compiled.Store(m, compiledEntry{f, err})
	return f, err
}

// matches reports whether the matcher of a spec of event ev matches subject. A Stop hook has no
// matcher, as in Claude Code, which ignores one written there. A tool event matches every name the
// tool goes by (matchNames): its own and the names hooks see it by.
func matches(ev Event, m string, subject string) bool {
	if ev == Stop {
		return true
	}
	f, err := cachedMatcher(m)
	if err != nil {
		return false
	}
	if f == nil {
		return true
	}
	names := []string{subject}
	if ev == PreToolUse || ev == PostToolUse {
		names = matchNames(subject)
	}
	for _, name := range names {
		if f(name) {
			return true
		}
	}
	return false
}

// Match is the specs of event ev that apply to subject, in their order: the tool's harness name on
// a tool event, the start's source on SessionStart, the child's agent name on SubagentStart. A spec
// whose matcher does not compile matches nothing; loading refuses such a spec.
func Match(specs []Spec, ev Event, subject string) []Spec {
	var out []Spec
	for _, s := range specs {
		if s.Event == ev && matches(ev, s.Matcher, subject) {
			out = append(out, s)
		}
	}
	return out
}

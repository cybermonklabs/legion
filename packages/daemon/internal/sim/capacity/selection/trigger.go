package selection

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// filterPattern compiles one pattern of GitHub's own filter syntax, as `branches`, `tags`,
// `paths` and `workflows` read it (https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#filter-pattern-cheat-sheet):
// `*` is any run of characters but `/`, `**` any run at all (`**/` any directories or none), `?`
// zero or one of the character before it, `+` one or more of it, and `[]` one of a class.
func filterPattern(pattern string) (*regexp.Regexp, error) {
	var out strings.Builder
	out.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c == '*' && strings.HasPrefix(pattern[i:], "**/"):
			out.WriteString("(?:.*/)?")
			i += 2
		case c == '*' && strings.HasPrefix(pattern[i:], "**"):
			out.WriteString(".*")
			i++
		case c == '*':
			out.WriteString("[^/]*")
		case c == '?' || c == '+':
			if i == 0 {
				return nil, fmt.Errorf("the pattern %q begins with %q, which repeats nothing", pattern, string(c))
			}
			out.WriteByte(c)
		case c == '[':
			end := strings.IndexByte(pattern[i+1:], ']')
			if end < 0 {
				out.WriteString(regexp.QuoteMeta("["))
				continue
			}
			out.WriteString(pattern[i : i+end+2])
			i += end + 1
		case c == '\\' && i+1 < len(pattern):
			out.WriteString(regexp.QuoteMeta(pattern[i+1 : i+2]))
			i++
		default:
			out.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	out.WriteString("$")
	re, err := regexp.Compile(out.String())
	if err != nil {
		return nil, fmt.Errorf("the pattern %q: %w", pattern, err)
	}
	return re, nil
}

// included is GitHub's reading of an ordered pattern list for one subject: the last pattern
// that matches decides, and a `!` pattern excludes.
func included(patterns []string, subject string) (bool, error) {
	in := false
	for _, pattern := range patterns {
		negated := strings.HasPrefix(pattern, "!")
		re, err := filterPattern(strings.TrimPrefix(pattern, "!"))
		if err != nil {
			return false, err
		}
		if re.MatchString(subject) {
			in = !negated
		}
	}
	return in, nil
}

// defaultTypes is each event's activity types where its trigger names none.
var defaultTypes = map[string][]string{
	"pull_request":        {"opened", "synchronize", "reopened"},
	"pull_request_target": {"opened", "synchronize", "reopened"},
	"pull_request_review": {"submitted", "edited", "dismissed"},
	"merge_group":         {"checks_requested"},
	"workflow_run":        {"completed", "requested", "in_progress"},
}

// TriggerEvent is what a workflow's `on:` reads of an event: its name and activity, the branch
// its filters read (a pull request's or a merge group's base, a pushed branch, the triggering
// run's head branch), a pushed tag, the triggering workflow's name, and the changed paths, with
// whether git read them and, where not, why.
type TriggerEvent struct {
	Name       string
	Action     string
	Branch     string
	Tag        string
	Workflow   string
	Paths      []string
	PathsRead  bool
	PathsGap   string
	BranchRead bool
}

// TriggerDecision is whether a workflow file starts a run for an event: Starts with the reason,
// or Incomplete naming what the decision lacks.
type TriggerDecision struct {
	Starts     bool   `json:"starts"`
	Reason     string `json:"reason"`
	Incomplete string `json:"incomplete,omitempty"`
}

// Starts decides whether w starts a run for event: its trigger for the event's name, the
// activity types, and the branches, tags, workflows and paths filters, as GitHub reads them.
func (w *Workflow) Starts(event TriggerEvent) TriggerDecision {
	trigger := w.Trigger(event.Name)
	if trigger == nil {
		return TriggerDecision{Reason: fmt.Sprintf("%s has no %s trigger", w.Path, event.Name)}
	}
	types, defaulted := trigger.Types, false
	if !trigger.HasTypes {
		types, defaulted = defaultTypes[event.Name], true
	}
	if len(types) > 0 && event.Action == "" {
		return TriggerDecision{Incomplete: fmt.Sprintf("the %s event's activity type is not recorded", event.Name)}
	}
	if len(types) > 0 && !slices.Contains(types, event.Action) {
		which := "its types"
		if defaulted {
			which = "its default types"
		}
		return TriggerDecision{Reason: fmt.Sprintf("%s's %s are %s, not %s", event.Name, which, strings.Join(types, ", "), event.Action)}
	}
	filters := trigger.Filters
	check := func(key, subject string) (bool, error) {
		patterns, named := filters[key]
		if !named {
			return true, nil
		}
		in, err := included(patterns, subject)
		if strings.HasSuffix(key, "-ignore") {
			return !in, err
		}
		return in, err
	}
	refFiltered := func(keys ...string) bool {
		for _, key := range keys {
			if _, named := filters[key]; named {
				return true
			}
		}
		return false
	}
	switch event.Name {
	case "push":
		if event.Tag != "" {
			if refFiltered("branches", "branches-ignore") && !refFiltered("tags", "tags-ignore") {
				return TriggerDecision{Reason: "the push is of a tag, and the trigger filters branches alone"}
			}
			for _, key := range []string{"tags", "tags-ignore"} {
				ok, err := check(key, event.Tag)
				if err != nil {
					return TriggerDecision{Incomplete: err.Error()}
				}
				if !ok {
					return TriggerDecision{Reason: fmt.Sprintf("the tag %s is outside %s", event.Tag, key)}
				}
			}
		} else {
			if refFiltered("tags", "tags-ignore") && !refFiltered("branches", "branches-ignore") {
				return TriggerDecision{Reason: "the push is of a branch, and the trigger filters tags alone"}
			}
			if decision, done := w.branchFilters(check, event); done {
				return decision
			}
		}
	case "pull_request", "pull_request_target", "merge_group", "workflow_run":
		if decision, done := w.branchFilters(check, event); done {
			return decision
		}
		if event.Name == "workflow_run" {
			ok, err := check("workflows", event.Workflow)
			if err != nil {
				return TriggerDecision{Incomplete: err.Error()}
			}
			if !ok {
				return TriggerDecision{Reason: fmt.Sprintf("the triggering workflow %q is not one the trigger names", event.Workflow)}
			}
		}
	}
	switch event.Name {
	case "push", "pull_request", "pull_request_target":
		if refFiltered("paths", "paths-ignore") {
			if !event.PathsRead {
				gap := event.PathsGap
				if gap == "" {
					gap = "the event's changed paths were not read"
				}
				return TriggerDecision{Incomplete: gap}
			}
			for _, key := range []string{"paths", "paths-ignore"} {
				if _, named := filters[key]; !named {
					continue
				}
				passed := false
				for _, path := range event.Paths {
					ok, err := check(key, path)
					if err != nil {
						return TriggerDecision{Incomplete: err.Error()}
					}
					if ok {
						passed = true
						break
					}
				}
				if !passed {
					return TriggerDecision{Reason: fmt.Sprintf("no changed path passes %s", key)}
				}
			}
		}
	}
	return TriggerDecision{Starts: true, Reason: fmt.Sprintf("%s starts on %s", w.Path, describe(event))}
}

func (w *Workflow) branchFilters(check func(string, string) (bool, error), event TriggerEvent) (TriggerDecision, bool) {
	for _, key := range []string{"branches", "branches-ignore"} {
		if _, named := w.Trigger(event.Name).Filters[key]; !named {
			continue
		}
		if !event.BranchRead {
			return TriggerDecision{Incomplete: fmt.Sprintf("the %s event's branch is not known", event.Name)}, true
		}
		ok, err := check(key, event.Branch)
		if err != nil {
			return TriggerDecision{Incomplete: err.Error()}, true
		}
		if !ok {
			return TriggerDecision{Reason: fmt.Sprintf("the branch %s is outside %s", event.Branch, key)}, true
		}
	}
	return TriggerDecision{}, false
}

func describe(event TriggerEvent) string {
	if event.Action == "" {
		return event.Name
	}
	return event.Name + " " + event.Action
}

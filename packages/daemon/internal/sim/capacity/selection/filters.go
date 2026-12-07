package selection

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// The precision labels of a filters file, which its first line states: computed as they are,
// forced to every path for the filters a change may alter, every filter open because the
// computation failed, and the file a revision committed before the generator existed.
const (
	Precise   = "precise"
	Forced    = "forced"
	FailOpen  = "fail_open"
	Committed = "committed"
)

var (
	failOpenLine    = regexp.MustCompile(`^# FAIL-OPEN: the filters could not be computed \(.*\), so every filter matches every path and every job runs\.$`)
	forcedAllLine   = regexp.MustCompile(`^# FORCED: every filter matches every path: .+\.$`)
	forcedNamesLine = regexp.MustCompile(`^# FORCED: ([\w-]+(?:, [\w-]+)*) differ from the base tree's filters, so each matches every path\.$`)
)

// generatedHead is the first line the generator writes over filters it computed as they are
// (ci_filter_coverage.py's GENERATED_HEAD).
const generatedHead = "# Every filter of .github/workflows/ci.yaml's changes job, computed by "

// Filter is one paths filter of a filters file: its name and its patterns in order.
type Filter struct {
	Name     string
	Patterns []string
}

// FilterFile is a filters file read as the paths filter reads it: its filters in order, with the
// label its first line states and the filters a FORCED line names (every one where ForcedAll).
type FilterFile struct {
	Label     string
	ForcedAll bool
	Forced    []string
	Filters   []Filter
}

// LabelOf is the precision label a generated file's first line states, and for a FORCED line
// the filters it names (none where it forces every filter). It refuses a first line in none of
// the generator's forms.
func LabelOf(first string) (string, []string, error) {
	switch {
	case failOpenLine.MatchString(first):
		return FailOpen, nil, nil
	case forcedAllLine.MatchString(first):
		return Forced, nil, nil
	case forcedNamesLine.MatchString(first):
		return Forced, strings.Split(forcedNamesLine.FindStringSubmatch(first)[1], ", "), nil
	case strings.HasPrefix(first, generatedHead):
		return Precise, nil, nil
	}
	return "", nil, fmt.Errorf("the first line %q is in none of the forms ci-filters-generate.sh writes", first)
}

// ParseFilters reads a filters file. A generated file's label is its first line's; a committed
// file states none, and label names it so.
func ParseFilters(text, label string) (FilterFile, error) {
	file := FilterFile{Label: label}
	if label != Committed {
		first, _, _ := strings.Cut(text, "\n")
		stated, names, err := LabelOf(first)
		if err != nil {
			return FilterFile{}, err
		}
		if label != "" && stated != label {
			return FilterFile{}, fmt.Errorf("the file's first line states %s, not %s", stated, label)
		}
		file.Label, file.Forced = stated, names
		file.ForcedAll = stated == Forced && names == nil || stated == FailOpen
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return FilterFile{}, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return FilterFile{}, errors.New("a filters file is no mapping of filters")
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		f := Filter{Name: root.Content[i].Value}
		if err := flattenPatterns(root.Content[i+1], &f.Patterns); err != nil {
			return FilterFile{}, fmt.Errorf("filter %s: %w", f.Name, err)
		}
		file.Filters = append(file.Filters, f)
	}
	return file, nil
}

func flattenPatterns(node *yaml.Node, into *[]string) error {
	node = deref(node)
	switch node.Kind {
	case yaml.ScalarNode:
		*into = append(*into, node.Value)
	case yaml.SequenceNode:
		for _, child := range node.Content {
			if err := flattenPatterns(child, into); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("line %d: a pattern that is no path glob (a change-type filter is not modeled)", node.Line)
	}
	return nil
}

// pathPattern compiles one pattern as dorny/paths-filter's picomatch reads it, with `dot`
// set: `**` spans directories (`**/` any or none), `*` and `?` stay in one, `[]` is a class and
// `{a,b}` either alternative.
func pathPattern(pattern string) (*regexp.Regexp, error) {
	var out strings.Builder
	out.WriteString("^")
	depth := 0
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case strings.HasPrefix(pattern[i:], "**/"):
			out.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(pattern[i:], "**"):
			out.WriteString(".*")
			i++
		case c == '*':
			out.WriteString("[^/]*")
		case c == '?':
			out.WriteString("[^/]")
		case c == '[':
			end := strings.IndexByte(pattern[i+1:], ']')
			if end < 0 {
				out.WriteString(regexp.QuoteMeta("["))
				continue
			}
			out.WriteString(pattern[i : i+end+2])
			i += end + 1
		case c == '{':
			depth++
			out.WriteString("(?:")
		case c == ',' && depth > 0:
			out.WriteString("|")
		case c == '}' && depth > 0:
			depth--
			out.WriteString(")")
		default:
			out.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("the pattern %q leaves a `{` open", pattern)
	}
	out.WriteString("$")
	return regexp.Compile(out.String())
}

// Matches says whether a filter matches any of paths, under dorny/paths-filter's quantifier:
// `some-with-excludes` takes a path that a plain pattern matches and no `!` pattern does, and
// `some` (its default) a path any pattern matches, where `!p` matches every path outside p.
func (f Filter) Matches(paths []string, quantifier string) (bool, error) {
	type rule struct {
		negated bool
		re      *regexp.Regexp
	}
	rules := make([]rule, 0, len(f.Patterns))
	for _, pattern := range f.Patterns {
		negated := strings.HasPrefix(pattern, "!")
		re, err := pathPattern(strings.TrimPrefix(pattern, "!"))
		if err != nil {
			return false, err
		}
		rules = append(rules, rule{negated, re})
	}
	excludes := false
	switch quantifier {
	case "", "some":
	case "some-with-excludes":
		excludes = true
	default:
		return false, fmt.Errorf("the predicate-quantifier %q is not modeled", quantifier)
	}
	for _, path := range paths {
		positive, negative := false, false
		for _, r := range rules {
			matched := r.re.MatchString(path)
			if excludes {
				if matched && r.negated {
					negative = true
				} else if matched {
					positive = true
				}
				continue
			}
			if matched != r.negated {
				positive = true
			}
		}
		if positive && !negative {
			return true, nil
		}
	}
	return false, nil
}

// ParseGitHubOutput reads the lines a step wrote to $GITHUB_OUTPUT: `name=value`, and
// `name<<DELIMITER` through the line DELIMITER for a value of many lines.
func ParseGitHubOutput(lines []string) (map[string]string, error) {
	out := map[string]string{}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line == "" {
			continue
		}
		if name, delimiter, many := strings.Cut(line, "<<"); many && !strings.Contains(name, "=") {
			var value []string
			closed := false
			for i++; i < len(lines); i++ {
				if lines[i] == delimiter {
					closed = true
					break
				}
				value = append(value, lines[i])
			}
			if !closed {
				return nil, fmt.Errorf("the output %s has no closing %s", name, delimiter)
			}
			out[name] = strings.Join(value, "\n")
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("the output line %q names no value", line)
		}
		out[name] = value
	}
	return out, nil
}

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

const (
	lintTemplateFile = "cmd/dispatch-modules/dependency-order.yml"
	lintFile         = ".dispatch-dependency-order.yml"
)

const filledBy = "filled in a copy by `go run ./cmd/dispatch-modules lint`; committed empty."

type section struct {
	name       string
	begin, end string
}

var (
	rulesSection      = section{name: "the rules section", begin: "# Module rules begin: " + filledBy, end: "# Module rules end: " + filledBy}
	exclusionsSection = section{name: "the exclusions section", begin: "# Baseline exclusions begin: " + filledBy, end: "# Baseline exclusions end: " + filledBy}
)

func fillSections(name string, data []byte, rules []rule, exclusions []exclusion) ([]byte, error) {
	lines := strings.SplitAfter(string(data), "\n")
	spans, err := sectionSpans(name, lines)
	if err != nil {
		return nil, err
	}
	type fill struct {
		markerSpan
		text func(indent string) string
	}
	fills := []fill{
		{spans[rulesSection.name], func(indent string) string { return renderRules(rules, indent) }},
		{spans[exclusionsSection.name], func(indent string) string { return renderExclusions(exclusions, indent) }},
	}
	slices.SortFunc(fills, func(a, b fill) int { return a.begin - b.begin })
	if fills[0].end > fills[1].begin {
		return nil, fmt.Errorf("%s: the two generated sections overlap", name)
	}
	var out strings.Builder
	next := 0
	for _, f := range fills {
		for _, line := range lines[next : f.begin+1] {
			out.WriteString(line)
		}
		marker := lines[f.begin]
		out.WriteString(f.text(marker[:len(marker)-len(strings.TrimLeft(marker, " \t"))]))
		next = f.end
	}
	for _, line := range lines[next:] {
		out.WriteString(line)
	}
	return []byte(out.String()), nil
}

type markerSpan struct{ begin, end int }

func sectionSpans(name string, lines []string) (map[string]markerSpan, error) {
	spans := map[string]markerSpan{}
	var problems []error
	for _, s := range []section{rulesSection, exclusionsSection} {
		begin, errBegin := markerLine(name, lines, s.begin)
		end, errEnd := markerLine(name, lines, s.end)
		switch {
		case errBegin != nil || errEnd != nil:
			problems = append(problems, errBegin, errEnd)
		case end < begin:
			problems = append(problems, fmt.Errorf("%s: the marker line %q comes before %q", name, s.end, s.begin))
		default:
			spans[s.name] = markerSpan{begin, end}
		}
	}
	return spans, errors.Join(problems...)
}

func markerLine(name string, lines []string, marker string) (int, error) {
	found := -1
	for i, line := range lines {
		if strings.TrimSpace(line) != marker {
			continue
		}
		if found >= 0 {
			return -1, fmt.Errorf("%s: the marker line %q is there twice, at lines %d and %d", name, marker, found+1, i+1)
		}
		found = i
	}
	if found < 0 {
		return -1, fmt.Errorf("%s: the marker line %q is absent", name, marker)
	}
	return found, nil
}

func renderRules(rules []rule, indent string) string {
	var b strings.Builder
	for _, r := range rules {
		fmt.Fprintf(&b, "%s%s:\n", indent, scalar(r.Name))
		fmt.Fprintf(&b, "%s  list-mode: %s\n", indent, r.ListMode)
		fmt.Fprintf(&b, "%s  files:\n", indent)
		for _, entry := range r.Files {
			fmt.Fprintf(&b, "%s    - %s\n", indent, scalar(entry))
		}
		if len(r.Deny) > 0 {
			fmt.Fprintf(&b, "%s  deny:\n", indent)
			for _, entry := range r.Deny {
				fmt.Fprintf(&b, "%s    - pkg: %s\n", indent, scalar(entry))
			}
		}
		if len(r.Allow) > 0 {
			fmt.Fprintf(&b, "%s  allow:\n", indent)
			for _, entry := range r.Allow {
				fmt.Fprintf(&b, "%s    - %s\n", indent, scalar(entry))
			}
		}
	}
	return b.String()
}

func renderExclusions(exclusions []exclusion, indent string) string {
	var b strings.Builder
	for _, e := range exclusions {
		fmt.Fprintf(&b, "%s- linters: [depguard]\n", indent)
		fmt.Fprintf(&b, "%s  path: %s\n", indent, scalar(e.Path))
		fmt.Fprintf(&b, "%s  text: %s\n", indent, scalar(e.Text))
	}
	return b.String()
}

var scalars sync.Map

func scalar(s string) string {
	if written, ok := scalars.Load(s); ok {
		return written.(string)
	}
	plain := false
	var doc map[string]any
	if err := yaml.Unmarshal([]byte("v: "+s+"\n"), &doc); err == nil {
		v, ok := doc["v"].(string)
		plain = ok && v == s
	}
	written := s
	if !plain {
		written = "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	scalars.Store(s, written)
	return written
}

type lintConfig struct {
	Linters struct {
		Settings struct {
			Depguard struct {
				Rules map[string]lintRule `yaml:"rules"`
			} `yaml:"depguard"`
		} `yaml:"settings"`
		Exclusions struct {
			Rules []lintExclusion `yaml:"rules"`
		} `yaml:"exclusions"`
	} `yaml:"linters"`
}

type lintRule struct {
	ListMode string   `yaml:"list-mode"`
	Files    []string `yaml:"files"`
	Allow    []string `yaml:"allow"`
	Deny     []struct {
		Pkg  string `yaml:"pkg"`
		Desc string `yaml:"desc"`
	} `yaml:"deny"`
}

func (r lintRule) rule(name string) rule {
	read := rule{Name: name, ListMode: r.ListMode, Files: r.Files, Allow: r.Allow}
	for _, entry := range r.Deny {
		read.Deny = append(read.Deny, entry.Pkg)
	}
	return read
}

type lintExclusion struct {
	Linters []string `yaml:"linters"`
	Path    string   `yaml:"path"`
	Text    string   `yaml:"text"`
}

func readLintFile(data []byte) (map[string]rule, []exclusion, error) {
	var config lintConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, nil, err
	}
	rules := map[string]rule{}
	for name, r := range config.Linters.Settings.Depguard.Rules {
		rules[name] = r.rule(name)
	}
	var exclusions []exclusion
	for _, e := range config.Linters.Exclusions.Rules {
		if slices.Equal(e.Linters, []string{"depguard"}) {
			exclusions = append(exclusions, exclusion{Path: e.Path, Text: e.Text})
		}
	}
	return rules, exclusions, nil
}

type committedSections struct {
	rules      []rule
	exclusions []exclusion
}

func readSections(name string, data []byte) (committedSections, error) {
	spans, err := sectionSpans(name, strings.SplitAfter(string(data), "\n"))
	if err != nil {
		return committedSections{}, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return committedSections{}, fmt.Errorf("%s does not read as YAML: %w", name, err)
	}
	inside := func(s section, n *yaml.Node) bool {
		return n.Line > spans[s.name].begin+1 && n.Line < spans[s.name].end+1
	}

	var read committedSections
	if rules := nodeAt(&doc, "linters", "settings", "depguard", "rules"); rules != nil && rules.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(rules.Content); i += 2 {
			key, value := rules.Content[i], rules.Content[i+1]
			if !inside(rulesSection, key) {
				continue
			}
			var r lintRule
			if err := value.Decode(&r); err != nil {
				return committedSections{}, fmt.Errorf("%s: the rule %s does not read as a depguard rule: %w", name, key.Value, err)
			}
			read.rules = append(read.rules, r.rule(key.Value))
		}
	}
	if exclusions := nodeAt(&doc, "linters", "exclusions", "rules"); exclusions != nil && exclusions.Kind == yaml.SequenceNode {
		for _, item := range exclusions.Content {
			if !inside(exclusionsSection, item) {
				continue
			}
			var e lintExclusion
			if err := item.Decode(&e); err != nil {
				return committedSections{}, fmt.Errorf("%s: the exclusion at line %d does not read as an exclusion: %w", name, item.Line, err)
			}
			if len(e.Linters) == 0 || slices.Contains(e.Linters, "depguard") {
				read.exclusions = append(read.exclusions, exclusion{Path: e.Path, Text: e.Text})
			}
		}
	}
	return read, nil
}

func nodeAt(node *yaml.Node, keys ...string) *yaml.Node {
	if node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		node = node.Content[0]
	}
	for _, key := range keys {
		if node.Kind != yaml.MappingNode {
			return nil
		}
		var next *yaml.Node
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				next = node.Content[i+1]
			}
		}
		if next == nil {
			return nil
		}
		node = next
	}
	return node
}

func sectionTexts(name string, data []byte) (map[string]string, error) {
	lines := strings.SplitAfter(string(data), "\n")
	spans, err := sectionSpans(name, lines)
	texts := map[string]string{}
	for sectionName, s := range spans {
		texts[sectionName] = strings.Join(lines[s.begin+1:s.end], "")
	}
	return texts, err
}

func readBack(name string, data []byte, m *model) error {
	rules, exclusions, err := readLintFile(data)
	if err != nil {
		return fmt.Errorf("%s does not read as YAML once written: %w", name, err)
	}
	var problems []error
	for _, want := range m.Rules {
		got, ok := rules[want.Name]
		if !ok || got.ListMode != want.ListMode || !slices.Equal(got.Files, want.Files) || !slices.Equal(got.Deny, want.Deny) || !slices.Equal(got.Allow, want.Allow) {
			problems = append(problems, fmt.Errorf("%s: the rule %s does not read back under linters.settings.depguard.rules as written", name, want.Name))
		}
	}
	for _, want := range m.Exclusions {
		if !slices.Contains(exclusions, want) {
			problems = append(problems, fmt.Errorf("%s: the exclusion of %s for %s does not read back under linters.exclusions.rules as written", name, want.Path, want.Text))
		}
	}
	return errors.Join(problems...)
}

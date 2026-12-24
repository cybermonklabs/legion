package alertrules

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type File struct {
	Rules []Rule
}

type Rule struct {
	Name    string
	Summary string
	Expr    string
	For     string
	Params  map[string]Param
}

type Param struct {
	Value  float64
	Reason string
}

type Values map[string]map[string]float64

type Group struct {
	Name  string         `yaml:"name"`
	Rules []AlertingRule `yaml:"rules"`
}

type AlertingRule struct {
	Alert       string            `yaml:"alert"`
	Expr        string            `yaml:"expr"`
	For         string            `yaml:"for"`
	Annotations map[string]string `yaml:"annotations"`
}

const groupName = "envoy_delivery"

var parameterName = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

var placeholderPattern = regexp.MustCompile(`\$\{([a-z_][a-z0-9_]*)\}`)

type (
	fileYAML struct {
		Rules []ruleYAML `yaml:"rules"`
	}
	ruleYAML struct {
		Name    string               `yaml:"name"`
		Summary string               `yaml:"summary"`
		Expr    string               `yaml:"expr"`
		For     string               `yaml:"for"`
		Params  map[string]paramYAML `yaml:"params"`
	}
	paramYAML struct {
		Value  *float64 `yaml:"value"`
		Reason string   `yaml:"reason"`
	}
)

func Load(path string) (File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return File{}, err
	}
	f, err := Parse(data)
	if err != nil {
		return File{}, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

func Parse(data []byte) (File, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var raw fileYAML
	if err := decoder.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		return File{}, err
	}
	var rest yaml.Node
	switch err := decoder.Decode(&rest); {
	case err == nil:
		return File{}, errors.New("the file holds a second YAML document, and a rules file is one")
	case !errors.Is(err, io.EOF):
		return File{}, fmt.Errorf("after its rules document: %w", err)
	}
	if len(raw.Rules) == 0 {
		return File{}, errors.New("the file holds no rule")
	}
	var problems []error
	seen := make(map[string]bool, len(raw.Rules))
	f := File{Rules: make([]Rule, 0, len(raw.Rules))}
	for i, r := range raw.Rules {
		name := r.Name
		if name == "" {
			name = fmt.Sprintf("number %d", i+1)
			problems = append(problems, fmt.Errorf("rule %s has no name", name))
		} else if seen[name] {
			problems = append(problems, fmt.Errorf("two rules are named %q, and a caller's value names its rule by name", name))
		}
		seen[name] = true
		for _, field := range []struct{ key, value string }{{"summary", r.Summary}, {"expr", r.Expr}, {"for", r.For}} {
			if strings.TrimSpace(field.value) == "" {
				problems = append(problems, fmt.Errorf("rule %q has no %s", name, field.key))
			}
		}
		if len(r.Params) == 0 {
			problems = append(problems, fmt.Errorf("rule %q has no params: each threshold of its expression is a parameter", name))
		}
		rule := Rule{Name: r.Name, Summary: r.Summary, Expr: r.Expr, For: r.For, Params: make(map[string]Param, len(r.Params))}
		for _, param := range slices.Sorted(maps.Keys(r.Params)) {
			p := r.Params[param]
			if !parameterName.MatchString(param) {
				problems = append(problems, fmt.Errorf("rule %q has a parameter named %q, and a parameter's name is a lower-case letter or an underscore, then lower-case letters, digits or underscores", name, param))
			}
			if p.Value == nil {
				problems = append(problems, fmt.Errorf("parameter %q of rule %q has no value", param, name))
			}
			if strings.TrimSpace(p.Reason) == "" {
				problems = append(problems, fmt.Errorf("parameter %q of rule %q has no reason: say why production uses its value", param, name))
			}
			var value float64
			if p.Value != nil {
				value = *p.Value
			}
			rule.Params[param] = Param{Value: value, Reason: p.Reason}
		}
		used := make(map[string]bool)
		for _, ph := range placeholders(r.Expr) {
			used[ph.name] = true
			if _, ok := rule.Params[ph.name]; !ok {
				problems = append(problems, fmt.Errorf("rule %q's expr names ${%s}, which is no parameter of the rule", name, ph.name))
			}
		}
		for _, param := range slices.Sorted(maps.Keys(rule.Params)) {
			if !used[param] {
				problems = append(problems, fmt.Errorf("parameter %q of rule %q is used by no placeholder of its expr", param, name))
			}
		}
		f.Rules = append(f.Rules, rule)
	}
	if len(problems) > 0 {
		return File{}, errors.Join(problems...)
	}
	return f, nil
}

func (f File) Render(values Values) (Group, error) {
	var problems []error
	for _, ruleName := range slices.Sorted(maps.Keys(values)) {
		i := slices.IndexFunc(f.Rules, func(r Rule) bool { return r.Name == ruleName })
		if i < 0 {
			problems = append(problems, fmt.Errorf("a value for rule %q, which the file does not have", ruleName))
			continue
		}
		for _, param := range slices.Sorted(maps.Keys(values[ruleName])) {
			if _, ok := f.Rules[i].Params[param]; !ok {
				problems = append(problems, fmt.Errorf("a value for parameter %q of rule %q, which that rule does not have", param, ruleName))
			}
		}
	}
	if len(problems) > 0 {
		return Group{}, errors.Join(problems...)
	}
	g := Group{Name: groupName, Rules: make([]AlertingRule, 0, len(f.Rules))}
	for _, r := range f.Rules {
		expr, err := r.expand(values[r.Name])
		if err != nil {
			return Group{}, err
		}
		g.Rules = append(g.Rules, AlertingRule{
			Alert:       r.Name,
			Expr:        expr,
			For:         r.For,
			Annotations: map[string]string{"summary": r.Summary},
		})
	}
	return g, nil
}

func (g Group) Marshal() ([]byte, error) {
	var b bytes.Buffer
	encoder := yaml.NewEncoder(&b)
	encoder.SetIndent(2)
	if err := encoder.Encode(struct {
		Groups []Group `yaml:"groups"`
	}{Groups: []Group{g}}); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func (r Rule) expand(values map[string]float64) (string, error) {
	var b strings.Builder
	last := 0
	for _, ph := range placeholders(r.Expr) {
		p, ok := r.Params[ph.name]
		if !ok {
			return "", fmt.Errorf("rule %q's expr names ${%s}, which is no parameter of the rule", r.Name, ph.name)
		}
		value := p.Value
		if v, ok := values[ph.name]; ok {
			value = v
		}
		b.WriteString(r.Expr[last:ph.start])
		b.WriteString(strconv.FormatFloat(value, 'g', -1, 64))
		last = ph.end
	}
	b.WriteString(r.Expr[last:])
	return b.String(), nil
}

type placeholder struct {
	start, end int
	name       string
}

func placeholders(expr string) []placeholder {
	matches := placeholderPattern.FindAllStringSubmatchIndex(expr, -1)
	found := make([]placeholder, len(matches))
	for i, m := range matches {
		found[i] = placeholder{start: m[0], end: m[1], name: expr[m[2]:m[3]]}
	}
	return found
}

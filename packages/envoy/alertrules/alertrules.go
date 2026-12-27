// Package alertrules loads the alert rules file packages/envoy/alerts/delivery.rules.yaml, refuses
// a file outside its schema, and renders it as one Prometheus rule group, each threshold parameter
// at its production value or at a caller's value. packages/envoy/alerts/README.md describes the
// schema, the rules and their committed render. The cluster deployment's alert policies and a load
// harness's rule evaluator import this package, so both read the same file the same way.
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

// File is a rules file Parse accepted. Hubs are the hubs that a rule whose expression names ${hub} is
// rendered for, once each. The file lists an example's, which its committed render is of, and a
// deployment sets its own before it calls Render.
type File struct {
	Hubs  []string
	Rules []Rule
}

// Rule is one rule of the file: the name of its alert, the line a person reads when it fires, its
// PromQL expression with a ${<parameter>} placeholder for each threshold and, in a rule on one hub,
// ${hub} for the hub's name, the Prometheus duration its expression must hold before the alert
// fires, its parameters by name, and the owner whose runbook answers it, empty where the file names
// none.
type Rule struct {
	Name    string
	Summary string
	Expr    string
	For     string
	Owner   string
	Params  map[string]Param
}

// Param is a threshold parameter: its production value, and why production uses that value.
type Param struct {
	Value  float64
	Reason string
}

// Values are a caller's parameter values, by rule name and then by parameter name: two rules may
// name a parameter alike, and a value sets the parameter of one rule alone.
type Values map[string]map[string]float64

// Group is a render: one Prometheus rule group, each rule an alerting rule.
type Group struct {
	Name  string         `yaml:"name"`
	Rules []AlertingRule `yaml:"rules"`
}

// AlertingRule is one rule of a Group as Prometheus reads it: the rule's name as `alert`, its
// expression with each placeholder replaced by a value, its `for`, its summary as the `summary`
// annotation, and its owner, where it has one, as the `owner` annotation. The rules that a rule on
// one hub renders for several hubs share their `alert`.
type AlertingRule struct {
	Alert       string            `yaml:"alert"`
	Expr        string            `yaml:"expr"`
	For         string            `yaml:"for"`
	Annotations map[string]string `yaml:"annotations"`
}

const groupName = "envoy_delivery"

const hubPlaceholder = "hub"

var hubPattern = regexp.MustCompile(`^[^\s"\\]+$`)

var parameterName = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

var placeholderPattern = regexp.MustCompile(`\$\{([a-z_][a-z0-9_]*)\}`)

type (
	fileYAML struct {
		Hubs  []string   `yaml:"hubs"`
		Rules []ruleYAML `yaml:"rules"`
	}
	ruleYAML struct {
		Name    string               `yaml:"name"`
		Summary string               `yaml:"summary"`
		Expr    string               `yaml:"expr"`
		For     string               `yaml:"for"`
		Owner   *string              `yaml:"owner"`
		Params  map[string]paramYAML `yaml:"params"`
	}
	paramYAML struct {
		Value  *float64 `yaml:"value"`
		Reason string   `yaml:"reason"`
	}
)

// Load reads the rules file at path and checks it as Parse does.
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

// Parse reads a rules file, one YAML document, and refuses it, naming each problem, where it holds
// a key the schema does not have, no rule, a rule with a field missing or a name another rule has,
// an explicitly empty or whitespace-only owner string, a placeholder that names no parameter of its
// rule, a parameter no placeholder of its rule uses, a parameter with no value or with an empty
// reason, a rule on one hub where the file lists no hub, a hub that is listed twice or that an
// expression cannot quote, or anything after its one document. An omitted or YAML-null owner names
// no annotation.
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
	f := File{Hubs: raw.Hubs, Rules: make([]Rule, 0, len(raw.Rules))}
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
		if r.Owner != nil {
			if strings.TrimSpace(*r.Owner) == "" {
				problems = append(problems, fmt.Errorf("rule %q has an empty owner: name the owner or leave the field out", name))
			}
			rule.Owner = *r.Owner
		}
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
			if ph.name == hubPlaceholder {
				continue
			}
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
	problems = append(problems, f.hubProblems()...)
	if len(problems) > 0 {
		return File{}, errors.Join(problems...)
	}
	return f, nil
}

func (f File) hubProblems() []error {
	var problems []error
	for i, hub := range f.Hubs {
		if !hubPattern.MatchString(hub) {
			problems = append(problems, fmt.Errorf("the hub %q is empty or holds a space, a quotation mark or a backslash, and a hub is a host and port", hub))
		}
		if slices.Contains(f.Hubs[:i], hub) {
			problems = append(problems, fmt.Errorf("the hub %q is listed twice", hub))
		}
	}
	if len(f.Hubs) > 0 {
		return problems
	}
	for _, r := range f.Rules {
		if r.onOneHub() {
			problems = append(problems, fmt.Errorf("rule %q's expr names ${%s}, and no hub is listed", r.Name, hubPlaceholder))
		}
	}
	return problems
}

// Render is the file as one Prometheus rule group, each placeholder replaced by its parameter's
// production value, or by the value values gives that parameter of that rule, and a rule whose
// expression names ${hub} rendered once for each of the file's Hubs. It refuses, naming each, a
// value for a rule the file does not have and a value for a parameter its rule does not have,
// whatever another rule names, and the Hubs that Parse refuses.
func (f File) Render(values Values) (Group, error) {
	problems := f.hubProblems()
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
		annotations := map[string]string{"summary": r.Summary}
		if r.Owner != "" {
			annotations["owner"] = r.Owner
		}
		hubs := []string{""}
		if r.onOneHub() {
			hubs = f.Hubs
		}
		for _, hub := range hubs {
			expr, err := r.expand(hub, values[r.Name])
			if err != nil {
				return Group{}, err
			}
			g.Rules = append(g.Rules, AlertingRule{
				Alert:       r.Name,
				Expr:        expr,
				For:         r.For,
				Annotations: maps.Clone(annotations),
			})
		}
	}
	return g, nil
}

// Marshal is the group as a Prometheus rules file, the one group under `groups`.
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

func (r Rule) onOneHub() bool {
	return slices.ContainsFunc(placeholders(r.Expr), func(ph placeholder) bool { return ph.name == hubPlaceholder })
}

func (r Rule) expand(hub string, values map[string]float64) (string, error) {
	var b strings.Builder
	last := 0
	for _, ph := range placeholders(r.Expr) {
		b.WriteString(r.Expr[last:ph.start])
		last = ph.end
		if ph.name == hubPlaceholder {
			b.WriteString(hub)
			continue
		}
		p, ok := r.Params[ph.name]
		if !ok {
			return "", fmt.Errorf("rule %q's expr names ${%s}, which is no parameter of the rule", r.Name, ph.name)
		}
		value := p.Value
		if v, ok := values[ph.name]; ok {
			value = v
		}
		b.WriteString(strconv.FormatFloat(value, 'g', -1, 64))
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

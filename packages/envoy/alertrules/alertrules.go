// Package alertrules loads the alert rules file packages/envoy/alerts/delivery.rules.yaml, refuses
// a file outside its schema, and renders it as one Prometheus rule group, each threshold parameter
// at its production value or at a caller's value, and each stack placeholder as written or, for a
// caller's stack, at that stack's value. packages/envoy/alerts/README.md describes the schema, the
// rules and their committed renders. The cluster deployment's alert policies and a load harness's
// rule evaluator import this package, so both read the same file the same way.
package alertrules

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// File is a rules file Parse accepted.
type File struct {
	Rules []Rule
}

// Rule is one rule of the file: the name of its alert, the line a person reads when it fires, its
// PromQL expression with a ${<parameter>} placeholder for each threshold and the stack
// placeholders, the Prometheus duration its expression must hold before the alert fires, its
// parameters by name, and the owner whose runbook answers it, empty where the file names none.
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

// Values are a caller's values, by rule name and then by parameter name: two rules may name a
// parameter alike, and a value sets the parameter of one rule alone. The key For sets the rule's
// for, in seconds, in place of the duration the file gives it.
type Values map[string]map[string]float64

// For is the key of a rule's Values that sets its for, in seconds, so a test configuration shortens
// a rule's hold as it shortens a threshold. No parameter takes this name.
const For = "for"

// Stack is the deployment a render selects: the values of ${project_id}, ${cluster}, ${namespace}
// and ${catchup_deployment}.
type Stack struct {
	ProjectID         string
	Cluster           string
	Namespace         string
	CatchupDeployment string
}

// stackPlaceholders are the placeholder names a Stack fills, which no parameter may take.
var stackPlaceholders = []string{"project_id", "cluster", "namespace", "catchup_deployment"}

// Group is a render: one Prometheus rule group, each rule an alerting rule.
type Group struct {
	Name  string         `yaml:"name"`
	Rules []AlertingRule `yaml:"rules"`
}

// AlertingRule is one rule of a Group as Prometheus reads it: the rule's name as `alert`, its
// expression with each placeholder replaced by a value, its `for`, its summary as the `summary`
// annotation, and its owner, where it has one, as the `owner` annotation.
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
// an explicitly empty or whitespace-only owner string, a placeholder that names no parameter of
// its rule or stack, a parameter no placeholder of its rule uses or that takes a stack placeholder's
// name, a parameter with no value or with an empty reason, or anything after its one document.
// An omitted or YAML-null owner names no annotation.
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
			if slices.Contains(stackPlaceholders, param) {
				problems = append(problems, fmt.Errorf("rule %q has a parameter named %q, which is a stack placeholder that only a render's stack fills", name, param))
			}
			if param == For {
				problems = append(problems, fmt.Errorf("rule %q has a parameter named %q, the name of alertrules.For, the key of a rule's alertrules.Values that sets its for", name, param))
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
			if slices.Contains(stackPlaceholders, ph.name) {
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
	if len(problems) > 0 {
		return File{}, errors.Join(problems...)
	}
	return f, nil
}

// Render is the file as one Prometheus rule group, each parameter placeholder replaced by its
// parameter's production value, or by the value values gives that parameter of that rule, each
// stack placeholder left as written, and each rule's for the file's, or the one values gives the
// rule under For. It refuses, naming each, a value for a rule the file does not have, a value for
// a parameter its rule does not have, whatever another rule names, and a for that is no whole
// number of milliseconds, 0 or more.
func (f File) Render(values Values) (Group, error) {
	var problems []error
	for _, ruleName := range slices.Sorted(maps.Keys(values)) {
		i := slices.IndexFunc(f.Rules, func(r Rule) bool { return r.Name == ruleName })
		if i < 0 {
			problems = append(problems, fmt.Errorf("a value for rule %q, which the file does not have", ruleName))
			continue
		}
		for _, param := range slices.Sorted(maps.Keys(values[ruleName])) {
			if param == For {
				if _, ok := promDuration(values[ruleName][For]); !ok {
					problems = append(problems, fmt.Errorf("rule %q's for is %v seconds, and a for is a whole number of milliseconds, 0 or more", ruleName, values[ruleName][For]))
				}
				continue
			}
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
		annotations := map[string]string{"summary": r.Summary}
		if r.Owner != "" {
			annotations["owner"] = r.Owner
		}
		hold := r.For
		if seconds, ok := values[r.Name][For]; ok {
			hold, _ = promDuration(seconds)
		}
		g.Rules = append(g.Rules, AlertingRule{
			Alert:       r.Name,
			Expr:        expr,
			For:         hold,
			Annotations: annotations,
		})
	}
	return g, nil
}

// RenderForStack is Render with each stack placeholder replaced by the stack's value. Each value
// goes between the quotes of a label matcher as it is, so it refuses, naming the placeholder, a
// value that is empty or that holds a quote, a backslash, a control character or a placeholder's
// `$`, `{` or `}`: such a value could end the matcher or change what it selects.
func (f File) RenderForStack(values Values, stack Stack) (Group, error) {
	stackValues := []string{stack.ProjectID, stack.Cluster, stack.Namespace, stack.CatchupDeployment}
	var problems []error
	for i, value := range stackValues {
		if value == "" || strings.ContainsAny(value, "\"\\${}") || strings.ContainsFunc(value, unicode.IsControl) {
			problems = append(problems, fmt.Errorf("the stack's %s %q is no value a quoted PromQL label value holds as it is", stackPlaceholders[i], value))
		}
	}
	if len(problems) > 0 {
		return Group{}, errors.Join(problems...)
	}
	g, err := f.Render(values)
	if err != nil {
		return Group{}, err
	}
	pairs := make([]string, 0, 2*len(stackValues))
	for i, value := range stackValues {
		pairs = append(pairs, "${"+stackPlaceholders[i]+"}", value)
	}
	replacer := strings.NewReplacer(pairs...)
	for i := range g.Rules {
		g.Rules[i].Expr = replacer.Replace(g.Rules[i].Expr)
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

func (r Rule) expand(values map[string]float64) (string, error) {
	var b strings.Builder
	last := 0
	for _, ph := range placeholders(r.Expr) {
		if slices.Contains(stackPlaceholders, ph.name) {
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
		b.WriteString(r.Expr[last:ph.start])
		b.WriteString(strconv.FormatFloat(value, 'g', -1, 64))
		last = ph.end
	}
	b.WriteString(r.Expr[last:])
	return b.String(), nil
}

// promDuration writes seconds as a Prometheus duration in hours, minutes, seconds and
// milliseconds, the finest unit Prometheus reads; it refuses seconds that are negative, not a
// number or no whole number of milliseconds, and any past 2^53 milliseconds, where a float64 no
// longer holds each whole number.
func promDuration(seconds float64) (string, bool) {
	ms := seconds * 1000
	if !(ms >= 0 && ms < 1<<53) || ms != math.Trunc(ms) {
		return "", false
	}
	left := int64(ms)
	if left == 0 {
		return "0s", true
	}
	var b strings.Builder
	for _, u := range []struct {
		name string
		ms   int64
	}{{"h", 3_600_000}, {"m", 60_000}, {"s", 1000}, {"ms", 1}} {
		if n := left / u.ms; n > 0 {
			b.WriteString(strconv.FormatInt(n, 10) + u.name)
			left -= n * u.ms
		}
	}
	return b.String(), true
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

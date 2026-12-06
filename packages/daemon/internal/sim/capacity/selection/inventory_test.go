package selection

//ci:reads .github/workflows/*.yaml TestEveryJobConditionIsEvaluated decodes all job if/outputs and workflow/job concurrency inputs from the head workflows

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// cr-select binds this test-only adapter to its real evaluator. A parser/AST is
// not an evaluation result. The tests-first change intentionally leaves it nil;
// every real expression then fails by workflow/job/field, not by a compile error.
var inventoryEvaluateExpression func(expressionMember, expressionContext) (any, error)

type expressionMember struct {
	Workflow     string
	Job          string
	Field        string
	Text         string
	YAMLTag      string
	WorkflowYAML []byte
}

func (m expressionMember) name() string { return m.Workflow + "#" + m.Job + "#" + m.Field }

type expressionContext struct {
	Name   string         `json:"name"`
	Status string         `json:"status"`
	Values map[string]any `json:"values"`
}

type expressionOracle struct {
	Expression string `json:"expression"`
	Want       any    `json:"want"`
}

func TestEveryJobConditionIsEvaluated(t *testing.T) {
	contexts := readExpressionJSON[[]expressionContext](t, "testdata/inventory/contexts.json")
	oracles := readExpressionJSON[[]expressionOracle](t, "testdata/inventory/evaluation-cases.json")
	if len(contexts) == 0 || len(oracles) == 0 {
		t.Fatal("expression inventory has no semantic contexts or hand-worked evaluations")
	}
	for _, member := range expressionMembers(t) {
		t.Run(member.name(), func(t *testing.T) {
			if inventoryEvaluateExpression == nil {
				t.Errorf("%s: no evaluator for %s %q", member.name(), member.YAMLTag, member.Text)
				return
			}
			for _, source := range contexts {
				context := completeExpressionContext(member, source)
				got, err := inventoryEvaluateExpression(member, context)
				if err != nil {
					t.Errorf("%s context %s cannot evaluate %q: %v", member.name(), context.Name, member.Text, err)
					continue
				}
				switch {
				case member.Field == "if" || strings.HasSuffix(member.Field, ".cancel-in-progress"):
					if _, ok := got.(bool); !ok {
						t.Errorf("%s context %s returned %T (%v), not an evaluated boolean", member.name(), context.Name, got, got)
					}
				default:
					if _, ok := got.(string); !ok {
						t.Errorf("%s context %s returned %T (%v), not an evaluated output/group string", member.name(), context.Name, got, got)
					}
				}
				// A whole context-reference output has an independent exact oracle:
				// the value supplied to the evaluator, not its parser's output.
				if match := wholeContextReference.FindStringSubmatch(member.Text); match != nil {
					want, ok := contextValue(context.Values, strings.Split(match[1], "."))
					if !ok {
						t.Errorf("%s lacks oracle input %s", context.Name, match[1])
						continue
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("%s context %s = %#v, want supplied value %#v", member.name(), context.Name, got, want)
					}
				}
				if member.YAMLTag == "!!bool" && got != (member.Text == "true") {
					t.Errorf("%s = %v, want literal %s", member.name(), got, member.Text)
				}
			}
		})
	}
	// These hand-worked values hold the adapter to evaluation, including status
	// functions, context lookup, projections, operators, JSON and interpolation.
	// Parsing the inventoried source successfully alone cannot turn this green.
	for _, oracle := range oracles {
		t.Run("semantic-evaluation/"+oracle.Expression, func(t *testing.T) {
			if inventoryEvaluateExpression == nil {
				t.Errorf("no evaluator for hand-worked case %q", oracle.Expression)
				return
			}
			member := expressionMember{Workflow: "semantic-oracle", Field: "oracle", Text: oracle.Expression, YAMLTag: "!!str"}
			got, err := inventoryEvaluateExpression(member, contexts[0])
			if err != nil || !reflect.DeepEqual(got, oracle.Want) {
				t.Errorf("evaluate %q = %#v, %v; want %#v", oracle.Expression, got, err, oracle.Want)
			}
		})
	}
	for _, expression := range []string{"unsupportedInventoryFunction()", "${{ fromJSON('not JSON') }}", "${{ needs.unrecorded.outputs.missing }}"} {
		t.Run("unsupported/"+expression, func(t *testing.T) {
			if inventoryEvaluateExpression == nil {
				t.Errorf("no evaluator to reject unsupported or unavailable input %q", expression)
				return
			}
			member := expressionMember{Workflow: "semantic-oracle", Field: "oracle", Text: expression, YAMLTag: "!!str"}
			if got, err := inventoryEvaluateExpression(member, contexts[0]); err == nil {
				t.Errorf("unsupported expression/input %q silently evaluated as %#v", expression, got)
			}
		})
	}
}

func readExpressionJSON[T any](t *testing.T, path string) T {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return value
}

func expressionField(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func expressionMembers(t *testing.T) []expressionMember {
	t.Helper()
	root := filepath.Join("..", "..", "..", "..", "..", "..")
	paths, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.yaml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no workflow input: %v", err)
	}
	var members []expressionMember
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if len(doc.Content) != 1 {
			t.Fatalf("%s: no workflow mapping", path)
		}
		workflow := ".github/workflows/" + filepath.Base(path)
		add := func(job, field string, value *yaml.Node) {
			if value == nil {
				return
			}
			if value.Kind != yaml.ScalarNode || !slices.Contains([]string{"!!str", "!!bool", "!!int", "!!float"}, value.Tag) {
				t.Errorf("%s#%s#%s: unsupported expression YAML %s", workflow, job, field, value.Tag)
				return
			}
			members = append(members, expressionMember{workflow, job, field, value.Value, value.Tag, data})
		}
		concurrency := func(job string, value *yaml.Node) {
			if value == nil {
				return
			}
			if value.Kind == yaml.ScalarNode {
				add(job, "concurrency.group", value)
				return
			}
			if value.Kind != yaml.MappingNode {
				t.Errorf("%s#%s: unsupported concurrency shape", workflow, job)
				return
			}
			group := expressionField(value, "group")
			if group == nil {
				t.Errorf("%s#%s: concurrency has no group", workflow, job)
			}
			add(job, "concurrency.group", group)
			add(job, "concurrency.cancel-in-progress", expressionField(value, "cancel-in-progress"))
		}
		concurrency("", expressionField(doc.Content[0], "concurrency"))
		jobs := expressionField(doc.Content[0], "jobs")
		if jobs == nil || jobs.Kind != yaml.MappingNode {
			t.Fatalf("%s: no job mapping", path)
		}
		for i := 0; i < len(jobs.Content); i += 2 {
			key, job := jobs.Content[i].Value, jobs.Content[i+1]
			add(key, "if", expressionField(job, "if"))
			if outputs := expressionField(job, "outputs"); outputs != nil {
				if outputs.Kind != yaml.MappingNode {
					t.Errorf("%s#%s: unsupported outputs shape", workflow, key)
					continue
				}
				for j := 0; j < len(outputs.Content); j += 2 {
					add(key, "outputs."+outputs.Content[j].Value, outputs.Content[j+1])
				}
			}
			concurrency(key, expressionField(job, "concurrency"))
		}
	}
	if len(members) == 0 {
		t.Fatal("no job if/output/concurrency member was inventoried")
	}
	return members
}

var wholeContextReference = regexp.MustCompile(`^\$\{\{\s*((?:steps|needs|inputs|matrix)\.[A-Za-z0-9_.-]+)\s*\}\}$`)
var outputContextReference = regexp.MustCompile(`\b(steps|needs)\.([A-Za-z0-9_-]+)\.(outputs\.([A-Za-z0-9_-]+)|result)\b`)
var inputContextReference = regexp.MustCompile(`\b(inputs|matrix)\.([A-Za-z0-9_-]+)\b`)

// Synthetic contexts are evaluation inputs, never described as captured output.
// Each referenced step/needs output gets a distinct value, so an evaluator that
// merely recognizes a reference cannot pass the exact-reference comparisons.
func completeExpressionContext(member expressionMember, source expressionContext) expressionContext {
	data, _ := json.Marshal(source)
	var context expressionContext
	_ = json.Unmarshal(data, &context)
	for _, match := range outputContextReference.FindAllStringSubmatch(member.Text, -1) {
		path := []string{match[1], match[2], "result"}
		value := "success"
		if strings.HasPrefix(match[3], "outputs.") {
			path = []string{match[1], match[2], "outputs", match[4]}
			value = "true"
			if strings.HasPrefix(member.Field, "outputs.") {
				value = fmt.Sprintf("%s:%s.%s.%s", context.Name, match[1], match[2], match[4])
			}
		}
		if _, exists := contextValue(context.Values, path); !exists {
			setContextValue(context.Values, path, value)
		}
	}
	for _, match := range inputContextReference.FindAllStringSubmatch(member.Text, -1) {
		path := []string{match[1], match[2]}
		if _, exists := contextValue(context.Values, path); !exists {
			setContextValue(context.Values, path, "")
		}
	}
	return context
}

func contextValue(values map[string]any, path []string) (any, bool) {
	var value any = values
	for _, key := range path {
		object, ok := value.(map[string]any)
		if !ok {
			return nil, false
		}
		value, ok = object[key]
		if !ok {
			return nil, false
		}
	}
	return value, true
}

func setContextValue(values map[string]any, path []string, value any) {
	for _, key := range path[:len(path)-1] {
		next, ok := values[key].(map[string]any)
		if !ok {
			next = make(map[string]any)
			values[key] = next
		}
		values = next
	}
	values[path[len(path)-1]] = value
}

package core

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

func TestTheRuleOfAHoldKnowsExactlyTheReasonsOfTheDaemon(t *testing.T) {
	t.Parallel()
	const source = "../../../../../daemon/internal/record/held.go"
	file, err := parser.ParseFile(token.NewFileSet(), source, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("read the daemon's reasons: %v", err)
	}
	words := map[string]string{}
	var reasons []string
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for index, value := range spec.Values {
			switch value := value.(type) {
			case *ast.BasicLit:
				word, err := strconv.Unquote(value.Value)
				if err != nil {
					t.Fatalf("read %s of %s: %v", spec.Names[index].Name, source, err)
				}
				words[spec.Names[index].Name] = word
			case *ast.CompositeLit:
				if spec.Names[index].Name != "HeldReasons" {
					continue
				}
				for _, element := range value.Elts {
					reason, ok := element.(*ast.Ident)
					if !ok {
						t.Fatalf("HeldReasons of %s has an element that is no name", source)
					}
					reasons = append(reasons, reason.Name)
				}
			}
		}
		return true
	})
	if len(reasons) == 0 {
		t.Fatalf("%s has no HeldReasons", source)
	}
	daemon := map[string]bool{}
	for _, reason := range reasons {
		word, known := words[reason]
		if !known {
			t.Errorf("%s gives %s no word", source, reason)
			continue
		}
		daemon[word] = true
		if _, ruled := legionHoldBases[word]; !ruled {
			t.Errorf("legionHoldBases has no rule for %q, for which the daemon holds issues", word)
		}
	}
	for word := range legionHoldBases {
		if !daemon[word] {
			t.Errorf("legionHoldBases has a rule for %q, which is no reason of the daemon", word)
		}
	}
}

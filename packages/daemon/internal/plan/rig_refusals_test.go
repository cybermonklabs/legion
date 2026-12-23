package plan

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
)

const rigRefusalsPath = "../../../contracts/fixtures/whole-plan-refusals.json"

var rigRefusalMarks = map[string]string{
	"no-id":             "has no id",
	"id-on-two-blocks":  "so it names no one block",
	"task-id-form":      "has an id outside the form of a task id",
	"unreadable-parent": ": its parent ",
	"malformed-steps":   "is neither a role nor a role:key",
	"parent-cycle":      "place in the plan",
}

type rigRefusalTable struct {
	Description string `json:"description"`
	Document    string `json:"document"`
	Plans       []struct {
		Name   string `json:"name"`
		Blocks []struct {
			ID     string  `json:"id"`
			Type   string  `json:"type"`
			Steps  *string `json:"steps"`
			Parent *string `json:"parent"`
		} `json:"blocks"`
		Refused *string `json:"refused"`
	} `json:"plans"`
}

// TestFromBlocksHoldsTheRigsPlanRefusals reads each plan of the rig's table with FromBlocks and
// holds the answer to the table: a plan it names no cause for is taken, and a plan it names a
// cause for is refused with the error of that cause alone (rigRefusalMarks). Each cause has plans
// of the table that hold it and plans with it undone, which FromBlocks takes, so FromBlocks taking
// a plan of the table the table says it refuses, refusing one the table says it takes, or refusing
// one for another cause fails here, and the table changes with it. The test also counts the
// returns of FromBlocks's own body that refuse a plan and holds the causes the table names to that
// count, so a refusing return that body gains fails here until the table names its cause. A
// refusal gained inside a function FromBlocks calls, ParentOf, taskOf (in its own body, or in
// ParseSteps, which taskOf calls) or Places, leaves through a return the count already holds, and
// fails here only where a plan of the table holds it.
func TestFromBlocksHoldsTheRigsPlanRefusals(t *testing.T) {
	raw, err := os.ReadFile(rigRefusalsPath)
	if err != nil {
		t.Fatalf("read the rig's table: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var table rigRefusalTable
	if err := decoder.Decode(&table); err != nil {
		t.Fatalf("parse %s: %v", rigRefusalsPath, err)
	}
	refused := map[string]bool{}
	for _, tc := range table.Plans {
		blocks := make([]Block, len(tc.Blocks))
		for i, block := range tc.Blocks {
			attributes := map[string]string{}
			if block.Steps != nil {
				attributes["steps"] = *block.Steps
			}
			if block.Parent != nil {
				attributes["parent"] = *block.Parent
			}
			blocks[i] = Block{ID: block.ID, Type: block.Type, Attributes: attributes, Text: "The task."}
		}
		_, err := FromBlocks("5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80", table.Document, 1, blocks)
		switch {
		case tc.Refused == nil && err != nil:
			t.Errorf("%s: FromBlocks refuses it (%v), and the table says it takes it", tc.Name, err)
		case tc.Refused == nil:
		case err == nil:
			t.Errorf("%s: FromBlocks takes it, and the table says it refuses it for %s", tc.Name, *tc.Refused)
		default:
			if _, known := rigRefusalMarks[*tc.Refused]; !known {
				t.Errorf("%s: the table names the cause %q, which is none of FromBlocks's", tc.Name, *tc.Refused)
				continue
			}
			var causes []string
			for cause, mark := range rigRefusalMarks {
				if strings.Contains(err.Error(), mark) {
					causes = append(causes, cause)
				}
			}
			if !slices.Equal(causes, []string{*tc.Refused}) {
				t.Errorf("%s: FromBlocks refuses it with %q, the error of %v, and the table names %s", tc.Name, err, causes, *tc.Refused)
			}
			refused[*tc.Refused] = true
		}
	}
	for cause := range rigRefusalMarks {
		if !refused[cause] {
			t.Errorf("no plan of the table is refused for %s, so nothing here holds FromBlocks's refusal of that cause", cause)
		}
	}
	if returns := refusingReturns(t); returns != len(rigRefusalMarks) {
		t.Errorf("FromBlocks refuses a plan at %d returns of its body, and the rig's table names %d causes: "+
			"give a cause FromBlocks gains plans in %s, and the rig's copy (plan-refusal.ts) its check", returns, len(rigRefusalMarks), rigRefusalsPath)
	}
}

func refusingReturns(t *testing.T) int {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "blocks.go", nil, 0)
	if err != nil {
		t.Fatalf("parse blocks.go: %v", err)
	}
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Recv != nil || function.Name.Name != "FromBlocks" {
			continue
		}
		returns := 0
		ast.Inspect(function.Body, func(node ast.Node) bool {
			statement, ok := node.(*ast.ReturnStmt)
			if !ok || len(statement.Results) == 0 {
				return true
			}
			if literal, ok := statement.Results[0].(*ast.CompositeLit); ok && len(literal.Elts) == 0 {
				if name, ok := literal.Type.(*ast.Ident); ok && name.Name == "Plan" {
					returns++
				}
			}
			return true
		})
		return returns
	}
	t.Fatal("blocks.go declares no FromBlocks")
	return 0
}

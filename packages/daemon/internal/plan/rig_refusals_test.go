package plan

import (
	"bytes"
	"encoding/json"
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
}

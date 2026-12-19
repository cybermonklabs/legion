// The fixture contract read in Go by a module that cannot import the writer's package: it decodes
// the fixture's answers into the types oapi-codegen writes from the fixture's document, the
// committed fixture/types_generated.go, which the rows of
// packages/contracts/scripts/contracts-gotypes.test.ts hold to the fixture register's step.
package contractsgotypes_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"contractsgotypes/fixture"
)

// thing is the fixture's open answer as a later writer may send it: with a member the document
// does not declare, in the answer and in its component, and a value of the open set `state` that
// its list does not name.
const thing = `{
  "id": "first",
  "count": 1,
  "state": "archived",
  "label": {"key": "colour", "value": "green", "later": 1},
  "later": true
}`

// receipt is the fixture's closed answer with a member the document does not declare.
const receipt = `{"id": "receipt", "label": {"key": "colour"}, "later": 1}`

func TestGeneratedAnswerDecodesUnknownFieldsAndOpenSet(t *testing.T) {
	var open fixture.Thing
	if err := json.Unmarshal([]byte(thing), &open); err != nil {
		t.Fatalf("the generated Thing refuses the open answer: %v", err)
	}
	if open.Id != "first" || open.Count != 1 || open.State != "archived" {
		t.Errorf("the generated Thing read id %q, count %d and state %q; want first, 1 and archived", open.Id, open.Count, open.State)
	}
	if open.Label == nil || open.Label.Key != "colour" || open.Label.Value == nil || *open.Label.Value != "green" {
		t.Errorf("the generated Thing read the label %+v; want the key colour and the value green", open.Label)
	}

	var closed fixture.Receipt
	if err := json.Unmarshal([]byte(receipt), &closed); err != nil {
		t.Fatalf("the generated Receipt refuses the closed answer with a member it does not declare: %v", err)
	}
	if closed.Id != "receipt" || closed.Label.Key != "colour" {
		t.Errorf("the generated Receipt read %+v; want the id receipt and the label key colour", closed)
	}

	// The control: each answer carries a member the generated types do not declare, so a decoder
	// that refuses an unknown field refuses it.
	for name, answer := range map[string]struct {
		text string
		into any
	}{"Thing": {thing, new(fixture.Thing)}, "Receipt": {receipt, new(fixture.Receipt)}} {
		strict := json.NewDecoder(bytes.NewReader([]byte(answer.text)))
		strict.DisallowUnknownFields()
		if err := strict.Decode(answer.into); err == nil {
			t.Errorf("a decoder that refuses an unknown field took the %s answer, so it holds no member the generated type does not declare", name)
		}
	}
}

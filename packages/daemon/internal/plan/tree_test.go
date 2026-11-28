package plan

import (
	"reflect"
	"strings"
	"testing"
)

// TestFromTreeAgreesWithFromBlocks catches a tree read that loses the written parent, needs,
// steps, text, role blocks, or task and element placement when the two reads agree on parents.
func TestFromTreeAgreesWithFromBlocks(t *testing.T) {
	blocks := []Block{
		under("owner", "", "architect"),
		under("part", "owner", ""),
		withParent(Block{ID: "element", Type: TaskBlockType, Text: "The part's guide."}, "part"),
		{ID: "later", Type: TaskBlockType, Attributes: map[string]string{
			"needs": planDocument + "#b-part@v2 " + planDocument + "#b-element", "steps": "implementer reviewer", "merges": "true",
		}, Text: "The last task."},
		{ID: "custom", Type: RoleBlockType},
	}
	want := planOf(t, 2, blocks...)
	want.Tree = true
	tree := Tree{Issue: "ACME-1", Blocks: []TreeBlock{
		{Block: blocks[0], Document: planDocument},
		{Block: blocks[1], Document: planDocument, Under: "owner"},
		{Block: blocks[2], Document: planDocument, Under: "part"},
		{Block: blocks[3], Document: planDocument},
		{Block: blocks[4], Document: planDocument},
	}, Held: map[BlockAt]bool{{planDocument, "owner"}: true, {planDocument, "part"}: true}}
	got, err := FromTree(want.ArtifactID, want.Version, tree)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FromTree = %+v, want the document plan %+v", got, want)
	}
}

// TestFromTreePlacesBlocksByTheTreeAndChecksWrittenParents catches placement by the written
// parent instead of the tree, and missing-parent checks against the wrong document or issue.
func TestFromTreePlacesBlocksByTheTreeAndChecksWrittenParents(t *testing.T) {
	const spec = "dispatch://ACME-1/spec"
	const missing = spec + "#b-gone%2Eheading"
	tree := Tree{Issue: "ACME-1", Blocks: []TreeBlock{
		{Block: under("first", "", ""), Document: planDocument},
		{Block: Block{ID: "guide", Type: TaskBlockType}, Under: "first", Document: planDocument},
		{Block: Block{ID: "at-heading", Type: TaskBlockType, Attributes: map[string]string{"parent": spec + "#b-heading@v2"}}, Document: planDocument},
		{Block: Block{ID: "at-missing", Type: TaskBlockType, Attributes: map[string]string{"parent": " " + missing + " "}}, Document: planDocument},
		{Block: Block{ID: "foreign", Type: TaskBlockType, Attributes: map[string]string{"parent": "dispatch://ACME-2/spec#b-gone"}}, Document: planDocument},
		{Block: Block{ID: "project", Type: TaskBlockType, Attributes: map[string]string{"parent": "dispatch://ACME/artifact/rules-md#b-heading"}}, Document: planDocument},
		{Block: Block{ID: "comment", Type: TaskBlockType, Attributes: map[string]string{"parent": "dispatch://ACME-1/comment/c#b-paragraph"}}, Document: planDocument},
		{Block: Block{ID: "ask", Type: TaskBlockType, Attributes: map[string]string{"parent": "dispatch://ACME-1/ask/q"}}, Document: planDocument},
		{Block: withParent(Block{ID: "written", Type: TaskBlockType}, "first"), Document: planDocument},
	}, Held: map[BlockAt]bool{{spec, "heading"}: true, {planDocument, "gone.heading"}: true, {planDocument, "first"}: true}}
	p, err := FromTree("plan-md", 3, tree)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Element{{ID: "guide", Of: "first", Under: "first"}}; !reflect.DeepEqual(p.Elements, want) {
		t.Errorf("elements = %+v, want %+v", p.Elements, want)
	}
	if len(p.Tasks) != len(tree.Blocks)-1 {
		t.Errorf("tasks = %+v, want every block but guide as a task at the top", p.Tasks)
	}
	for _, task := range p.Tasks {
		if task.PartOf != "" {
			t.Errorf("%s is part of %s, want it at the top", task.ID, task.PartOf)
		}
		if task.ID == "at-missing" {
			if task.MissingParent != "gone.heading" || task.ParentRef != missing {
				t.Errorf("at-missing has MissingParent %q and ParentRef %q, want gone.heading and %q", task.MissingParent, task.ParentRef, missing)
			}
		} else if task.MissingParent != "" {
			t.Errorf("%s has MissingParent %q, want none", task.ID, task.MissingParent)
		}
	}
	wantRefusals := []Refusal{{Task: "at-missing", Reason: "task block at-missing names " + missing +
		" as its parent, which the tree of the issue does not hold at version 3 of the plan. " +
		"Name a block of the issue's tree at this version in parent, or leave parent out."}}
	if got := Validate(p, Deployment{Roles: BuiltinRoles()}); !reflect.DeepEqual(got, wantRefusals) {
		t.Errorf("Validate = %+v, want %+v", got, wantRefusals)
	}
}

// TestFromTreeResolvesNeedsInTheirNamedDocuments catches matching a task or element by id alone
// when a Dispatch reference names another document or names no block at all.
func TestFromTreeResolvesNeedsInTheirNamedDocuments(t *testing.T) {
	const spec = "dispatch://ACME-1/spec"
	const taskRef = spec + "#b-%61@v1"
	const elementRef = spec + "#b-guide"
	const wrongTaskRef = planDocument + "#b-a"
	const wrongElementRef = planDocument + "#b-guide"
	words := []string{wrongTaskRef, taskRef, wrongElementRef, elementRef, spec, "a"}
	p, err := FromTree("plan-md", 3, Tree{Issue: "ACME-1", Blocks: []TreeBlock{
		{Block: under("a", "", ""), Document: spec},
		{Block: Block{ID: "guide", Type: TaskBlockType}, Document: spec, Under: "a"},
		{Block: Block{ID: "b", Type: TaskBlockType, Attributes: map[string]string{"needs": strings.Join(words, " ")}}, Document: planDocument},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Tasks) != 2 || p.Tasks[1].ID != "b" {
		t.Fatalf("tasks = %+v, want a and b", p.Tasks)
	}
	b := p.Tasks[1]
	if !reflect.DeepEqual(b.Needs, []string{"a"}) || !reflect.DeepEqual(b.ElementNeeds, []string{elementRef}) ||
		!reflect.DeepEqual(b.Unresolved, []string{wrongTaskRef, wrongElementRef, spec}) {
		t.Errorf("needs = %v, element needs = %v, unresolved = %v; want [a], [%s], [%s %s %s]", b.Needs, b.ElementNeeds,
			b.Unresolved, elementRef, wrongTaskRef, wrongElementRef, spec)
	}
}

// TestFromTreeRefusesAmbiguousBlocksAndMalformedParents catches a tree read that accepts the
// same id from different documents or ignores a malformed written parent when it uses Under.
func TestFromTreeRefusesAmbiguousBlocksAndMalformedParents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		blocks []TreeBlock
		reason string
	}{
		{name: "duplicate id", blocks: []TreeBlock{
			{Block: under("twice", "", ""), Document: planDocument},
			{Block: under("twice", "", ""), Document: "dispatch://ACME-1/spec"},
		}, reason: "the id twice names a plan_task block and a plan_task block"},
		{name: "not one reference", blocks: []TreeBlock{{Block: Block{ID: "a", Type: TaskBlockType,
			Attributes: map[string]string{"parent": "dispatch://ACME-1/spec#b-one dispatch://ACME-1/spec#b-two"}}}},
			reason: "is not one dispatch:// reference"},
		{name: "bad encoding in foreign parent", blocks: []TreeBlock{{Block: Block{ID: "a", Type: TaskBlockType,
			Attributes: map[string]string{"parent": "dispatch://ACME-2/spec#b-%ZZ"}}}}, reason: "by an id that does not decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := FromTree("plan-md", 3, Tree{Issue: "ACME-1", Blocks: tc.blocks})
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("FromTree error = %v, want %q", err, tc.reason)
			}
		})
	}
}

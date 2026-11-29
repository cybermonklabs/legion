package plan

import (
	"reflect"
	"strings"
	"testing"
)

const (
	treeRoom = "dispatch://ACME-1/tree"
	treeSpec = "dispatch://ACME-1/spec"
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
	tree := Tree{Blocks: []TreeBlock{
		{Block: blocks[0], Document: treeRoom},
		{Block: blocks[1], Document: treeRoom, Under: "owner"},
		{Block: blocks[2], Document: treeRoom, Under: "part"},
		{Block: blocks[3], Document: treeRoom},
		{Block: blocks[4], Document: treeRoom},
	}, Room: map[string]string{planDocument: treeRoom},
		Held: map[BlockAt]bool{{treeRoom, "owner"}: true, {treeRoom, "part"}: true}}
	got, err := FromTree(want.ArtifactID, planDocument, want.Version, tree)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FromTree = %+v, want the document plan %+v", got, want)
	}
}

func TestPlanReadsReferencesWithRepeatedBlockMarkers(t *testing.T) {
	const reference = planDocument + "#b-x#b-b"
	for _, tc := range []struct {
		name     string
		block    Block
		under    string
		elements []Element
		needs    []string
	}{
		{
			name:  "parent",
			block: Block{ID: "guide", Type: TaskBlockType, Attributes: map[string]string{"parent": reference}},
			under: "b", elements: []Element{{ID: "guide", Of: "b", Under: "b"}},
		},
		{name: "need", block: taskNeeding("a", reference), needs: []string{"b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := taskNeeding("b")
			document := planOf(t, 2, b, tc.block)
			tree, err := FromTree(document.ArtifactID, planDocument, 2, Tree{
				Blocks: []TreeBlock{{Block: b, Document: treeRoom}, {Block: tc.block, Document: treeRoom, Under: tc.under}},
				Room:   map[string]string{planDocument: treeRoom},
				Held:   map[BlockAt]bool{{treeRoom, "b"}: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			tree.Tree = false
			for _, read := range []struct {
				name string
				plan Plan
			}{{"document", document}, {"tree", tree}} {
				p := read.plan
				if tc.under != "" {
					if len(p.Tasks) != 1 || p.Tasks[0].ID != "b" || !reflect.DeepEqual(p.Elements, tc.elements) {
						t.Errorf("%s read: tasks = %+v, elements = %+v; want task b and element guide under b", read.name, p.Tasks, p.Elements)
					}
				} else if len(p.Tasks) != 2 || !reflect.DeepEqual(p.Tasks[1].Needs, tc.needs) || len(p.Tasks[1].Unresolved) != 0 {
					t.Errorf("%s read: tasks = %+v; want a needing b with no unresolved need", read.name, p.Tasks)
				}
				if reasons := Validate(p, Deployment{Roles: BuiltinRoles()}); len(reasons) != 0 {
					t.Errorf("%s read: unexpected refusals: %+v", read.name, reasons)
				}
			}
			if !reflect.DeepEqual(tree, document) {
				t.Errorf("tree plan = %+v, want document plan %+v", tree, document)
			}
		})
	}
}

// TestFromTreePlacesBlocksByTheTreeAndChecksWrittenParents catches placement by the written
// parent instead of the tree, and missing-parent checks against the wrong document or issue.
func TestFromTreePlacesBlocksByTheTreeAndChecksWrittenParents(t *testing.T) {
	const heading = planDocument + "#b-heading@v2"
	const missing = planDocument + "#b-gone%2Eheading"
	tree := Tree{Blocks: []TreeBlock{
		{Block: under("first", "", ""), Document: treeRoom},
		{Block: Block{ID: "guide", Type: TaskBlockType}, Under: "first", Document: treeRoom},
		{Block: Block{ID: "at-spec", Type: TaskBlockType, Attributes: map[string]string{"parent": treeSpec + "#b-r1"}}, Document: treeRoom},
		{Block: Block{ID: "at-plan", Type: TaskBlockType, Attributes: map[string]string{"parent": planDocument + "#b-r1@v2"}}, Document: treeRoom},
		{Block: Block{ID: "at-heading", Type: TaskBlockType, Attributes: map[string]string{"parent": heading}}, Document: treeRoom},
		{Block: Block{ID: "at-missing", Type: TaskBlockType, Attributes: map[string]string{"parent": " " + missing + " "}}, Document: treeRoom},
		{Block: Block{ID: "foreign", Type: TaskBlockType, Attributes: map[string]string{"parent": "dispatch://ACME-2/spec#b-gone"}}, Document: treeRoom},
		{Block: Block{ID: "no-spec-heading", Type: TaskBlockType, Attributes: map[string]string{"parent": treeSpec + "#b-gone"}}, Document: treeRoom},
		{Block: Block{ID: "foreign-bad-encoding", Type: TaskBlockType, Attributes: map[string]string{"parent": "dispatch://ACME-2/spec#b-%ZZ"}}, Document: treeRoom},
		{Block: Block{ID: "project", Type: TaskBlockType, Attributes: map[string]string{"parent": "dispatch://ACME/artifact/rules-md#b-heading"}}, Document: treeRoom},
		{Block: Block{ID: "comment", Type: TaskBlockType, Attributes: map[string]string{"parent": "dispatch://ACME-1/comment/c#b-paragraph"}}, Document: treeRoom},
		{Block: Block{ID: "ask", Type: TaskBlockType, Attributes: map[string]string{"parent": "dispatch://ACME-1/ask/q"}}, Document: treeRoom},
		{Block: withParent(Block{ID: "written", Type: TaskBlockType}, "first"), Document: treeRoom},
	}, Room: map[string]string{treeSpec: treeRoom, planDocument: treeRoom},
		Held: map[BlockAt]bool{{treeRoom, "r1"}: true, {treeRoom, "first"}: true}}
	p, err := FromTree("plan-md", planDocument, 3, tree)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Element{{ID: "guide", Of: "first", Under: "first"}}; !reflect.DeepEqual(p.Elements, want) {
		t.Errorf("elements = %+v, want %+v", p.Elements, want)
	}
	if len(p.Tasks) != len(tree.Blocks)-1 {
		t.Errorf("tasks = %+v, want every block but guide as a task at the top", p.Tasks)
	}
	wantMissing := map[string]string{"at-heading": "heading", "at-missing": "gone.heading"}
	for _, task := range p.Tasks {
		if task.PartOf != "" {
			t.Errorf("%s is part of %s, want it at the top", task.ID, task.PartOf)
		}
		if task.MissingParent != wantMissing[task.ID] {
			t.Errorf("%s has MissingParent %q, want %q", task.ID, task.MissingParent, wantMissing[task.ID])
		}
	}
	const reason = " as its parent. The tree of the issue does not hold that parent at version 3 of the plan " +
		"as a plan block or a node a plan block stands under. A heading is never such a node. Name one of those nodes in parent, or omit parent."
	wantRefusals := []Refusal{
		{Task: "at-heading", Reason: "task block at-heading names " + heading + reason},
		{Task: "at-missing", Reason: "task block at-missing names " + missing + reason},
	}
	if got := Validate(p, Deployment{Roles: BuiltinRoles()}); !reflect.DeepEqual(got, wantRefusals) {
		t.Errorf("Validate = %+v, want %+v", got, wantRefusals)
	}
}

// TestFromTreeResolvesNeedsInTheirNamedDocuments catches matching a task or element by id alone
// when a Dispatch reference names another document or names no block at all.
func TestFromTreeResolvesNeedsInTheirNamedDocuments(t *testing.T) {
	const verification = "dispatch://ACME-1/artifact/verification-md"
	const other = "dispatch://ACME-1/artifact/extra-md"
	const taskRef = treeSpec + "#b-%61@v1"
	const elementRef = planDocument + "#b-guide"
	const wrongTaskRef = other + "#b-a"
	const wrongElementRef = other + "#b-guide"
	words := []string{wrongTaskRef, taskRef, planDocument + "#b-a", verification + "#b-a@v2", wrongElementRef, elementRef, treeSpec, "a", other + "#b-external"}
	p, err := FromTree("plan-md", planDocument, 3, Tree{Blocks: []TreeBlock{
		{Block: under("a", "", ""), Document: treeRoom},
		{Block: Block{ID: "guide", Type: TaskBlockType}, Document: treeRoom, Under: "a"},
		{Block: Block{ID: "b", Type: TaskBlockType, Attributes: map[string]string{"needs": strings.Join(words, " ")}}, Document: treeRoom},
		{Block: under("external", "", ""), Document: other},
	}, Room: map[string]string{treeSpec: treeRoom, planDocument: treeRoom, verification: treeRoom}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Tasks) != 3 || p.Tasks[1].ID != "b" {
		t.Fatalf("tasks = %+v, want a, b and external", p.Tasks)
	}
	b := p.Tasks[1]
	if !reflect.DeepEqual(b.Needs, []string{"a", "external"}) || !reflect.DeepEqual(b.ElementNeeds, []string{elementRef}) ||
		!reflect.DeepEqual(b.Unresolved, []string{wrongTaskRef, wrongElementRef, treeSpec}) {
		t.Errorf("needs = %v, element needs = %v, unresolved = %v; want [a external], [%s], [%s %s %s]", b.Needs, b.ElementNeeds,
			b.Unresolved, elementRef, wrongTaskRef, wrongElementRef, treeSpec)
	}
}

func TestFromTreeAddsTupleNeedsAfterWrittenNeeds(t *testing.T) {
	const written = planDocument + "#b-written@v2"
	const spaced = "ACME-1/tree#x a"
	tree := Tree{Room: map[string]string{planDocument: treeRoom}, Blocks: []TreeBlock{
		{Block: under("a", "", ""), Document: treeRoom},
		{Block: under("b", "", ""), Document: treeRoom},
		{Block: under("c", "", ""), Document: treeRoom},
		{Block: under("guide", "", ""), Document: treeRoom, Under: "a"},
		{Block: Block{ID: "d", Type: TaskBlockType, Attributes: map[string]string{"needs": "b " + written}},
			Document: treeRoom, TupleNeeds: []TreeNeed{
				{At: BlockAt{treeRoom, "a"}, Kind: "block", StoreID: "ACME-1/tree#a"},
				{At: BlockAt{treeRoom, "b"}, Kind: "block", StoreID: "ACME-1/tree#b"},
				{At: BlockAt{treeRoom, "c"}, Kind: "block", StoreID: "ACME-1/tree#c"},
				{At: BlockAt{treeRoom, "guide"}, Kind: "block", StoreID: "ACME-1/tree#guide"},
				{At: BlockAt{treeRoom, "written"}, Kind: "block", StoreID: "ACME-1/tree#written"},
				{At: BlockAt{treeRoom, "x a"}, Kind: "block", StoreID: spaced},
				{At: BlockAt{treeRoom, "x a"}, Kind: "block", StoreID: spaced},
			}},
	}}
	p, err := FromTree("plan-md", planDocument, 2, tree)
	if err != nil || len(p.Tasks) != 4 {
		t.Fatalf("FromTree = %+v, %v, want a, b, c and d", p, err)
	}
	d := p.Tasks[3]
	if !reflect.DeepEqual(d.Needs, []string{"b", "a", "c"}) ||
		!reflect.DeepEqual(d.Unresolved, []string{written, "block:" + spaced}) ||
		!reflect.DeepEqual(d.ElementNeeds, []string{"guide"}) {
		t.Errorf("task d has needs %q, unresolved %q, element needs %q; want [b a c], [%q %q], [guide]",
			d.Needs, d.Unresolved, d.ElementNeeds, written, "block:"+spaced)
	}
	const foreignBlock = "dispatch://ACME-2/artifact/plan-md#b-x"
	const foreignIssue = "dispatch://ACME-3"
	blockX := TreeNeed{Kind: "block", StoreID: "ACME-2/tree#x"}
	blockY := TreeNeed{Kind: "block", StoreID: "ACME-2/tree#y"}
	blockZ := TreeNeed{Kind: "block", StoreID: "ACME-2/tree#z"}
	for _, tc := range []struct {
		name, word, kept string
		ends             []TreeNeed
	}{
		{"foreign block", foreignBlock, "", []TreeNeed{blockX}},
		{"foreign issue", foreignIssue, "", []TreeNeed{{Kind: "issue", StoreID: "ACME-3"}}},
		{"own issue", "dispatch://ACME-1", "", []TreeNeed{{Kind: "issue", StoreID: "ACME-1"}}},
		{"keeps different block", foreignBlock, "block:ACME-2/tree#y", []TreeNeed{blockY}},
		{"keeps block beside issue", foreignIssue, "block:ACME-2/tree#x", []TreeNeed{blockX}},
		{"keeps tuple-only block", "", "block:ACME-2/tree#z", []TreeNeed{blockZ}},
		{"keeps first slug for tuple block", "", "block:ACME-2/tree#z", []TreeNeed{blockZ, {Kind: "block", StoreID: "ACME-2/plan-md#z"}}},
		{"tree path does not identify written block", "dispatch://ACME-2/tree#b-x", "block:ACME-2/tree#x", []TreeNeed{blockX}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := taskNeeding("a", tc.word)
			document := planOf(t, 2, a)
			tree, err := FromTree(document.ArtifactID, planDocument, 2, Tree{Blocks: []TreeBlock{
				{Block: a, Document: treeRoom, TupleNeeds: tc.ends},
			}, Room: map[string]string{planDocument: treeRoom}})
			if err != nil {
				t.Fatal(err)
			}
			deployment := Deployment{Roles: BuiltinRoles()}
			want := Validate(document, deployment)
			if (tc.word == "" && len(want) != 0) || (tc.word != "" && len(want) != 1) {
				t.Fatalf("document refusals for needs %q = %+v; want one reason per written word", tc.word, want)
			}
			if tc.kept != "" {
				want = append(want, Refusal{Task: "a", Reason: "task a needs " + tc.kept + ", which names no task of this plan."})
			}
			if got := Validate(tree, deployment); !reflect.DeepEqual(got, want) {
				t.Errorf("tree refusals = %+v; want %+v", got, want)
			}
		})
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
		{name: "bad encoding in plan parent", blocks: []TreeBlock{{Block: Block{ID: "a", Type: TaskBlockType,
			Attributes: map[string]string{"parent": planDocument + "#b-%ZZ"}}}}, reason: "by an id that does not decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := FromTree("plan-md", planDocument, 3, Tree{Blocks: tc.blocks})
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("FromTree error = %v, want %q", err, tc.reason)
			}
		})
	}
}

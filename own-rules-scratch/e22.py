import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
F='operations_generated_test.go'
s=open(P+F).read()
a=s.index('func requireOperationsLikeOnesOfTheirOwn('); 
new='''func requireOperationsLikeOnesOfTheirOwn(t *testing.T, seed uint64, done, refused map[string]int) {
	t.Helper()
	g := &operationGen{Rand: rand.New(rand.NewPCG(20261230, seed))}
	first := g.document()
	firstBefore := cloneNode(first)
	edited := newEditedDocument(t, first)
	for step := range 10 {
		doc := edited.valid.doc
		edited.own, edited.where = validOf(t, cloneNode(doc)), fmt.Sprintf("seed %d step %d", seed, step)
		edited.requirePlaces(t, g, g.fragment)

		operation := generatedOperations[max(0, g.IntN(len(generatedOperations)+3)-3)]
		args := g.args(doc, operation.on, g.fragment)
		ownArgs := args
		ownArgs.with = cloneNode(args.with)
		what := fmt.Sprintf("%s of %+v with %s", operation.name, args, described(args.with))
		got := operation.run(edited.valid, args)
		edited.same(t, "the document given to "+what, all(doc), all(edited.own.doc))
		edited.same(t, what, got, operation.run(edited.own, ownArgs))
		tree := got[0].(*Node)
		if tree == nil {
			refused[operation.name]++
			continue
		}
		done[operation.name]++
		edited.next(t, what, tree)
	}
	if !first.EqualWithBlockIDs(firstBefore) {
		t.Fatalf("seed %d: the operations changed the first document to %s, which was %s", seed, described(first), described(firstBefore))
	}
}

func TestEveryPlaceAnswersAsOverADocumentOfItsOwn(t *testing.T) {
	t.Parallel()
	for seed := range uint64(16) {
		g := &operationGen{Rand: rand.New(rand.NewPCG(20270101, seed))}
		first := g.recordedDocument(t)
		for draw := range 10 {
			edited := newEditedDocument(t, cloneNode(first))
			for step := range 10 {
				edited.own, edited.where = validOf(t, cloneNode(edited.valid.doc)), fmt.Sprintf("seed %d draw %d step %d", seed, draw, step)
				edited.requirePlaces(t, g, func() *Node { return nil })
				edited.next(t, "a change", g.changed(edited.valid.doc))
			}
		}
	}
}

func (g *operationGen) changed(doc *Node) *Node {
	blocks, at := slices.Clone(doc.Children), g.IntN(len(doc.Children))
	block := blocks[at]
	switch change := g.IntN(4); {
	case change == 0 && len(blocks) > 1:
		blocks = slices.Delete(blocks, at, at+1)
	case change == 1:
		blocks = slices.Delete(blocks, at, at+1)
		blocks = slices.Insert(blocks, g.IntN(len(blocks)+1), block)
	case change == 2:
		block = cloneNode(block)
		Walk(block, func(node *Node) bool {
			if node.Type == "text" && g.IntN(2) == 0 {
				node.Text += " gamma"
			}
			return true
		})
		blocks[at] = block
	default:
		added := paragraph("two alpha")
		added.SetID(g.mint())
		blocks = slices.Insert(blocks, at, added)
	}
	return &Node{Type: "doc", Children: blocks}
}

type editedDocument struct {
	valid, own ValidDocument
	where      string
	texts      *BlockTexts
	priorTexts map[string]string
	splits     MarkSplits
}

func newEditedDocument(t *testing.T, first *Node) *editedDocument {
	t.Helper()
	return &editedDocument{valid: validOf(t, first).ForEdits(), texts: NewBlockTexts(first), priorTexts: BlockText(first)}
}

func (e *editedDocument) same(t *testing.T, what string, got, want []any) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	if got, want := described(got...), described(want...); got != want && withFreshIDsNumbered(got) != withFreshIDsNumbered(want) {
		t.Fatalf("%s: %s answers\\n%s\\nwant\\n%s\\nover %s", e.where, what, got, want, described(e.own.doc))
	}
}

func (e *editedDocument) sameEach(t *testing.T, what string, got, want map[string][]any) {
	t.Helper()
	for name := range want {
		e.same(t, name+" "+what, got[name], want[name])
	}
}

func (e *editedDocument) requirePlaces(t *testing.T, g *operationGen, fragment func() *Node) {
	t.Helper()
	doc := e.valid.doc
	wantSplits := map[MarkRef]bool{}
	for _, mark := range ListMarks(e.own.doc) {
		wantSplits[mark.MarkRef] = mark.Split
	}
	e.same(t, "MarkSplits", all(e.splits.Of(doc)), all(wantSplits))
	finder, whole := e.valid.EditQuoteFinder(), newWholeSearch(e.own)
	for range 4 {
		quote, args := g.quote(doc), g.args(doc, g.one("", "table"), fragment)
		var occurrence *int
		if g.IntN(2) == 0 {
			occurrence = new(g.IntN(5) - 1)
		}
		want := placesOf(e.own, quote, occurrence, args)
		maps.Copy(want, placesWalked(e.own.doc, args))
		e.sameEach(t, fmt.Sprintf("of %q and %+v", quote, args), placesOf(e.valid, quote, occurrence, args), want)
		e.sameEach(t, fmt.Sprintf("%q", quote), stepsRead(quote, finder.stepMatches, finder), stepsRead(quote, whole.step, whole.finder))
		e.sameEach(t, fmt.Sprintf("of %q at %v", quote, occurrence), editAnswers(finder, quote, occurrence), whole.answers(quote, occurrence))
	}
	index, inside := g.IntN(len(doc.Children)), []*Node{paragraph("x")}
	for _, added := range []*Node{nil, {Type: "text", Text: "x"}, {Type: "list_item", Children: inside}, {Type: "paragraph", Children: inside}} {
		bad := &Node{Type: "doc", Children: slices.Concat(doc.Children[:index], []*Node{added}, doc.Children[index:])}
		_, err := e.valid.Edited(bad, "test")
		_, want := ValidateDocument(bad, "test")
		e.same(t, fmt.Sprintf("Edited with %+v", added), all(err), all(want))
	}
}

func (e *editedDocument) next(t *testing.T, what string, tree *Node) {
	t.Helper()
	next, err := e.valid.Edited(tree, "test")
	_, wantErr := ValidateDocument(tree, "test")
	if e.same(t, "Edited after "+what, all(err), all(wantErr)); err != nil {
		t.Fatalf("%s: %s made a document that is not valid: %v", e.where, what, err)
	}
	gained, added := e.texts.Next(tree)
	wantGained, wantTexts := BlocksGainingText(e.priorTexts, tree)
	wantAdded := slices.DeleteFunc(slices.Sorted(maps.Keys(wantTexts)), func(id string) bool {
		_, held := e.priorTexts[id]
		return held
	})
	e.same(t, "BlockTexts after "+what, all(gained, slices.Sorted(slices.Values(added))), all(wantGained, wantAdded))
	e.valid, e.priorTexts = next, wantTexts
}
'''
s=s[:a]+new
s=s.replace('func (g *operationGen) args(doc *Node, on string) operationArgs {','func (g *operationGen) args(doc *Node, on string, fragment func() *Node) operationArgs {').replace('with: g.fragment()}','with: fragment()}')
open(P+F,'w').write(s)
F='typed_blocks_test.go'
s=open(P+F).read().rstrip()+'''

func TestTheWalksOfTypedBlocksVisitEachWaitingOrCreditedOneInOrder(t *testing.T) {
	t.Parallel()
	doc := recorded(t, "# Title\\n\\n:::ask{#a1 urgency=\\"high\\" multiple=\\"false\\" state=\\"open\\"}\\nWhich?\\n\\n- A: a\\n- B: b\\n:::\\n\\nText.\\n\\n> :::ask{#a2 urgency=\\"high\\" multiple=\\"false\\" state=\\"open\\"}\\n> Which?\\n>\\n> - A: a\\n> - B: b\\n> :::\\n\\n"+
		"::::decision{#d1}\\nWe chose A.\\n\\n:::reading{#g1}\\nThe agent reads it as A.\\n:::\\n::::\\n")
	for _, walk := range []struct {
		name  string
		visit func(node *Node, visit func(id string))
		want  []string
	}{
		{"WalkAskBlocks", WalkAskBlocks, []string{"a1", "a2"}},
		{"WalkCreditedBlocks", WalkCreditedBlocks, []string{"a1", "a2", "d1", "g1"}},
	} {
		var visited []string
		walk.visit(doc, func(id string) { visited = append(visited, id) })
		if !slices.Equal(visited, walk.want) {
			t.Errorf("%s visits %v, want %v", walk.name, visited, walk.want)
		}
	}
}
'''
open(P+F,'w').write(s)
imp(F,'slices')

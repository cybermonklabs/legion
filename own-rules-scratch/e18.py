import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
S='/legion/scratch/tmp/own-rules/'
B='beside_markdown_test.go'
ed('readings_shortcut_test.go',
('func shortcutRandomPair(seed uint64) (live, upload *Node) {\n	rng := rand.New(rand.NewPCG(seed, 11))\n	var blocks []string\n','''func shortcutRandomPair(seed uint64) (live, upload *Node) {
	blocks, next := shortcutRandomTexts(seed)
	return shortcutDocument(blocks), shortcutDocument(next)
}

func shortcutRandomTexts(seed uint64) (blocks, next []string) {
	rng := rand.New(rand.NewPCG(seed, 11))
'''),
('	next := slices.Clone(blocks)\n	for range 1 + rng.IntN(4) {','	next = slices.Clone(blocks)\n	for range 1 + rng.IntN(4) {'),
('''	return shortcutDocument(blocks), shortcutDocument(next)
}

const shortcutList''','''	return blocks, next
}

const shortcutList'''))
orc=open(S+'moved-oracle.go').read()
a=orc.index('func oracleRender('); orc=orc[a:]
most=open(S+'moved-most.go').read().replace('func mostShortParagraphs(t *testing.T) int {\n	t.Helper()\n','func TestMostShortParagraphsIsWhatOneUploadMayHold(t *testing.T) {\n	t.Parallel()\n').replace('	return most\n}','	if most != mostShortParagraphs {\n		t.Errorf("one upload may hold %d short paragraphs, want mostShortParagraphs, %d", most, mostShortParagraphs)\n	}\n}')
s=open(P+B).read().rstrip()+'\n\n'+r'''func TestTheDrawnBlocksAreTheReadersBlocks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		markdown string
		blocks   []*Node
	}{
		{"## Head\n", []*Node{heading(2, "Head")}},
		{"***\n", []*Node{rule()}},
		{"> a\n>\n> b\n", []*Node{blockquote(paragraph("a"), paragraph("b"))}},
		{"```go\nsame()\n```\n", []*Node{codeBlock("go", "same()")}},
		{"See [note 1](https://notes.example/1 \"Note 1\") before.\n", []*Node{linkedParagraph("See ", "note 1", "https://notes.example/1", "Note 1", " before.")}},
		{"| A | B |\n| --- | --- |\n| a | |\n", []*Node{table([]string{"A", "B"}, []string{"a", ""})}},
		{"| A | B |\n| --- | --- |\n", []*Node{table([]string{"A", "B"})}},
		{"- a\n- b\n", []*Node{bulletListAsRead(false, []*Node{paragraph("a")}, []*Node{paragraph("b")})}},
		{"- a\n\n- b\n", []*Node{bulletListAsRead(true, []*Node{paragraph("a")}, []*Node{paragraph("b")})}},
		{"- a\n\n  b\n- c\n", []*Node{bulletListAsRead(true, []*Node{paragraph("a"), paragraph("b")}, []*Node{paragraph("c")})}},
		{"1. a\n2. b\n", []*Node{orderedListAsRead(false, []*Node{paragraph("a")}, []*Node{paragraph("b")})}},
		{"- a\n\n- b\n\n1. c\n\n1. d\n", joinedAsRead([]*Node{
			bulletListAsRead(false, []*Node{paragraph("a")}), bulletListAsRead(false, []*Node{paragraph("b")}),
			orderedListAsRead(false, []*Node{paragraph("c")}), orderedListAsRead(false, []*Node{paragraph("d")}),
		})},
		{":::callout{#c}\nA.\n:::\n", []*Node{drawnTyped("callout", "c", nil, paragraph("A."))}},
		{":::callout{}\nA.\n:::\n", []*Node{drawnTyped("callout", "", nil, paragraph("A."))}},
		{":::plan_task{#t}\nA.\n\nB.\n:::\n", []*Node{drawnTyped("plan_task", "t", nil, paragraph("A."), paragraph("B."))}},
		{":::ask{#a urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- A: b\n:::\n", []*Node{
			drawnTyped("ask", "a", BlockValues{"urgency": "med", "multiple": false, "state": "open"}, paragraph("Which?"), bulletListAsRead(false, []*Node{paragraph("A: b")})),
		}},
	} {
		requireRead(t, row.markdown, synthDoc(row.blocks...), row.markdown)
	}
}

func requireRead(t *testing.T, what string, got *Node, markdown string) {
	t.Helper()
	want, err := parseUnstamped(markdown, NewWriteBudget())
	if err != nil {
		t.Errorf("%s: read %q: %v", what, markdown, err)
		return
	}
	if !got.Equal(want) || !keepsIDsOf(got, want) || !keepsIDsOf(want, got) {
		t.Errorf("%s: the blocks are\n%s\nand the reader's blocks of\n%s\nare\n%s", what, described(got), markdown, described(want))
	}
}

var unnamedID = regexp.MustCompile(`#` + alignGenUnnamed + `[0-9]+ ?`)

func TestAGeneratedUploadIsReadAndMatchedAsItsBlocks(t *testing.T) {
	t.Parallel()
	for seed := range uint64(alignGenSeeds) {
		draw := alignGenDrawLive(t, seed, alignGenCaps)
		edited, _, edits, upload := draw.edit()
		for _, tree := range []struct {
			what         string
			from, blocks *Node
		}{{"uploaded again", draw.live, draw.written}, {"edited", edited, upload}} {
			what := fmt.Sprintf("seed %d %s (%v)", seed, tree.what, edits)
			rendered, err := Render(tree.from)
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			markdown := unnamedID.ReplaceAllString(rendered, "")
			requireRead(t, what, tree.blocks, markdown)
			read, aligned, _, err := ParseWritten(markdown, draw.live)
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			blocks := cloneNode(tree.blocks)
			stands := matched(t, blocks, draw.live, alignBudget)
			if !keepsLiveIDsAlike(blocks, read, draw.live) {
				t.Errorf("%s: the match gives\n%s\nand the reader's carry\n%s", what, described(blocks), described(read))
			}
			if got, want := alignStandPaths(draw.live, blocks, stands.blocks), alignStandPaths(draw.live, read, aligned.blocks); !maps.Equal(got, want) {
				t.Errorf("%s: the blocks stand in at %v, and in the reader's carry at %v", what, got, want)
			}
		}
		if t.Failed() && seed%100 == 99 {
			return
		}
	}
}

func keepsLiveIDsAlike(blocks, read, live *Node) bool {
	held := map[string]bool{}
	for block := range blockPaths(live) {
		held[block.ID()] = true
	}
	kept := func(tree *Node) map[string]string {
		ids := map[string]string{}
		for block, path := range blockPaths(tree) {
			if held[block.ID()] {
				ids[path] = block.ID()
			}
		}
		return ids
	}
	return maps.Equal(kept(blocks), kept(read))
}

func TestTheOraclesDrawnTreesAreTheReadersBlocks(t *testing.T) {
	t.Parallel()
	require := func(what string, root *oracleDrawn) bool {
		t.Helper()
		var text strings.Builder
		oracleRender(root.children, "", &text)
		read, err := Parse(text.String())
		want := err == nil && oracleSameShape(root.children, blockChildren(read))
		blocks, writable := oracleBlocks(root.children)
		if writable != want {
			t.Errorf("%s: oracleBlocks takes the tree %t, and the reader keeps its shape %t:\n%s", what, writable, want, text.String())
		} else if writable {
			requireRead(t, what, synthDoc(blocks...), text.String())
		}
		return writable
	}
	writable := 0
	for seed := range uint64(2_000) {
		root, upload := oracleDrawnTrees(rand.New(rand.NewPCG(seed, 7439)))
		for _, tree := range []*oracleDrawn{root, upload} {
			if require(fmt.Sprintf("seed %d", seed), tree) {
				writable++
			}
		}
	}
	if writable < 2_000 {
		t.Errorf("only %d of the 4000 drawn trees are written as they are, too few to hold oracleBlocks to the reader", writable)
	}
	for at, live := range oracleNetLives() {
		require(fmt.Sprintf("net %d", at), live)
		for step, upload := range oracleNetSteps(oracleNetUpload{root: live}, 'x') {
			require(fmt.Sprintf("net %d step %d", at, step), upload.root)
		}
	}
	for _, tokens := range oracleLives(3) {
		var paragraphs, rows strings.Builder
		rows.WriteString("| k | v |\n|---|---|\n")
		for _, token := range tokens {
			word := oracleWords[token]
			fmt.Fprintf(&paragraphs, "%s.\n\n", word)
			fmt.Fprintf(&rows, "| %s | %s |\n", strings.ToLower(word[:1]), word)
		}
		requireRead(t, string(tokens), oracleTokens(tokens, false), paragraphs.String())
		requireRead(t, string(tokens), oracleTokens(tokens, true), rows.String())
	}
}

func TestTheRandomDocumentsOfTheReadingsAreTheReadersBlocks(t *testing.T) {
	t.Parallel()
	for seed := range uint64(2_000) {
		live, upload := shortcutRandomTexts(seed)
		for _, blocks := range [][]string{live, upload} {
			requireRead(t, fmt.Sprintf("seed %d", seed), shortcutDocument(blocks), strings.Join(blocks, "\n\n")+"\n")
		}
	}
}

'''+most+'\n'+orc
open(P+B,'w').write(s)
imp(B,'maps','math/rand/v2','regexp')

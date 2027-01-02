import sys; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
D='drawn_blocks_test.go'; G='alignment_generated_test.go'
s=open(P+D).read(); a=s.index('func uploadedBlocks('); tail=s[a:]; open(P+D,'w').write(s[:a].rstrip()+'\n')
tail=tail.replace('''			node.Attrs.Block = values
''','''			node.Attrs.Block = values
			if strings.HasPrefix(node.ID(), alignGenUnnamed) {
				node.SetID("")
			}
''')
ed(G,('const alignGenUnnamed = "unnamed-"\n','const alignGenUnnamed = "unnamed-"\n\n'+tail),
('''	upload := uploadedBlocks(edited)
	alignRefWalk(upload, func(node *Node) {
		if strings.HasPrefix(node.ID(), alignGenUnnamed) {
			node.SetID("")
		}
	})
	return edited, origins, edits, upload
''','''	return edited, origins, edits, uploadedBlocks(edited)
'''),
('	drawn := [][]string{{"A", "B", "C"}[:columns]}\n','	drawn := [][]string{[]string{"A", "B", "C"}[:columns]}\n'),
('''	align := func(draw alignGenDrawn, upload string) {
		next, err := parseUnstamped(upload, NewWriteBudget())
		if err != nil {
			t.Fatalf("seed %d: parse the upload: %v\\n%s", draw.seed, err, upload)
		}
		alignGenTallyCapped(tally, alignForTest(StripAnchorMarks(draw.live), next, writtenBlockIDs(next), alignBudget), "the code's budget")
''','''	align := func(draw alignGenDrawn, upload *Node) {
		alignGenTallyCapped(tally, alignForTest(StripAnchorMarks(draw.live), upload, writtenBlockIDs(upload), alignBudget), "the code's budget")
'''),
('		align(draw, draw.markdown)\n		_, _, _, upload := draw.edit(t)\n','		align(draw, draw.written)\n		_, _, _, upload := draw.edit()\n'),
('live: draw.live, liveMarkdown: draw.markdown, tally: tally}\n			check.upload(draw.markdown, nil,','live: draw.live, liveWritten: draw.written, tally: tally}\n			check.upload(draw.written, nil,'),
('edited, origins, edits, upload := draw.edit(t)','edited, origins, edits, upload := draw.edit()'),
# classes test
('''		name, live string
		upload     func(rendered string) string
		exception  bool
		objects    []any
		pageIDs    []string
		classes    []string
''','''		name, live, upload string
		exception          bool
		objects            []any
		pageIDs            []string
		classes            []string
'''),
('''			name:   "a document with marks no markdown writes, uploaded again",
			live:   "Plain words stand here.\\n\\n- item one here\\n- item two here\\n\\n:::plan_task{#t1}\\nStatus: open.\\n\\nDo the thing now.\\n:::\\n",
			upload: func(rendered string) string { return rendered },
''','''			name: "a document with marks no markdown writes, uploaded again",
			live: "Plain words stand here.\\n\\n- item one here\\n- item two here\\n\\n:::plan_task{#t1}\\nStatus: open.\\n\\nDo the thing now.\\n:::\\n",
'''),
('''			upload: func(string) string {
				return ":::ask{#a1 urgency=\\"med\\" multiple=\\"false\\" state=\\"open\\"}\\nWhich option now?\\n\\n- Opt A: first\\n- Opt B: second\\n:::\\n"
			},
''','''			upload: ":::ask{#a1 urgency=\\"med\\" multiple=\\"false\\" state=\\"open\\"}\\nWhich option now?\\n\\n- Opt A: first\\n- Opt B: second\\n:::\\n",
'''),
('''			upload: func(string) string {
				return ":::callout{}\\nBody words.\\n:::\\n\\n:::callout{#k}\\nOther words.\\n:::\\n"
			},
''','''			upload: ":::callout{}\\nBody words.\\n:::\\n\\n:::callout{#k}\\nOther words.\\n:::\\n",
'''),
('''			name:   "paragraphs of one text holding object- and list-valued attributes, equal and not",
			live:   strings.Repeat("Same.\\n\\n", 16),
			upload: func(rendered string) string { return rendered },
''','''			name: "paragraphs of one text holding object- and list-valued attributes, equal and not",
			live: strings.Repeat("Same.\\n\\n", 16),
'''),
('''			name:   "paragraphs of one text holding the integers and bytes a read from Yjs makes, equal and not",
			live:   strings.Repeat("Same.\\n\\n", 12),
			upload: func(rendered string) string { return rendered },
''','''			name: "paragraphs of one text holding the integers and bytes a read from Yjs makes, equal and not",
			live: strings.Repeat("Same.\\n\\n", 12),
'''),
('			upload:  func(rendered string) string { return rendered },\n',''),
('''			tree, err := Parse(row.live)
			if err != nil {
				t.Fatal(err)
			}
			(&alignGen''','''			tree := recorded(t, row.live)
			(&alignGen'''),
('''			rendered, err := Render(live)
			if err != nil {
				t.Fatal(err)
			}
			next, err := parseUnstamped(row.upload(rendered), NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
''','''			next := uploadedBlocks(live)
			if row.upload != "" {
				next = recordedWithoutIDs(t, row.upload)
			}
'''),
# check
('''	t            *testing.T
	seed         uint64
	live         *Node
	liveMarkdown string
	tally        map[string]int
''','''	t                 *testing.T
	seed              uint64
	live, liveWritten *Node
	tally             map[string]int
'''),
('func (c alignGenCheck) upload(upload string, edits','func (c alignGenCheck) upload(next *Node, edits'),
('''	next, err := parseUnstamped(upload, NewWriteBudget())
	if err != nil {
		t.Fatalf("seed %d: parse the upload: %v\\n%s", c.seed, err, upload)
	}
	written := writtenBlockIDs(next)
	ref := newAlignRef(compared, next, written)
	full''','''	written := writtenBlockIDs(next)
	ref := newAlignRef(compared, next, written)
	full'''),
('the upload parses to other blocks than the tree it was rendered from, so','the upload holds other blocks than the tree it was made from, so'),
('edits %v\\nlive markdown:\\n%s\\nuploaded markdown:\\n%s", c.seed, edits, c.liveMarkdown, upload)','edits %v\\nlive blocks:\\n%s\\nuploaded blocks:\\n%s", c.seed, edits, described(c.liveWritten), described(next))'),
('budget.amount, upload, edits, written, fail)','budget.amount, next, edits, written, fail)'),
('budget int, upload string, edits []alignGenEdit, written','budget int, upload *Node, edits []alignGenEdit, written'),
('''	var result *Node
	var stands map[*Node]*Node
	if budget == alignBudget {
		parsed, aligned, _, err := ParseWritten(upload, c.live)
		if err != nil {
			fail("parse", "ParseWritten refused the upload: %v", err)
			return
		}
		result = asUploadedCopy(parsed)
		if stands, err = aligned.In(c.live, result); err != nil {
			fail("parse", "the parse's stand-ins in a copy of its tree: %v", err)
			return
		}
	} else {
		parsed, err := parseUnstamped(upload, NewWriteBudget())
		if err != nil {
			fail("parse", "parse the upload: %v", err)
			return
		}
		aligned, err := carryBlockIDsWithin(parsed, c.live, writtenBlockIDs(parsed), budget)
		if err == nil {
			EnsureBlockIDs(parsed)
			stands, err = aligned.In(c.live, parsed)
		}
		if err != nil {
			fail("parse", "the carry within the budget: %v", err)
			return
		}
		result = parsed
	}
''','''	result := cloneNode(upload)
	aligned := matched(c.t, result, c.live, budget)
	EnsureBlockIDs(result)
	if budget == alignBudget {
		result = asUploadedCopy(result)
	}
	stands, err := aligned.In(c.live, result)
	if err != nil {
		fail("match", "the match's stand-ins: %v", err)
		return
	}
'''),
('"the parse holds %d blocks, parseUnstamped %d"','"the match left %d blocks of the %d uploaded"'),
('"the parse and parseUnstamped disagree at %s"','"the matched upload and the upload disagree at %s"'),
('oracleIDInput(c.liveMarkdown, upload,','oracleIDInput(c.liveWritten, upload,'),
('oracleStands(c.liveMarkdown, upload,','oracleStands(c.liveWritten, upload,'),
('"the parse carries %d live ids','"the match carries %d live ids'),
('"the parse\'s stand-ins %s','"the match\'s stand-ins %s'),
)
unimp(G,'regexp'); imp(G,'strconv')
# oracle
O='alignment_oracle_test.go'
s=open(P+O).read()
a=s.index('func oracleJudge('); b=s.index('	stands, err := aligned.In(live, next)\n',a)
s=s[:a]+'''func oracleJudge(live, upload *Node, budget int, plant func(*alignedUpload)) ([]oracleFinding, oracleSets, *oracleTree, *oracleTree, error) {
	live, next := cloneNode(live), cloneNode(upload)
	EnsureBlockIDs(live)
	aligned, err := matchedWithin(next, live, budget)
	if err != nil {
		return nil, oracleSets{}, nil, nil, fmt.Errorf("match the upload: %w", err)
	}
	EnsureBlockIDs(next)
'''+s[b:]
open(P+O,'w').write(s)
ed(O,('fmt.Errorf("the parse\'s stand-ins: %w", err)','fmt.Errorf("the match\'s stand-ins: %w", err)'),
('		budgetFindings, err := oracleBudgetFindings(liveText, uploadText, live, liveTree, blocks, plant)\n		if err != nil {\n			return nil, oracleSets{}, nil, nil, err\n		}\n		findings = append(findings, budgetFindings...)\n',
 '		findings = append(findings, oracleBudgetFindings(live, upload, liveTree, blocks, plant)...)\n'),
('live: liveText, upload: uploadText,','live: live, upload: upload,',5),
('	check, class string\n	live, upload string\n	at, detail   string\n','	check, class string\n	live, upload *Node\n	at, detail   string\n'),
('''func oracleBudgetFindings(liveText, uploadText string, live *Node, liveTree *oracleTree, blocks int, plant func(*alignedUpload)) ([]oracleFinding, error) {
	compared := asReadBack(live)
	parsed, err := parseUnstamped(uploadText, NewWriteBudget())
	if err != nil {
		return nil, fmt.Errorf("parse the upload: %w", err)
	}
	next := asReadBack(parsed)
''','''func oracleBudgetFindings(live, upload *Node, liveTree *oracleTree, blocks int, plant func(*alignedUpload)) []oracleFinding {
	compared, next := StripAnchorMarks(live), StripAnchorMarks(upload)
'''),
('			live: live, upload: upload, detail: failure, blocks: blocks,\n		})\n	}\n	return findings, nil\n','			live: live, upload: upload, detail: failure, blocks: blocks,\n		})\n	}\n	return findings\n'),
('func oracleStands(liveText, uploadText string, stands','func oracleStands(live, upload *Node, stands'),
('	liveTree, nextTree, sets, fits := oracleReadTexts(liveText, uploadText)\n','	liveTree, nextTree, sets, fits := oracleReadTrees(live, upload)\n'),
('names a block the texts do not hold','names a block the documents do not hold'),
('''func oracleReadTexts(liveText, uploadText string) (liveTree, nextTree *oracleTree, sets oracleSets, fits bool) {
	live, err := Parse(liveText)
	if err != nil {
		return nil, nil, oracleSets{}, false
	}
	next, err := Parse(uploadText)
	if err != nil {
		return nil, nil, oracleSets{}, false
	}
''','''func oracleReadTrees(live, next *Node) (liveTree, nextTree *oracleTree, sets oracleSets, fits bool) {
'''),
('''func oracleIDs(liveText, uploadText string, carried map[string]string, alignment *alignedUpload) (failure string, fits bool) {
	input, fits := oracleIDInput(liveText, uploadText,''','''func oracleIDs(live, upload *Node, carried map[string]string, alignment *alignedUpload) (failure string, fits bool) {
	input, fits := oracleIDInput(live, upload,'''),
('		oracleCalibrate(t, row.name, row.live, row.upload, row.at, row.keep)\n','		oracleCalibrate(t, row.name, recordedWithoutIDs(t, row.live), recordedWithoutIDs(t, row.upload), row.at, row.keep)\n'),
('''func oracleCalibrateRow(t *testing.T, name, liveText, uploadText string, stands map[string]string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		live, err := Parse(liveText)
		if err != nil {
			t.Fatal(err)
		}
		next, err := Parse(uploadText)
		if err != nil {
			t.Fatal(err)
		}
''','''func oracleCalibrateRow(t *testing.T, name, liveText, uploadText string, stands map[string]string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		live, next := recordedWithoutIDs(t, liveText), recordedWithoutIDs(t, uploadText)
'''),
('''	read := func(liveText, uploadText string, unpruned bool) (oracleSets, bool) {
		live, err := Parse(liveText)
		if err != nil {
			return oracleSets{}, false
		}
		next, err := Parse(uploadText)
		if err != nil {
			return oracleSets{}, false
		}
''','''	read := func(live, next *Node, unpruned bool) (oracleSets, bool) {
'''),
('	check := func(name, liveText, uploadText string) {\n		unpruned, fits := read(liveText, uploadText, true)\n','	check := func(name string, live, next *Node) {\n		unpruned, fits := read(live, next, true)\n'),
('		pruned, _ := read(liveText, uploadText, false)\n','		pruned, _ := read(live, next, false)\n'),
('		check(row.name, row.live, row.upload)\n','		check(row.name, recordedWithoutIDs(t, row.live), recordedWithoutIDs(t, row.upload))\n'),
('''		tree, err := Parse(g.document())
		if err != nil {
			continue
		}
		EnsureBlockIDs(tree)
		liveText, err := Render(tree)
		if err != nil {
			continue
		}
		edited := cloneNode(tree)
		g.edit(edited)
		uploadText, err := Render(edited)
		if err != nil {
			continue
		}
		check(fmt.Sprintf("seed %d", seed), liveText, uploadText)
''','''		tree := g.document()
		EnsureBlockIDs(tree)
		edited := cloneNode(tree)
		g.edit(edited)
		check(fmt.Sprintf("seed %d", seed), uploadedBlocks(tree), uploadedBlocks(edited))
'''),
('''			live := alignCostTree(t, row.live, nil)
			next, err := parseUnstamped(row.upload, NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
			alignment''','''			live, next := alignCostTree(recordedWithoutIDs(t, row.live), nil), recordedWithoutIDs(t, row.upload)
			alignment'''),
('oracleStands(row.live, row.upload, stands, asked, nil)','oracleStands(live, next, stands, asked, nil)'),
('the oracle does not read the two texts','the oracle does not read the two documents'),
('func oracleCalibrate(t *testing.T, name, liveText, uploadText, at string, keep bool) {\n	t.Helper()\n	_, sets, live, next, err := oracleJudge(liveText, uploadText, alignBudget, nil)\n',
 'func oracleCalibrate(t *testing.T, name string, held, upload *Node, at string, keep bool) {\n	t.Helper()\n	_, sets, live, next, err := oracleJudge(held, upload, alignBudget, nil)\n'),
('	held, stand, _ := strings.Cut(at, "=")\n	i, heldOK := live.byPath[held]\n','	from, stand, _ := strings.Cut(at, "=")\n	i, heldOK := live.byPath[from]\n'),
('	findings, _, _, _, err := oracleJudge(alignRowsAcrossRulesLive, alignRowsAcrossRulesUpload, alignBudget, nil)\n','	live, next := recordedWithoutIDs(t, alignRowsAcrossRulesLive), recordedWithoutIDs(t, alignRowsAcrossRulesUpload)\n	findings, _, _, _, err := oracleJudge(live, next, alignBudget, nil)\n'),
('''	live := alignCostTree(t, alignRowsAcrossRulesLive, nil)
	next, err := parseUnstamped(alignRowsAcrossRulesUpload, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
''','''	live = alignCostTree(live, nil)
'''),
('	liveText, uploadText := oracleText([]byte("SaSb"), false), oracleText([]byte("SbSa"), false)\n','	live, upload := oracleTokens([]byte("SaSb"), false), oracleTokens([]byte("SbSa"), false)\n'),
('oracleJudge(liveText, uploadText, alignBudget, plant)','oracleJudge(live, upload, alignBudget, plant)'),
('''		live, upload string
		history      oracleStep
		table        bool
''','''		live, upload *Node
		history      oracleStep
		table        bool
'''),
('t.Errorf("live %q, upload %q: %v", job.live, job.upload, err)','t.Errorf("live blocks:\\n%s\\nuploaded blocks:\\n%s\\n%v", described(job.live), described(job.upload), err)',2),
('t.Errorf("live %q, upload %q: %s", job.live, job.upload, historyErr)','t.Errorf("live blocks:\\n%s\\nuploaded blocks:\\n%s\\n%s", described(job.live), described(job.upload), historyErr)'),
('''					if failure, err := certainPlacesAgreeOnTexts(job.live, job.upload); err != nil {
						t.Errorf("live blocks:\\n%s\\nuploaded blocks:\\n%s\\n%v", described(job.live), described(job.upload), err)
					} else if failure != "" {
''','''					if failure := certainPlacesAgreeOnTrees(job.live, job.upload); failure != "" {
'''),
('t.Logf("  live %q, upload %q, stand-in %s: %s", finding.live, finding.upload, finding.at, finding.detail)','t.Logf("  live blocks:\\n%s\\nuploaded blocks:\\n%s\\nstand-in %s: %s", described(finding.live), described(finding.upload), finding.at, finding.detail)'),
('jobs <- job{live: oracleText(tokens, table), upload: oracleText(upload.tokens, table), history','jobs <- job{live: oracleTokens(tokens, table), upload: oracleTokens(upload.tokens, table), history'),
('				liveText, ok := oracleNetText(live)\n','				liveTree, ok := oracleBlocks(live.children)\n'),
('				seen := map[string]bool{liveText: true}\n','				seen := map[string]bool{described(synthDoc(liveTree...)): true}\n'),
('''						text, ok := oracleNetText(upload.root)
						if !ok || seen[text] {
							continue
						}
						seen[text] = true
						jobs <- job{live: liveText, upload: text, history''','''						blocks, ok := oracleBlocks(upload.root.children)
						uploaded := synthDoc(blocks...)
						if !ok || seen[described(uploaded)] {
							continue
						}
						seen[described(uploaded)] = true
						jobs <- job{live: synthDoc(liveTree...), upload: uploaded, history'''),
('					jobs <- job{live: live, upload: upload}\n','					jobs <- job{live: live, upload: upload}\n'),
)
s=open(P+O).read()
a=s.index('func oracleText('); b=s.index('\n}\n',a)+3
s=s[:a]+'''func oracleTokens(tokens []byte, inRows bool) *Node {
	rows := [][]string{{"k", "v"}}
	var paragraphs []*Node
	for _, token := range tokens {
		word := oracleWords[token]
		rows = append(rows, []string{strings.ToLower(word[:1]), word})
		paragraphs = append(paragraphs, paragraph(word+"."))
	}
	if inRows {
		return synthDoc(table(rows...))
	}
	return synthDoc(paragraphs...)
}
'''+s[b:]
a=s.index('func oracleNetText('); b=s.index('\n}\n',a)+4; net=s[a:b]; s=s[:a]+s[b:]
a=s.index('func oracleRender('); b=s.index('\n}\n',a)+3; render=s[a:b]
s=s[:a]+'''func oracleBlocks(drawn []*oracleDrawn) (blocks []*Node, writable bool) {
	for at, block := range drawn {
		switch block.kind {
		case 'p':
			blocks = append(blocks, paragraph(oracleWords[block.token]+"."))
		case 'q':
			children, written := oracleBlocks(block.children)
			if !written || len(children) == 0 {
				return nil, false
			}
			blocks = append(blocks, blockquote(children...))
		case 't':
			var rows [][]string
			for _, row := range block.children {
				var cells []string
				for _, cell := range row.children {
					cells = append(cells, oracleWords[cell.children[0].token])
				}
				rows = append(rows, cells)
			}
			if len(rows) < 2 {
				return nil, false
			}
			blocks = append(blocks, table(rows...))
		case 'l':
			if len(block.children) == 0 || at > 0 && drawn[at-1].kind == 'l' {
				return nil, false
			}
			loose := len(block.children) > 1
			var items [][]*Node
			for _, item := range block.children {
				children, written := oracleBlocks(item.children)
				if !written || len(children) == 0 || children[0].Type != "paragraph" {
					return nil, false
				}
				loose = loose || len(children) > 1
				items = append(items, children)
			}
			blocks = append(blocks, bulletListAsRead(loose, items...))
		}
	}
	return blocks, true
}
'''+s[b:]
a=s.index('func oracleSameShape('); b=s.index('\n}\n',a)+3; shape=s[a:b]; s=s[:a].rstrip()+'\n'+s[b:]
a=s.index('func oracleDrawnPair('); b=s.index('\n}\n',a)+3
s=s[:a]+'''func oracleDrawnPair(random *rand.Rand) (live, next *Node, writable bool) {
	root, upload := oracleDrawnTrees(random)
	liveBlocks, liveWritable := oracleBlocks(root.children)
	nextBlocks, nextWritable := oracleBlocks(upload.children)
	live, next = synthDoc(liveBlocks...), synthDoc(nextBlocks...)
	return live, next, liveWritable && nextWritable && !live.Equal(next)
}

func oracleDrawnTrees(random *rand.Rand) (root, upload *oracleDrawn) {
	budget := 8
	root = &oracleDrawn{kind: 'q'}
	for budget > 0 && len(root.children) < 4 {
		root.children = append(root.children, oracleDraw(random, 0, &budget))
	}
	upload = oracleCopy(root)
	for range 2 {
		oracleDrawnStep(random, upload)
	}
	return root, upload
}
'''+s[b:]
open(P+O,'w').write(s)
open('/legion/scratch/tmp/own-rules/moved-oracle.go','w').write(net+'\n'+render+'\n'+shape)
C='carry_block_ids_test.go'
setfunc(C,'matched','''func matched(t testing.TB, next, live *Node, budget int) *StandIns {
	t.Helper()
	stands, err := matchedWithin(next, live, budget)
	if err != nil {
		t.Fatal(err)
	}
	return stands
}

func matchedWithin(next, live *Node, budget int) (*StandIns, error) {
	if live == nil {
		return nil, nil
	}
	comparedLive, liveOf, err := matchedAs(live)
	if err != nil {
		return nil, err
	}
	comparedNext, nextOf, err := matchedAs(next)
	if err != nil {
		return nil, err
	}
'''+func(C,'matched').split('	comparedNext, nextOf := matchedAs(t, next)\n')[1].replace('	return stands\n','	return stands, nil\n'))
setfunc(C,'matchedAs','''func matchedAs(tree *Node) (*Node, func(*Node) *Node, error) {
	compared := StripAnchorMarks(tree)
	twins, err := twinBlocks(compared, tree)
	return compared, func(block *Node) *Node { return twins[block] }, err
}
''')

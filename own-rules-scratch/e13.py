import sys; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
open(P+'drawn_blocks_test.go','w').write('''package pmdoc

func heading(level int, text string) *Node {
	node := &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{ID: Some(""), Level: Some(float64(level))}}}
	if text != "" {
		node.Children = []*Node{{Type: "text", Text: text}}
	}
	return node
}

func blockquote(children ...*Node) *Node { return &Node{Type: "blockquote", Children: children} }

func codeBlock(language, text string) *Node {
	return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some(language)}}, Children: []*Node{{Type: "text", Text: text}}}
}

func linkedParagraph(before, text, href, title, after string) *Node {
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: Some(title)}}}
	return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: before}, {Type: "text", Text: text, Marks: []Mark{link}}, {Type: "text", Text: after}}}
}

func table(rows ...[]string) *Node {
	drawn := &Node{Type: "table"}
	for at, texts := range rows {
		row, cell := &Node{Type: "table_row"}, "table_cell"
		if at == 0 {
			row.Type, cell = "table_header_row", "table_header"
		}
		for _, text := range texts {
			row.Children = append(row.Children, &Node{
				Type:     cell,
				Attrs:    Attrs{Core: TableCellAttrs{Colspan: Some(1.0), Rowspan: Some(1.0), Colwidth: Null[[]float64](), Alignment: Null[string]()}},
				Children: []*Node{paragraph(text)},
			})
		}
		drawn.Children = append(drawn.Children, row)
	}
	if len(rows) == 1 {
		drawn.Children = append(drawn.Children, &Node{Type: "table_row"})
	}
	return drawn
}

func bulletListAsRead(loose bool, items ...[]*Node) *Node {
	list := bulletList(false)
	for _, children := range items {
		list.Children = append(list.Children, listItem(false, children...))
	}
	setSpreadAsRead(list, loose)
	return list
}

func orderedListAsRead(loose bool, items ...[]*Node) *Node {
	list := bulletListAsRead(loose, items...)
	list.Type, list.Attrs = "ordered_list", Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(listSpread(list).Value())}}
	return list
}

func setSpreadAsRead(list *Node, loose bool) {
	spread := loose
	for _, item := range list.Children {
		itemSpread := loose && len(item.Children) > 1
		setListSpread(item, Some(itemSpread))
		spread = spread && !itemSpread
	}
	setListSpread(list, Some(spread))
}

func drawnTyped(name, id string, attributes BlockValues, children ...*Node) *Node {
	typ, _ := typedBlock(name)
	values := defaultAttributes(typ)
	for attribute, value := range attributes {
		values[attribute] = value
	}
	block := &Node{Type: name, Attrs: Attrs{Block: values}, Children: children}
	block.SetID(id)
	return block
}

func joinedAsRead(blocks []*Node) []*Node {
	var joined []*Node
	for _, block := range blocks {
		if last := len(joined) - 1; last >= 0 && isList(block) && joined[last].Type == block.Type {
			joined[last].Children = append(joined[last].Children, block.Children...)
			setSpreadAsRead(joined[last], true)
			continue
		}
		joined = append(joined, block)
	}
	return joined
}

func uploadedBlocks(tree *Node) *Node {
	read := StripAnchorMarks(tree)
	Walk(read, func(node *Node) bool {
		node.Attrs.carried = nil
		for at := range node.Marks {
			node.Marks[at].Attrs.carried = nil
		}
		typ, typed := typedBlock(node.Type)
		switch {
		case typed:
			values := defaultAttributes(typ)
			for _, attribute := range typ.Attributes {
				if value, held := node.Attrs.Block[attribute.Name]; held && value != nil && attribute.InMarkdown() {
					values[attribute.Name] = value
				}
			}
			node.Attrs.Block = values
		case isList(node):
			setSpreadAsRead(node, writtenLoose(node))
			fallthrough
		default:
			node.SetID("")
		}
		return true
	})
	return read
}

func writtenLoose(list *Node) bool {
	if len(list.Children) > 1 && listSpread(list).Value() {
		return true
	}
	for _, item := range list.Children {
		for at := 1; at < len(item.Children); at++ {
			if listSpread(item).Value() || item.Children[at].Type == "paragraph" {
				return true
			}
		}
	}
	return false
}
''')
G='alignment_generated_test.go'
setfunc(G,'(g *alignGen) document','''func (g *alignGen) document() *Node {
	g.budget = min(g.budget, 40)
	var blocks []*Node
	for g.budget > 0 {
		if block := g.block(0); block.Type != "hr" || len(blocks) > 0 {
			blocks = append(blocks, block)
		}
	}
	return synthDoc(joinedAsRead(blocks)...)
}
''') if False else None
def meth(f,name,new):
    s=open(P+f).read(); a=s.index(f'func (g *alignGen) {name}('); b=s.index('\n}\n',a)+3
    open(P+f,'w').write(s[:a]+new+s[b:])
meth(G,'document','''func (g *alignGen) document() *Node {
	g.budget = min(g.budget, 40)
	var blocks []*Node
	for g.budget > 0 {
		if block := g.block(0); block.Type != "hr" || len(blocks) > 0 {
			blocks = append(blocks, block)
		}
	}
	return synthDoc(joinedAsRead(blocks)...)
}
''')
ed(G,('func (g *alignGen) block(depth int) string {','func (g *alignGen) block(depth int) *Node {'),
('			return "## Notes"\n','			return heading(2, "Notes")\n'),
('		return fmt.Sprintf("%s Section %d", strings.Repeat("#", 2+g.rng.IntN(2)), g.unique())\n','		return heading(2+g.rng.IntN(2), fmt.Sprintf("Section %d", g.unique()))\n'),
('		g.budget--\n		return "---"\n','		g.budget--\n		return rule()\n'),
('			return "> " + g.line() + "\\n>\\n> " + g.line()\n','			return blockquote(g.line(), g.line())\n'),
('		return "> " + g.line()\n','		return blockquote(g.line())\n'),
('func (g *alignGen) line() string {','func (g *alignGen) line() *Node {'),
('		return "TBD."\n','		return paragraph("TBD.")\n'),
('		return "Status: open."\n','		return paragraph("Status: open.")\n'),
('		return "Same words here."\n','		return paragraph("Same words here.")\n'),
('		return fmt.Sprintf("See [note %d](https://notes.example/%d \\"Note %d\\") before the change.", n, n, n)\n',
 '		return linkedParagraph("See ", fmt.Sprintf("note %d", n), fmt.Sprintf("https://notes.example/%d", n), fmt.Sprintf("Note %d", n), " before the change.")\n'),
('		return fmt.Sprintf("Unique words %d stand here.", g.unique())\n','		return g.uniqueParagraph()\n'),
('func (g *alignGen) paragraph() string {\n	g.budget--\n	return g.line()\n}\n','func (g *alignGen) uniqueParagraph() *Node {\n	return paragraph(fmt.Sprintf("Unique words %d stand here.", g.unique()))\n}\n\nfunc (g *alignGen) count() *Node {\n	return paragraph(alignGenCounts[g.rng.IntN(len(alignGenCounts))])\n}\n\nfunc (g *alignGen) paragraph() *Node {\n	g.budget--\n	return g.line()\n}\n'),
)
meth(G,'list','''func (g *alignGen) list(depth int, ordered bool) *Node {
	if !ordered && g.rng.IntN(3) == 0 {
		g.budget -= 5
		return bulletListAsRead(false, []*Node{paragraph("TBD")}, []*Node{paragraph("Same words here.")})
	}
	var items [][]*Node
	if !ordered && g.rng.IntN(4) == 0 {
		g.budget--
		for range 2 + g.rng.IntN(2) {
			g.budget -= 3
			items = append(items, []*Node{g.count(), g.count()})
		}
		return bulletListAsRead(true, items...)
	}
	g.budget--
	loose := false
	for range 2 + g.rng.IntN(3) {
		g.budget -= 2
		if ordered {
			items = append(items, []*Node{g.line()})
			continue
		}
		item := []*Node{g.line()}
		switch roll := g.rng.IntN(5); {
		case roll == 0 && depth < 2:
			g.budget -= 5
			sub, serial := paragraph("TBD"), g.unique()
			if serial%2 == 0 {
				sub = cloneNode(item[0])
			}
			item = append(item, bulletListAsRead(false, []*Node{paragraph(fmt.Sprintf("Sub item %d", serial))}, []*Node{sub}))
		case roll == 1:
			g.budget--
			item, loose = append(item, g.line()), true
		}
		items = append(items, item)
	}
	if ordered {
		return orderedListAsRead(false, items...)
	}
	return bulletListAsRead(loose, items...)
}
''')
ed(G,('func (g *alignGen) code() string {','func (g *alignGen) code() *Node {'),
('	return "```" + alignGenLanguages[g.rng.IntN(len(alignGenLanguages))] + "\\n" + body + "\\n```"\n','	return codeBlock(alignGenLanguages[g.rng.IntN(len(alignGenLanguages))], body)\n'),
('func (g *alignGen) table() string {','func (g *alignGen) table() *Node {'),
('	rows := []string{"| Name | Value |", "| --- | --- |"}\n','	rows := [][]string{{"Name", "Value"}}\n'),
('			rows = append(rows, "| TBD | TBD |")\n','			rows = append(rows, []string{"TBD", "TBD"})\n'),
('		rows = append(rows, fmt.Sprintf("| row %d | value %d |", n, n))\n	}\n	return strings.Join(rows, "\\n")\n','		rows = append(rows, []string{fmt.Sprintf("row %d", n), fmt.Sprintf("value %d", n)})\n	}\n	return table(rows...)\n'),
('func (g *alignGen) countTable(rows int) string {','func (g *alignGen) countTable(rows int) *Node {'),
('	header := []string{"A", "B", "C"}[:columns]\n	lines := []string{"| " + strings.Join(header, " | ") + " |", "|" + strings.Repeat(" --- |", columns)}\n','	drawn := [][]string{{"A", "B", "C"}[:columns]}\n'),
('		lines = append(lines, "| "+strings.Join(cells, " | ")+" |")\n	}\n	return strings.Join(lines, "\\n")\n','		drawn = append(drawn, cells)\n	}\n	return table(drawn...)\n'),
('func (g *alignGen) countList(items int) string {\n	var drawn []string\n','func (g *alignGen) countList(items int) *Node {\n	var drawn [][]*Node\n'),
('		drawn = append(drawn, fmt.Sprintf("- %s\\n\\n  Unique words %d stand here.", alignGenCounts[g.rng.IntN(len(alignGenCounts))], g.unique()))\n	}\n	return strings.Join(drawn, "\\n")\n','		drawn = append(drawn, []*Node{g.count(), g.uniqueParagraph()})\n	}\n	return bulletListAsRead(true, drawn...)\n'),
('func (g *alignGen) cappedDocument() string {\n	blocks := []string{fmt.Sprintf("Unique words %d stand here.", g.unique())}\n','func (g *alignGen) cappedDocument() *Node {\n	blocks := []*Node{g.uniqueParagraph()}\n'),
('	blocks = append(blocks, fmt.Sprintf("Unique words %d stand here.", g.unique()))\n	return strings.Join(blocks, "\\n\\n") + "\\n"\n','	blocks = append(blocks, g.uniqueParagraph())\n	return synthDoc(joinedAsRead(blocks)...)\n'),
('func (g *alignGen) callout(depth int) string {\n	g.budget--\n	open := ":::callout{}"\n	if g.rng.IntN(2) == 0 {\n		open = fmt.Sprintf(":::callout{#c%d}", g.unique())\n	}\n	var body []string\n',
 'func (g *alignGen) callout(depth int) *Node {\n	g.budget--\n	id := ""\n	if g.rng.IntN(2) == 0 {\n		id = fmt.Sprintf("c%d", g.unique())\n	}\n	var body []*Node\n'),
('	return open + "\\n" + strings.Join(body, "\\n\\n") + "\\n:::"\n','	return drawnTyped("callout", id, nil, joinedAsRead(body)...)\n'),
('func (g *alignGen) planTask() string {\n	n := g.unique()\n	lines := []string{"Status: open.", fmt.Sprintf("Do thing %d.", n)}\n','func (g *alignGen) planTask() *Node {\n	n := g.unique()\n	lines := []*Node{paragraph("Status: open."), paragraph(fmt.Sprintf("Do thing %d.", n))}\n'),
('		lines = append(lines, "Verify: run the tests.")\n','		lines = append(lines, paragraph("Verify: run the tests."))\n'),
('	return fmt.Sprintf(":::plan_task{#t%d}\\n%s\\n:::", n, strings.Join(lines, "\\n\\n"))\n','	return drawnTyped("plan_task", fmt.Sprintf("t%d", n), nil, lines...)\n'),
('func (g *alignGen) ask() string {','func (g *alignGen) ask() *Node {'),
('	return fmt.Sprintf(":::ask{#a%d urgency=\\"med\\" multiple=\\"false\\" state=\\"open\\"}\\nWhich option %d?\\n\\n- Opt A: first\\n- Opt B: second\\n:::", n, n)\n','	return drawnTyped("ask", fmt.Sprintf("a%d", n), BlockValues{"urgency": "med", "multiple": false, "state": "open"}, paragraph(fmt.Sprintf("Which option %d?", n)),\n		bulletListAsRead(false, []*Node{paragraph("Opt A: first")}, []*Node{paragraph("Opt B: second")}))\n'),
# draws
('	markdown   string\n}\n','	written    *Node\n}\n'),
('''	tree, err := Parse(drawn)
	if err != nil {
		t.Fatalf("seed %d: parse the drawn document: %v\\n%s", seed, err, drawn)
	}
	g.decorate(tree)
	g.objects(tree)
	_, _, live := writeLiveDocument(t, tree)
	rendered, err := Render(live)
	if err != nil {
		t.Fatalf("seed %d: render the live document: %v", seed, err)
	}
	return alignGenDrawn{g: g, seed: seed, cappedDraw: cappedDraw, live: live, markdown: rendered}
''','''	EnsureBlockIDs(drawn)
	g.decorate(drawn)
	g.objects(drawn)
	_, _, live := writeLiveDocument(t, drawn)
	return alignGenDrawn{g: g, seed: seed, cappedDraw: cappedDraw, live: live, written: uploadedBlocks(live)}
'''),
('func (d alignGenDrawn) edit(t *testing.T) (*Node, map[*Node]*Node, []alignGenEdit, string) {\n	t.Helper()\n','func (d alignGenDrawn) edit() (*Node, map[*Node]*Node, []alignGenEdit, *Node) {\n'),
('''	rendered, err := Render(edited)
	if err != nil {
		t.Fatalf("seed %d: render the edited document (%v): %v", d.seed, edits, err)
	}
	return edited, origins, edits, alignGenUnnamed.ReplaceAllString(rendered, "")
''','''	upload := uploadedBlocks(edited)
	alignRefWalk(upload, func(node *Node) {
		if strings.HasPrefix(node.ID(), alignGenUnnamed) {
			node.SetID("")
		}
	})
	return edited, origins, edits, upload
'''),
('var alignGenUnnamed = regexp.MustCompile(`#unnamed-[0-9]+ ?`)\n','const alignGenUnnamed = "unnamed-"\n'),
('fmt.Sprintf("unnamed-%d", g.unique())','alignGenUnnamed+strconv.Itoa(g.unique())',2),
)

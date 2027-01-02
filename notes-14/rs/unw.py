import sys
P='packages/envoy/internal/dispatch/'
def rep(f,pairs):
    s=open(P+f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,s.count(a),a[:90]); s=s.replace(a,b)
    open(P+f,'w').write(s)
rep('pmdoc/pieces.go',[('withUnwritten(doc, writing.Offsets)','withUnwritten(doc, markdown, writing.Offsets)'),
('''	followers := map[*Node]*Node{}
	Walk(doc, func(node *Node) bool {
		if node.Type == "list_item" && opensWithUnwrittenParagraph(node) {
			followers[node.Children[0]] = node.Children[1]
		}
		return true
	})
	return followers
}
''','''	unwritten := map[*Node]*Node{}
	var under func(node, item *Node)
	under = func(node, item *Node) {
		switch {
		case (node.Type == "list_item" || opensWithAParagraph(node.Type)) && opensWithUnwrittenParagraph(node):
			unwritten[node.Children[0]] = node.Children[1]
		case item != nil && IsTypedBlock(node.Type) && holdsOnlyAnEmptyParagraph(node) && !itemWritesOnly(item, node):
			unwritten[node.Children[0]] = node
		}
		switch node.Type {
		case "blockquote":
			item = nil
		case "list_item":
			item = node
		}
		for _, child := range node.Children {
			if !isInlineNodeType(child.Type) {
				under(child, item)
			}
		}
	}
	under(doc, nil)
	return unwritten
}
'''),
('func withUnwritten(doc *Node, offsets []BlockOffset) []BlockOffset {\n	before := map[string]*Node{}\n	for paragraph, follower := range unwrittenParagraphs(doc) {','func withUnwritten(doc *Node, markdown string, offsets []BlockOffset) []BlockOffset {\n	before, inside := map[string]*Node{}, map[string]*Node{}\n	for paragraph, beside := range unwrittenParagraphs(doc) {'),
('		case follower == nil:\n','		case beside == nil:\n'),
('		default:\n			before[follower.ID()] = paragraph\n		}\n	}\n	if len(before) == 0 {','		case len(beside.Children) > 0 && beside.Children[0] == paragraph:\n			inside[beside.ID()] = paragraph\n		default:\n			before[beside.ID()] = paragraph\n		}\n	}\n	if len(before)+len(inside) == 0 {'),
('len(offsets)+len(before))','len(offsets)+len(before)+len(inside))'),
('''		all = append(all, offset)
	}
	return all
''','''		all = append(all, offset)
		if paragraph := inside[offset.ID]; paragraph != nil {
			fence := len(strings.TrimRight(markdown[:offset.To], ":"))
			all = append(all, BlockOffset{ID: paragraph.ID(), Type: paragraph.Type, From: fence, To: fence})
		}
	}
	return all
'''),
])
rep('doctext/gocopy_test.go',[('"- - # a\\n", "> \\n"} {','"- - # a\\n", "> \\n",\n\t\t":::ask{#a1 multiple=\\"false\\" state=\\"open\\" urgency=\\"med\\"}\\n- x\\n:::\\n", "- :::callout{#c1 kind=\\"note\\" title=\\"T\\"}\\n  :::\\n- a\\n\\n  :::callout{#c2 kind=\\"note\\" title=\\"T\\"}\\n  :::\\n",\n\t} {')])

import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
D='drawn_blocks_test.go'; G='alignment_generated_test.go'; B='beside_markdown_test.go'
setfunc(D,'setSpreadAsRead','''func setSpreadAsRead(list *Node, apart bool) {
	setListSpread(list, Some(apart && len(list.Children) > 1))
	for _, item := range list.Children {
		setListSpread(item, Some(holdsASecondParagraph(item)))
	}
}

func holdsASecondParagraph(item *Node) bool {
	for at, child := range item.Children {
		if at > 0 && child.Type == "paragraph" {
			return true
		}
	}
	return false
}
''')
s=open(P+D).read()
s=s.replace('func bulletListAsRead(loose bool,','func bulletListAsRead(apart bool,').replace('	setSpreadAsRead(list, loose)\n','	setSpreadAsRead(list, apart)\n')
s=s.replace('func orderedListAsRead(loose bool,','func orderedListAsRead(apart bool,').replace('	list := bulletListAsRead(loose, items...)\n','	list := bulletListAsRead(apart, items...)\n')
open(P+D,'w').write(s)
ed(D,('			setSpreadAsRead(joined[last], true)\n','			setListSpread(joined[last], Some(true))\n'))
ed(G,('		return bulletListAsRead(true, items...)\n','		return bulletListAsRead(false, items...)\n'),
('	g.budget--\n	loose := false\n	for range 2 + g.rng.IntN(3) {','	g.budget--\n	for range 2 + g.rng.IntN(3) {'),
('			item, loose = append(item, g.line()), true\n','			item = append(item, g.line())\n'),
('	return bulletListAsRead(loose, items...)\n','	return bulletListAsRead(false, items...)\n'),
('	return bulletListAsRead(true, drawn...)\n','	return bulletListAsRead(false, drawn...)\n'),
('			setSpreadAsRead(node, writtenLoose(node))\n			fallthrough\n','''			setListSpread(node, Some(len(node.Children) > 1 && listSpread(node).Value()))
			node.SetID("")
		case node.Type == "list_item":
			setListSpread(node, Some(len(node.Children) > 1 && listSpread(node).Value() || holdsASecondParagraph(node)))
			node.SetID("")
'''))
s=open(P+G).read(); a=s.index('func writtenLoose('); b=s.index('\n}\n',a)+4; s=s[:a]+s[b:]; open(P+G,'w').write(s)
ed('alignment_oracle_test.go',('			loose := len(block.children) > 1\n			var items','			var items'),
('				loose = loose || len(children) > 1\n',''),
('			blocks = append(blocks, bulletListAsRead(loose, items...))\n','''			list := bulletListAsRead(true, items...)
			for _, item := range list.Children {
				setListSpread(item, Some(len(item.Children) > 1))
			}
			blocks = append(blocks, list)
'''))
ed(B,('{"- a\\n\\n  b\\n- c\\n", []*Node{bulletListAsRead(true,','{"- a\\n\\n  b\\n- c\\n", []*Node{bulletListAsRead(false,'),
# tasks of each form
('''	for _, fx := range slices.Concat(loadFixtures(t), loadTaskFormNear(t)) {
		doc, err := Parse(fx.Markdown)
		if taskFormNearRefusesHTML(fx.Name) {
			if !errors.Is(err, ErrBlockHTML) {
				t.Errorf("%s: Parse = %v, want the near fixture's ErrBlockHTML", fx.Name, err)
			}
			continue
		}
''','''	fixtures, near := loadFixtures(t), loadTaskFormNear(t)
	for at, fx := range slices.Concat(fixtures, near) {
		doc, err := Parse(fx.Markdown)
		if at >= len(fixtures) && taskFormNearRefusesHTML(fx.Name) {
			if !errors.Is(err, ErrBlockHTML) {
				t.Errorf("%s: Parse = %v, want the near fixture's ErrBlockHTML", fx.Name, err)
			}
			continue
		}
'''))
# emphasis of walks
ed('walk_test.go',('runs(word, emphasisMark("_"))','runs(word, emphasisMark("*"))'))

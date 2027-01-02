import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
ed('carry_block_ids_test.go',('	next, _ := uploaded(t, markdown, live)\n	before := doc.StateVector()\n','	next, stands := uploaded(t, markdown, live)\n	stands.givePageIDs()\n	before := doc.StateVector()\n'))
setfunc('task_form_test.go','writtenInTextlessTask','''func writtenInTextlessTask(t *testing.T, paragraph *Node) string {
	t.Helper()
	var written strings.Builder
	for _, child := range paragraph.Children {
		if child.Type != "html" {
			t.Fatalf("a textless task holds %s, whose Markdown this test does not know", described(child))
		}
		written.WriteString(attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value())
	}
	return written.String()
}
''')
ed('drawn_blocks_test.go',('func emphasisMark(marker string) Mark {','func emphasisMark() Mark {'),('EmphasisAttrs{Marker: Some(marker)}','EmphasisAttrs{Marker: Some("*")}'))
ed('find_marks_test.go',('emphasisMark("*")','emphasisMark()'))
ed('walk_test.go',('emphasisMark("*")','emphasisMark()'))

import sys; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
F='pointers_hooks_test.go'
ed(F,('''	parse := func(markdown string) *Node {
		t.Helper()
		return recorded(t, markdown)
	}
	claim := func(ref string) *Node {
		return parse(":::claim{#c1 serves=\\"" + ref + "\\"}\\nIt holds.\\n:::\\n")
	}
	task := func(ref string) *Node {
		return parse(":::plan_task{#t2 needs=\\"" + ref + "\\"}\\nDo it.\\n:::\\n")
	}
''','''	claim := func(refs ...string) *Node { return claimServing(refs...) }
	holding := func(typeName, id string, serves any) *Node {
		tree := claimServing()
		block := tree.Children[0]
		block.Type = typeName
		block.SetID(id)
		block.Attrs.Block["serves"] = serves
		return tree
	}
	task := func(ref string) *Node {
		return recorded(t, ":::plan_task{#t2 needs=\\""+ref+"\\"}\\nDo it.\\n:::\\n")
	}
'''),
('tree: parse(":::claim{#c2 serves=\\"" + callout + "\\"}\\nIt holds.\\n:::\\n")','tree: holding("claim", "c2", []string{callout})'),
('prior: parse(":::draft{#c1 serves=\\"" + callout + "\\"}\\nIt holds.\\n:::\\n")','prior: holding("draft", "c1", callout)'),
('prior: parse(":::loose{#c1 serves=\\"" + callout + "\\"}\\nIt holds.\\n:::\\n")','prior: holding("loose", "c1", []string{callout})'),
('tree: claim(requirement + " " + callout)','tree: claim(requirement, callout)'),
('tree: claim(callout + " " + paragraph)','tree: claim(callout, paragraph)'),
)
s=open(P+F).read().replace('	claim := func(refs ...string) *Node { return claimServing(refs...) }\n','	claim := claimServing\n'); open(P+F,'w').write(s)

from ed import *
ed('find_test.go',
 ('	want := recorded(t, "The quick brown fox.\\n")\n	doc.Transact(','	want := recorded(t, "The quick brown fox.\\n")\n	var err error\n	doc.Transact('),
 ('	tree := recorded(t, "one\\n\\ntwo\\n")\n	doc.Transact(','	tree := recorded(t, "one\\n\\ntwo\\n")\n	var err error\n	doc.Transact('),
 ('''				tree := recorded(t, "The quick brown fox\\n")
				doc.Transact(func''','''				tree := recorded(t, "The quick brown fox\\n")
				var err error
				doc.Transact(func'''),
 ('''	frag := state.GetXmlFragment("prosemirror")
	state.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, doc)''','''	frag := state.GetXmlFragment("prosemirror")
	var err error
	state.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, doc)''',1),
 ('		_, err = FindQuote(doc, quote, nil)\n		runtime.ReadMemStats(&after)','		_, err := FindQuote(doc, quote, nil)\n		runtime.ReadMemStats(&after)'),
)
ed('reanchor_test.go',('	err = perCall.TransactE(','	err := perCall.TransactE('))
ed('scattered_replace_bench_test.go',
 ('func scatteredSeed(markdown string) (*crdt.Doc, *crdt.YXmlFragment, error) {\n	tree := recorded(t, markdown)\n','func scatteredSeed(tree *Node) (*crdt.Doc, *crdt.YXmlFragment, error) {\n'),
 ('''func alternatingDocument(blocks int) (*crdt.Doc, *crdt.YXmlFragment, error) {
	return scatteredSeed(strings.Repeat("#\\n\\na\\n\\n", blocks/2))''','''func alternatingDocument(t testing.TB, blocks int) (*crdt.Doc, *crdt.YXmlFragment, error) {
	t.Helper()
	return scatteredSeed(recorded(t, strings.Repeat("#\\n\\na\\n\\n", blocks/2)))'''),
 ('alternatingDocument(2 * runs)','alternatingDocument(t, 2*runs)'),
)

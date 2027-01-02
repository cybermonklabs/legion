from ed import *
ed('image_links_test.go',('tree := uploaded(t, markdown, nil)','tree := recorded(t, markdown)'),
('''	if got := mustRender(t, unlinked); got != want || links != 2 {
		t.Errorf("WithoutImageLinks takes %d links and leaves %q, want 2 and %q", links, got, want)
	}
	if got := mustRender(t, tree); got != markdown {
		t.Errorf("the tree it copies renders %q afterwards, want %q", got, markdown)
	}
''','''	if !unlinked.Equal(recorded(t, want)) || links != 2 {
		t.Errorf("WithoutImageLinks takes %d links and leaves %q, want 2 and the blocks of %q", links, unlinked.Children, want)
	}
	if !tree.Equal(recorded(t, markdown)) {
		t.Errorf("the tree it copies holds %q afterwards, want the blocks of %q", tree.Children, markdown)
	}
'''))
f='scattered_replace_bench_test.go'
ed(f,('''					var old, next string
					bytesReplaced := runs * len("a\\n\\n")
					if shape == "alternating" {
						old, next = strings.Repeat("#\\n\\na\\n\\n", runs), strings.Repeat("a\\n\\n", 2*runs)
					} else {
''','''					var old, next *Node
					bytesReplaced := runs * len("a\\n\\n")
					if shape == "alternating" {
						old, next = alternatingBlocks(2*runs), paragraphsOf(slices.Repeat([]string{"a"}, 2*runs)...)
					} else {
'''),
('scatteredSeed(old)','scatteredSeed(cloneNode(old))'),
('''(old, next string, bytesReplaced int) {
	var before, after strings.Builder
''','''(old, next *Node, bytesReplaced int) {
	old, next = &Node{Type: "doc"}, &Node{Type: "doc"}
'''),
('''		kept := fmt.Sprintf("Kept paragraph %d%s.\\n\\n", i, words)
		fmt.Fprintf(&before, "## Old heading %d%s\\n\\n", i, words)
		before.WriteString(kept)
		written, _ := fmt.Fprintf(&after, "New paragraph %d%s.\\n\\n", i, words)
		bytesReplaced += written
		after.WriteString(kept)
	}
	return before.String(), after.String(), bytesReplaced
''','''		kept, written := fmt.Sprintf("Kept paragraph %d%s.", i, words), fmt.Sprintf("New paragraph %d%s.", i, words)
		old.Children = append(old.Children, heading(2, fmt.Sprintf("Old heading %d%s", i, words)), paragraph(kept))
		next.Children = append(next.Children, paragraph(written), paragraph(kept))
		bytesReplaced += len(written + "\\n\\n")
	}
	EnsureBlockIDs(old)
	EnsureBlockIDs(next)
	return old, next, bytesReplaced
'''),
('''	return scatteredSeed(recorded(t, strings.Repeat("#\\n\\na\\n\\n", blocks/2)))
''','''	return scatteredSeed(alternatingBlocks(blocks))
'''),
('''func alternatingDocument(''','''func alternatingBlocks(blocks int) *Node {
	doc := &Node{Type: "doc"}
	for range blocks / 2 {
		doc.Children = append(doc.Children, heading(1, ""), paragraph("a"))
	}
	EnsureBlockIDs(doc)
	return doc
}

func alternatingDocument('''),
('''t testing.TB, markdown string) ValidDocument {
	t.Helper()
	tree := recorded(t, markdown)
''','''t testing.TB, tree *Node) ValidDocument {
	t.Helper()
'''))

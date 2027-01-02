P='packages/envoy/internal/dispatch/'
def rep(f,pairs):
    s=open(P+f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,s.count(a),a[:90]); s=s.replace(a,b)
    open(P+f,'w').write(s)
rep('pmdoc/pieces.go',[('		addresses += copiedAddress(node)\n','		use, _ := referenceUseOf(node)\n		addresses += len(use.destination) + len(use.title)\n'),
('''func copiedAddress(node ast.Node) int {
	switch link := node.(type) {
	case *ast.Link:
		if link.Reference != nil {
			return len(link.Destination) + len(link.Title)
		}
	case *ast.Image:
		if link.Reference != nil {
			return len(link.Destination) + len(link.Title)
		}
	}
	return 0
}

''',''),
('''	for _, block := range before {
		if isList(block) {
			continue
		}
		if err := validateNode(block, 1); err != nil {
			return PieceWriting{Refused: err}
		}
	}
	if !form.Whole && len(blocks) == 1''','''	if !form.Whole && len(blocks) == 1'''),
('''	lead := form.standInsBefore(before)
''','''	lead, err := form.standInsBefore(before)
	if err != nil {
		return PieceWriting{Refused: err}
	}
'''),
('''func (form PieceForm) standInsBefore(before []*Node) []*Node {
	if form.atDocumentStart() {
		return nil
	}''','''func (form PieceForm) standInsBefore(before []*Node) ([]*Node, error) {
	if form.atDocumentStart() {
		return nil, nil
	}'''),
('''		stand := standInParagraph()
		switch {
		case isList(block):
			item := &Node{Type: "list_item", Attrs: Attrs{Core: tightListItemCore}, Children: []*Node{stand}}
			stand = &Node{Type: block.Type, Attrs: Attrs{Core: block.Attrs.Core}, Children: []*Node{item}}
		case writtenClass(block) == blockEmptyParagraph:
			stand = &Node{Type: "paragraph"}
		}
		stands = append(stands, stand)
	}
	return stands
''','''		stand := standInParagraph()
		if isList(block) {
			item := &Node{Type: "list_item", Attrs: Attrs{Core: tightListItemCore}, Children: []*Node{stand}}
			stand = &Node{Type: block.Type, Attrs: Attrs{Core: block.Attrs.Core}, Children: []*Node{item}}
		} else if err := validateNode(block, 1); err != nil {
			return nil, err
		} else if writtenClass(block) == blockEmptyParagraph {
			stand = &Node{Type: "paragraph"}
		}
		stands = append(stands, stand)
	}
	return stands, nil
''')])
rep('doctext/gocopy_test.go',[('''		for _, block := range read.Source {
			if block.Type == "footnote_definition" && !strings.Contains(row.markdown, "]:") {
				t.Errorf("%s: the places hold the footnote %s, which is not in the piece", row.name, block.Path)
			}
		}
''','''		if alone := readOne(t, doctext.Go(), doctext.Piece{Markdown: row.markdown, Source: row.source, Place: doctext.Inside}); !reflect.DeepEqual(read.Source, alone.Source) {
			t.Errorf("%s: Source is %+v, want that of the piece without footnotes outside it, %+v", row.name, read.Source, alone.Source)
		}
''')])

from ed import *
import re
f='carry_block_ids_test.go'
ed(f,
('"LOAD-1", 25_000)','"LOAD-1", 4_000)'),
# answered ask
('''		parsed, err := Parse("Opening paragraph.\\n\\n" + answered + "\\nClosing paragraph.\\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
''','''		doc, frag, live, markdown := liveMarkdown(t, "Opening paragraph.\\n\\n"+answered+"\\nClosing paragraph.\\n")
'''),
('''want the one it was written with", got)
		}
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
''','''want the one it was written with", got)
		}
'''),
# typed block naming an untyped live block's id
('''		parsed, err := Parse("First paragraph.\\n\\nSecond paragraph.\\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
		held, _ := storedBlockID(live.Children[0])
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
		after, diff := uploadOver(t, doc, frag, live, fmt.Sprintf(":::callout{#%s}\\nA note.\\n:::\\n\\n", held)+markdown)
''','''		const markdown, held = "First paragraph.\\n\\nSecond paragraph.\\n", "first-held"
		parsed := recorded(t, markdown)
		parsed.Children[0].SetID(held)
		doc, frag, live := writeLiveDocument(t, parsed)
		after, diff := uploadOver(t, doc, frag, live, fmt.Sprintf(":::callout{#%s}\\nA note.\\n:::\\n\\n", held)+markdown)
'''),
('''		parsed, err := Parse("Opening paragraph.\\n\\nSame paragraph.\\n\\nMiddle paragraph.\\n\\nSame paragraph.\\n\\nClosing paragraph.\\n")
		if err != nil {
			t.Fatal(err)
		}
		doc, frag, live := writeLiveDocument(t, parsed)
''','''		doc, frag, live, _ := liveMarkdown(t, "Opening paragraph.\\n\\nSame paragraph.\\n\\nMiddle paragraph.\\n\\nSame paragraph.\\n\\nClosing paragraph.\\n")
'''),
('''		parsed, err := Parse("First paragraph.\\n\\nSecond paragraph.\\n\\nThird paragraph.\\n\\nFourth paragraph r0.\\n")
		if err != nil {
			t.Fatal(err)
		}
''','''		const markdown = "First paragraph.\\n\\nSecond paragraph.\\n\\nThird paragraph.\\n\\nFourth paragraph r0.\\n"
		parsed := recorded(t, markdown)
'''),
('''want the repeat %q", id, repeated)
		}
		markdown, err := Render(live)
		if err != nil {
			t.Fatal(err)
		}
''','''want the repeat %q", id, repeated)
		}
'''),
# reference naming the kept list
('''		doc, frag, live, markdown := liveMarkdown(t, listDocument)
		listID := blockIDOfNode(t, live.Children[1])
		reference := "dispatch://LOAD-1/spec#b-" + listID
		cited, diff := uploadOver(t, doc, frag, live, strings.Replace(markdown, "Closing paragraph.", "Closing paragraph. See "+reference+".", 1))
''','''		const listID = "kept-list"
		parsed := recorded(t, listDocument)
		parsed.Children[1].SetID(listID)
		doc, frag, live := writeLiveDocument(t, parsed)
		citing := strings.Replace(listDocument, "Closing paragraph.", "Closing paragraph. See dispatch://LOAD-1/spec#b-"+listID+".", 1)
		cited, diff := uploadOver(t, doc, frag, live, citing)
'''),
('''		citedMarkdown, err := Render(cited)
		if err != nil {
			t.Fatal(err)
		}
		after, diff := uploadOver(t, doc, frag, cited, strings.Replace(citedMarkdown, "Beta item", "Beta item, revised", 1))
''','''		stored := strings.Replace(citing, "Beta item", "Beta item, revised", 1)
		after, diff := uploadOver(t, doc, frag, cited, stored)
'''),
('''		stored, err := Render(after)
		if err != nil {
			t.Fatal(err)
		}
		found :=''','''		found :='''),
('''	parsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc, frag, live := writeLiveDocument(t, parsed)
	rendered, err := Render(live)
	if err != nil {
		t.Fatal(err)
	}
	return doc, frag, live, rendered
''','''	doc, frag, live := writeLiveDocument(t, recorded(t, markdown))
	return doc, frag, live, markdown
'''),
('''	next, err := ParseForWrite(markdown, live)
	if err != nil {
		t.Fatalf("ParseForWrite: %v", err)
	}
	before := doc.StateVector()''','''	next, _ := uploaded(t, markdown, live)
	before := doc.StateVector()'''),
('nameHeadings(parsedDoc(t, "# Plan','nameHeadings(recorded(t, "# Plan'),
# stands test
('''			live, err := Parse(test.live)
			if err != nil {
				t.Fatalf("parse the live document: %v", err)
			}
			for block, path''','''			live := recorded(t, test.live)
			for block, path'''),
('''			next := &Node{Type: "doc"}
			var aligned *StandIns
			if test.noBlocks {
				aligned, err = carryBlockIDs(next, live, nil)
			} else {
				next, aligned, _, err = parseForWriteHolding(test.upload, live, live, true, "", dropLeadingMark, NewWriteBudget())
			}
			if err != nil {
				t.Fatalf("parse the upload: %v", err)
			}
			found, err''','''			next := &Node{Type: "doc"}
			if !test.noBlocks {
				next = recordedWithoutIDs(t, test.upload)
			}
			aligned := matched(t, next, live, alignBudget)
			found, err'''),
('''				t.Fatalf("the parse's stand-ins: %v", err)
			}
			livePaths, nextPaths''','''				t.Fatalf("the match's stand-ins: %v", err)
			}
			livePaths, nextPaths'''),
# pairing
('''		live, err := Parse(document(paragraphs, "Start unique.", "End unique."))
		if err != nil {
			t.Fatal(err)
		}
		next, err := parseUnstamped(document(paragraphs, "End unique.", "Start unique."), NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
''','''		live, next := document(paragraphs, "Start unique.", "End unique."), document(paragraphs, "End unique.", "Start unique.")
		EnsureBlockIDs(live)
'''),
('''	document := func(paragraphs int, first, last string) string {
		var markdown strings.Builder
		markdown.WriteString(first + "\\n\\n")
		for range paragraphs {
			markdown.WriteString("Same paragraph.\\n\\n")
		}
		markdown.WriteString(last + "\\n")
		return markdown.String()
	}
''','''	document := func(paragraphs int, first, last string) *Node {
		texts := slices.Concat([]string{first}, slices.Repeat([]string{"Same paragraph."}, paragraphs), []string{last})
		return paragraphsOf(texts...)
	}
'''),
('''		if _, err := carryBlockIDs(next, live, writtenBlockIDs(next)); err != nil {
			t.Fatal(err)
		}
''','''		matched(t, next, live, alignBudget)
'''),
('''				live, err := Parse(row.live)
				if err != nil {
					t.Fatal(err)
				}
				EnsureBlockIDs(live)
				live.Children''','''				live := recorded(t, row.live)
				live.Children'''),
('''				next, err := parseUnstamped(row.upload, NewWriteBudget())
				if err != nil {
					t.Fatal(err)
				}
				aligned, err := carryBlockIDsWithin(next, live, writtenBlockIDs(next), budget)
				if err != nil {
					t.Fatal(err)
				}
				EnsureBlockIDs(next)
''','''				next := recordedWithoutIDs(t, row.upload)
				aligned := matched(t, next, live, budget)
				EnsureBlockIDs(next)
'''),
('''			parsed, aligned, _, err := ParseWritten(row.upload, live)
			if err != nil {
				t.Fatalf("ParseWritten: %v", err)
			}
			uploaded := asUploadedCopy(parsed)
''','''			parsed, aligned := uploaded(t, row.upload, live)
			uploaded := asUploadedCopy(parsed)
'''),
('''	parsed, aligned, _, err := ParseWritten("Intro words.\\n\\n- item one\\n- item three\\n\\nOutro words.\\n", live)
	if err != nil {
		t.Fatalf("ParseWritten: %v", err)
	}
''','''	parsed, aligned := uploaded(t, "Intro words.\\n\\n- item one\\n- item three\\n\\nOutro words.\\n", live)
'''),
)

import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
F='find_work_hooks_test.go'
ed(F,('''	const paragraphs, most = 4_096, 128 << 10
	var markdown strings.Builder
	for index := range paragraphs {
		fmt.Fprintf(&markdown, "Paragraph %d says **what** it says, and it says it in `some` more words than it would have needed.\\n\\n", index)
	}
	edited := validOf(t, recorded(t, markdown.String())).ForEdits()
''','''	const paragraphs, most = 4_096, 128 << 10
	doc := paragraphsOfMarkedText(paragraphs)
	size := len(TextContent(doc))
	edited := validOf(t, doc).ForEdits()
'''),('beside a text of %d, want at most %d", quote, allocated, markdown.Len(), most)','beside a text of %d, want at most %d", quote, allocated, size, most)'),
('finder := validOf(t, recorded(t, strings.Repeat("x y\\n\\n", paragraphs))).EditQuoteFinder()','''doc := synthDoc()
	for range paragraphs {
		doc.Children = append(doc.Children, paragraph("x y"))
	}
	EnsureBlockIDs(doc)
	finder := validOf(t, doc).EditQuoteFinder()'''))
s=open(P+F).read()
s=s.replace('func TestAnEditFindsItsQuoteWithNoCopyOfTheText(','''func paragraphsOfMarkedText(count int) *Node {
	doc := synthDoc()
	for index := range count {
		doc.Children = append(doc.Children, synthParagraph(joinedRuns("", runs(fmt.Sprintf("Paragraph %d says ", index)), runs("what", strongMark()),
			runs(" it says, and it says it in "), runs("some", codeMark()), runs(" more words than it would have needed."))...))
	}
	EnsureBlockIDs(doc)
	return doc
}

func TestAnEditFindsItsQuoteWithNoCopyOfTheText(''',1)
open(P+F,'w').write(s)
F='frozen_test.go'
ed(F,('''		var markdown strings.Builder
		for range 1 + random.IntN(4) {
			markdown.WriteString("x")
			for range random.IntN(120) {
				markdown.WriteString([]string{"a", "b", " a", "\\u00e9", "\\U0001f600", "**a**"}[random.IntN(6)])
			}
			markdown.WriteString("\\n\\n")
		}
		doc := recorded(t, markdown.String())
''','''		doc := synthDoc()
		for range 1 + random.IntN(4) {
			words := [][]*Node{runs("x")}
			for range random.IntN(120) {
				words = append(words, [][]*Node{runs("a"), runs("b"), runs(" a"), runs("\\u00e9"), runs("\\U0001f600"), runs("a", strongMark())}[random.IntN(6)])
			}
			doc.Children = append(doc.Children, synthParagraph(joinedRuns("", words...)...))
		}
		EnsureBlockIDs(doc)
'''))
if 'strings.' not in open(P+F).read(): unimp(F,'strings')
F='footnotes_test.go'
ed(F,('''		tree := recorded(t, strings.Repeat("`a` b ", pieces/2)+"`end`")
		EnsureBlockIDs(tree)
''','''		tree := paragraphInPieces(pieces)
'''))
s=open(P+F).read()
s=s.replace('func TestABlocksTextIsNotCopiedForEachPieceOfIt(','''func paragraphInPieces(pieces int) *Node {
	var text [][]*Node
	for range pieces / 2 {
		text = append(text, runs("a", codeMark()), runs(" b "))
	}
	doc := synthDoc(synthParagraph(joinedRuns("", append(text, runs("end", codeMark()))...)...))
	EnsureBlockIDs(doc)
	return doc
}

func TestABlocksTextIsNotCopiedForEachPieceOfIt(''',1)
open(P+F,'w').write(s)
if 'strings.' not in s: unimp(F,'strings')
ed('beside_markdown_test.go',('''	words := trialWords(rand.New(rand.NewPCG(1, commentTrialStream)), 2_000)
''','''	var marked strings.Builder
	for index := range 4_096 {
		fmt.Fprintf(&marked, "Paragraph %d says **what** it says, and it says it in `some` more words than it would have needed.\\n\\n", index)
	}
	requireReadDocument(t, "the paragraphs of marked text", paragraphsOfMarkedText(4_096), marked.String())
	requireReadDocument(t, "a paragraph in 4,001 pieces", paragraphInPieces(4_000), strings.Repeat("`a` b ", 2_000)+"`end`")
	words := trialWords(rand.New(rand.NewPCG(1, commentTrialStream)), 2_000)
'''))
# the file wins over the fixtures
for v in ('variants/final.go','variants/capture.go'):
    s=open('/legion/scratch/tmp/own-rules/'+v).read()
    print(v,'fixtureBlocks(t)[markdown]' in s)

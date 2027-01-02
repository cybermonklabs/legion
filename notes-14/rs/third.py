import re,sys
d=sys.argv[1]
def sub(f,pairs):
    s=open(d+'/'+f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,a,s.count(a))
        s=s.replace(a,b)
    open(d+'/'+f,'w').write(s)
sub('parse.go',[
 ("	definitions *linkDefinitions\n}\n","	definitions *linkDefinitions\n	outside     *outsideFootnotes\n}\n"),
 ("	doc, err = convert(root, source, at.line, footnoteLabels(root))\n","	doc, err = convert(root, source, at.line, reader.outside.with(footnoteLabels(root)))\n")])
sub('lines.go',[("		pc.Set(writtenTextKey, true)\n	}\n	pc.Set(writeBudgetKey","		pc.Set(writtenTextKey, true)\n	}\n	if reader.outside != nil {\n		pc.Set(outsideFootnotesKey, reader.outside)\n	}\n	pc.Set(writeBudgetKey")])
sub('footnotes.go',[("byKey[FootnoteLabelKey(string(label))], false\n	}\n","byKey[FootnoteLabelKey(string(label))], false\n	}\n	if definition == nil {\n		definition = outsideFootnotesOf(pc).named(string(label))\n	}\n")])
p=open(d+'/pieces.go').read()
a=p.index("	if form.Stored {\n		return form.readStored(markdown)")
b=p.index("func documentOf(")
p=p[:a]+"	return form.read(markdown)\n}\n\n"+p[b:]
def one(a,b):
    global p
    assert p.count(a)==1,(a,p.count(a)); p=p.replace(a,b)
one("func documentOf(blocks []*Node) *Node { return &Node{Type: \"doc\", Children: blocks} }\n\n","")
one("		reader.definitions = &definitions\n	}\n","		reader.definitions = &definitions\n	}\n	reader.outside = form.outside(markdown)\n")
one("			read.Links = form.Stored && strings.Contains(given, \"]:\") && definesLink(root)\n","")
one("	read.Links = read.Links || definitions.found\n","	read.Links = definitions.found\n")
one("		read.Source = form.storedSource(markdown)\n","		read.Source = form.storedSource(markdown, reader.outside)\n")
one("		form.readRefused(markdown, &read)\n","		form.readRefused(markdown, reader.outside, &read)\n")
one("func (form PieceForm) storedSource(markdown string) []SourceBlock {\n	normalized := LineFeeds(markdown)\n","func (form PieceForm) storedSource(markdown string, outside *outsideFootnotes) []SourceBlock {\n	reader, normalized := storedVersionReader, LineFeeds(markdown)\n	reader.outside = outside\n")
one("parseMarkdown(storedVersionReader, normalized","parseMarkdown(reader, normalized")
one("readRefused(markdown string, read *PieceReading) {\n","readRefused(markdown string, outside *outsideFootnotes, read *PieceReading) {\n")
one("	root, err := refusedBlocksOf(source[rest:], unclosed, form.budget())\n","	reader := blockReader\n	reader.outside = outside\n	root, err := refusedBlocksOf(reader, source[rest:], unclosed, form.budget())\n")
one("labels: footnoteLabels(root), listsOnly","labels: outside.with(footnoteLabels(root)), listsOnly")
one("func refusedBlocksOf(source []byte","func refusedBlocksOf(reader markdownReader, source []byte")
one("	root, _, _, err = blockReader.read(source","	root, _, _, err = reader.read(source")
for imp in ('"slices"','"strconv"','"sync"'):
    if p.count(imp.strip('"')+'.')==0: p=p.replace('\t'+imp+'\n','')
open(d+'/pieces.go','w').write(p)
open(d+'/outside_footnotes.go','w').write('''package pmdoc

import (
	"maps"
	"strings"

	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
)

type outsideFootnotes struct {
	byKey     map[string]*extensionast.Footnote
	labels    map[int]string
	anyEscape bool
}

var outsideFootnotesKey = parser.NewContextKey()

const firstOutsideFootnote = 1 << 30

// A sent piece goes into a live document, whose definitions are written with the escapes that they need
// alone. How a stored document wrote its definitions is not known here.
func (form PieceForm) outside(markdown string) *outsideFootnotes {
	if len(form.Footnotes) == 0 || !strings.Contains(markdown, "[^") {
		return nil
	}
	outside := &outsideFootnotes{
		byKey:     make(map[string]*extensionast.Footnote, len(form.Footnotes)),
		labels:    make(map[int]string, len(form.Footnotes)),
		anyEscape: form.Stored,
	}
	for _, label := range form.Footnotes {
		written := escapeFootnoteLabel(label)
		key := FootnoteLabelKey(written)
		if outside.byKey[key] != nil {
			continue
		}
		definition := extensionast.NewFootnote([]byte(written))
		definition.Index = firstOutsideFootnote + len(outside.byKey)
		outside.byKey[key], outside.labels[definition.Index] = definition, written
	}
	return outside
}

func outsideFootnotesOf(pc parser.Context) *outsideFootnotes {
	outside, _ := pc.Get(outsideFootnotesKey).(*outsideFootnotes)
	return outside
}

func (o *outsideFootnotes) named(label string) *extensionast.Footnote {
	if o == nil {
		return nil
	}
	meant := decodeMarkdownText([]byte(label))
	written := label
	if o.anyEscape {
		written = escapeFootnoteLabel(meant)
	}
	definition := o.byKey[FootnoteLabelKey(written)]
	if definition == nil || FootnoteLabelKey(meant) != FootnoteLabelKey(decodeMarkdownText(definition.Ref)) {
		return nil
	}
	return definition
}

func (o *outsideFootnotes) with(labels map[int]string) map[int]string {
	if o != nil {
		maps.Copy(labels, o.labels)
	}
	return labels
}
''')

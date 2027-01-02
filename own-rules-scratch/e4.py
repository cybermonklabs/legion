from ed import *
f='carry_block_ids_test.go'
s=open(P+f).read()
a=s.index('''	t.Run("markdown naming a held typed block's id on another block is refused"'''); b=s.index('''	t.Run("a typed block naming an untyped live block's id keeps it"''')
blk=s[a:b]
print(blk)
s=s[:a]+s[b:]
new='''func TestAnUploadNamingAHeldTypedBlocksIDOnAnotherBlockIsRefused(t *testing.T) {
	t.Parallel()
	const markdown = ":::callout{#note}\\nA note.\\n:::\\n\\nFirst paragraph.\\n"
	_, _, live := writeLiveDocument(t, parsedDoc(t, markdown))
	_, err := ParseForWrite(markdown+"\\n:::callout{#note}\\nAnother note.\\n:::\\n", live)
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `block id "note" would name two blocks`) {
		t.Fatalf("ParseForWrite = %v, want ErrSchema naming note twice", err)
	}
}

'''
s=s.replace('func TestAnUploadKeepsAnUntypedContainersIDWhenItsContentsChange(',new+'func TestAnUploadKeepsAnUntypedContainersIDWhenItsContentsChange(')
open(P+f,'w').write(s)
ed(f,
('''	fresh, none, _, err := ParseWritten("Intro words.\\n", nil)
	if err != nil {
		t.Fatalf("ParseWritten: %v", err)
	}
''','''	fresh, none := uploaded(t, "Intro words.\\n", nil)
'''),
('''			if asReadBack(live) != live {
				t.Fatal("asReadBack cloned a live document that holds no anchor marks")
			}
			parsed, aligned, _, err := ParseWritten(row.upload, live)
			if err != nil {
				t.Fatalf("ParseWritten: %v", err)
			}
			if asReadBack(parsed) == parsed {
				t.Fatal("asReadBack returned the marked upload node unchanged")
			}
''','''			parsed, aligned := uploaded(t, row.upload, live)
			if StripAnchorMarks(parsed).Equal(parsed) {
				t.Fatal("the upload holds no anchor mark")
			}
'''),
('''			if !UnchangedUploadedBlock(parsed.Children[1], live.Children[1]) {
				t.Error("UnchangedUploadedBlock = false for the marked original paragraph, want true")
			}
''',''),
('''		{name: "other words beside a value outside the schema",''','''		{name: "the same words, one of them in the span of a comment", live: "red Q\\n", upload: "red <span data-proof=\\"comment\\" data-id=\\"c1\\" data-by=\\"user:x\\">Q</span>\\n", unchanged: true},
		{name: "the same words, one of them in the span of a suggestion", live: "red Q\\n", upload: "red <span data-proof=\\"suggestion\\" data-id=\\"s1\\" data-by=\\"user:x\\" data-kind=\\"replace\\">Q</span>\\n", unchanged: true},
		{name: "the same words, one of them in the span of an ask", live: "red Q\\n", upload: "red <span data-dispatch=\\"ask\\" data-id=\\"a1\\" data-by=\\"user:x\\">Q</span>\\n", unchanged: true},
		{name: "other words beside a value outside the schema",'''),
)
u=open('/legion/scratch/tmp/own-rules/variants/upl.txt').read().replace('''	t.Helper()
	comparedLive, liveOf''','''	t.Helper()
	if live == nil {
		return nil
	}
	comparedLive, liveOf''')
s=open(P+f).read()
s=s.replace('func requireOnlyTheChangedLeafChangesID(',u.strip('\n')+'\n\nfunc requireOnlyTheChangedLeafChangesID(')
open(P+f,'w').write(s)

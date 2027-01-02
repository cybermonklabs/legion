from ed import *
f='typed_blocks_hooks_test.go'
restore(f,'TestMinutesAttributeReadsStoredCountsAndKeepsThoseAWriteLeavesUnchanged')
ed(f,
('''		encoded := escapeDirectiveAttribute(raw)
		if _, err := Parse(":::timed{#timed-1 duration=\\"" + encoded + "\\"}\\nBody.\\n:::\\n"); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "duration") {
			t.Errorf("markdown duration %q = %v; want ErrSchema naming duration", raw, err)
		}
''',''),
('''			tree := recorded(t, ":::timed{#timed-1 duration=\\"" + row.Written + "\\"}\\nBody.\\n:::\\n")
			if got := tree.Children[0].Attrs.Block["duration"]; got != row.Minutes {
				t.Fatalf("parsed duration = %v (%T), want %v", got, got, row.Minutes)
			}
''','''			tree := timedBlock(value)
'''),
('''			rendered, err := Render(read)
			if err != nil {
				t.Fatalf("render numeric attribute: %v", err)
			}
			want := fmt.Sprintf(":::timed{#timed-1 duration=\\"%.0f\\"}\\nBody.\\n:::\\n", row.Minutes)
			if rendered != want {
				t.Fatalf("canonical minutes = %q, want %q", rendered, want)
			}
			back, err := Parse(rendered)
			if err != nil || !tree.Equal(back) {
				t.Fatalf("parse canonical minutes: %v", err)
			}
''',''),
('''		tree := recorded(t, ":::timed{#timed-1}\\nBody.\\n:::\\n")
		if got, held := tree.Children[0].Attrs.Block["duration"]; held {
			t.Fatalf("omitted duration with no default = %v (%T), want absent", got, got)
		}
		if rendered, err := Render(tree); err != nil || strings.Contains(rendered, "duration=") {
			t.Fatalf("omitted duration rendered as %q: %v", rendered, err)
		}
''','''		if got, held := storedTimedBlock(t).Children[0].Attrs.Block["duration"]; held {
			t.Fatalf("omitted duration with no default = %v (%T), want absent", got, got)
		}
'''),
('''			tree := recorded(t, ":::timed{#timed-1}\\nBody.\\n:::\\n")
			if got := tree.Children[0].Attrs.Block["duration"]; got != value {
				t.Fatalf("numeric default = %v (%T), want %v", got, got, value)
			}
			rendered, err := Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(rendered)
			if err != nil || !tree.Equal(back) {
				t.Fatalf("numeric default round trip: %v", err)
			}
''','''			if got := storedTimedBlock(t).Children[0].Attrs.Block["duration"]; got != value {
				t.Fatalf("numeric default = %v (%T), want %v", got, got, value)
			}
'''),
('''		useTestBlockSchema(t, minutesTestSchema(float64(45)))
		tree := recorded(t, ":::timed{#timed-1}\\nBody.\\n:::\\n")
''','''		useTestBlockSchema(t, minutesTestSchema(float64(45)))
		tree := storedTimedBlock(t)
'''),
('''		rendered, err := Render(read)
		if err != nil {
			t.Fatal(err)
		}
		const want = ":::timed{#timed-1 duration=\\"1\\"}\\nBody.\\n:::\\n"
		if rendered != want {
			t.Fatalf("explicit 1 rendered as %q, want %q", rendered, want)
		}
		back := recorded(t, rendered)
		if got := back.Children[0].Attrs.Block["duration"]; got != float64(1) {
			t.Fatalf("Markdown changed explicit 1 to %v with default 45", got)
		}
''',''),
('''tree := recorded(t, ":::timed{#timed-1}\\nBody.\\n:::\\n")''','tree := storedTimedBlock(t)',2),
('func TestMinutesAttributeValueRoundTrips(','''func timedBlock(duration any) *Node {
	block := &Node{Type: "timed", Attrs: Attrs{BlockID: Some("timed-1"), Block: BlockValues{}}, Children: []*Node{paragraph("Body.")}}
	if duration != nil {
		block.Attrs.Block["duration"] = duration
	}
	return synthDoc(block)
}

func storedTimedBlock(t *testing.T) *Node {
	t.Helper()
	_, fragment := writeTree(t, timedBlock(nil))
	stored, err := Read(fragment)
	if err != nil {
		t.Fatalf("read a timed block written without a duration: %v", err)
	}
	return stored
}

func TestMinutesAttributeValueRoundTrips('''))
f='pointers_hooks_test.go'

name='TestABlockPointerAttributeRoundTripsThroughMarkdownAndYjs'
b=func(f,name)
i=b.index('		doc := crdt.New()\n'); j=b.index('		if rendered, err := Render(read)'); 
setfunc(f,name,'''const (
	pointerToRequirement = "dispatch://CORE-1/spec#b-r1"
	pointerToHandbook    = "dispatch://CORE/artifact/handbook-md#b-d%C3%A9cision%3A1@v3"
	malformedPointer     = "dispatch://CORE-1/artifact/spec#b-r1"
)

func claimServing(pointers ...string) *Node {
	return synthDoc(&Node{Type: "claim", Attrs: Attrs{BlockID: Some("c1"), Block: BlockValues{"serves": append([]string{}, pointers...)}}, Children: []*Node{paragraph("It holds.")}})
}

func TestABlockPointerAttributeRoundTripsThroughMarkdownAndYjs(t *testing.T) {
	useTestBlockSchema(t, blockPointerTestSchema(nil))
	for _, tree := range []*Node{claimServing(pointerToRequirement, pointerToHandbook), claimServing()} {
'''+b[i:j]+'''		if !read.EqualWithBlockIDs(tree) {
			t.Fatalf("Yjs claim round-trip = %s, want %s", described(read), described(tree))
		}
	}
	err := claimServing(malformedPointer).Validate()
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `"serves"`) || !strings.Contains(err.Error(), malformedPointer) {
		t.Fatalf("validate a malformed pointer = %v, want a schema refusal naming serves and %s", err, malformedPointer)
	}
}
''')

from ed import *
f='manifest_test.go'
s=open(P+f).read()
a=s.index('func TestPlanTaskSizeIsWholeMinutes('); b=s.index('// This build reads a stored plan task\'s size in both forms',a)
doc=s.rindex('\n\n',0,a)+2
old=s[a:b]
print(s[doc:a])
new='''func TestPlanTaskSizeIsWholeMinutes(t *testing.T) {
	t.Parallel()
	corpus := minutesTestCorpus(t)
	for _, row := range slices.Concat(corpus.Valid, corpus.Stored, corpus.Held) {
		tree := recorded(t, sizedPlanTask(row.Written))
		if got := tree.Children[0].Attrs.Block["size"]; got != row.Minutes {
			t.Errorf("this build reads size=%q as %v (%T), want the number %v", row.Written, got, got, row.Minutes)
		}
	}
	plain := recorded(t, ":::plan_task{#task}\\nBody.\\n:::\\n")
	if size := plain.Children[0].Attrs.Block["size"]; size != nil {
		t.Errorf("omitted size = %#v, want absent", size)
	}
	empty := recorded(t, ":::plan_task{#task skills=\\"[]\\" docs=\\"[]\\"}\\nBody.\\n:::\\n")
	for _, name := range []string{"skills", "docs"} {
		if values, ok := empty.Children[0].Attrs.Block[name].([]string); !ok || len(values) != 0 {
			t.Errorf("empty %s = %#v, want an empty string list", name, empty.Children[0].Attrs.Block[name])
		}
	}

	if version := SchemaVersion(); version < planTaskSizeCreatableSince {
		t.Errorf("this build's manifest is at version %d, below %d, which creates size", version, planTaskSizeCreatableSince)
	}
	for _, row := range corpus.Valid {
		written, minutes := row.Written, row.Minutes
		t.Run(written, func(t *testing.T) {
			tree := recorded(t, sizedPlanTask(written))
'''
i=old.index('			attrs := tree.Children[0].Attrs.Block\n'); j=old.index('			rendered, err := Render(read)\n')
new+=old[i:j]+'''		})
	}
}

func sizedPlanTask(size string) string {
	return ":::plan_task{#task size=\\"" + escapeDirectiveAttribute(size) + "\\" skills=\\"[&#x22;developing-ci&#x22;]\\" docs=\\"[&#x22;README.md&#x22;,&#x22;CONTRIBUTING.md&#x22;]\\"}\\nBody.\\n:::\\n"
}

func TestAPlanTaskWritesItsSizeInMarkdownAsWholeMinutes(t *testing.T) {
	t.Parallel()
	corpus := minutesTestCorpus(t)
	for name, values := range map[string][]string{
		"skills": {"not-json", "[1]", "{}", "[&#x22;skill&#x22;,false]"},
		"docs":   {"not-json", "[1]", "{}"},
	} {
		for _, value := range values {
			markdown := ":::plan_task{#task " + name + "=\\"" + value + "\\"}\\nBody.\\n:::\\n"
			if _, err := Parse(markdown); !errors.Is(err, ErrSchema) {
				t.Errorf("reading %s=%q = %v, want ErrSchema", name, value, err)
			}
		}
	}
	sizeRefusal := `attribute "size" ` + minutesAttributeRule
	rendered, err := Render(recorded(t, ":::plan_task{#task}\\nBody.\\n:::\\n"))
	if err != nil || strings.Contains(rendered, "size=") {
		t.Errorf("omitted size rendered as %q: %v", rendered, err)
	}
	for _, row := range corpus.Valid {
		tree, err := ParseForWrite(sizedPlanTask(row.Written), nil)
		if err != nil {
			t.Errorf("this build writing size=%q into no document: %v", row.Written, err)
			continue
		}
		rendered, err := Render(tree)
		if err != nil {
			t.Fatal(err)
		}
		if spelled := fmt.Sprintf(" size=\\"%.0f\\" ", row.Minutes); !strings.Contains(rendered, spelled) {
			t.Errorf("rendered %q, want it to spell the size as%s", rendered, spelled)
		}
		back, err := Parse(rendered)
		if err != nil || !tree.Equal(back) || back.Children[0].ID() != "task" {
			t.Errorf("the round trip of size=%q through markdown lost content, attributes or the task id: %v", row.Written, err)
		}
	}
	for _, row := range slices.Concat(corpus.Stored, corpus.Held) {
		if _, err := ParseForWrite(sizedPlanTask(row.Written), nil); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), sizeRefusal) {
			t.Errorf("this build writing size=%q into no document = %v, want the refusal saying the size %s", row.Written, err, minutesAttributeRule)
		}
	}
	for _, written := range corpus.Invalid {
		if _, err := Parse(sizedPlanTask(written)); !errors.Is(err, ErrSchema) {
			t.Errorf("reading size=%q = %v, want ErrSchema", written, err)
		}
		if _, err := ParseForWrite(sizedPlanTask(written), nil); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), sizeRefusal) {
			t.Errorf("this build writing size=%q into no document = %v, want the refusal saying the size %s", written, err, minutesAttributeRule)
		}
	}
}

'''
s=s[:a]+new+s[b:]
open(P+f,'w').write(s)
open(P+'drawn_blocks_test.go','w').write('''package pmdoc

func heading(level int, text string) *Node {
	node := &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{ID: Some(""), Level: Some(float64(level))}}}
	if text != "" {
		node.Children = []*Node{{Type: "text", Text: text}}
	}
	return node
}
''')

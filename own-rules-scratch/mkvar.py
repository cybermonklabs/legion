import re
s=open('variants/final.go').read()
s=s.replace('''	"path/filepath"
	"slices"
	"testing"
''','''	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
''')
a=s.index('func TestTheRecordedBlocks'); b=s.index('func writeRecorded')
s=s[:a]+'''func TestTheRecordedBlocksAreTheReadersBlocks(t *testing.T) {
	if *updateRecorded {
		writeRecorded(t, slices.Clone(recordedblocks.Texts(t)))
		return
	}
	var texts []string
	for _, text := range recordedblocks.Texts(t) {
		texts = append(texts, text.Markdown)
	}
	for markdown := range fixtureBlocks(t) {
		texts = append(texts, markdown)
	}
	for _, markdown := range texts {
		want, err := parseUnstamped(markdown, NewWriteBudget())
		if err != nil {
			t.Errorf("parse %.200q: %v", markdown, err)
			continue
		}
		if got := recordedWithoutIDs(t, markdown); !got.EqualWithBlockIDs(want) {
			recorded, recordedErr := got.JSON()
			read, readErr := want.JSON()
			t.Errorf("the blocks recorded for %.200q are not the ones that the reader reads\\nrecorded: %s\\n    read: %s\\n%v", markdown, recorded, read, errors.Join(recordedErr, readErr))
		}
	}
}

'''+s[b:]
s=s.replace('''	slices.SortFunc(texts, func''','''	fixtures := fixtureBlocks(t)
	texts = slices.DeleteFunc(texts, func(text recordedblocks.Text) bool { return fixtures[text.Markdown] != nil })
	slices.SortFunc(texts, func''').replace('''return cmp.Compare(a.Markdown, b.Markdown)''','''return strings.Compare(a.Markdown, b.Markdown)''').replace('	"cmp"\n','').replace('	"encoding/json"\n','	"encoding/json"\n	"errors"\n')
a=s.index('func recordedWithoutIDs'); b=s.index('func recorded(t')
tail=s[b:]
fix='''var readFixtureBlocks = sync.OnceValues(func() (map[string]json.RawMessage, error) {
	raw, err := os.ReadFile(filepath.Join("testdata", "fixtures.json"))
	if err != nil {
		return nil, err
	}
	var fixtures []struct {
		Markdown string          `json:"markdown"`
		PMJSON   json.RawMessage `json:"pm_json"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		return nil, err
	}
	blocks := make(map[string]json.RawMessage, len(fixtures))
	for _, fixture := range fixtures {
		blocks[fixture.Markdown] = fixture.PMJSON
	}
	return blocks, nil
})

func fixtureBlocks(t testing.TB) map[string]json.RawMessage {
	t.Helper()
	blocks, err := readFixtureBlocks()
	if err != nil {
		t.Fatalf("read the blocks of the fixtures: %v", err)
	}
	return blocks
}

var countedBlockID = regexp.MustCompile(`^b-[0-9]{6}$`)

func recordedWithoutIDs(t testing.TB, markdown string) *Node {
	t.Helper()
	blocks := fixtureBlocks(t)[markdown]
	if blocks == nil {
		BLOCKS
	}
	doc, err := (JSONTreeDecoder{}).FromJSON(blocks)
	if err != nil {
		t.Fatalf("decode the blocks recorded for %.200q: %v", markdown, err)
	}
	Walk(doc, func(node *Node) bool {
		if countedBlockID.MatchString(node.ID()) {
			node.Attrs = node.Attrs.withoutID()
		}
		return true
	})
	return doc
}

'''
final=s[:a]+fix.replace('BLOCKS','blocks = recordedblocks.JSON(t, markdown)')+tail
open('variants/final.go','w').write(final)
cap=s[:a]+'''var captured = struct {
	sync.Mutex
	known map[string]bool
}{}

func captureRecorded(t testing.TB, markdown string) *Node {
	t.Helper()
	captured.Lock()
	defer captured.Unlock()
	if captured.known == nil {
		captured.known = map[string]bool{}
		for _, text := range recordedblocks.Texts(t) {
			captured.known[text.Markdown] = true
		}
	}
	if captured.known[markdown] {
		return nil
	}
	doc, err := parseUnstamped(markdown, NewWriteBudget())
	if err != nil {
		t.Fatalf("CAPTURE parse %.200q: %v", markdown, err)
	}
	blocks, err := doc.JSON()
	if err != nil {
		t.Fatalf("CAPTURE encode %.200q: %v", markdown, err)
	}
	got, err := (JSONTreeDecoder{}).FromJSON(blocks)
	equal := err == nil && got.EqualWithBlockIDs(doc)
	line, _ := json.Marshal(map[string]any{"test": strings.SplitN(t.Name(), "/", 2)[0], "markdown": markdown, "size": len(blocks), "equal": equal})
	if file, err := os.OpenFile(os.Getenv("CAPTURE"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		file.Write(append(line, '\\n'))
		file.Close()
	}
	return doc
}

'''+fix.replace('BLOCKS','''if doc := captureRecorded(t, markdown); doc != nil {
			return doc
		}
		blocks = recordedblocks.JSON(t, markdown)''')+tail
open('variants/capture.go','w').write(cap)

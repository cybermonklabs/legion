import os, sys, subprocess
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
B = '053fd35fd13aabe020a398c0a491bed83d570ea1'
p, pt, r, rt = D + 'itemblocks/place.go', D + 'itemblocks/place_test.go', D + 'refs/item_blocks.go', D + 'refs/blocks_test.go'
s = show(B, p).decode()
a = s.index('// Place is where the blocks stand'); b = s.index('func lineOfWords(')
s = s[:a] + '''// Place is where the blocks stand that body was divided into when their hashes were stored, in
// body order, also where Split divides body otherwise now. It reads no Markdown: a block starts on
// the first line with words after the block before it, and ends where the hash of its text is its
// own. Two things are in no block and can stand before the first one: a byte order mark, and the
// definitions of links. So each line under a definition is tried too, one without `]:` and one with
// it in turn: the first line that is no definition is most often the first one without. ok is false
// where the hashes are not those of body's blocks, or finding them takes more work than placeWork,
// which leaves every such line of about 170 lines of text a try, and fewer of a longer text.
func Place(body string, hashes []string) (spans []Span, ok bool) {
	lines := strings.Count(body, "\\n") + strings.Count(body, "\\r") + 1
	tries := 3 + placeWork/(len(body)+lines*hashWork)
	for try, from := range firstLines(body) {
		if try == tries {
			break
		}
		if spans, ok := placeFrom(body, from, hashes); ok {
			return spans, true
		}
	}
	return nil, false
}

func firstLines(body string) []int {
	firsts, from := []int{0}, 0
	if rest, marked := strings.CutPrefix(body, "\\ufeff"); marked {
		from = lineOfWords(body, len(body)-len(rest))
		firsts = append(firsts, from)
	}
	var plain, named []int
	for _, start := range startsUnderDefinitions(body, from) {
		line := body[start:]
		if ending := strings.IndexAny(line, "\\r\\n"); ending >= 0 {
			line = line[:ending]
		}
		if strings.Contains(line, "]:") {
			named = append(named, start)
		} else {
			plain = append(plain, start)
		}
	}
	for index := range max(len(plain), len(named)) {
		for _, starts := range [][]int{plain, named} {
			if index < len(starts) {
				firsts = append(firsts, starts[index])
			}
		}
	}
	return firsts
}

func startsUnderDefinitions(body string, from int) []int {
	var starts []int
	definition := false
	for {
		from = lineOfWords(body, from)
		definition = definition || strings.HasPrefix(strings.TrimLeft(body[from:], " \\t"), "[")
		ending := strings.IndexAny(body[from:], "\\r\\n")
		if !definition || ending < 0 {
			return starts
		}
		from += ending
		next := strings.TrimLeft(strings.TrimPrefix(strings.TrimPrefix(body[from:], "\\r"), "\\n"), " \\t")
		definition = next != "" && !strings.ContainsAny(next[:1], "\\r\\n")
		starts = append(starts, lineOfWords(body, from))
	}
}

''' + s[b:]
t = sub(show(B, pt), [
 ('	underParagraph := "Results:\\n| a |\\n|---|\\n| 1 |\\n\\nDone."\n', '	underParagraph := "Results:\\n| a |\\n|---|\\n| 1 |\\n\\nDone."\n	long := "| a |\\n|---|" + strings.Repeat("\\n| 1 |", 200)\n'),
 ('		{"nothing but a definition",', '''		{"a first line that names a link, over many lines", "[1]: /u\\nSee [a][1]:\\n" + long, []string{"See [a][1]:", long}, nil},
		{"a mark that stands alone", "\\ufeff\\nFirst.\\n\\nSecond.", []string{"First.", "Second."}, nil},
		{"a mark that stands alone over a definition", "\\ufeff \\n[1]: /u\\nSee.", []string{"See."}, nil},
		{"a mark before the first words", "\\ufeff# H\\n\\nx", []string{"\\ufeff# H", "x"}, nil},
		{"a mark before a definition", "\\ufeff[1]: /u\\n\\nSee.", []string{"See."}, nil},
		{"nothing but a mark", "\\ufeff\\n", nil, nil},
		{"nothing but a definition",'''),
])
i = sub(show(B, r), [
 ('	blocks, windowContext, found, err := itemWindowText(ctx, tx, kind, tables, itemID, stored)\n', '	blocks, windowContext, indexed, found, err := itemWindowText(ctx, tx, kind, tables, itemID, stored)\n'),
 ('	if !aligned {\n		return false, markItemBlocksOwed(', '	if !indexed || !aligned {\n		return false, markItemBlocksOwed('),
 ('// with their own text alone. found is false when the item is gone.\n', '// with their own text alone. found is false when the item is gone, and indexed is false where the\n// index read another body than the stored one.\n'),
 ('func itemWindowText(ctx context.Context, tx pgx.Tx, kind ItemKind, tables itemTables, itemID string, stored []itemblocks.Stored) ([]itemblocks.Block, string, bool, error) {', 'func itemWindowText(ctx context.Context, tx pgx.Tx, kind ItemKind, tables itemTables, itemID string, stored []itemblocks.Stored) (blocks []itemblocks.Block, title string, indexed, found bool, err error) {'),
 ('			return nil, "", false, err\n		}\n		return AskParts(read.ask), read.ask.Question, true, nil\n', '			return nil, "", false, false, err\n		}\n		return AskParts(read.ask), read.ask.Question, true, true, nil\n'),
 ('	var body, title string\n	switch err := tx.QueryRow(ctx, `\n		select t.body, coalesce(i.title, \'\') from `+tables.items+` t\n		left join issues i on i.key = t.issue_key\n', '	var body, indexedSum string\n	switch err := tx.QueryRow(ctx, `\n		select t.body, coalesce(i.title, \'\'), coalesce(s.body_sha256, \'\') from `+tables.items+` t\n		left join issues i on i.key = t.issue_key\n		left join `+tables.state+` s on s.`+tables.item+` = t.id\n'),
 ('	`, itemID).Scan(&body, &title); {\n	case errors.Is(err, pgx.ErrNoRows):\n		return nil, "", false, nil\n	case err != nil:\n		return nil, "", false, fmt', '	`, itemID).Scan(&body, &title, &indexedSum); {\n	case errors.Is(err, pgx.ErrNoRows):\n		return nil, "", false, false, nil\n	case err != nil:\n		return nil, "", false, false, fmt'),
 ('	return blocksAsStored(body, stored), title, true, nil\n', '	if indexedSum != itemblocks.BodySHA256(body) {\n		return nil, title, false, true, nil\n	}\n	return blocksAsStored(body, stored), title, true, true, nil\n'),
])
w = sub(show(B, rt), [('\nfunc TestOneParagraphEditReEmbedsOnlyItsWindows(', '''
func TestATextThatNoIndexReadIsOwedItsBlocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	var comment string
	if err := tx.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('WIND-1', '{"kind":"user","id":"alice"}', 'Keep.') returning id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("insert the comment: %v", err)
	}
	if _, err := IndexItem(ctx, tx, ItemComment, comment, "Keep.", text.Origins{}, time.Now(), nil, nil); err != nil {
		t.Fatalf("index the comment: %v", err)
	}
	for _, write := range []string{
		"update comments set body = E'[A new paragraph]\\\\n\\\\nKeep.' where id = $1::uuid",
		"update comment_block_state set owed_at = null where comment_id = $1::uuid",
	} {
		if _, err := tx.Exec(ctx, write, comment); err != nil {
			t.Fatalf("write the text and index nothing: %v", err)
		}
	}
	if written, err := WriteItemWindows(ctx, tx, ItemComment, comment); written || err != nil {
		t.Errorf("window the comment = %v, %v; want (false, nil)", written, err)
	}
	var owed bool
	if err := tx.QueryRow(ctx, "select owed_at is not null from comment_block_state where comment_id = $1::uuid", comment).Scan(&owed); err != nil || !owed {
		t.Errorf("the comment is owed its blocks = %v (%v), want true", owed, err)
	}
}

func TestOneParagraphEditReEmbedsOnlyItsWindows(''')])
files = {p: s.encode(), pt: t, r: i, rt: w}
for q, v in files.items():
    d = subprocess.run(['gofmt', '-d'], input=v, capture_output=True)
    if d.stdout or d.stderr: sys.exit(q + '\n' + d.stdout.decode()[:1500] + d.stderr.decode())
C = commit(B, files, 'fix(dispatch): stored blocks are found under a mark and under one definition (INFRA-8402)\n\nThe search for the first block tried each line without `]:` before the\nfirst one with it, so one definition over a long table used up its\nlimit. It knew nothing of a byte order mark that stands alone on the\nfirst line. And the writer of the windows looked for the blocks in a\ntext that the index had not read, where the lines that are new could\npass for a definition: such a text is owed an index.')
ctl = commit(C, {r: show(B, r), p: show(B, p)}, 'control: the tests against the code before the fix')
git('push', '-q', 'origin', f'{C}:refs/heads/legion/INFRA-8402.small-texts-kept-fix', f'{ctl}:refs/heads/legion/INFRA-8402.small-texts-kept-control')
open(S + '/k1.heads', 'w').write(f'{C} {ctl}\n'); print(C, ctl)

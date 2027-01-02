import os, sys, re, subprocess
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
H = '1a891fde3811ec2b67c108bcd65b278678a5613a'
X = open(S + '/lp.head').read().strip()
T = git('merge-tree', '--write-tree', '--no-messages', X, H, ok=(0, 1)).decode().split('\n')[0]
def both(s, pick):
    return re.sub(r'<<<<<<< [0-9a-f]+\n(.*?)=======\n(.*?)>>>>>>> [0-9a-f]+\n', lambda m: pick(m[1], m[2]), s, flags=re.S)
j, c, t = D + 'text/testdata/cases/small-texts.json', D + 'text/smalltextcases/cases.go', D + 'itemblocks/small_text_cases_test.go'
ts = 'packages/proof-editor/tests/small-text-readers.test.ts'
js = both(show(T, j).decode(), lambda a, b: a.replace('"name": "an indented line in a directive of an unknown type",\n', '') .rstrip(' ') + b)
js = sub(js.encode(), [
 ('"blocks": [["code_block", "\\r\\r    CORE-1"]],\n    "code": ["CORE-1"],\n    "go": {"why": "starts the block behind the lone carriage returns, and reads none of them as the end of a line where it looks for code", "blocks": [["code_block", "    CORE-1"]], "code": []}',
  '"blocks": [["code_block", "    CORE-1"]],\n    "code": ["CORE-1"],\n    "go": {"why": "reads no lone carriage return as the end of a line where it looks for code", "code": []}'),
 ('"go": {"why": "opens no block at a directive without attributes", "decision": ["2", "ask"]}',
  '"go": {"why": "reads a directive without attributes as a block of its own, with nothing inside", "decision": ["2", "ask"]}'),
])
import json; json.loads(js)
cs = both(show(T, c).decode(), lambda a, b: b.replace("// GoCopy is what those readers answer, which is the editor's reading but for the fields that the row's\n// `go` names.\n",
  "// GoCopy and GoRefuses are what those readers answer, which is the editor's reading but for the fields\n// that the row's `go` names.\n"))
tt = both(show(T, t).decode(), lambda a, b: '\t\tif err := Check(t.Context(), nil, "body", c.Text); errors.As(err, &held) {\n')
tsx = sub(show(T, ts), [("""  const starts = top.map(({ start }, index) =>
    index === 0 ? 0 : text.slice(0, start).search(/[^\\r\\n]*$/)
  );
""", "  const starts = top.map(({ start }) => text.slice(0, start).search(/[^\\r\\n]*$/));\n")])
m, mt = D + 'docs/moved_block_texts.go', D + 'docs/moved_posts_copy_test.go'
mg = sub(show(X, m), [
("""func movedBlockTexts(blocks []itemblocks.Block, listed []movedTextBlock) (ids, texts []string) {
	for _, block := range listed {
""", """func movedBlockTexts(ctx context.Context, body string, listed []movedTextBlock) (ids, texts []string, err error) {
	hashes := make([]string, len(listed))
	for index, block := range listed {
		hashes[index] = block.TextSHA256
	}
	if spans, ok := itemblocks.Place(body, hashes); ok {
		for index, span := range spans {
			ids, texts = append(ids, listed[index].BlockID), append(texts, body[span.From:span.To])
		}
		return ids, texts, nil
	}
	blocks, err := itemblocks.Split(ctx, nil, body)
	if err != nil {
		return nil, nil, err
	}
	for _, block := range listed {
"""),
("\treturn ids, texts\n}\n", "\treturn ids, texts, nil\n}\n"),
("	select o.comment_id::text, c.deleted_at is not null, o.blocks,\n", """	select o.comment_id::text, c.deleted_at is not null, (
	         select jsonb_agg(l.block order by b.position, l.place)
	         from jsonb_array_elements(o.blocks) with ordinality l (block, place)
	         left join comment_blocks b on b.comment_id = o.comment_id and b.block_id = l.block->>'block_id'),
"""),
("which SQL cannot, since it cannot split a body as itemblocks.Split\n// does.", "which SQL cannot, since it cannot find the blocks of a body.\n//"),
("// A block is recorded only where the split of today gives a block of the hash the message's build\n// stored, and",
 "// A block is recorded only where its text stands in the body by the hash the message's build stored\n// (itemblocks.Place), or where the split of today gives a block of that hash, and"),
("""		var blocks []itemblocks.Block
		if revision.body != nil {
			if blocks, err = itemblocks.Split(ctx, nil, *revision.body); err != nil {
				return drainedBatch{}, fmt.Errorf("divide the text of post %s: %w", revision.post, err)
			}
		}
		ids, recorded := movedBlockTexts(blocks, revision.blocks)
""", """		var ids, recorded []string
		if revision.body != nil {
			if ids, recorded, err = movedBlockTexts(ctx, *revision.body, revision.blocks); err != nil {
				return drainedBatch{}, fmt.Errorf("divide the text of post %s: %w", revision.post, err)
			}
		}
"""),
])
mts = sub(show(X, mt), [("""		t.Errorf("the copy's blocks = %q, want the message's, %q", got, want)
	}
""", """		t.Errorf("the copy's blocks = %q, want the message's, %q", got, want)
	}
	var texts []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(text order by block_id) from comment_block_texts where comment_id = $1`, post).Scan(&texts); err != nil {
		t.Fatalf("read the recorded texts of the copy's blocks: %v", err)
	}
	if !slices.Equal(texts, []string{lead, last}) {
		t.Errorf("the recorded texts of the copy's blocks = %q, want %q", texts, []string{lead, last})
	}
"""), ('\t"context"\n\t"strings"\n', '\t"context"\n\t"slices"\n\t"strings"\n')])
files = {j: js, c: cs.encode(), t: tt.encode(), ts: tsx}
for q, v in [*files.items(), (m, mg), (mt, mts)]:
    if q.endswith('.go'):
        d = subprocess.run(['gofmt', '-d'], input=v, capture_output=True)
        if d.stdout or d.stderr: sys.exit(q + '\n' + d.stdout.decode()[:1500] + d.stderr.decode())
import pickle; pickle.dump(({**files}, {m: mg, mt: mts}), open(S + '/lp7.pkl', 'wb'))
M = merge(X, H, 'Merge the approved table of small texts (INFRA-8402)', files)
N = commit(M, {m: mg, mt: mts}, 'scratch: the drain of copied texts finds the blocks as they were stored')
open(S + '/lp7.heads', 'w').write(M + ' ' + N + '\n'); print(M, N)

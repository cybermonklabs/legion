import os, sys
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
X = open(S + '/lp.head').read().strip()
files = {}
p = D + 'api/tests/conversations/mentions_test.go'
files[p] = sub(show(X, p), [
 ('\trow, answered, err := apiinbox.ScanMyReplyRowForTest(t.Context(), stored.Row, apitest.TestOrigins)\n',
  '\tlines := apiinbox.MyReplyLinesForTest{}\n\trow, answered, err := apiinbox.ScanMyReplyRowForTest(t.Context(), stored.Row, lines)\n'),
 ('\t\tapiinbox.AnswerReplyForTest(&row.Reply, ask, apitest.TestOrigins)\n\t}\n\treturn row\n',
  '\t\tapiinbox.AnswerReplyForTest(&row.Reply, ask, lines)\n\t}\n\treturn apiinbox.CutMyReplyRowForTest(t.Context(), row, lines, apitest.TestOrigins)\n')])
p = D + 'api/inbox/bridge_conversations_testhooks.go'
b = show(X, p).decode()
assert 'import' not in b
b = b.replace('package inbox\n', 'package inbox\n\nimport (\n\t"context"\n\n\t"github.com/sjawhar/envoy/internal/dispatch/displaymodel"\n\t"github.com/sjawhar/envoy/internal/dispatch/text"\n)\n', 1)
b = b.replace('type MyThreadsV2ForTest = myThreadsV2\n', '''type MyReplyLinesForTest = myReplyLines

func CutMyReplyRowForTest(ctx context.Context, row displaymodel.MyReplyRow, lines MyReplyLinesForTest, origins text.Origins) displaymodel.MyReplyRow {
	rows := []displaymodel.MyReplyRow{row}
	lines.cutInto(ctx, nil, origins, rows)
	return rows[0]
}

type MyThreadsV2ForTest = myThreadsV2
''', 1)
files[p] = b.encode()
p = D + 'api/tests/documents/item_blocks_test.go'
files[p] = sub(show(X, p), [
 ('\tconst lead, table = "See #q1 😀:", "| a |\\n|---|\\n| 1 |"\n', '\tconst lead, last = "See #q1 😀:\\n| a |\\n|---|\\n| 1 |", "Done."\n'),
 ('{"body": lead + "\\n" + table + "\\n\\nDone."}', '{"body": lead + "\\n\\n" + last}'),
 ("""		{`update comment_blocks set type = 'paragraph', position = 2 where comment_id = $1 and block_id = 'b2'`, []any{comment}},
		{`update comment_blocks set type = 'paragraph', text_sha256 = $2 where comment_id = $1 and block_id = 'b1'`, []any{comment, itemblocks.Hash(lead)}},
		{`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at, changed_revision)
			values ($1::uuid, 'b3', 'comment/' || $1::text || '#b3', 1, 'table', $2, '| a |', now(), now(), 1)`, []any{comment, itemblocks.Hash(table)}},
""", """		{`delete from comment_blocks where comment_id = $1 and block_id = 'b3'`, []any{comment}},
		{`update comment_blocks set type = 'text', text_sha256 = $2 where comment_id = $1 and block_id = 'b1'`, []any{comment, itemblocks.Hash(lead)}},
		{`update comment_blocks set type = 'text', text_sha256 = $2 where comment_id = $1 and block_id = 'b2'`, []any{comment, itemblocks.Hash(last)}},
"""),
 ('\twant := "b1:paragraph:0-11:1:" + lead + ":" + ref + "b1 | b3:table:12-29:1:" + table + ":" + ref + "b3 | b2:paragraph:31-36:1:Done.:" + ref + "b2"\n',
  '\twant := "b1:text:0-29:1:" + lead + ":" + ref + "b1 | b2:text:31-36:1:" + last + ":" + ref + "b2"\n')])
p = D + 'docs/moved_posts_copy_test.go'
files[p] = sub(show(X, p), [
 ('\tconst lead, table = "See #q1:", "| a |\\n|---|\\n| 1 |"\n\twriteIndexedBaseMessage(t, database, post, lead+"\\n"+table+"\\n\\nDone.")\n',
  '\tconst lead, last = "See #q1:\\n| a |\\n|---|\\n| 1 |", "Done."\n\twriteIndexedBaseMessage(t, database, post, lead+"\\n\\n"+last)\n'),
 ("""	movedExec(t, database.Pool, `update message_blocks set position = 2 where message_id = $1 and block_id = 'b2'`, post)
	movedExec(t, database.Pool, `update message_blocks set text_sha256 = encode(sha256(convert_to($2, 'UTF8')), 'hex') where message_id = $1 and block_id = 'b1'`, post, lead)
	movedExec(t, database.Pool, `
		insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
		values ($1::uuid, 'b3', 'message/' || $1::text || '#b3', 1, 'table', encode(sha256(convert_to($2, 'UTF8')), 'hex'), '| a |', now(), now())`, post, table)
""", """	movedExec(t, database.Pool, `delete from message_blocks where message_id = $1 and block_id = 'b3'`, post)
	for id, text := range map[string]string{"b1": lead, "b2": last} {
		movedExec(t, database.Pool, `
			update message_blocks set type = 'text', text_sha256 = encode(sha256(convert_to($3, 'UTF8')), 'hex')
			where message_id = $1 and block_id = $2`, post, id, text)
	}
""")])
jb = show(X, '.job.sh').decode()
files['.job.sh'] = jb.replace('echo "LOOP conversations"', '''echo "LOOP kept blocks"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 10m ./internal/dispatch/api/tests/documents -run 'Block' 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -100
  go -C packages/envoy test -tags testhooks -count=1 -timeout 10m ./internal/dispatch/docs -run 'ACopied|TheCopy|MovedBlock|MovedPost' 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -100
  echo "LOOP conversations"''').encode()
import subprocess
for q, v in files.items():
    if q.endswith('.go'):
        r = subprocess.run(['gofmt', '-l'], input=v, capture_output=True)
        d = subprocess.run(['gofmt', '-d'], input=v, capture_output=True).stdout
        if d or r.stderr: sys.exit(q + '\n' + d.decode()[:1500] + r.stderr.decode())
c = commit(X, files, 'scratch: the kept blocks are stored as an older build divided them, and the helper of the mention tests')
open(S + '/lp.head', 'w').write(c); print(c)
git('push', '-q', 'origin', f'{c}:refs/heads/legion/INFRA-8402.small-texts-loop')

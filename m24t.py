import os,re,subprocess
T=os.environ['TMPDIR']; E='packages/envoy/internal/dispatch/'; R=T+'/m24/'+E
p=R+'api/tests/documents/item_blocks_test.go'
s=open(p).read()
a=s.index('<<<<<<< '); b=s.index('>>>>>>> '); b=s.index('\n',b)+1
new='''// A comment that nobody edits keeps its blocks and their ids, also where this build divides its text
// otherwise: the route lists the stored blocks, the writer of its windows does not owe it a new index,
// and an index of the same text, for another question of its document or for another grammar, leaves
// them as they are.
func TestACommentKeepsTheBlocksItWasStoredWith(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Stored blocks", "before")
	const lead, table = "See #q1 😀:", "| a |\\n|---|\\n| 1 |"
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": lead + "\\n" + table + "\\n\\nDone."}, "alice").ID
	for _, write := range []struct {
		statement string
		args      []any
	}{
		{`update comment_blocks set type = 'paragraph', position = 2 where comment_id = $1 and block_id = 'b2'`, []any{comment}},
		{`update comment_blocks set type = 'paragraph', text_sha256 = $2 where comment_id = $1 and block_id = 'b1'`, []any{comment, itemblocks.Hash(lead)}},
		{`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at, changed_revision)
			values ($1::uuid, 'b3', 'comment/' || $1::text || '#b3', 1, 'table', $2, '| a |', now(), now(), 1)`, []any{comment, itemblocks.Hash(table)}},
	} {
		if tag, err := database.Pool.Exec(t.Context(), write.statement, write.args...); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("store the blocks as another reader divides the text: %s: %v (%v)", write.statement, tag, err)
		}
	}
	ref := "dispatch://" + issue.Key + "/comment/" + comment + "#b-"
	want := "b1:paragraph:0-11:1:" + lead + ":" + ref + "b1 | b3:table:12-29:1:" + table + ":" + ref + "b3 | b2:paragraph:31-36:1:Done.:" + ref + "b2"
	owed := apitest.OweBlockGrammar(t, database, "comment", comment)
	for _, step := range []struct {
		name string
		run  func() (bool, error)
	}{
		{"the writer of its windows", func() (bool, error) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				return false, err
			}
			defer tx.Rollback(t.Context())
			written, err := refs.WriteItemWindows(t.Context(), tx, refs.ItemComment, comment)
			if err != nil {
				return false, err
			}
			return written, tx.Commit(t.Context())
		}},
		{"an index for another question of its document", func() (bool, error) {
			return refs.ReindexScopeSource(t.Context(), database.Pool, database.Pool.Begin, "comment", comment, apitest.TestOrigins, refs.ScopeChange{WholeBecause: "a test"})
		}},
		{"an index for another grammar", func() (bool, error) {
			return refs.ReindexOwed(t.Context(), database.Pool.Begin, owed, apitest.TestOrigins)
		}},
	} {
		if done, err := step.run(); err != nil || !done {
			t.Fatalf("%s = %v (%v), want it done", step.name, done, err)
		}
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment+"/blocks", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the blocks: status=%d body=%s", response.Code, response.Body.String())
		}
		if got := apitest.DescribeItemBlocks(apitest.DecodeBody[displaymodel.ItemBlocks](t, response).Blocks); got != want {
			t.Errorf("after %s the blocks = %q, want those the comment was stored with, %q", step.name, got, want)
		}
	}
}

'''
s=s[:a]+new+s[b:].lstrip('\n')
open(p,'w').write(s)
p=R+'itemblocks/place_test.go'
s=open(p).read()
old='''		if spans, ok := Place(body, hashes); !ok || !slices.Equal(spans, want) {
			t.Errorf("Place(%q) = %v, %v, want %v", body, spans, ok, want)
		}
'''
assert old in s
s=s.replace(old,'''		if spans, ok := placeFrom(body, 0, hashes); !ok || !slices.Equal(spans, want) {
			t.Errorf("placeFrom(%q) = %v, %v, want %v", body, spans, ok, want)
		}
''').replace('FuzzPlaceFindsWhatSplitReads','FuzzPlaceFindsWhatSplitReadsAtItsFirstTry')
open(p,'w').write(s)
p=R+'docs/moved_posts_copy_test.go'
os.makedirs(R+'docs',exist_ok=True)
M=open(T+'/st/main.sha').read().strip()
s=subprocess.run(['git','-C','/legion/repos/github.com/cybermonklabs/legion','show',f'{M}:{E}docs/moved_posts_copy_test.go'],capture_output=True,text=True,check=True).stdout
s=s.replace('''	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
''','''	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
''')
s+='''
// TestACopiedMessageKeepsTheBlocksItWasStoredWith copies an old message whose stored blocks another
// reader made, and indexes its comment again: the comment holds the message's blocks, with their ids,
// though this build divides the text otherwise.
func TestACopiedMessageKeepsTheBlocksItWasStoredWith(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMovedPostsBase(t)
	post := movedID(91)
	const lead, table = "See #q1:", "| a |\\n|---|\\n| 1 |"
	writeIndexedBaseMessage(t, database, post, lead+"\\n"+table+"\\n\\nDone.")
	movedExec(t, database.Pool, `update message_blocks set position = 2 where message_id = $1 and block_id = 'b2'`, post)
	movedExec(t, database.Pool, `update message_blocks set text_sha256 = $2 where message_id = $1 and block_id = 'b1'`, post, itemblocks.Hash(lead))
	movedExec(t, database.Pool, `
		insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
		values ($1::uuid, 'b3', 'message/' || $1::text || '#b3', 1, 'table', $2, '| a |', now(), now())`, post, itemblocks.Hash(table))
	blocks := func(kind string) string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select block_id || ' ' || type || ' ' || text_sha256 from `+kind+`_blocks
			where `+kind+`_id = $1 and position is not null order by position`, post)
		if err != nil {
			t.Fatalf("read the blocks of the %s: %v", kind, err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the blocks of the %s: %v", kind, err)
		}
		return strings.Join(held, ", ")
	}
	want := blocks("message")
	migrateMovedPosts(t, database)
	if got := blocks("comment"); got != want {
		t.Errorf("the copy's blocks = %q, want the message's, %q", got, want)
	}
	if indexed, err := refs.ReindexScopeSource(ctx, database.Pool, database.Pool.Begin, "comment", post, testOrigins, refs.ScopeChange{WholeBecause: "a test"}); err != nil || !indexed {
		t.Fatalf("index the copy again = %v (%v), want it indexed", indexed, err)
	}
	if got := blocks("comment"); got != want {
		t.Errorf("the copy's blocks after another index = %q, want the message's, %q", got, want)
	}
}
'''
s=s.replace('''	"context"
	"testing"
''','''	"context"
	"strings"
	"testing"
''')
open(p,'w').write(s)

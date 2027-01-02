"""usage: python3 -I to-11493.py <worktree>: turns ReadPosts and CommentItem of today's tables into those of #11493's. Each line is checked."""
import sys
D=sys.argv[1]+'/packages/envoy/internal/dispatch/'
def edit(path,*changes):
    s=open(D+path).read()
    for a,b in changes:
        assert s.count(a)==1,(path,s.count(a),a[:80]); s=s.replace(a,b)
    open(D+path,'w').write(s)
edit('refs/direct_posts.go',('func directPost(id string) string {','''// DirectPostPartySQL passes a comment of an issue or a document, and a direct post to a person and to a session in its conversation, as
// DirectPostReader knows the two. It knows no session that took another's place.
func DirectPostPartySQL(alias, person, session string) string {
	return directPostParty(alias, person, session, `'{}'`)
}

func directPost(id string) string {'''))
edit('api/conversations/posts_of_comments.go',
('access.ItemClause("comments", postVisibility) + `)`','access.PostClause("comments", postVisibility) + `)\n		and ` + refs.DirectPostPartySQL("comments", "$3", "$4")'),
('readReadableComments(ctx, q, ids)\n','readReadableComments(ctx, q, who, ids)\n'),
('func readReadableComments(ctx context.Context, q core.Queryer, ids []string)','func readReadableComments(ctx context.Context, q core.Queryer, who model.Actor, ids []string)'),
('	from (` + commentThreadRepliesQuery + `) below\n','''	from (` + commentThreadRepliesQuery + `) below
	where below.issue_key is not null or below.artifact_id is not null or ` + access.EveryRowSeen("$2") + `
		or ` + access.DirectPostClause("below.id::uuid", "$2") + `
'''),
('	replies   []int\n','	replies   []int\n	viewer    []byte\n'),
('	var viewer []byte\n	rows := &commentThreadRows{}\n	if err := rows.scan(found, &viewer); err != nil {','	rows := &commentThreadRows{}\n	if err := rows.scan(found, &rows.viewer); err != nil {'),
('access.KeepArgument(ctx, viewer)','access.KeepArgument(ctx, rows.viewer)'),
('batch.Queue(repliesWithRevisionsQuery, root.ID)','batch.Queue(repliesWithRevisionsQuery, root.ID, json.RawMessage(rows.viewer))'),
('import (\n	"context"\n','import (\n	"context"\n	"encoding/json"\n'),
('	found, err := q.Query(ctx, readableCommentsQuery, ids, credential)\n','	person, session := refs.DirectPostReader(who)\n	found, err := q.Query(ctx, readableCommentsQuery, ids, credential, person, session)\n'))
edit('displaymodel/comment_item.go',
('ID: read.ID, IssueKey: read.IssueKey, ArtifactID: read.ArtifactID, Author: read.Author,','ID: read.ID, IssueKey: read.IssueKey, ArtifactID: read.ArtifactID, Author: read.Author,\n		DirectSessionID: read.DirectSessionID, BroadcastID: read.BroadcastID,'),
('	if comment.ReplyTo != nil || comment.AskID != nil {\n','	if comment.ReplyTo != nil || comment.AskID != nil || comment.DirectSessionID != nil {\n'),
('Null on a reply and on a comment under a question, which have no state of their own.','Null on a reply, on a comment under a question and on a direct post, which have no state of their own.'))
edit('displaymodel/delivery_item.go',
('ReplyID: attempt.ReplyID, CreatedAt: attempt.CreatedAt, FirstTriedAt: attempt.FirstTriedAt, StoppedAt: attempt.StoppedAt,','''ReplyID: attempt.ReplyID, CreatedAt: attempt.CreatedAt, RequestedBy: attempt.RequestedBy, AcceptedAt: attempt.AcceptedAt,
			AcceptedAs: attempt.AcceptedAs, WithdrawnAt: attempt.WithdrawnAt, FirstTriedAt: attempt.FirstTriedAt, StoppedAt: attempt.StoppedAt,'''))
print('edited')

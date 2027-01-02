"""usage: python3 -I apply.py <worktree>, on a tree that has parts 2 and 3: adds agent= and unread= to the list of comments, and unread and send_request_key to a row. Each line is checked."""
import sys,os,subprocess
E=sys.argv[1]+'/packages/envoy/'; H=os.path.dirname(os.path.abspath(__file__))+'/'
def edit(path,*changes):
    s=open(E+path).read()
    for a,b in changes:
        assert s.count(a)==1,(path,s.count(a),a[:90]); s=s.replace(a,b)
    open(E+path,'w').write(s)
A='internal/dispatch/api/'; C=A+'conversations/'; T=A+'tests/conversations/'
edit('dispatchops/comments/list.go',
('"List comments, oldest first. Send exactly one of issue, artifact and ids: with none or with two the answer is 400 INVALID_INPUT. " +',
 '"List comments, oldest first. Send exactly one of issue, artifact, agent and ids: with none or with two the answer is 400 INVALID_INPUT. agent alone may stand beside issue or artifact. " +'),
('''	ReplyTo   string   `query:"reply_to"''','''	Agent     string   `query:"agent" doc:"The id of an agent's session: the conversations with it, which are the threads that begin with a comment sent to it, naming it or delivered to it. It needs the person scope. An agent that does not exist, or that the caller may not see, has none."`
	Unread    bool     `query:"unread" doc:"true keeps the threads in which an agent wrote something that the caller has not read. It needs agent and reply_to=none."`
	ReplyTo   string   `query:"reply_to"'''),
('''	Replies        []displaymodel.CommentItem `json:"replies,omitzero" doc:"Every comment below this one, oldest first. Left out unless the query includes replies."`
}''','''	Unread         *bool                      `json:"unread,omitempty" doc:"Whether an agent wrote something in the thread that the caller has not read. Left out unless the query has agent and reply_to=none."`
	SendRequestKey *string                    `json:"send_request_key,omitempty" doc:"The request key with which the caller sent the text to an agent. Left out unless the query has agent, and for everybody but the person who sent the text at a browser."`
	Replies        []CommentReply `json:"replies,omitzero" doc:"Every comment below this one, oldest first. Left out unless the query includes replies."`
}

// CommentReply is one comment below a row of the list.
type CommentReply struct {
	displaymodel.CommentItem
	SendRequestKey *string `json:"send_request_key,omitempty" doc:"The request key of the text, as in the row above it."`
}'''),
('''			{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed},
''','''			{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed},
			{Condition: apicode.AgentCommentListWithoutPersonScope, Code: apicode.OAuthScopeRequired},
'''))
for name in ('comment_list_ids.go','comment_list_owners.go'):
    open(E+C+name,'w').write(open(H+name).read())
edit(C+'comment_list.go',
('''	ids, active := make([]string, len(rows)), make(map[string]time.Time, len(rows))
	for index, row := range rows {
		ids[index], active[row.id] = row.id, row.active
	}
''','''	ids, listed := make([]string, len(rows)), make(map[string]listedComment, len(rows))
	for index, row := range rows {
		ids[index], listed[row.id] = row.id, row
	}
'''),
('''	for index, post := range posts {
''','''	keys, err := listing.sendRequestKeys(ctx, q, posts)
	if err != nil {
		return comments.CommentList{}, err
	}
	for index, post := range posts {
'''),
('comments.CommentRow{CommentItem: post.CommentItem, LastActivityAt: active[post.ID], Replies: post.Replies}',
 '''comments.CommentRow{
			CommentItem: post.CommentItem, LastActivityAt: listed[post.ID].active, Unread: listed[post.ID].unread, SendRequestKey: keys[post.ID],
		}
		if post.Replies != nil {
			list.Items[index].Replies = make([]comments.CommentReply, len(post.Replies))
		}
		for place, reply := range post.Replies {
			list.Items[index].Replies[place] = comments.CommentReply{CommentItem: reply, SendRequestKey: keys[reply.ID]}
		}'''),
('	"slices"\n	"time"\n','	"slices"\n'))
s=open(E+C+'comment_list.go').read().rstrip('\n')+'''

// sendRequestKeys reads the request keys of the posts, and of the replies in them, that the sender of the listing wrote.
func (listing commentListing) sendRequestKeys(ctx context.Context, q core.Queryer, posts []PostRead) (map[string]*string, error) {
	var own []string
	for _, post := range posts {
		for _, comment := range append([]displaymodel.CommentItem{post.CommentItem}, post.Replies...) {
			if listing.sender != nil && ownsSendRequestKey(*listing.sender, comment.Author) {
				own = append(own, comment.ID)
			}
		}
	}
	return commentSendRequestKeys(ctx, q, own)
}
'''
open(E+C+'comment_list.go','w').write(s)
edit(C+'comment_list.go',('	"github.com/sjawhar/envoy/internal/dispatch/asof"\n','	"github.com/sjawhar/envoy/internal/dispatch/asof"\n	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"\n'))
edit(A+'tests/routes/openapi_closed_sets_test.go',('		"CommentRow.state":     true,\n','		"CommentReply.state":   true,\n		"CommentRow.state":     true,\n'))
open(E+T+'comment_list_agent_test.go','w').write(open(H+'comment_list_agent_test.go').read())
edit(A+'apicode/agents_conditions.go',
('	AgentArtifactListWithoutPersonScope = Condition{"agent conversation\'s file list without the person scope"}\n',
 '	AgentArtifactListWithoutPersonScope = Condition{"agent conversation\'s file list without the person scope"}\n'
 '	// AgentCommentListWithoutPersonScope is the list of comments with agent in its query, read by a credential that does not hold\n	// the person scope.\n'
 '	AgentCommentListWithoutPersonScope = Condition{"comments with an agent without the person scope"}\n'))
p=E+T+'agent_comments_test.go'; s=open(p).read()
a='	path := "/api/v2/agents/" + apitest.DirectSession + "/comments"\n	for _, reader := range readers {\n'; b='	for _, version := range []string{"v1", "v2"} {\n'
i=s.index(a); j=s.index(b,i); assert s.count(a)==1
inside='	for _, reader := range readers {\n'+s[i+len(a):j]
s=s[:i]+'	for _, path := range []string{\n		"/api/v2/agents/" + apitest.DirectSession + "/comments",\n		"/api/v2/comments?reply_to=none&include=replies&agent=" + apitest.DirectSession,\n	} {\n'+''.join('	'+l for l in inside.splitlines(True))+'	}\n'+s[j:]
open(p,'w').write(s)
edit(T+'comment_list_test.go',
('''	"a document without questions":    {http.StatusBadRequest, "INVALID_INPUT", "ask"},
''','''	"a document without questions":    {http.StatusBadRequest, "INVALID_INPUT", "ask"},
	"an agent at a past time":         {http.StatusBadRequest, "AS_OF_NOT_SERVED", "agent"},
	"an agent beside ids":             {http.StatusBadRequest, "INVALID_INPUT", "agent"},
	"what is new on an issue":         {http.StatusBadRequest, "INVALID_INPUT", "unread"},
'''),
('''		"a document without questions":    "artifact=" + f.document + "&ask=none",
''','''		"a document without questions":    "artifact=" + f.document + "&ask=none",
		"an agent at a past time":         "agent=" + apitest.AsOfListenerSession + "&as_of=" + url.QueryEscape(f.rig.Cut(t).String()),
		"an agent beside ids":             "agent=" + apitest.AsOfListenerSession + "&ids=" + f.ids["on the text"],
		"what is new on an issue":         "issue=" + f.issue + "&reply_to=none&unread=true",
'''))
subprocess.run(['gofmt','-w',*(E+f for f in ('dispatchops/comments/list.go',C+'comment_list.go',T+'agent_comments_test.go',T+'comment_list_test.go'))],check=True)
print('agent edited')

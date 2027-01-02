import sys
W=sys.argv[1]; H='/legion/scratch/tmp/comment-list-work/after-11493/'
def sub(f,*pairs):
    p=W+'/packages/envoy/'+f; s=open(p).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,a,s.count(a)); s=s.replace(a,b)
    open(p,'w').write(s)
sub('dispatchops/comments/list.go',
 ('oldest first: its own, those in its documents, those under its questions, and the replies. ','oldest first: its own, its messages, those in its documents, those under its questions, and the replies. '),
 ('''			"The messages on an issue are not in this list yet: GET /api/v2/issues/{key}/messages lists them. " +
''',''))
p=W+'/packages/envoy/internal/dispatch/api/tests/conversations/comment_list_test.go'
s=open(p).read(); assert 'HoldsTheMessagesOfAnIssue' not in s; open(p,'w').write(s+open(H+'messages_test_part.go').read())
sub('.changes/unreleased/INFRA-10465-comment-list-Added-20270102-040000.yaml',
 ('The messages on an issue are not in this list yet; read them at `GET /api/v2/issues/{key}/messages`.','The messages on an issue stand in it too, with the ids that they have at `GET /api/v2/issues/{key}/messages`.'))

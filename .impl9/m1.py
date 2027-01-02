import sys,re,os
sys.path.insert(0,'/legion/scratch/tmp/impl9')
from ed import F,ROOT
def res(p,fn):
    """fn(list of (ours,theirs)) -> list of replacement strings"""
    t=open(ROOT+p).read()
    pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
    hs=pat.findall(t)
    out=fn(hs); assert len(out)==len(hs),p
    it=iter(out)
    t=pat.sub(lambda m:next(it),t)
    open(ROOT+p,'w').write(t); print(p,len(hs))
D='internal/dispatch/'
res('cmd/dispatch/migrate_test.go',lambda h:['\t"github.com/sjawhar/envoy/internal/dispatch/text"\n'])
res('cmd/dispatch/release_passes.go',lambda h:['\tmovedPostsCopyReleasePass = iota\n\tmovedPostWritersReleasePass\n'])
res('cmd/dispatch/worker_alone_deliveries_multiprocess_test.go',lambda h:[h[0][0]])
res(D+'api/apitest/own_dismiss.go',lambda h:[h[0][1]])
def own(h):
    t=h[0][1]; i=t.index('\t\t{Name: "system note"'); j=t.index('\t\t{Name: "rewrite\'s side question"'); return [t[:i]+t[j:]]
res(D+'api/apitest/testserver/own_dismiss.go',own)
res(D+'api/search/searchkit/search_meaning_vectors.go',lambda h:[h[0][1].replace(', "session_projects_filled"','')])
res(D+'api/server.go',lambda h:[h[0][0]])
res(D+'model/posts_model.go',lambda h:[h[0][0]])
res(D+'api/tests/conversations/agent_messages_access_test.go',lambda h:[h[0][1].split('\n',1)[1]])
res(D+'api/tests/conversations/limited_member_test.go',lambda h:['\tthreads := func(session string) []readThread {\n'])
def lock(h):
    a='\t"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"\n'
    t=h[1][1]; i=t.index('func readyAnchorArtifactSpellingFill'); j=t.index('func readyDirectPost('); return [a,t[:i]+t[j:]]+[None]*(len(h)-2)
res(D+'api/tests/rest/item_row_owner_lock_test.go',lock)
def auth(h):
    t=h[0][1]
    a='''(outbox.deliveredGraph) or the attempt's own settle does (graphstore.QueueReached), and a
// fallback copy an older build's outbox published on a session's agent subject in either form or on
// Dispatch's form of its copy (subjectnames.AgentSessionSQL); an ask a session opened, every session that follows an ask
// now, and every session an ask.follower_added event ever named (asks.Follow), so a follower added
'''
    assert a in t
    t=t.replace(a,'''(outbox.deliveredGraph) or the attempt's own settle does (graphstore.QueueReached); an ask a
// session opened, every session that follows an ask now, and every session an ask.follower_added
// event ever named (asks.Follow), so a follower added
''')
    return [t,'@@NONE@@']
res(D+'graphcensus/census_authors.go',auth)
F(D+'graphcensus/census_authors.go').sub('\t\tunion all\n@@NONE@@\t\tunion all\n','\t\tunion all\n').save()
res(D+'graphcensus/census_projections.go',lambda h:['''\ttable: "comments.author, going_requests.author, comment_deliveries, asks.author," +
		" ask_followers, block_refs.decided_by, events.payload, graph_nodes.made_by",
'''])
res(D+'outbox/role_expiry.go',lambda h:[h[0][1].replace('endsFull || keepFull || postFull','endsFull || keepFull').replace('keepFailed || postFailed ||','keepFailed ||')])
res(D+'readiness/native_attempt_keys_upgrade_test.go',lambda h:['\t\tgrant select on public.moved_posts_copy, public.projects to %[1]s;\n'])
for p in ('api/conversations/system_message.go','outbox/role_undelivered_notes.go','outbox/role_undelivered_notes_test.go','api/tests/documents/anchor_spelling_fill_test.go'):
    q=ROOT+D+p
    if os.path.exists(q): os.remove(q); print('gone',p)

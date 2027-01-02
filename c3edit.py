import os,re
R=os.environ['TMPDIR']+'/c3/packages/envoy/'; D=R+'internal/dispatch/'
def ed(p,*reps):
    s=open(p).read()
    for a,b,*n in reps:
        n=n[0] if n else 1
        c=s.count(a)
        assert c==n,(p[len(R):],a[:90],c)
        s=s.replace(a,b)
    open(p,'w').write(s)
IB='\t"github.com/sjawhar/envoy/internal/dispatch/itemblocks"\n'
DT='\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n'
A=D+'api/'
def dropimport(p):
    s=open(p).read()
    if 'itemblocks.' not in s.replace(IB,''):
        s=s.replace(IB,''); print('dropped itemblocks',p[len(R):])
    open(p,'w').write(s)
ed(A+'asks/ask_rewrite.go',('core.BlockBoundError(itemblocks.Check("body", question))','s.CheckBody(ctx, "body", question)'))
ed(A+'conversations/comment_delivery_reply.go',
 ('core.BlockBoundError(itemblocks.Check("body", *input.Body))','s.CheckBody(ctx, "body", *input.Body)'),
 ('func CommentReplyRefusal(actor','func (s *Server) CommentReplyRefusal(ctx context.Context, actor'),
 ('CommentReplyRefusal(actor, input, input.Body != nil)','s.CommentReplyRefusal(r.Context(), actor, input, input.Body != nil)'))
ed(A+'core/conversationkit/messages.go',('func MessageBody(body','func (s *Server) MessageBody(ctx context.Context, body'))
ed(A+'issues/issue_state_v2.go',('conversationkit.MessageBody(*sent','messages.MessageBody(ctx, *sent'))
for f in ('asks/ask_rewrite.go','conversations/broadcasts.go','conversations/comment_delivery_reply.go','core/conversationkit/messages.go','core/conversationkit/issue_comment.go'): dropimport(A+f)
L=A+'core/legionkit/task_dependent_notices.go'
s=open(L).read()
s=s.replace('broker *events.Broker, ','broker *events.Broker, texts *doctext.Texts, ')
s=s.replace('(ctx, tx, broker, ','(ctx, tx, broker, texts, ')
s=s.replace('core.Deps{Events: broker}','core.Deps{Events: broker, Texts: texts}')
s=s.replace('refs.PlanItemIndex(reads.Item.Index','refs.PlanItemIndex(ctx, texts, reads.Item.Index')
s=s.replace('\t"github.com/sjawhar/envoy/internal/dispatch/events"\n',DT+'\t"github.com/sjawhar/envoy/internal/dispatch/events"\n')
open(L,'w').write(s)
NE=re.compile(r'((?:AppendTaskNotices|AppendTaskNoticeMessages|AppendTaskDependentNotices|settleImportedRunReports)\([^\n]*?s\.Deps\.Events), ')
for f in ('core/checkkit/task_dependent_notices.go','core/legionkit/workflow_report_notices.go','core/legionkit/workflow_tasks.go','issues/plans.go','issues/task_launch_binding.go','issues/task_reports.go','issues/workflow_reports.go','legion/route_api_v2_issues_{key}_workflow_import+put.go','legion/route_api_v2_issues_{key}_workflow_import_continuation+put.go','legion/workflow_tasks.go','task_tester_wait_notices.go'):
    s=open(A+f).read(); s,n=NE.subn(r'\1, s.Deps.Texts, ',s); print(n,f); open(A+f,'w').write(s)
EV='\t"github.com/sjawhar/envoy/internal/dispatch/events"\n'
for f in ('legion/route_api_v2_issues_{key}_workflow_import+put.go','delivery/workflow_tasks.go'):
    s=open(A+f).read()
    s=s.replace('broker *events.Broker, issue','broker *events.Broker, texts *doctext.Texts, issue').replace('(ctx, tx, broker, issue','(ctx, tx, broker, texts, issue')
    assert EV in s; s=s.replace(EV,DT+EV); open(A+f,'w').write(s)
ed(A+'delivery/check_states_publish.go',('AppendTaskDependentNotices(ctx, tx, c.events,','AppendTaskDependentNotices(ctx, tx, c.events, c.texts,',2),('noticeClosedTests(ctx, tx, c.events,','noticeClosedTests(ctx, tx, c.events, c.texts,'))
p=A+'delivery/check_states.go'
ed(p,('\tdocs              docs.API\n','\ttexts             *doctext.Texts\n\tdocs              docs.API\n'),('events: deps.Events, docs:','events: deps.Events, texts: deps.Texts, docs:'))
s=open(p).read(); assert '\t"github.com/sjawhar/envoy/internal/dispatch/docs"\n' in s
s=s.replace('\t"github.com/sjawhar/envoy/internal/dispatch/docs"\n','\t"github.com/sjawhar/envoy/internal/dispatch/docs"\n'+DT); open(p,'w').write(s)
W=R+'cmd/dispatch-seed/write_items.go'
ed(W,('refs.PlanItemIndex(refs.NeverIndexed(','refs.PlanItemIndex(ctx, nil, refs.NeverIndexed(',2),('refs.PlanItemIndex(indexing.Held(','refs.PlanItemIndex(ctx, nil, indexing.Held('))
I=D+'refs/item_blocks.go'
ed(I,('func itemBodySource(index ItemIndex, kind ItemKind, body string, origins text.Origins, located []text.Located, carried *CarriedEdit) itemBlockSource {',
 'func itemBodySource(\n\tctx context.Context, texts *doctext.Texts, index ItemIndex, kind ItemKind, body string, origins text.Origins,\n\tlocated []text.Located, carried *CarriedEdit,\n) (itemBlockSource, error) {'),
 ('func IndexItem(\n\tctx context.Context,\n\ttx pgx.Tx,\n','func IndexItem(\n\tctx context.Context,\n\ttx pgx.Tx,\n\ttexts *doctext.Texts,\n'),
 ('PlanItemIndex(index, kind, itemID, body,','PlanItemIndex(ctx, texts, index, kind, itemID, body,'),
 ('(ItemIndexing.Moved). It reads nothing, and it is where the excerpts are cut: a writer plans in\n// its read phase, before its write phase holds a transaction id, and queues the plan there\n// (ItemIndexing.Queue).',
  '(ItemIndexing.Moved). It reads nothing but body, with texts, whose doctext.ErrNoAnswer it passes\n// on, and it is where the excerpts are cut: a writer plans in its read phase, before its write\n// phase holds a transaction id, and queues the plan there (ItemIndexing.Queue).'))
M=D+'docs/moved_block_texts.go'
ed(M,('\t\t\tblocks = itemblocks.Split(*revision.body)\n','\t\t\tif blocks, err = itemblocks.Split(ctx, nil, *revision.body); err != nil {\n\t\t\t\treturn drainedBatch{}, fmt.Errorf("divide the text of post %s: %w", revision.post, err)\n\t\t\t}\n'))
B=D+'store/storetest/base_message_index.go'
ed(B,('\tnext := itemblocks.Split(body)\n','\tnext, err := itemblocks.Split(ctx, nil, body)\n\tif err != nil {\n\t\treturn fmt.Errorf("divide the body of base message %s: %w", id, err)\n\t}\n',2))
T=D+'refs/item_blocks_test.go'
ed(T,('\tnext := itemblocks.Split(body)\n','\tnext, err := itemblocks.Split(ctx, nil, body)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n'))
T=D+'refs/moved_post_block_texts_test.go'
ed(T,('\t\tids := make([]string, len(itemblocks.Split(body)))\n','\t\tblocks, err := itemblocks.Split(ctx, nil, body)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tids := make([]string, len(blocks))\n'),
 ('\tfor index, block := range itemblocks.Split(body) {\n','\tblocks, err := itemblocks.Split(ctx, nil, body)\n\tif err != nil {\n\t\treturn err\n\t}\n\tfor index, block := range blocks {\n'),
 ('IndexItem(ctx, tx, ItemComment, p.id','IndexItem(ctx, tx, nil, ItemComment, p.id'))
T=R+'cmd/dispatch/twobuild_release_one_deleted_texts_test.go'
ed(T,('firstBlocks, firstSplit := currentBlocks(post.id), itemblocks.Split(post.first)','firstBlocks, firstSplit := currentBlocks(post.id), paragraphs(post.first)'),
 ('secondBlocks, secondSplit := currentBlocks(post.id), itemblocks.Split(post.second)','secondBlocks, secondSplit := currentBlocks(post.id), paragraphs(post.second)'),
 ('\tposts := []struct{ name, id, first, second string }','\tparagraphs := func(body string) []itemblocks.Block {\n\t\tblocks, err := itemblocks.Split(t.Context(), nil, body)\n\t\tif err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n\t\treturn blocks\n\t}\n\tposts := []struct{ name, id, first, second string }'))
T=R+'cmd/dispatch/twobuild_release_one_texts_test.go'
ed(T,('\twant := itemblocks.Split(body)[1].Text\n','\tparagraphs, err := itemblocks.Split(t.Context(), nil, body)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\twant := paragraphs[1].Text\n'))
def sub(f,*reps): ed(D+f,*reps)
sub('api/tests/conversations/comment_list_watermark_test.go',('database.Pool.Begin, refs.Owed','database.Pool.Begin, nil, refs.Owed'))
sub('api/tests/search/moved_post_seed_test.go',('database.Pool.Begin, refs.Owed','database.Pool.Begin, nil, refs.Owed'))
sub('api/tests/documents/item_blocks_test.go',('database.Pool.Begin, owed,','database.Pool.Begin, nil, owed,'),('database.Pool.Begin, apitest.Owe','database.Pool.Begin, nil, apitest.Owe',2),('database.Pool.Begin, "comment", comment','database.Pool.Begin, nil, "comment", comment'))
sub('api/tests/rest/item_row_owner_lock_test.go',('pool.Begin, owed,','pool.Begin, nil, owed,'),('pool.Begin, refs.Owed','pool.Begin, nil, refs.Owed'))
sub('docs/moved_posts_copy_test.go',('database.Pool.Begin, "comment", post','database.Pool.Begin, nil, "comment", post'))
sub('docs/moved_window_marks_test.go',('refs.IndexItem(ctx, tx, refs.','refs.IndexItem(ctx, tx, nil, refs.'))
sub('refs/owner_lock_test.go',('database.Pool.Begin, Owed{','database.Pool.Begin, nil, Owed{'))
sub('embedqueue/lock_order_test.go',('refs.PlanItemIndex(index,','refs.PlanItemIndex(context.Background(), nil, index,'))
ed(R+'AGENTS.md',('Compare `BlockBoundError(itemblocks.Check(...))` (`internal/dispatch/api/core/conversationkit/comment_create.go`).','Compare `CheckBody` (`internal/dispatch/api/core/server.go`).'))
Y=R+'checks/subject-order/depguard.yml'
s=open(Y).read()
H=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def both(m):
    assert m.group(2).count('text/fencecases|text/units16cases')==1
    return m.group(2).replace('text/fencecases|text/units16cases','text/fencecases|text/smalltextcases|text/units16cases')
s,n=H.subn(both,s); print('depguard',n); open(Y,'w').write(s)

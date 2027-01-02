import sys,re
sys.path.insert(0,'/legion/scratch/tmp/impl9')
from ed import F
D='internal/dispatch/'; T=D+'api/tests/'
def line(p,s):
    f=F(p); ls=f.t.split('\n'); hit=[i for i,l in enumerate(ls) if s in l]; assert len(hit)==1,(p,hit)
    del ls[hit[0]]; f.t='\n'.join(ls); f.save()
F('cmd/dispatch-seed/inbox_reader.go').sub('''		), tied as (
			insert into session_owners (session_id, login, first_at)
			select session, $3, $4 from unnest($1::text[]) session
		)
		insert into session_projects_filled (filled_at)
		select $4 where not exists (select from session_projects_filled)
''','''		)
		insert into session_owners (session_id, login, first_at)
		select session, $3, $4 from unnest($1::text[]) session
''').save()
M='session_projects_filled'
for p in ('cmd/dispatch/dropped_schema_test.go',D+'access/access_test.go',D+'api/apitest/testserver/direct_post_ownerless_bounds.go',T+'conversations/agent_comments_test.go',T+'conversations/limited_member_test.go',T+'rest/direct_post_backlink_counts_test.go',T+'rest/direct_post_event_readers_test.go',T+'writes/write_matrix_test.go',T+'search/search_records_request_pool_test.go'): line(p,M)
F('ARCHITECTURE.md').sub('no ask changes without an open page hearing of it, but for the two changes below.','no ask changes without an open page hearing of it, but for the change below.').sub("  `asks.RespellAnchor` hands out none: it writes the id of the document in its canonical spelling, and the ask quotes the same text of the same document as before.\n",'').save()
F(D+'refs/item_blocks.go').sub('''// (WriteItemWindows), the serving routes through their own helpers (api's lockedComment and
// lockCommentOwner, docs' lockArtifactOwner), and the anchor artifact spelling fill, which
// takes it here, one row at a time (docs.respellAnchorArtifact). A writer that reads what it writes reads
// it in a statement after this one, never in the same one.
''','''// (WriteItemWindows) and the serving routes through their own helpers (api's lockedComment and
// lockCommentOwner, docs' lockArtifactOwner). A writer that reads what it writes reads it in a
// statement after this one, never in the same one.
''').save()

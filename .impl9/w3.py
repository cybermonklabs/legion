import sys,re
sys.path.insert(0,"/legion/scratch/tmp/impl9")
from ed import F
R='/legion/scratch/tmp/impl9/w2/'; D=R+'packages/envoy/internal/dispatch/'
f=F('access/access_test.go',D); f.sub('		delete from session_projects_filled;\n','').save()
f=F('api/tests/search/search_records_request_pool_test.go',D)
f.sub('''	apitest.SeedExec(t, database, "the sessions' projects are filled", `insert into session_projects_filled default values on conflict do nothing`)
''','').save()
f=F('api/tests/search/search_as_of_keyword_reads_test.go',D); f.sub('''
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)''',' true)), false)').save()
f=F('packages/dispatch/e2e/reset.ts',R)
f.sub('  "comment_fallback_copies",\n','').sub('  "outbox_role_undelivered_notes",\n','')
for n in ['server_process_search_upkeep','workflow_step_fill','anchor_artifact_spelling_fill','meaning_vectors_stale_sweep','server_process_session_recording']:
    f.t,c=re.subn(r'  '+n+r': \{\n    class: "server",\n    reason:\n [^\n]*\n  \},\n','',f.t); assert c==1,n
f.sub('  session_projects_filled: { class: "server", reason: "marks a fill done" },\n','').save()

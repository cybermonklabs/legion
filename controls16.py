"""Each break of the past-time search by name: exact replacements that must match as often as said, or the run stops."""
import sys
D='packages/envoy/internal/dispatch/'
S,B,G=D+'api/core/search_as_of.go',D+'api/core/search_meaning_before_arms.go',D+'api/core/search.go'
F=D+'store/migrations/20261229081258_search_texts_nearest.up.sql'
A=D+'docs/copied_asks.go'
ISS="ofItsOwner = ` and a.issue_key = $3`"; PRO="ofItsOwner = ` and a.artifact_id = any(array(select d.id from artifacts d where ` + documents + `))`"
NEAR="            from public.search_texts_nearest('` + kind + `', $11, ` + cut + `, ` + project + `, $9::vector) e` + filter + `"
NODES='packages/envoy/internal/dispatch/api/core/search_as_of.go'
C={
 'texts-join-their-issues':[(S,"""    cross join lateral (select (select k.issues from text_issues_by_key k) -> ` + row + `.issue_key as at_cut offset 0) held
    cross join lateral (select held.at_cut ->> 0 as project_key, held.at_cut ->> 1 as title, held.at_cut ->> 2 as status,
                               (held.at_cut ->> 3)::timestamptz as updated_at) i`""","""    left join lateral (select x.*, x.key as at_cut from text_issues x where x.key = ` + row + `.issue_key) held on true
    cross join lateral (select held.project_key, held.title, held.status, held.updated_at) i`""")],
 'issue-time-to-the-millisecond':[(S,"(held.at_cut ->> 3)::timestamptz as updated_at","date_trunc('milliseconds', (held.at_cut ->> 3)::timestamptz) as updated_at")],
 'issue-of-no-title-without-one':[(S,"held.at_cut ->> 1 as title","nullif(held.at_cut ->> 1, '') as title")],
 'message-of-no-issue-kept':[(S,"m.kind = 'message' and held.at_cut is not null","m.kind = 'message'",2)],
 'one-arm-by-index':[(B,NEAR,"            from ` + map[bool]string{true: `(select x.id, x.covers, x.embedding <=> $9::vector as distance from public.embeddings x where x.kind = 'message_block' and x.embedding is not null and x.model = $11 and x.embedded_at <= ` + cut + ` and (` + project + `::text is null or x.project_key = ` + project + `) order by x.embedding <=> $9::vector)`, false: `public.search_texts_nearest('` + kind + `', $11, ` + cut + `, ` + project + `, $9::vector)`}[kind == \"message_block\"] + ` e` + filter + `")],
 'function-by-index':[(F,"(x.embedding <=> p_query) + 0","x.embedding <=> p_query",2)],
 'function-walks-as-of-old':[(F,"(x.embedding <=> p_query) + 0","x.embedding <=> p_query",2),(F,"order by x.embedding <=> p_query, x.id","order by x.embedding <=> p_query"),(F,"  set work_mem = '32MB'","  set work_mem = '32MB'\n  set enable_sort = off\n  set enable_seqscan = off\n  set hnsw.iterative_scan = 'relaxed_order'")],
 'post-kept-without-its-test':[(B,"on v.body = k.question || ' ' || ask_search_suffix(k.options, k.row_answer), q","on true, q"),(B,"` on v.body = m.body, q","` on true, q")],
 'changed-documents-status-of-today':[(S,"(select x.* from issues x where x.key = a.issue_key and v.search @@ q.tsq offset 0)","(select x.* from public.issues x where x.key = a.issue_key and v.search @@ q.tsq offset 0)")],
 'ended-small-read-500':[(G,"\t\terr = s.searchReadFailed(ctx, err)\n\t\ttrace.settle(ctx, response, err)","\t\ttrace.settle(ctx, response, err)")],
 'zero-vector-kept':[(F,"     where compared.distance < 'NaN'","     where compared.distance is not null")],
 'message-readable-by-all':[(B,'+" and "+searchAsOfReadable("v.project_key")+searchAuthorFilter("m.author")','+searchAuthorFilter("m.author")')],
 'hidden-nodes-ignored':[(NODES,"""                      and not ` + refs.VisibleKindRow(kind, "item_node", searchParam(seen))""","""                      and false and not ` + refs.VisibleKindRow(kind, "item_node", searchParam(seen))""")],
 'hidden-asks-shown':[(B,'searchAsOfVisibleItem("ask", windowItemUUID+"::text", seen)','"true or "+searchAsOfVisibleItem("ask", windowItemUUID+"::text", seen)')],
 'message-deleted-kept':[(B,"and m.deleted_at is null and m.created_at <= `+cut+`","and m.created_at <= `+cut+`")],
 'embedded-later-kept':[(F,"x.model = p_model and x.embedded_at <= p_by","x.model = p_model")],
 'post-status-of-today':[(S,'searchStatusFilter(searchAsOfIssueStatusOf(post+".issue_key", cut))','searchStatusFilter("(select now_issue.status from public.issues now_issue where now_issue.key = "+post+".issue_key)")')],
 'issue-text-of-today':[(B," on v.body = i.present_title\n"," on true\n")],
 'hit-shows-its-issue-of-today':[(S,"""` + asof.IssueThen("present_issue", cut, "i", "key", "project_key", "title", "status", "updated_at") + `""",""" join public.issues i on i.key = present_issue.key""")],
 'hidden-project-searched':[(G,"if parameters.namesProjects() && len(parameters.readableProjects()) == 0 {","if parameters.namesProjects() && len(parameters.readableProjects()) == 0 && parameters.Text == \"\" {")],
 'texts-of-every-project-ranked':[(S,"		wanted += searchAsOfTextsOfProject\n","		wanted += \"\"\n")],
 'document-of-no-issue-by-its-project-now':[(S,"else v.issue_key is null or v.project_key = $2 end)","else v.project_key = $2 end)")],
 'texts-of-no-issue-dropped':[(S,"else v.issue_key is null or v.project_key = $2 end)","else v.issue_key is not null and v.project_key = $2 end)")],
 'every-kind-ranked':[(S,'wanted := " and " + kinds.versionsOn("v.kind")','wanted := " and (" + kinds.versionsOn("v.kind") + " or true)"')],
 'issue-in-the-project-of-its-text':[(S,"when v.kind = 'issue' then exists (select from public.issues named_issue where named_issue.key = v.id and named_issue.project_key = $2)","when false then true")],
 'memory-for-the-whole-statement':[(S,"	_, err := tx.Exec(ctx, searchWordsMemoryReset)\n	return words, err","	return words, nil")],
 'every-message-read':[(B,"                from public.messages m\n                join `+searchAsOfVersionThen(","                from (select * from public.messages offset 0) m\n                join `+searchAsOfVersionThen(")],
 'every-message-read-whole':[(B,"                from public.messages m\n                join `+searchAsOfVersionThen(","                from (select * from public.messages z order by z.body offset 0) m\n                join `+searchAsOfVersionThen(")],
 'every-ask-read-whole':[(B,"                from `+askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor,","                from (select * from `+askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor,"),(B,"askrows.RowAnswer, askrows.CreatedAt, askrows.EditedAt))+` k\n                join `+","askrows.RowAnswer, askrows.CreatedAt, askrows.EditedAt))+` z order by z.question offset 0) k\n                join `+")],
 'every-ask-read':[(B,"                from `+askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor,","                from (select * from `+askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor,"),(B,"askrows.RowAnswer, askrows.CreatedAt, askrows.EditedAt))+` k\n                join `+","askrows.RowAnswer, askrows.CreatedAt, askrows.EditedAt))+` z offset 0) k\n                join `+")],
 'words-read-every-post':[(S,"     and not exists (select from public.` + deleted + ` d where d.id = ` + matched + ` and d.deleted_at is not null)`","     and ` + matched + ` = any(array(select d.id from public.` + deleted + ` d where d.deleted_at is null))`")],
 'text-builds-every-ask':[(A,ISS,"ofItsOwner = ` and $2::uuid is not null and $3::text is not null`"),(A,PRO,"ofItsOwner = ` and $2::uuid is not null and $3::text is not null`")],
 'text-the-documents-own-asks-alone':[(A,ISS,"ofItsOwner = ` and a.block_artifact_id = $2 and $3::text is not null`"),(A,PRO,"ofItsOwner = ` and a.block_artifact_id = $2 and $3::text is not null`")],
 'text-the-issues-asks-alone':[(A,PRO,"ofItsOwner = ` and a.issue_key = $3`")],
}
def apply(name):
    for step in C[name]:
        path,was,new=step[:3]; want=(step[3:] or [1])[0]; s=open(path).read()
        if s.count(was)!=want: sys.exit(f'PROVES NOTHING: {name}: {s.count(was)} matches in {path} for {was[:90]!r}')
        open(path,'w').write(s.replace(was,new))
if __name__=='__main__':
    if sys.argv[1]=='list': print('\n'.join(C))
    else: apply(sys.argv[1])

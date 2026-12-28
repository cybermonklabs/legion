# cases.py <url a> <url b>: the same writes in two databases that hold fixture.sql, and after each step every stored key of
# every row, compared between them and with a fresh stamp of the row. A step whose name starts with ~ may differ, because
# a mark or a fill is still to come there. unfound_issue_keys is left out, because the schema before the form has no such column. HAD is what the last step has to hold on both sides. ONLY names the cases to run, with commas between them, SAY=1 prints each such difference.
import collections,os,re,subprocess,sys
W=os.path.dirname(os.path.abspath(__file__)); T=W; A,B=sys.argv[1:3]; only=os.environ.get('ONLY','')
KEYS="array['target_project_key','target_project_keys','target_owner_required','target_parties','source_rule_required','words_unread','copied_project_keys','copied_owner_required','copied_parties','item_claim_issue_keys','item_claims_unread','item_own_claimed','item_words_unread','subject_project']"
GONE="array['id','event_at','updated_at','recorded_at','checked_at','created_at','facts_at','written_at','at','seq','xid','writer_xid','closed_at','opened_at','merged_at','started_at','ended_at','left_at','generation','due_at','ci_head_version','queued_at','read_at','first_unread_at','first_stored_at','last_message_at','unfound_issue_keys']"
SNAP=f"""create or replace function pg_temp.snap(step text) returns setof text language plpgsql as $$ declare r record; begin
 for r in select c.relname from pg_class c join pg_attribute a on a.attrelid=c.oid and a.attname='source_rule_required' and not a.attisdropped where c.relkind='r' and c.relnamespace='public'::regnamespace loop
  return query execute format('select ''K|'' || %L || ''|'' || %L || ''|'' || left(regexp_replace((to_jsonb(t) - {KEYS.replace("'","''")} - {GONE.replace("'","''")})::text, ''[0-9]{{4}}-[0-9][0-9]-[0-9][0-9][T ][0-9:.+]+'', ''T'', ''g''), 400) || ''|'' || (select jsonb_object_agg(e.key,e.value order by e.key)::text from jsonb_each(to_jsonb(t)) e where e.key = any({KEYS.replace("'","''")})) from public.%I t', step, r.relname, r.relname);
 end loop; end $$;
"""
fx=[l for l in open(T+'/fixture.sql').read().split('\n') if l.startswith('insert into ')]
sha=lambda c: c*20
HANG=set('''merge_bot_pull_request_claims pull_request_former_heads pull_request_texts'''.split())-{'pull_request_former_heads'}
def own(n,c,repo='acme/widgets'): return rows(n,c,repo,True)
def rows(n,c,repo='acme/widgets',after=False):
    "one row of every table that can be about pull request n at commit c, stored before the pull request or after"
    o=[]
    for l in fx:
        t=l.split()[2]
        if t in('projects','issues','pull_request_heads','delivery_pull_requests','pull_request_former_heads','merge_window_repositories','merge_window_code_owners') or (t in HANG)!=after: continue
        l=l.replace('7a'*20,sha(c)).replace("repeat('7a',20)",f"'{sha(c)}'").replace('176',str(n)).replace("0000000000aa",f"000000{n:04d}aa").replace("0000000000bb",f"000000{n:04d}bb").replace('acme/widgets',repo)
        if t=='merge_bot_stagings': l=l.replace('members, sha, commits)','members, sha, commits, ended_at)').replace("'[]') on conflict","'[]', now()) on conflict")
        if t=='merge_bot_groups': l=l.replace("now(), 1, 'x'",f"now(), {n}, 'x'")
        if t=='ci_check_maps': l=re.sub(r"'x', '\{\}'|'x'",lambda m: m.group(0).replace("'x'",f"'{c}'"),l)
        l=l.replace(' on conflict do nothing','')
        if t in('ci_check_runs','ci_check_suites','ci_workflow_runs','ci_workflow_jobs','delivery_runs','deploys','merge_bot_run_causes','merge_bot_staging_cancels','delivery_run_jobs','delivery_run_warnings'): l=re.sub(r"(?<![\w\[-])1(?=[,)])",str(n),l)
        if t=='merge_bot_staging_pushes': l=l.replace("1, 'x', 'x')",f"1, 'staging-{n}', 'x')").replace(f"{n}, 'x', 'x')",f"{n}, 'staging-{n}', 'x')")
        if t=='ci_check_map_heads': l='delete from ci_check_map_heads;\n'+l
        o.append(l)
    return '\n'.join(o)+'\n'
mark=lambda *n,repo='acme/widgets': "select set_config('dispatch.pull_request_item_writers', '["+','.join(f'"{repo}#{x}"' for x in n)+"]', true);\n"
unmark="select set_config('dispatch.pull_request_item_writers', '[]', true);\n"
settle="select count(public.settle_pull_request_item_claim_marks(m.repo, m.number)) from (select distinct repo, number from pull_request_item_claim_marks) m;\n"
def head(n,c,key='HEAD-76',title=None,src='title_body',ref=None,repo='acme/widgets',via='null',complete='true'):
    k='null' if key is None else f"'{key}'"; title=title or (f'{key}: the work' if key and src=='title_body' else 'The work')
    return f"insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at, attribution_rule, merge_commit_sha, attribution_complete, facts_at, read_via) values ('{repo}',{n},'{sha(c)}','{ref or 'work-'+str(n)}','main','open',{k},'{src if key else 'none'}','{title}','https://github.com/{repo}/pull/{n}',now(),now(),1,'',{complete},now(),{via});\n"
def push(n,c,repo='acme/widgets'): return f"update pull_request_heads set head_before_sha=head_sha, head_sha='{sha(c)}', event_at=clock_timestamp() where repo='{repo}' and number={n};\ninsert into pull_request_former_heads (repo, number, head_sha) select repo, number, head_before_sha from pull_request_heads where repo='{repo}' and number={n} on conflict do nothing;\n"
def words(n,title='The work',**f):
    v={'TitleKeys':[],'CitedIssues':[],'BranchKeys':[],'CommitKeys':[],'BodyTrailerKeys':[],'CommitTrailerKeys':[],'TitleOnlyKeys':[],'HeadRepo':'acme/widgets'}; v.update(f)
    import json
    return f"update pull_request_items i set own_claims_unread=false, own_words_unread=false, own_inputs=jsonb_build_object('version',1,'head_sha',h.head_sha,'base_ref',h.base_ref,'head_ref',h.head_ref,'title',h.title,'event_at',h.event_at,'url',h.url,'inputs','{json.dumps(v)}'::jsonb) from pull_request_heads h where h.repo=i.repo and h.number=i.number and i.number={n};\nselect refresh_pull_request_item_claims('acme/widgets',{n});\n"
def delivered(n,key='HEAD-76',cited='{}',**f):
    a=dict(title='{}',branch='{}',commit='{}',body='{}',trailer='{}',only='{}'); a.update(f); k='null' if key is None else f"'{key}'"
    return f"insert into delivery_pull_requests (repo, number, title, url, author, issue_key, merged_at, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo, attribution_inputs_stale) values ('acme/widgets',{n},'x','https://github.com/acme/widgets/pull/{n}','octocat',{k},now(),'{a['title']}','{cited}','{a['branch']}','{a['commit']}','{a['body']}','{a['trailer']}','{a['only']}','acme/widgets',false);\n"
link=lambda n,key='GDGT-1': f"insert into issue_external_links (issue_key, url, kind) values ('{key}','https://github.com/acme/widgets/pull/{n}','url');\n"
unlink=lambda n,key='GDGT-1': f"delete from issue_external_links where issue_key='{key}' and url like '%/pull/{n}';\n"
mv=lambda n,key,src='title_body': f"update pull_request_heads set issue_key='{key}', attribution_source='{src}', title='{key}: moved', event_at=clock_timestamp() where number={n};\n"
commit_rows="insert into ci_check_runs (check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub) values ({i},'acme/widgets','{s}',now(),now(),1,1,'x',true);\ninsert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery) values ('acme/widgets',1,'{s}','c{i}',true,now(),now(),1,1,'x');\ninsert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub) values ({i},1,'acme/widgets','{s}',now(),now(),1,1,'x',true);\ninsert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery) values ({i},'acme/widgets','{s}',{i},1,'completed',now(),now(),1,1,'x');\ninsert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url) values ('acme/widgets',{i},'pr_checks','{s}',now(),now(),'x');\ninsert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ('acme/widgets','{s}','{s}',false,now());\ninsert into commit_pull_reads (repo, sha, not_before) values ('acme/widgets','{s}',now());\ninsert into branch_commits (repo, branch, sha, on_branch) values ('acme/widgets','main','{s}',false);\n"
early=lambda i,c: commit_rows.replace('{i}',str(i)).replace('{s}',sha(c))
W1=mark(180)
S=collections.OrderedDict()
S['1a rows before the pull request']=[('rows stored',rows(180,'8a')),('head stored',W1+head(180,'8a')),('the rows that need a head',own(180,'8a')),('moved',mv(180,'GDGT-1')),('pushed',push(180,'8b')),('head deleted','delete from pull_request_heads where number=180;')]
S['1b a check before its push']=[('opened',W1+head(180,'8a')),('check, status and runs of a commit that nobody pushed',early(9001,'8b')),('pushed',push(180,'8b')),('moved',mv(180,'GDGT-1')),('checks of the next commit',early(9002,'8c')),('pushed again',push(180,'8c')),('moved back',mv(180,'HEAD-76')),('late checks of the first commits',early(9003,'8a').replace("'acme/widgets','8a","'acme/widgets','8a"))]
S['1c a check before a linked push']=[('link',link(180)),('early check',early(9001,'8b')),('opened at another commit',W1+head(180,'8a','GDGT-1',src='external_link')),('pushed',push(180,'8b')),('words read',words(180)),('pushed again',push(180,'8c')),('unlinked',W1+unlink(180)+settle)]
S['1d an early check of two pull requests']=[('early check',early(9001,'8b')),('first opened',W1+head(180,'8b')),('second opened at the same commit',mark(181)+head(181,'8b','GDGT-1')),('first pushed on',W1+push(180,'8c')),('second deleted',mark(181)+'delete from pull_request_heads where number=181;')]
base=[('rows and head',rows(180,'8a')+W1+head(180,'8a',None)+own(180,'8a'))]
S['2a link']=base+[('joined',link(180)+settle),('head follows the link',W1+"update pull_request_heads set issue_key='GDGT-1', attribution_source='external_link' where number=180;"),('words read',words(180)),('left',unlink(180)+settle),('head follows',W1+"update pull_request_heads set issue_key=null, attribution_source='none' where number=180;")]
S['2b title']=base+[('joined',W1+mv(180,'GDGT-1')),('left',W1+"update pull_request_heads set issue_key=null, attribution_source='none', title='The work' where number=180;")]
S['2c branch']=base+[('joined',W1+"update pull_request_heads set issue_key='GDGT-1', attribution_source='branch', head_ref='GDGT-1/work' where number=180;"),('left',W1+"update pull_request_heads set issue_key=null, attribution_source='none', head_ref='work' where number=180;")]
S['2d commit']=base+[('joined',W1+"update pull_request_heads set issue_key='GDGT-1', attribution_source='commit_message', commit_keys='{GDGT-1}', commit_trailer_keys='{}', commit_keys_head=head_sha, commit_keys_base=base_ref, commit_keys_version=1 where number=180;"),('words read with it',words(180,CommitKeys=['GDGT-1'])),('left',W1+"update pull_request_heads set issue_key=null, attribution_source='none', commit_keys='{}' where number=180;"+words(180))]
S['2e trailer']=base+[('joined',W1+"update pull_request_heads set commit_keys='{}', commit_trailer_keys='{GDGT-1}', commit_keys_head=head_sha, commit_keys_base=base_ref, commit_keys_version=1 where number=180;"),('words read with it',words(180,CommitTrailerKeys=['GDGT-1'],BodyTrailerKeys=['HEAD-77'])),('left',W1+"update pull_request_heads set commit_trailer_keys='{}' where number=180;"+words(180))]
S['2f cited issue']=[('an issue that links the cited one',"insert into issue_external_links (issue_key, url, kind) values ('GDGT-1','https://github.com/acme/widgets/issues/60','url');\n")]+base+[('joined',words(180,CitedIssues=['https://github.com/acme/widgets/issues/60'])),('the link of the cited issue goes',"delete from issue_external_links where url like '%/issues/60';\n"+settle),('words without it',words(180))]
S['2g delivery row']=base+[('joined',W1+delivered(180,'GDGT-1',title='{GDGT-1}')),('its issue changes',"update delivery_pull_requests set issue_key='HEAD-77', attribution_inputs_stale=true where number=180;"),('left','delete from delivery_pull_requests where number=180;')]
S['2h an issue goes away']=[('rows and head',rows(180,'8a')+W1+head(180,'8a','GDGT-1')+own(180,'8a')),('its project moves to another repository',"update projects set default_repo='acme/other' where key='GDGT';\n"+settle)]
S['3a delivery row beside the head']=[('rows, head and delivery row',rows(180,'8a')+W1+head(180,'8a')+own(180,'8a')+delivered(180,'HEAD-76',title='{HEAD-76}')),('moved',mv(180,'GDGT-1')+"update delivery_pull_requests set issue_key='GDGT-1', attribution_inputs_stale=true where number=180;"),('head deleted','delete from pull_request_heads where number=180;'),('delivery row deleted','delete from delivery_pull_requests where number=180;')]
S['3b an older build inserts a head']=[('rows',rows(180,'8a')),('~ before the settle',unmark+head(180,'8a','GDGT-1')),('settled',settle),('the rows that need a head',own(180,'8a'))]
S['3c an older build moves a head']=[('rows and head',rows(180,'8a')+W1+head(180,'8a')+own(180,'8a')),('~ before the settle',unmark+mv(180,'GDGT-1')),('settled',settle)]
S['3d an older build pushes']=[('rows and head',rows(180,'8a')+W1+head(180,'8a')+own(180,'8a')),('early check',early(9001,'8b')),('~ before the settle',unmark+push(180,'8b')),('settled',settle)]
S['3e an older build inserts a delivery row, no head']=[('rows',rows(180,'8a')),('~ before the settle',unmark+delivered(180,'GDGT-1',title='{GDGT-1}')),('settled',settle)]
S['3f an older build changes and deletes a delivery row']=[('rows, head and delivery row',rows(180,'8a')+W1+head(180,'8a')+own(180,'8a')+delivered(180)),('~ before the settle',unmark+"update delivery_pull_requests set issue_key='GDGT-1' where number=180;"),('settled',settle),('~ deleted',"delete from delivery_pull_requests where number=180;"),('settled',settle)]
S['3g an older build deletes a head']=[('rows and head',rows(180,'8a')+W1+head(180,'8a')+own(180,'8a')),('~ before the settle',unmark+'delete from pull_request_heads where number=180;'),('settled',settle)]
UP='acme/upstream'; WF=mark(5,repo=UP)
S['4a read through a fork']=[('rows of the commit in the fork',rows(180,'8a')),('early check of the next commit',early(9001,'8b')),('head stored in the upstream repository',WF+head(5,'8a','GDGT-1',repo=UP,via="'acme/widgets'")),('pushed',push(5,'8b',repo=UP)),('moved',mv(5,'HEAD-76')),('no longer read through it',f"update pull_request_heads set read_via=null where number=5;"),('read through it again',f"update pull_request_heads set read_via='acme/widgets' where number=5;"),('head deleted','delete from pull_request_heads where number=5;')]
S['4b a repository in other letters']=[('rows',rows(180,'8a',repo='Acme/Widgets')),('head',mark(180)+head(180,'8a','GDGT-1',repo='Acme/Widgets')+own(180,'8a',repo='Acme/Widgets')),('pushed',push(180,'8b',repo='Acme/Widgets')),('moved',mv(180,'HEAD-76'))]
def psql(sql):
    r=subprocess.run(['psql','-d',A,'-XqAt','-v','ON_ERROR_STOP=1','-c',sql],text=True,capture_output=True)
    if r.returncode: sys.exit(r.stderr[:500])
    return r.stdout.split()
# The tables that hold targets now. A table that the unfill does not know would be left out of the comparison, so it ends the run.
ruled=set(psql("select c.relname from pg_class c join pg_attribute a on a.attrelid=c.oid and a.attname='target_project_keys' and not a.attisdropped join pg_attribute s on s.attrelid=c.oid and s.attname='source_rule_required' and not s.attisdropped where c.relkind='r' and c.relnamespace='public'::regnamespace"))
known=[l for l in open(T+'/unfill.sql').read().split('\n') if l.strip()]
named=lambda l: l.split('public.')[1].split()[0]
strange=ruled-{named(l) for l in known}-{'pull_request_items','pull_request_item_heads','pull_request_heads','delivery_pull_requests'}
if strange or not ruled: sys.exit(f'ERROR the unfill knows nothing of {sorted(strange)}, of {len(ruled)} tables')
unfill=''.join(l+'\n' for l in known if named(l) in ruled)
release='set constraints all immediate; set constraints all deferred;\n'+unfill+''.join(f"alter table {t} disable trigger user; update {t} set item_claim_issue_keys=null,item_claims_unread=null,item_own_claimed=null,item_words_unread=null; alter table {t} enable trigger user;\n" for t in('pull_request_heads','delivery_pull_requests'))+''.join(f"alter table {t} disable trigger user; delete from {t}; alter table {t} enable trigger user;\n" for t in('pull_request_item_heads','pull_request_items'))
tables=[l.split('public.')[1].split()[0] for l in unfill.split('\n') if l.strip()]
order=[t for t in ('ci_check_maps','ci_workflow_runs','merge_window_merge_groups','merge_bot_groups','delivery_runs','merge_bot_stagings','deploys') if t in ruled]; order+=[t for t in tables if t not in order+['events','pull_request_items','pull_request_heads','delivery_pull_requests','pull_request_item_heads']]+['events']
fillrows=''.join(f"update {t} set target_project_keys=target_project_keys where {'type ~ $x$^(deploy|merge_bot.group|merge_window.stack|issue.deployed|issue.pull)$x$ and ' if t=='events' else ''}(target_project_keys is null or source_rule_required is null or words_unread is null);\n" for t in order)
fillheads=''.join(f"update {t} set target_project_keys=target_project_keys where target_project_keys is null;\n" for t in('pull_request_heads','delivery_pull_requests'))
fillitems=''.join(f"select count(public.fill_pull_request_item_claims(repo, number)) from (select distinct repo, number from {t} where item_claim_issue_keys is null or item_claims_unread is null) x;\n" for t in('pull_request_heads','delivery_pull_requests'))+settle
begun="delete from key_fills; insert into key_fills (table_name, started_at) select unnest('{%s}'::text[]), now();\n"
stored=rows(180,'8a')+W1+head(180,'8a','GDGT-1')+own(180,'8a')+push(180,'8b')+early(9001,'8b')+mark(181)+head(181,'8e')+delivered(181)
S['5a rows filled before the items']=[('stored',stored),('~ as the release before stored them',release+begun%'pull_request_heads'),('~ rows filled first',begun%','.join(tables)+fillrows),('~ then the claims',fillitems+fillheads),('then the rows again',fillrows)]
S['5b items filled before the rows']=[('stored',stored),('~ as the release before stored them',release+begun%'pull_request_heads'),('~ the claims first',fillitems+fillheads),('then the rows',begun%','.join(tables)+fillrows)]
S['5c a write while half is filled']=[('stored',stored),('~ as the release before stored them',release+begun%'pull_request_heads'),('~ rows filled first',begun%','.join(tables)+fillrows),('~ a push and a move',W1+push(180,'8c')+mv(180,'HEAD-76')),('then the claims and the rows',fillitems+fillheads+fillrows)]
# A row of a table whose fill has not begun, but that holds keys, beside a head that has none.
headsonly='set constraints all immediate; set constraints all deferred;\n'+''.join(f"alter table {t} disable trigger user; update {t} set item_claim_issue_keys=null,item_claims_unread=null,item_own_claimed=null,item_words_unread=null,target_project_keys=null,source_rule_required=null,words_unread=null; alter table {t} enable trigger user;\n" for t in('pull_request_heads','delivery_pull_requests'))+''.join(f"alter table {t} disable trigger user; delete from {t}; alter table {t} enable trigger user;\n" for t in('pull_request_item_heads','pull_request_items'))
S['5d a filled row beside an unfilled head']=[('stored',stored),('~ the heads and items as before',headsonly+begun%'pull_request_heads,pull_request_heads_item_claims'),('~ the claims',fillitems+fillheads),('then the rows',begun%','.join(tables)+fillrows)]
S['5e a push to an unfilled head beside filled rows']=[('stored',stored),('~ the heads and items as before',headsonly+begun%'pull_request_heads,pull_request_heads_item_claims'),('~ a push',W1+push(180,'8c')),('then the claims and the rows',begun%','.join(tables)+fillitems+fillheads+fillrows)]
S['5f rows filled, then a new pull request without a fill']=[('early rows',rows(182,'8a')+early(9001,'8b')),('opened',mark(182)+head(182,'8a','GDGT-1')),('pushed',push(182,'8b')),('moved',mv(182,'HEAD-76'))]
restamp=''.join(f"update {t} set target_project_keys=target_project_keys{' where type ~ $x$^(deploy|merge_bot.group|merge_window.stack|issue.deployed|issue.pull)$x$' if t=='events' else ''};\n" for t in ['pull_request_items','pull_request_item_heads','pull_request_heads','delivery_pull_requests']+order)
def first(n,c): return head(n,c,'GDGT-1')
def pushed_over(n,before,after): return f"update pull_request_heads set head_before_sha='{sha(before)}', head_sha='{sha(after)}', event_at=clock_timestamp() where number={n};\n"+''.join(f"insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets',{n},'{sha(c)}') on conflict do nothing;\n" for c in before.split())
WATCH={}
known=W1+delivered(180,'GDGT-1',title='{GDGT-1}')
S['6a a check, then the first head of a known item']=[('early check',early(9001,'8b')),('the item, through a delivery row',known),('its first head',W1+first(180,'8b'))]
S['6b a known item, then a check, then the first head']=[('the item, through a delivery row',known),('early check',early(9001,'8b')),('its first head',W1+first(180,'8b'))]
S['6c the same, by an older build']=[('the item, through a delivery row',known),('early check',early(9001,'8b')),('~ its first head, before the settle',unmark+first(180,'8b')),('settled',settle)]
S['6d a push whose replaced commit was never stored']=[('head',W1+first(180,'8a')),('checks of the replaced and of the new commit',early(9001,'8b')+early(9002,'8c')),('pushed',W1+pushed_over(180,'8b','8c'))]
S['6e the same, by an older build']=[('head',W1+first(180,'8a')),('checks of the replaced and of the new commit',early(9001,'8b')+early(9002,'8c')),('~ pushed, before the settle',unmark+pushed_over(180,'8b','8c')),('settled',settle)]
S['6f a first head whose replaced commit was never stored']=[('early checks',early(9001,'8b')+early(9002,'8c')),('the item, through a delivery row',known),('~ first head, by an older build',unmark+first(180,'8c')+f"update pull_request_heads set head_before_sha='{sha('8b')}' where number=180;\ninsert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets',180,'{sha('8b')}');\n"),('settled',settle)]
def late(n,before):
    "a push that is older than the stored one: it changes nothing of the head, and stores the commit that it replaced as recordFormerHead does"
    at="now() - interval '1 hour'"
    return f"""update pull_request_heads set head_sha = head_sha where repo='acme/widgets' and number={n};
insert into pull_request_former_heads (repo, number, head_sha, event_at)
    select h.repo, h.number, '{sha(before)}', {at} from pull_request_heads h
    where h.repo = 'acme/widgets' and h.number = {n} and h.state = 'open' and (greatest(h.closed_at, h.opened_at) is null or {at} > greatest(h.closed_at, h.opened_at))
    on conflict (repo, number, head_sha) do update set event_at = greatest(pull_request_former_heads.event_at, excluded.event_at);
"""
newer=[('head',W1+first(180,'8a')),('the newer push',W1+push(180,'8c')),('checks of the commit that no push has named yet',early(9001,'8b'))]
S['6g an older push arrives after a newer one']=newer+[('the older push',W1+late(180,'8b'))]
S['6h the same, by an older build']=newer+[('~ the older push, before the settle',unmark+late(180,'8b')),('settled',settle)]
def readback(n,after):
    "a pull request read from GitHub: the new head replaces the stored one, and no former head is stored"
    return f"update pull_request_heads set head_before_sha=null, head_sha='{sha(after)}', event_at=clock_timestamp() where repo='acme/widgets' and number={n};\n"
def closed(n):
    "a close that merges nothing: it deletes the former heads, as endHeadLifetime does"
    return f"update pull_request_heads set state='closed', closed_at=clock_timestamp() where repo='acme/widgets' and number={n};\ndelete from pull_request_former_heads where lower(repo)='acme/widgets' and number={n};\n"
queued="insert into pull_request_items (repo, number, item_claims_unread, item_words_unread) values ('acme/widgets',180,true,true) on conflict (repo, number) do nothing;\n"
fillall=begun%','.join(tables)+fillrows
bothchecks=early(9001,'8b')+early(9002,'8c')
S['6i a head read back over a commit, no former head']=[('head',W1+first(180,'8b')),('read back',W1+readback(180,'8c')),('checks of both commits',bothchecks)]
S['6j the same, by an older build']=[('head',W1+first(180,'8b')),('~ read back, before the settle',unmark+readback(180,'8c')),('settled',settle),('checks of both commits',bothchecks)]
S['6k a close deletes the former heads, by an older build']=[('head',W1+first(180,'8b')),('~ a push and a close, before the settle',unmark+push(180,'8c')+closed(180)),('settled',settle),('checks of both commits',bothchecks)]
unfilled=[('head',W1+first(180,'8b')),('~ as the release before stored it',release+begun%'pull_request_heads')]
S['6l an unfilled head read back, by an older build']=unfilled+[('~ read back',unmark+readback(180,'8c')),('settled and filled',settle+fillitems+fillheads+fillall),('checks of both commits',bothchecks)]
S['6m an unfilled head whose item is queued']=unfilled+[('~ queued',queued),('~ filled',fillitems+fillheads+fillall),('checks of both commits',bothchecks)]
S['6n the same, then read back']=unfilled+[('~ queued',queued),('~ read back',W1+readback(180,'8c')),('filled',fillitems+fillheads+fillall),('checks of both commits',bothchecks)]
S['6o a commit replaced before the migration']=[('head',W1+first(180,'8b')),('~ read back, then as the release before stored it',W1+readback(180,'8c')+release+begun%'pull_request_heads'),('filled',fillitems+fillheads+fillall),('checks of both commits',bothchecks)]
S['6p an unfilled head whose item is queued, then a close deletes its former head']=[('head and push',W1+first(180,'8b')+push(180,'8c')),('~ as the release before stored it',release+begun%'pull_request_heads'),('~ queued',queued),('~ closed',W1+closed(180)),('filled',fillitems+fillheads+fillall),('checks of both commits',bothchecks)]
S['6q an unfilled head whose item a reader queues and whose words are read before the fill']=unfilled+[('~ queued',queued),('~ words read',words(180,TitleKeys=['GDGT-1'])),('filled',fillitems+fillheads+fillall),('checks of both commits',bothchecks)]
fillsall=fillitems+fillheads+fillall
S['7a a link before the fill, on a pull request with a delivery row alone']=[('delivery row',W1+delivered(180,None)),('~ as the release before stored it',release+begun%'pull_request_heads'),('~ link',link(180)+settle),('filled',fillsall),('rows about it',rows(180,'8b'))]
S['7b its issue changes before the fill']=[('delivery row',W1+delivered(180,'GDGT-1',title='{GDGT-1}')),('~ as the release before stored it',release+begun%'pull_request_heads'),('~ the issue moves to another repository',"update issues set repo='acme/other' where key='GDGT-1';\n"+settle),('filled',fillsall),('rows about it',rows(180,'8b'))]
through="update pull_request_heads set read_via='octo/fork', event_at=clock_timestamp() where number=180;\n"
forkchecks=bothchecks.replace("'acme/widgets'","'octo/fork'")
S['7c a head that is read through a fork only after a push']=[('head',W1+first(180,'8b')),('pushed',W1+push(180,'8c')),('read through the fork',W1+through),('the fork checks both commits',forkchecks)]
S['7d the same, by an older build, with the checks first']=[('head',W1+first(180,'8b')),('pushed',W1+push(180,'8c')),('the fork checks both commits',forkchecks),('~ read through the fork, before the settle',unmark+through),('settled',settle)]
S['7e the same, then a close deletes its former heads']=[('head',W1+first(180,'8b')),('pushed',W1+push(180,'8c')),('read through the fork',W1+through),('closed',W1+closed(180)),('the fork checks both commits',forkchecks)]
for name in S:
    if name[0] in '67': WATCH[name]=('8b','8c')
# The commits that the pull request had, whose checks have to hold its project at the end of the case. Both databases can
# lose one alike, which their comparison does not show.
HAD={'6a':'8b','6b':'8b','6c':'8b','6d':'8b 8c','6e':'8b 8c','6f':'8b 8c','6g':'8b','6h':'8b','6i':'8b 8c','6j':'8b 8c','6k':'8b 8c','6l':'8b 8c','6m':'8b','6n':'8b 8c','6p':'8b 8c','6q':'8b','7c':'8b 8c','7d':'8b 8c','7e':'8b 8c'}
def run(db,steps):
    q="\\set ON_ERROR_STOP 1\nset client_min_messages=error; set statement_timeout=0; set lock_timeout=0;\n"+SNAP+"select count(setval(c.oid::regclass, 100000)) from pg_class c where c.relkind='S' and c.relnamespace='public'::regnamespace;\n"+"begin;\n"+''.join(f"\\echo @{i}\n{sql}\nselect pg_temp.snap('{i}');\nsavepoint fresh;\n{restamp}select pg_temp.snap('{i+1000}');\nrollback to savepoint fresh;\n" for i,(_,sql) in enumerate(steps))+"rollback;\n"
    r=subprocess.run(['psql','-d',db,'-XqAt'],input=q,text=True,capture_output=True)
    if r.returncode or 'ERROR' in r.stderr: return r.stderr[:700] or f'psql ended with {r.returncode}',None
    got=collections.defaultdict(lambda: collections.defaultdict(list))
    for l in r.stdout.split('\n'):
        if l.startswith('K|'): _,i,t,rest=l.split('|',3); ident,keys=rest.rsplit('|',1); got[int(i)][(t,ident)].append(keys)
    return None,got
# The schema before the form records a replaced commit a second time, without its branch, and the form never does.
# Where the head is gone, the form also takes the issue that the title of the merged row names, and its project. Nothing else may differ.
ADDED={('3a delivery row beside the head','head deleted'):('HEAD','HEAD-76')}
def takes(added,before,after):
    "whether each row holds the added project and issue after the form, and otherwise what it held before it"
    project,issue=added; load=__import__('json').loads; before,after=[load(k) for k in before],[load(k) for k in after]
    def less(row): return {**row,'target_project_keys':[p for p in row['target_project_keys'] or [] if p!=project],**({'item_claim_issue_keys':[k for k in row['item_claim_issue_keys'] or [] if k!=issue]} if 'item_claim_issue_keys' in row else {})}
    order=lambda row: __import__('json').dumps(row,sort_keys=True)
    return bool(before) and all(project not in row['target_project_keys'] for row in before) and all(project in row['target_project_keys'] for row in after) and sorted(map(order,before))==sorted(order(less(row)) for row in after)
def doubled(held):
    "the records of a commit without a branch, where the pull request has the same commit recorded with one"
    of=lambda k: tuple(__import__('json').loads(k[1])[c] for c in('repo','number','head_sha','read_via')); records=[k for k in held if k[0]=='pull_request_item_heads']
    named={of(k) for k in records if '"head_ref": ""' not in k[1]}
    return [k for k in records if '"head_ref": ""' in k[1] and of(k) in named]
total=bad=twice=0; stale=collections.Counter()
if __name__=='__main__':
  for name,steps in S.items():
    if only and not name.startswith(tuple(only.split(','))): continue
    ea,a=run(A,steps); eb,b=run(B,steps)
    if ea or eb: print(f"{name}: ERROR {ea or ''} // {eb or ''}"); bad+=1; continue
    for i,(label,_) in enumerate(steps):
        x,y=a[i],b[i]; again=doubled(x); twice+=len(again); x={k:v for k,v in x.items() if k not in again}; d=[k for k in set(x)|set(y) if sorted(x.get(k,[]))!=sorted(y.get(k,[]))]; n=sum(map(len,x.values())); loose=label.startswith('~'); total+=1
        if added:=ADDED.get((name,label)):
            other=[k for k in d if not takes(added,x.get(k,[]),y.get(k,[]))]
            print(f"   {name} / {label}: {len(d)-len(other)} rows take the project {added[0]} too"); bad+=not d; d=other
        if doubled(y): bad+=1; print(f"X DOUBLED b {name} / {label}: {doubled(y)[:2]}")
        bad+=(bool(d) and not loose) or not n
        print(f"{'  ' if not d else '~ ' if loose else 'X '}{name} / {label.lstrip('~ ')}: {n} rows, {len(d)} differ {dict(collections.Counter(k[0] for k in d)) if d else ''}")
        for side,held,new in(('a',a[i],a[i+1000]),('b',b[i],b[i+1000])):
            w=[k for k in set(held)|set(new) if sorted(held.get(k,[]))!=sorted(new.get(k,[]))]
            stale[side]+=bool(w) and not loose
            if w: print(f"   STALE {side} {name} / {label}: {len(w)} rows change when they are stamped again {dict(collections.Counter(k[0] for k in w))}")
        for c in WATCH.get(name,()):
            for side,held in(('a',a[i]),('b',b[i])):
                v=[__import__('json').loads(x) for k,xs in held.items() if k[0]=='ci_check_runs' and sha(c) in k[1] for x in xs]
                for x in v: print(f"   {side} the check of {c}: {x['target_project_keys']} unread={x['words_unread']} source={x['source_rule_required']}")
        for c in HAD.get(name.split()[0],'').split() if i==len(steps)-1 else ():
            for side,held in(('a',a[i]),('b',b[i])):
                v=[__import__('json').loads(x) for k,xs in held.items() if k[0]=='ci_check_runs' and sha(c) in k[1] for x in xs]
                if not v or any('GDGT' not in x['target_project_keys'] for x in v): bad+=1; print(f"X LOST {side} {name}: the check of {c} holds {[x['target_project_keys'] for x in v]}, and the pull request had that commit")
        for k in ([] if loose and not os.environ.get('SAY') else sorted(d)[:3]): print('       ',k[0],k[1][:110],'\n          a',x.get(k),'\n          b',y.get(k))
  print(f"CASES {total} states compared, {bad} that must agree differ; states with a stale row: a {stale['a']}, b {stale['b']}; second records of a commit: a {twice}, b none allowed")
  sys.exit(1 if bad or stale['b'] or not total else 0)

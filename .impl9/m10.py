# m10.py <tree with conflict markers> <out dir>: solves the conflicts of HEAD with the group g0102-5b
import re,subprocess,os,sys
C='/legion/scratch/tmp/impl9/clone'; T=sys.argv[1]; X=sys.argv[2].rstrip('/')+'/'
S='packages/envoy/internal/dispatch/'
pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def show(p): return subprocess.run(['git','-C',C,'show',f'{T}:{p}'],capture_output=True,text=True,check=True).stdout
def put(p,t):
    assert '<<<<<<<' not in t,p; os.makedirs(os.path.dirname(X+p),exist_ok=True); open(X+p,'w').write(t); print('solved',p)
def sub(a,b,t): assert t.count(a)==1,(a[:70],t.count(a)); return t.replace(a,b)
def drop(rx,t): n=re.sub(rx,'',t); assert n!=t,rx; return n
def res(p,fn,after=lambda t:t):
    t=show(p); h=pat.findall(t)
    if not h: print('no conflict',p); return
    out=fn(h); assert len(out)==len(h),(p,len(h)); it=iter(out); put(p,after(pat.sub(lambda m:next(it),t)))
res('docs/site/src/content/docs/dispatch/running-dispatch.md',lambda h:[sub('the workflow step order fill, ','',h[0][0])])
res('packages/envoy/ARCHITECTURE.md',lambda h:[sub('but for the two changes below.','but for the change below.',drop(r'  `asks\.RespellAnchor`[^\n]*\n',h[0][0]))])
res('packages/envoy/cmd/dispatch/roles_test.go',lambda h:[sub(' "anchor artifact spelling fill",','',h[0][0])])
res('packages/envoy/cmd/dispatch/startup_outbox.go',lambda h:[drop(r'[^\n]*PostIssueMessage[^\n]*\n',h[0][0])])
res(S+'api/server.go',lambda h:[drop(r'[^\n]*PostSystemMessage:[^\n]*\n',h[0][0]),'\n'+h[1][0][h[1][0].index('	OwnSubjectEvents func'):]])
res(S+'outbox/publisher.go',lambda h:['\n'+h[0][0][h[0][0].index('	OwnSubjectEvents func'):]])
res(S+'api/tests/legion/agents_list_test.go',lambda h:[h[0][0]])
res(S+'api/tests/search/search_keyword_list_setting_test.go',lambda h:[h[0][1]],lambda t:sub('cd85bf4e14fa8e3bc7636a74ba8443f3700aedfc6d25f5239664fb9eebe48a0b','45340232060d8b0d5355357849eff47daecd452912bcc5be14d3befb3f311524',sub('6e20de9e820c0a9785e5e3ffb984e32e0454c08a3d8b52580dd3cd47627f379b','f1f7157348b24c5ee9dc1efc8d6f734d38b6dde422ddd50077a10a57f17733ca',t)))
res(S+'api/tests/sight/event_answers_beside_listener_test.go',lambda h:[h[0][0]])
res(S+'inbox/integration/read_test.go',lambda h:[drop(r'\texec\(t, s\.db, `insert into session_projects_filled default values`\)\n',h[0][0])])
res(S+'processes/processes.go',lambda h:['',sub(', SessionRecording)',')',h[1][0])])
res(S+'store/pool_leases.go',lambda h:[drop(r'//   - anchor-artifact-spelling-fill:[^\n]*\n[^\n]*\n',h[0][0])],lambda t:sub('the two sequential boot repairs one more','the three sequential boot repairs one more',t))
res(S+'store/sqlfunctions_generated.go',lambda h:[h[0][1]+h[0][0]])
res(S+'store/table_statements.txt',lambda h:[x[0] for x in h])
res(S+'upkeep/gate_test.go',lambda h:[h[0][1]])

def edit(p,fn):
    t=open(X+p).read() if os.path.exists(X+p) else show(p); put(p,fn(t))
MARK=r'\t(?:apitest\.SeedExec\(t, rig\.Database, "mark the session pairs filled"|c\.seed\("the agents\' projects marked filled"), `insert into session_projects_filled [^\n]*\n'
for p in ('as_of_files_test.go','event_answers_beside_listener_test.go','own_subject_beside_event_list_test.go'): edit(S+'api/tests/sight/'+p,lambda t:drop(MARK,t))
M=S+'store/migrations/20270102055100_session_fill_mark_unread.up.sql'
def safe(t):
    for f in ('session_content_visible','session_addressed_visible'):
        t=sub(f'create or replace function public.{f}(session_id text, viewer jsonb) returns boolean\nlanguage sql stable security definer cost 0.0001 set',f'create or replace function public.{f}(session_id text, viewer jsonb) returns boolean\nlanguage sql stable parallel safe security definer cost 0.0001 set',t)
    return t
edit(M,safe)
edit(S+'processes/earlier_release_facts_test.go',lambda t:sub('store.OwnerLockProtocol, LegionStateIntake).Scan(&earlier)','store.OwnerLockProtocol).Scan(&earlier)',sub("values (gen_random_uuid(), 'earlier', $1, $2, $3)","values (gen_random_uuid(), 'earlier', $1, $2, 1)",t)))

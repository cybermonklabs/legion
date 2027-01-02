"""brk.py <repo> <head> <name>: one scratch commit on head with the named breaks of the board's part; prints it."""
import os,subprocess,sys,tempfile
repo,head,name=sys.argv[1:]
C='packages/envoy/internal/dispatch/api/core/'
L='packages/envoy/internal/dispatch/legion/'
X={
'y1':[(C+'legion_issue.go','if carried && !viewer.Reads(answer.Project) {','if false && !viewer.Reads(answer.Project) {'),
      (C+'legion_issue.go','if misses && read.failure != nil {','if false && read.failure != nil {'),
      (C+'legion_issue.go','	state.BlockedBy, state.Needs = blockers, blockers\n','	_ = blockers\n'),
      (C+'legion_issue.go','where project = $1 and read_owed)','where project = $1 and read_owed and false)'),
      ('packages/envoy/internal/dispatch/routes/v2/ended/GET%20%2Fapi%2Fv2%2Fprojects%2F%7Bkey%7D%2Flegion%2Fboard','GET /api/v2/issues/{key}?include=legion','GET /api/v2/issues/{key}?include=legion'.replace('?include=legion','/nothing'))],
'y2':[(L+'store.go','select pg_notify($9, id::text) from recorded',"select pg_notify($9 || '_none', id::text) from recorded"),
      (L+'store.go','			full join newest on newest.issue_key = found.issue_key','			left join newest on newest.issue_key = found.issue_key'),
      (L+'issue.go','	for _, role := range legionclaim.Roles {\n		if state, held := s.claims[role]; held {\n			roles = append(roles, RoleClaim{Role: role, State: state, InTurn: s.inTurnOf(role, state)})','	for _, role := range legionclaim.Roles {\n		if state, held := s.claims[role]; held {\n			roles = append(roles, RoleClaim{Role: role, State: state})'),
      (L+'phase_work.go','if RoleSessionWorks(titles[one.session], one.issue) {','if !RoleSessionWorks(titles[one.session], one.issue) {')],
}
env=dict(os.environ)
def g(*a,inp=None): return subprocess.run(['git','-C',repo,*a],input=inp,capture_output=True,check=True,env=env).stdout.decode()
d=tempfile.mkdtemp(); env['GIT_INDEX_FILE']=d+'/index'; g('read-tree',head)
texts={}
for p,a,b in X[name]:
    t=texts.get(p) or g('show',f'{head}:{p}'); assert t.count(a)==1,(p,a,t.count(a)); texts[p]=t.replace(a,b)
P='packages/envoy/internal/dispatch/routes/api_v2_ended_test.go'
if name=='y2':
    texts[P]=g('show',f'{head}:{P}')+"""
func TestProbeTheEndedBoard(t *testing.T) {
	handler, _ := newTestRouter(t)
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, "/api/v2/projects/INFRA/legion/board"},
		{http.MethodPost, "/api/v2/projects/INFRA/legion/board"},
		{http.MethodGet, "/api/v1/projects/INFRA/legion/board"},
	} {
		response := serveAt(handler, call.method, call.path)
		t.Errorf("PROBE %s %s: %d %s %s", call.method, call.path, response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
}
"""
for p,t in texts.items():
    r=subprocess.run(['gofmt','-l'] if p.endswith('.go') else ['true'],input=t.encode(),capture_output=True); assert not r.stdout and not r.stderr,(p,r)
    g('update-index','--cacheinfo',f"100644,{g('hash-object','-w','--stdin',inp=t.encode()).strip()},{p}")
tree=g('write-tree','--missing-ok').strip(); os.remove(d+'/index'); os.rmdir(d)
print(g('commit-tree',tree,'-p',head,'-m',f'scratch: the breaks {name} of the live view\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer').strip())

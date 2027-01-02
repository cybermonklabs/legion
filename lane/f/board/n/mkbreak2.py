"""mkbreak.py <base sha>: one commit on the base that breaks each rule a new test of drop-observations holds; the worktree is untouched."""
import subprocess,sys,os,tempfile,urllib.parse
W='/legion/scratch/tmp/i10462/c-obs'; base=sys.argv[1]
idx=tempfile.mktemp(prefix='obsidx'); env=dict(os.environ,GIT_INDEX_FILE=idx)
def g(*a,inp=None): return subprocess.run(['git','-C',W,*a],input=inp,capture_output=True,env=env,check=True).stdout
g('read-tree',base)
D='packages/envoy/internal/dispatch/'
def put(p,pairs):
    s=g('show',f'{base}:{p}').decode()
    for a,b in pairs:
        assert s.count(a)==1,(p,s.count(a),a); s=s.replace(a,b)
    h=g('hash-object','-w','--stdin',inp=s.encode()).decode().strip()
    g('update-index','--cacheinfo',f'100644,{h},{p}')
put(D+'routes/api_v2_ended.go',[('\tif lacks != "" {\n','\tif !strings.Contains(call, "/legion/observations") {\n\t\tlacks = ""\n\t}\n\tif lacks != "" {\n')])
PROBE='''
func TestProbeTheEndedList(t *testing.T) {
	handler, _ := newTestRouter(t)
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, "/api/v2/projects/INFRA/legion/observations?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z"},
		{http.MethodPost, "/api/v2/projects/INFRA/legion/observations"},
		{http.MethodGet, "/api/v1/projects/INFRA/legion/observations"},
	} {
		response := serveAt(handler, call.method, call.path)
		t.Errorf("PROBE %s %s: %d %s %s", call.method, call.path, response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
}
'''
put(D+'routes/api_v2_ended_test.go',[('func TestTheServerReadsItsFilesOfEndedAPIV2Routes(',PROBE.lstrip()+'\nfunc TestTheServerReadsItsFilesOfEndedAPIV2Routes(')])
put(D+'api/tests/routes/api_v2_ended_test.go',[('if says && !oneSentence.MatchString(lacks) {','if says && lacks == "" {'),('if says && (forPrograms || line == routes.NoSuccessor) {','if says && line == "" {')])
put(D+'legion/observations.go',[('\tpublic.Held = nil\n','')])
put('packages/pi-legion/scripts/skill-scenarios/rebuild-case.ts',[('.refine(({ world }) => world.task !== "catch-up", {','.refine(() => true, {')])
t=g('write-tree').decode().strip()
c=g('commit-tree',t,'-p',base,'-m','scratch: each rule that a new test holds is broken').decode().strip()
os.unlink(idx); print(c); print(g('show','--stat','--format=%h %s',c).decode())

"""mkprobe.py <base sha>: one commit on the base whose routes_test prints the real 410 of the ended route and of a neighbour."""
import subprocess,sys,os,tempfile
W='/legion/scratch/tmp/i10462/c-obs'; base=sys.argv[1]
idx=tempfile.mktemp(prefix='obsidx'); env=dict(os.environ,GIT_INDEX_FILE=idx)
def g(*a,inp=None): return subprocess.run(['git','-C',W,*a],input=inp,capture_output=True,env=env,check=True).stdout
g('read-tree',base)
p='packages/envoy/internal/dispatch/routes/api_v2_ended_test.go'
s=g('show',f'{base}:{p}').decode()+'''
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
h=g('hash-object','-w','--stdin',inp=s.encode()).decode().strip()
g('update-index','--cacheinfo',f'100644,{h},{p}')
c=g('commit-tree',g('write-tree').decode().strip(),'-p',base,'-m','scratch: print the refusal of the ended list').decode().strip()
os.unlink(idx); print(c)

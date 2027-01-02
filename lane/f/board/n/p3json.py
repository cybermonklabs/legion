import subprocess
T='packages/envoy/internal/dispatch/api/testdata/'
def form(p):
    def f(t):
        r=subprocess.run(['node_modules/.bin/biome','format','--stdin-file-path='+p],input=t,capture_output=True,text=True,cwd='/legion/scratch/tmp/i10462/c-onmain')
        assert r.returncode==0 and r.stdout,r.stderr[:300]
        import json; assert json.loads(r.stdout)==json.loads(t)
        return r.stdout
    return f
EDIT={p:form(p) for p in (T+'refusal-bytes.json',)}
def log(t):
    a="which gives one issue's Legion state.\n"
    assert t.count(a)==1
    return t.replace(a,"which gives one issue's Legion state and, in `read`, the last read of the project's daemon.\n")
EDIT['packages/envoy/.changes/unreleased/INFRA-10462-board-Removed-20270101-060000.yaml']=log

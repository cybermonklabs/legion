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
put(D+'routes/api_v2_ended.go',[('in its place. " + lacks +\n','in its place. " +\n')])
put(D+'api/tests/routes/api_v2_ended_test.go',[('if says && !oneSentence.MatchString(lacks) {','if says && lacks == "" {'),('if says && (forPrograms || line == routes.NoSuccessor) {','if says && line == "" {')])
put(D+'legion/observations.go',[('\tpublic.Held = nil\n','')])
put('packages/pi-legion/scripts/skill-scenarios/rebuild-case.ts',[('.refine(({ world }) => world.task !== "catch-up", {','.refine(() => true, {')])
n=D+'routes/v2/ended/'+urllib.parse.quote('GET /api/v2/projects/{key}/legion/observations',safe='')
g('update-index','--force-remove',n)
t=g('write-tree').decode().strip()
c=g('commit-tree',t,'-p',base,'-m','scratch: each rule that a new test holds is broken').decode().strip()
os.unlink(idx); print(c); print(g('show','--stat','--format=%h %s',c).decode())

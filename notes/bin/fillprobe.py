"""usage: fillprobe.py <commit> <branch>: a scratch commit whose key fill case prints its steps' times and fails to show them"""
import os,subprocess,sys,tempfile
G='/legion/repos/github.com/cybermonklabs/legion/.git'; C='packages/envoy/cmd/dispatch/'
env={k:v for k,v in os.environ.items() if k not in('GIT_DIR','GIT_INDEX_FILE')}
def git(*a,**k): return subprocess.run(['git','--git-dir='+G,*a],check=True,capture_output=True,text=True,env={**env,**k.pop('env',{})},**k).stdout
c,branch=sys.argv[1:]
t=git('show',f'{c}:{C}roles_multiprocess_test.go')
a='''seed: (*workerAloneRig).seedKeyFill, check: workerAloneSQL(
		`select count(*) > 0 and bool_and(done_at is not null) from key_fills`)}'''
assert t.count(a)==1
t=t.replace(a,'seed: (*workerAloneRig).seedKeyFill, check: (*workerAloneRig).zzKeyFill}')
r=git('show',f'{c}:{C}worker_alone_rig_multiprocess_test.go')
r+='''
func (r *workerAloneRig) zzKeyFill() {
	from := time.Now()
	defer func() {
		var line string
		if err := r.db.Pool.QueryRow(context.Background(), `select format('steps %s, open %s, first start to last end %s, sum of steps %s, slowest: %s; open: %s',
			count(*), count(*) filter (where done_at is null), max(done_at) - min(started_at), sum(done_at - started_at),
			(select string_agg(table_name || ' ' || (done_at - started_at), ', ') from (select * from key_fills where started_at is not null and done_at is not null order by done_at - started_at desc limit 6) s),
			(select string_agg(table_name || ' started ' || coalesce((now() - started_at)::text, 'never'), ', ') from key_fills where done_at is null)) from key_fills`).Scan(&line); err != nil {
			line = err.Error()
		}
		r.t.Errorf("zz key fill waited %s: %s", time.Since(from).Round(time.Millisecond), line)
	}()
	r.waitSQL(`select count(*) > 0 and bool_and(done_at is not null) from key_fills`)
}
'''
if '"context"' not in r: r=r.replace('import (','import (\n\t"context"',1)
ix=tempfile.mktemp(dir='/legion/scratch/tmp/fd'); e={'GIT_INDEX_FILE':ix}
git('read-tree',c,env=e)
for p,s in ((C+'roles_multiprocess_test.go',t),(C+'worker_alone_rig_multiprocess_test.go',r)):
    s=subprocess.run(['gofmt'],input=s,capture_output=True,text=True,check=True).stdout
    git('update-index','--cacheinfo',f"100644,{git('hash-object','-w','--stdin',input=s).strip()},{p}",env=e)
n=git('commit-tree',git('write-tree',env=e).strip(),'-p',c,'-m','test(dispatch): scratch probe of the key fill case, not for merge (INFRA-10507)').strip(); os.unlink(ix)
git('push','origin',f'{n}:refs/heads/{branch}')
print(n)

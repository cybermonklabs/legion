"""usage: trace.py <base commit> <scratch branch>: adds a lock watcher to the outbox roll test, commits, pushes, prints the commit"""
import os,subprocess,sys,tempfile
G='/legion/repos/github.com/cybermonklabs/legion/.git'; base,branch=sys.argv[1:]
def git(*a,**k): return subprocess.run(['git','--git-dir='+G,*a],check=True,capture_output=True,text=True,**k).stdout
p='packages/envoy/cmd/dispatch/twobuild_outbox_roll_test.go'; t=git('show',f'{base}:{p}')
a='\trun = commentsReadTogether(t, builds, writer, issue, body)\n'; assert t.count(a)==1
t=t.replace(a,'''\ttraced := make(chan struct{})
	defer close(traced)
	go func() {
		for i := 0; i < 20; i++ {
			select {
			case <-traced:
				return
			case <-time.After(3 * time.Second):
			}
			var held string
			_ = builds.database.Pool.QueryRow(context.Background(), `select coalesce(string_agg(format('pid %s app %s state %s wait %s/%s xmin %s blocked by %s: %s', pid, application_name, state, wait_event_type, wait_event, backend_xmin, pg_blocking_pids(pid)::text, left(regexp_replace(query, '\\s+', ' ', 'g'), 130)), E'\\n' order by pid), '') from pg_stat_activity where datname = current_database() and (cardinality(pg_blocking_pids(pid)) > 0 or pid in (select unnest(pg_blocking_pids(a.pid)) from pg_stat_activity a))`).Scan(&held)
			fmt.Printf("ZZTRACE %s after %ds: blocker %d\\n%s\\n", body, 3*(i+1), blocker, held)
		}
	}()
'''+a)
t=t.replace('\t"testing"\n','\t"testing"\n\t"time"\n',1)
new=subprocess.run(['gofmt'],input=t,capture_output=True,text=True,check=True).stdout
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(dir='/legion/scratch/tmp/fd'))
git('read-tree',base,env=env); blob=git('hash-object','-w','--stdin',input=new).strip()
git('update-index','--cacheinfo',f'100644,{blob},{p}',env=env); tree=git('write-tree',env=env).strip(); os.unlink(env['GIT_INDEX_FILE'])
c=git('commit-tree',tree,'-p',base,'-m','test(dispatch): scratch lock trace for INFRA-10507, not for merge').strip()
subprocess.run(['git','--git-dir='+G,'push','-q','-f','origin',f'{c}:refs/heads/{branch}'],check=True,stderr=subprocess.DEVNULL); print(c)

# pre.py FILE.json OUT.jsonl: each build alone in the pod, one at a time, under the build lock, its named test only.
import fcntl,json,os,subprocess,sys
X='/legion/scratch/tmp/t9024/plan360/endings/r87/'; L=json.load(open(sys.argv[1])); done={json.loads(l)['id'] for l in open(sys.argv[2])} if os.path.exists(sys.argv[2]) else set()
env={**os.environ,'GOMEMLIMIT':'2GiB','NAMED_ONLY':'1','JOBS':'1'}
for b in L:
    if b['id'] in done: continue
    with open('/legion/scratch/tmp/t9024/build.lock','w') as f:
        fcntl.flock(f,fcntl.LOCK_EX); subprocess.run(['python3',X+'mutrun4.py',X+'full',sys.argv[2],sys.argv[1],b['id']],stdout=subprocess.DEVNULL,env=env)

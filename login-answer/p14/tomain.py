import sys,os,subprocess,shutil
base,out=sys.argv[1:3]
W='/legion/scratch/tmp/impl/w-lossj'; T='/legion/scratch/tmp/impl/login-answer/p14/t/'; A='a2296efca1f70490c1ffa36e889c01d506bdf415'
git=lambda *a: subprocess.run(['git','-C',W,*a],check=True,capture_output=True,text=True).stdout
def sub(s,a,b): assert s.count(a)==1,(s.count(a),a[:80]); return s.replace(a,b)
changed=git('diff-tree','-r','--name-only',A,'refs/keep/login-part14').split()
own={'packages/envoy/internal/cipher/natscallout/login_end_test.go','packages/envoy/internal/cipher/natscallout/BUILD.bazel','packages/envoy/ARCHITECTURE.md','docs/site/src/content/docs/broker/operate.md'}
for f in changed:
    os.makedirs(os.path.dirname(out+'/'+f),exist_ok=True)
    if f not in own: shutil.copyfile(T+f,out+'/'+f); continue
    s=git('show',base+':'+f); d=git('show',A+':'+f); n=open(T+f).read()
    if f.endswith('BUILD.bazel'): s=sub(s,'        "report.go",\n','        "queue.go",\n        "report.go",\n')
    elif f.endswith('login_end_test.go'): s=sub(s,'service.waiting.Load()','service.sessions.waiting.Load()')
    elif f.endswith('operate.md'):
        for a,b in (('because the replica already held 1024 requests waiting for a decision','because the replica already held 1024 requests of its kind waiting for a decision'),
                    ('`past_bounds` (the replica already held 1024 requests waiting and 1024 being refused)','`past_bounds` (the replica already held 1024 requests of its kind waiting and 1024 being refused; sessions are one kind, and services with ClickHouse and the operator the other)')): s=sub(s,a,b)
    else:
        i=n.index('- The auth service keeps two rooms'); j=n.index('\n\n',i)+2; bullet=n[i:j]
        k='- A sign-in asks for its path and its list only in one of the 64 places for decisions, and for 200 ms a question (`logindb.Ask`).\n'
        s=sub(s,k,bullet+k.replace('places for decisions','places for the decisions of sessions'))
    open(out+'/'+f,'w').write(s)
for f in changed:
    if f in own: continue
    a=subprocess.run(['git','-C',W,'rev-parse',A+':'+f],capture_output=True,text=True); b=subprocess.run(['git','-C',W,'rev-parse',base+':'+f],capture_output=True,text=True)
    if (a.returncode,a.stdout if a.returncode==0 else '')!=(b.returncode,b.stdout if b.returncode==0 else ''): print('DIFFERS ON THE BASE',f)
print(len(changed),'files')

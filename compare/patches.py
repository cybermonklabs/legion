import subprocess,sys,os,tempfile,re,collections
main=sys.argv[1]; git=lambda *a:subprocess.run(['git',*a],capture_output=True,text=True,errors='surrogateescape')
changed=set()
for c in ('5409cf13c79','d86281b5'): changed|=set(git('diff','--name-only',c+'^',c).stdout.split())
ps=[l.split(':',1)[1] for l in git('grep','-l','-E',r'^\+\+\+ ',main,'--','*.patch').stdout.split('\n') if l]
print('patches',len(ps),'files changed by ours',len(changed))
root=tempfile.mkdtemp(dir='/legion/scratch/tmp'); cache={}
bad=collections.OrderedDict(); n=0
for p in ps:
    text=git('show',f'{main}:{p}').stdout
    targets=[t for t in re.findall(r'^\+\+\+ (?:b/)?(\S+)',text,re.M) if t!='/dev/null']
    if not any(t in changed for t in targets): continue
    n+=1
    for t in targets:
        if t not in cache:
            r=git('show',f'{main}:{t}'); cache[t]=r.returncode
            if r.returncode==0:
                os.makedirs(os.path.join(root,os.path.dirname(t)),exist_ok=True); open(os.path.join(root,t),'w',errors='surrogateescape').write(r.stdout)
    r=subprocess.run(['patch','-p1','--dry-run','-F0','-f'],cwd=root,input=text,capture_output=True,text=True,errors='surrogateescape')
    if r.returncode: bad[p]=r.stdout.strip().split('\n')[-1][:140]
print('checked',n); [print('BAD',k,'|',v) for k,v in bad.items()]
print(root)

import subprocess,sys,os,glob,re
root=sys.argv[1]; base=sys.argv[2]
changed=set(subprocess.run(['git','-C',root,'diff','--name-only',base],capture_output=True,text=True).stdout.split())
n=bad=0
for d in ('packages/envoy','packages/contracts','packages/daemon','packages/envoy-client'):
    for dirpath,dirs,files in os.walk(os.path.join(root,d)):
        dirs[:]=[x for x in dirs if x!='node_modules']
        if os.path.basename(dirpath)!='mutants' and 'mutants' not in dirpath.split('/'): continue
        for f in files:
            if not f.endswith('.patch'): continue
            p=os.path.join(dirpath,f); text=open(p,errors='replace').read()
            targets=set(re.findall(r'^\+\+\+ b/(\S+)',text,re.M))
            hit=[c for c in changed if any(c==t or c.endswith('/'+t) for t in targets)]
            if not hit: continue
            n+=1
            pre=[h[:-len(t)] for h in hit for t in targets if h.endswith(t)][0]
            r=subprocess.run(['patch','-p1','--batch','--forward','--dry-run','-d',os.path.join(root,pre) or '.','-i',p],capture_output=True,text=True)
            if r.returncode: bad+=1; print('NO',os.path.relpath(p,root),(r.stdout+r.stderr).strip().splitlines()[-1][:150])
print(root.split('/')[-1],'faults against changed files',n,'not applying',bad)

import subprocess,os,sys,tempfile
R='/legion/workspaces/cybermonklabs/legion/infra-8402'; P=os.path.dirname(os.path.abspath(__file__)); G=P+'/g/'
head,main,tree=sys.argv[1:4]
def git(*a,inp=None,env=None,ok=(0,)):
    r=subprocess.run(['git','-C',R,*a],input=inp,capture_output=True,env={**os.environ,**(env or {})})
    assert r.returncode in ok,(a,r.stderr[:300]); return r.stdout
F='packages/envoy/cmd/dispatch/startup_state.go'
t=git('cat-file','blob',f'{tree}:{F}').decode()
a=t.index('<<<<<<< '); m=t.index('=======\n',a); z=t.index('>>>>>>> ',m); end=t.index('\n',z)+1
ours=t[t.index('\n',a)+1:m]
assert 'editorCode' not in ours and 'editorCode' in t[m:z]
t=t[:a]+'\teditorCode *editorengine.Engine\n\n'+ours+t[end:]
assert '<<<<' not in t and t.count('editorCode ')==1
blob=git('hash-object','-w','--stdin',inp=t.encode()).decode().strip()
ix=tempfile.mktemp(dir=P); env={'GIT_INDEX_FILE':ix}
git('read-tree',tree,env=env); git('update-index','--cacheinfo',f'100644,{blob},{F}',env=env)
mt=git('write-tree',env=env).decode().strip(); os.remove(ix)
msg=f'''Merge main into legion/INFRA-8402.engine

Omp-Session: 01a2d461-22d4-76b6-ab2f-92780523505d
Legion-Role: implementer
'''
M=git('commit-tree',mt,'-p',head,'-p',main,'-F','-',inp=msg.encode()).decode().strip()
changed=set(git('diff','--name-only',head,M).decode().split('\n'))
for d,_,fs in os.walk(G):
    for f in fs:
        p=os.path.join(d,f)[len(G):]
        if p not in changed: continue
        base,new=[git('cat-file','blob',f'{c}:{p}') for c in (head,M)]
        mine=open(G+p,'rb').read()
        if mine==base: open(G+p,'wb').write(new); print('takes the merge:',p); continue
        x=[tempfile.NamedTemporaryFile(dir=P,delete=False) for _ in range(3)]
        for h,c in zip(x,(mine,base,new)): h.write(c); h.close()
        r=subprocess.run(['git','merge-file','-p',x[0].name,x[1].name,x[2].name],capture_output=True)
        for h in x: os.remove(h.name)
        print('merged:',p,'conflicts',r.returncode)
        open(G+p,'wb').write(r.stdout)
print('M',M); open(P+'/merge.id','w').write(M)

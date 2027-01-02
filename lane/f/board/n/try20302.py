import json,os,subprocess
D='/legion/scratch/tmp/i10462/f/board/n/'; W='/legion/scratch/tmp/i10462/c-board'; J=D+'j20302/'
os.makedirs(J,exist_ok=True)
sha=subprocess.run(['gh','api','repos/cybermonklabs/legion/pulls/20302','--jq','.merge_commit_sha'],capture_output=True,text=True,check=True).stdout.strip()
print('squash',sha)
ours=set(l.strip() for l in open(D+'ours.txt')); base='700908f6c86f'
def show(ref,f):
    r=subprocess.run(['git','-C',W,'show',f'{ref}:{f}'],capture_output=True); return r.stdout if r.returncode==0 else None
for l in open(D+'p20302.txt'):
    st,a,d,f=l.rstrip('\n').split('\t')
    if f not in ours: continue
    n=J+f.replace('/','__')
    o,b=show('HEAD',f),show(base,f)
    r=subprocess.run(['gh','api','-H','Accept: application/vnd.github.raw',f'repos/cybermonklabs/legion/contents/{f}?ref={sha}'],capture_output=True)
    t=r.stdout if r.returncode==0 else None
    for s,c in (('ours',o),('base',b),('main',t)):
        if c is not None: open(f'{n}.{s}','wb').write(c)
    if None in (o,b,t):
        print('GONE ours=%s main=%s'%(o is None,t is None),f); continue
    m=subprocess.run(['git','merge-file','-p','--diff3',n+'.ours',n+'.base',n+'.main'],capture_output=True)
    open(n+'.merged','wb').write(m.stdout); print('conflicts',m.returncode,f)

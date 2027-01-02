import subprocess,sys,os,tempfile,re
main=sys.argv[1]
git=lambda *a,**k:subprocess.run(['git',*a],capture_output=True,**k)
changed=set()
for c in ('5409cf13c79','d86281b5'): changed|=set(git('diff','--name-only',c+'^',c).stdout.decode().split())
pat=tempfile.NamedTemporaryFile('w',delete=False,dir='/legion/scratch/tmp'); pat.write('\n'.join('+++ b/'+f for f in sorted(changed))+'\n'); pat.close()
ps=[l.split(':',1)[1] for l in git('grep','-l','-F','-f',pat.name,main,'--','*.patch').stdout.decode().split('\n') if l]
print('patches on our files',len(ps))
def batch(paths):
    r=subprocess.run(['git','cat-file','--batch'],input='\n'.join(f'{main}:{p}' for p in paths).encode()+b'\n',capture_output=True).stdout
    out={};i=0
    for p in paths:
        j=r.index(b'\n',i); h=r[i:j].split(); i=j+1
        if h[-1]==b'missing': out[p]=None; continue
        n=int(h[2]); out[p]=r[i:i+n]; i+=n+1
    return out
texts=batch(ps); targets={p:[t for t in re.findall(rb'^\+\+\+ b/(\S+)',texts[p],re.M)] for p in ps}
need=sorted({t.decode() for v in targets.values() for t in v}); files=batch(need)
root=tempfile.mkdtemp(dir='/legion/scratch/tmp')
for t,b in files.items():
    if b is not None: os.makedirs(os.path.join(root,os.path.dirname(t)),exist_ok=True); open(os.path.join(root,t),'wb').write(b)
bad=0
for p in ps:
    r=subprocess.run(['patch','-p1','--dry-run','-F0','-f'],cwd=root,input=texts[p],capture_output=True)
    if r.returncode: bad+=1; print('BAD',p,'|',' ; '.join(l.decode(errors='replace') for l in r.stdout.strip().split(b'\n') if b'FAILED' in l)[:160])
print('bad',bad)

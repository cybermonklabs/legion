# repatch.py ROW BASEREF PATCHNAME...: writes each stored fault anew for what rowROW.py made of BASEREF, by doing the fault first and the move second
import os,re,shutil,subprocess,sys,tempfile
I='/legion/scratch/tmp/impl/'; row,base,names=sys.argv[1],sys.argv[2],sys.argv[3:]
T=tempfile.mkdtemp(prefix='repatch.',dir=os.environ['TMPDIR'])
paths=['packages/envoy/cmd/cipherd','packages/envoy/internal/cipher/identity/boot']
if subprocess.run(['git','-C',I+'w-lossj','cat-file','-e',base+':packages/envoy/internal/cipher/natslogin'],capture_output=True).returncode==0: paths.append('packages/envoy/internal/cipher/natslogin')
tar=subprocess.run(['git','-C',I+'w-lossj','archive',base,*paths],capture_output=True,check=True).stdout
def tree(name):
    d=T+'/'+name; os.mkdir(d); subprocess.run(['tar','-x','-C',d],input=tar,check=True); return d
def go(d):
    out={}
    for r,_,fs in os.walk(d):
        for f in fs:
            if f.endswith('.go'): out[os.path.relpath(r+'/'+f,d)]=open(r+'/'+f).read()
    return out
def move(d): return subprocess.run([sys.executable,I+f'login-answer/row{row}.py'],env={**os.environ,'ROOT':d},capture_output=True,text=True)
clean=tree('clean'); r=move(clean); assert r.returncode==0,r.stderr
want=go(clean)
for f,s in want.items():
    p=I+'w-login/'+f; assert os.path.exists(p) and open(p).read()==s,('w-login differs from the row',f)
listed={os.path.basename(l.strip())[:-6]:l.strip() for l in open(I+'login-answer/patches5.txt')}
for n in names:
    src=I+'w-login/'+listed[n]; d=tree(n)
    a=subprocess.run(['patch','-p1','--batch','--forward','-d',d,'-i',src],capture_output=True,text=True)
    if a.returncode: print('OLD PATCH FAILS',n,a.stdout); continue
    for r_,_,fs in os.walk(d):
        for f in fs:
            if f.endswith('.orig'): os.remove(r_+'/'+f)
    m=move(d)
    if m.returncode: print('BY HAND',n,m.stderr.strip().splitlines()[-1][:200]); continue
    got=go(d); head=[]
    for l in open(src):
        if l.startswith('--- '): break
        head.append(l)
    body=''
    for f in sorted(set(want)|set(got)):
        if want.get(f)!=got.get(f):
            body+=subprocess.run(['diff','-u','--label','a/'+f,'--label','b/'+f,clean+'/'+f,d+'/'+f],capture_output=True,text=True).stdout
    if not body: print('NO FAULT LEFT',n); continue
    open(src,'w').write(''.join(head)+body); print('written',n)
shutil.rmtree(T)

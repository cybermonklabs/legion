import subprocess,os,re,shutil,tempfile
R='/legion/scratch/tmp/impl/judge-prog/'
def funcs(tree,pdir,f):
    text=open(R+pdir+'/'+f).read(); files=re.findall(r'^\+\+\+ b/(\S+)',text,re.M); d=tempfile.mkdtemp(dir=R+'tmpw'); out=[]
    for x in files:
        if os.path.exists(R+tree+'/'+x): os.makedirs(os.path.dirname(d+'/'+x),exist_ok=True); shutil.copy(R+tree+'/'+x,d+'/'+x)
    p=subprocess.run(['patch','-p1','--batch','--forward','-d',d,'-i',R+pdir+'/'+f],capture_output=True,text=True)
    fuzz='fuzz' in p.stdout
    for x in files:
        if not os.path.exists(R+tree+'/'+x): continue
        q=subprocess.run(['diff','-U0','-F','^func\\|^type\\|^const\\|^var',R+tree+'/'+x,d+'/'+x],capture_output=True,text=True).stdout
        out+=[(x.rsplit('/',1)[1],re.sub(r'.*@@ ?','',l)[:50]) for l in q.splitlines() if l.startswith('@@')]
    shutil.rmtree(d); return sorted(out),fuzz
os.makedirs(R+'tmpw',exist_ok=True)
CH={'store.go','sessionlist.go','callout.go','level.go','login.go','database.go','paths.go','sets.go','config.go','nats.go'}
for f in open(R+'mine-rest.txt').read().split():
    a,_=funcs('bt','pold',f); b,fz=funcs('pt','pt',f)
    mark=('MOVED ' if [x[1] for x in a]!=[x[1] for x in b] else '')+('FUZZ ' if fz else '')
    if mark or any(x[0] in CH and re.search(r'Admit|func \(a \*answerer\) (reply|deliver)|func start|func Start|loginName|Hold\(|func Open|settle|LoginState',x[1]) for x in b): print(mark,os.path.basename(f),'|',a if mark.startswith('MOVED') else '','|',b)

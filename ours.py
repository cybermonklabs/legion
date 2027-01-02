import subprocess,os,sys,collections
W=os.environ['LEGION_WORKSPACE']
def lines(a,b):
    p=subprocess.Popen(['git','-C',W,'diff','-U0','--no-renames',a,b],stdout=subprocess.PIPE); out=collections.defaultdict(collections.Counter); old=new=''
    for raw in p.stdout:
        l=raw.decode('utf8','replace').rstrip('\n')
        if l.startswith('--- '): old=l[6:] if l[4:6]=='a/' else ''; continue
        if l.startswith('+++ '): new=l[6:] if l[4:6]=='b/' else old; continue
        if l[:1] in '+-' and l.strip() not in '+-': out[new][l]+=1
    assert p.wait()==0; return out
A=lines(sys.argv[1],sys.argv[2]); B=lines(sys.argv[3],sys.argv[4])
print(len(A),'files of ours before,',len(B),'after')
for f in sorted(set(A)|set(B)):
    a,b=A.get(f,collections.Counter()),B.get(f,collections.Counter())
    lost,got=a-b,b-a
    if lost or got:
        print('##',f.replace('packages/envoy/internal/dispatch/',''),'lost',sum(lost.values()),'new',sum(got.values()))
        with open('ours-diff.txt','a') as o:
            o.write('## %s\n'%f)
            for l in lost: o.write('  LOST %s\n'%l[:260])
            for l in got: o.write('  NEW  %s\n'%l[:260])

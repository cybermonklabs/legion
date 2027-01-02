import subprocess,collections
W='/legion/workspaces/cybermonklabs/legion/infra-9913'
g=lambda *a: subprocess.run(['git',*a],cwd=W,capture_output=True,text=True,errors='replace').stdout
BC='f89de0f2210f346a366a53038f76aed9f28d898f'; OLD='afb388cb8b70b3301d5ee129f702c7a6bae565e3'
E='fc3d5d1e04755ec2e60a7a20adf4b7e6cf52a0bc'; H='3a597c64d31d60c1c079d8cf6dbd56d0f6ef5c2a'
def lines(a,b):
    out=collections.defaultdict(lambda:[collections.Counter(),collections.Counter()]); f=None
    for l in g('diff','--no-renames',a,b).split('\n'):
        if l.startswith('diff --git '): f=l.split(' b/')[-1]
        elif l.startswith(('+++','---')): continue
        elif l[:1]=='+': out[f][0][l[1:]]+=1
        elif l[:1]=='-': out[f][1][l[1:]]+=1
    return out
x,y=lines(BC,OLD),lines(E,H)
print('files before',len(x),'after',len(y),'only before',sorted(set(x)-set(y)),'only after',sorted(set(y)-set(x)))
for f in sorted(set(x)|set(y)):
    d=[(s,(y[f][i]-x[f][i]),(x[f][i]-y[f][i])) for i,s in enumerate(('added','removed'))]
    for s,new,gone in d:
        if new or gone: print('DIFFERS',f,s,'new',[l[:160] for l in new],'gone',[l[:160] for l in gone])
print('lines',sum(sum(c[0].values()) for c in y.values()),sum(sum(c[1].values()) for c in y.values()))
prog=[f for f in y if f.endswith('.go') and not f.endswith('_test.go')]
print('== main in program files of ours'); print(g('diff','--stat',BC,E,'--',*prog))


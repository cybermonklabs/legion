import re,subprocess,sys,glob
base,head=sys.argv[1:3]
def sh(*a): return subprocess.run(a,capture_output=True,text=True).stdout
files=[f for f in sh('git','diff','--name-only',base,head,'--','packages/daemon').split() if f.endswith('_test.go')]
bz=sh('git','show',head+':packages/daemon/internal/daemon/BUILD.bazel')+sh('git','show',head+':packages/daemon/internal/daemon/test_parts.bzl')
names=set(re.findall(r'Test[A-Z][A-Za-z0-9]+',bz))
bscripts=['child-adoption','sub-architect','task-copies','parent-waits','composed-workflows','owner-steps-client','delivery-rank']
bs=set()
for s in bscripts:
    bs|=set(re.findall(r'Test[A-Z][A-Za-z0-9]+',sh('git','show',f'{head}:scripts/e2e/{s}.sh')))
allsh={}
for f in sh('git','ls-tree','--name-only',head,'scripts/e2e/').split():
    if f.endswith('.sh'):
        for t in re.findall(r'Test[A-Z][A-Za-z0-9]+',sh('git','show',f'{head}:{f}')): allsh.setdefault(t,set()).add(f.split('/')[-1])
n=0
for f in files:
    s=sh('git','show',f'{head}:{f}')
    if not re.search(r'^//go:build.*\be2e\b',s,re.M): continue
    n+=1
    tests=re.findall(r'^func (Test[A-Za-z0-9_]+)\(',s,re.M)
    run=[t for t in tests if t in names or t in bs]
    print(f.split('/')[-1][:-8].ljust(58), 'tests',len(tests),'run',len(run), '' if run or not tests else 'scripts '+','.join(sorted(set().union(*[allsh.get(t,set()) for t in tests]))) )
print(len(files),'files',n,'e2e')

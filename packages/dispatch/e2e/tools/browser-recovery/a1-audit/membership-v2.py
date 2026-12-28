from pathlib import Path
import ast,subprocess,sys,json,csv,re,itertools,collections
repo=Path(sys.argv[1]);out=Path(sys.argv[2]);raw=Path(sys.argv[3]).read_text()
main,proof,original,variant=sys.argv[4:]
def git(*args):return subprocess.check_output(['git','-C',str(repo),*args],text=True)
def src(ref,path):return git('show',ref+':packages/dispatch/'+path)
def values(ref,path):return {x.targets[0].id:ast.literal_eval(x.value) for x in ast.parse(src(ref,path)).body if isinstance(x,ast.Assign) and isinstance(x.value,(ast.List,ast.Dict))}
def universe(ref):
    files=[p.removeprefix('packages/dispatch/')for p in git('ls-tree','-r','--name-only',ref,'--','packages/dispatch/e2e').splitlines()];assert files and not any(p.endswith(('/BUILD','/BUILD.bazel'))for p in files)
    blocks=values(ref,'e2e/browser-step-specs.bzl');drop=set(blocks['E2E_CLOCK_SPECS']+blocks['E2E_OTHER_STEP_SPECS']+['e2e/stub-engines.stub.e2e.ts'])
    build=src(ref,'BUILD.bazel');glob=build.split('_ALL_BROWSER_SPECS = glob(',1)[1].split('\n)',1)[0]
    assert all(t in glob for t in ['e2e/**/*.e2e.ts','E2E_CLOCK_SPECS + E2E_OTHER_STEP_SPECS','_STUB_ENGINE_SPEC','e2e/**/*.multiprocess.e2e.ts']) and '_STUB_ENGINE_SPEC = "e2e/stub-engines.stub.e2e.ts"' in build
    return {p for p in files if p.endswith('.e2e.ts') and not p.endswith('.multiprocess.e2e.ts')}-drop
def code(path):
    signed=0
    for c in path:signed=(signed*31+ord(c))&0xffffffff
    return signed-2**32 if signed>=2**31 else signed
def groups(ref,implicit=True):
    args=values(ref,'browser-groups.bzl');split=args['BROWSER_SPLIT_SPECS'];allfiles=universe(ref);labels=collections.defaultdict(list);fallback=[]
    for path in sorted(allfiles):
        if path in split:
            for k in split[path]['shards']:labels[str(k)].append(path)
        else:
            stub=path.endswith('.stub.e2e.ts');kind='STUB' if stub else 'REAL';table=args['BROWSER_'+kind+'_GROUPS'];members=[n for n,r in enumerate(table)if path in r['specs']];assert len(members)<=1
            if not members:
                fallback.append(path)
                if not implicit:continue
            n=members[0]if members else code(path)%len(table);labels[str(n+(3001 if stub else 1001))].append(path)
    return dict(labels),fallback
actual={n:sorted(x for x in ast.literal_eval(args) if x.endswith('.e2e.ts'))for n,args in re.findall(r'(?ms)^  name = "e2e_full_shard_(\d+)",.*?^  args = (\[.*?\]),$',raw)};assert actual and all(actual.values())
neg,fall=groups(proof,False);assert neg!=actual and 'e2e/editor-flush.e2e.ts'in actual['1001'] and 'e2e/editor-flush.e2e.ts'not in neg['1001']
print('CONTROL: ignoring hash fallback omits',len(fall),'specs, including editor-flush from real group 1001')
observed,_=groups(proof);assert observed==actual,[(k,actual.get(k),observed.get(k))for k in set(actual)|set(observed)if actual.get(k)!=observed.get(k)][:3]
print('matched older Bazel dump',len(actual),'targets',len(set(itertools.chain(*actual.values()))),'specs')
def stack(members):
    kinds={'stub' if p.endswith('.stub.e2e.ts')else'real'for p in members}
    assert len(kinds)==1
    return next(iter(kinds))
def fact(q):
    argv=ast.literal_eval(q);k=argv.index('e2e/tools/dispatch-browser-shard-suite.sh');return (argv[k+2], argv[k+3],argv[argv.index('--overlay')+1])
dumped={n:fact(q)for n,q in re.findall(r'(?ms)^  name = "e2e_full_shard_(\d+)",.*?^  args = (\[.*?\]),$',raw)}
wrong=[k for k,(n,mode,overlay)in dumped.items()if ('real' if int(k)<3000 else 'stub')!=mode]
assert wrong and all(x in wrong for x in ['2166','2167','2168']);print('CONTROL: inferring mode from number misclassifies stub splits',wrong)
def closure(k,members,splits):
    name='split'if members[0] in splits else stack(members)
    return 'e2e_'+name+'_'+k+'_closure'
psplits=values(proof,'browser-groups.bzl')['BROWSER_SPLIT_SPECS']
assert dumped and all(dumped[k]==(k,stack(members),'$(rlocationpath :'+closure(k,members,psplits)+')')for k,members in observed.items())
print('matched older Bazel modes, numbers and closure overlays',len(dumped))
labels,fallback=groups(main);splits=values(main,'browser-groups.bzl')['BROWSER_SPLIT_SPECS'];prior=values(original,'e2e/spec-targets.bzl')['E2E_SPEC_PARTS'];later=values(variant,'e2e/spec-targets.bzl')['E2E_SPEC_PARTS'];files=universe(main);assert set(itertools.chain(*labels.values()))==files and set(splits)<=files
print('main source only',len(labels),'targets',len(files),'specs including',len(fallback),'implicit memberships,',len(splits),'split-table entries')
print('all original splits retained',len(prior),sum(prior.values()));assert prior and all([parts==len(splits[k]['shards']) for k,parts in prior.items()])
print('new files vs original',sorted(files-universe(original)));print('removed',sorted(universe(original)-files))
rows=[];mapping=[]
for p in sorted(files):
    own=[n for n,members in labels.items() if p in members];nums=sorted(int(n) for n in own);assert len(own)>0 and (len(own)==1 or all(len(labels[n])==1 for n in own))
    shared=len(labels[own[0]])>1;rows.append(dict(spec=p,mode='stub'if p.endswith('.stub.e2e.ts')else'real',byHash=p in fallback,labels=','.join(map(str,nums)),closure='shared' if shared else 'single',oldParts=prior.get(p,''),proofParts=later.get(p,''),currentParts=len(own),companions=', '.join(x for x in labels[own[0]]if x!=p)))
    if p in later and len(own)!=later[p]:print('later proof only',p,later[p],nums)
for k,members in sorted(labels.items()):
    mode=stack(members)
    mapping.append(dict(label='//packages/dispatch:e2e_full_shard_'+k,closure=closure(k,members,splits),mode=mode,specs=len(members),files=', '.join(members)))
print('specs',collections.Counter((r['mode'],r['closure'])for r in rows));print('targets',collections.Counter((r['mode'],r['specs']>1)for r in mapping));print('shared examples',[(r['spec'],r['labels'],r['companions'])for r in rows if r['spec'] in ['e2e/inbox-threads.e2e.ts','e2e/inbox-threads.stub.e2e.ts']])
for name,series in [('specs',rows),('targets',mapping)]:
    with(out/(name+'.tsv')).open('w') as f:
        w=csv.DictWriter(f,fieldnames=list(series[0]),delimiter='\t');w.writeheader();w.writerows(series)

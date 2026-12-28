from collections import defaultdict, Counter, deque
from pathlib import Path
import re, subprocess, sys, xml.etree.ElementTree as ET

scratch = Path(__file__).parent
replay = Path('/work/infra9347/phase2/jobs/reach-after-20261222t205855z-m8ntl/log.txt')
pkg = '//packages/envoy/internal/dispatch/model:'
model, leaf = pkg+'model', pkg+'model.go'

def block(name, text):
    start = f'==> main-after-{name}.count.txt <=='
    assert text.count(start)==1, name
    labels = text.split(start)[1].split('-- run, cacheable\n',1)[1].split('-- run, external\n',1)[0].splitlines()
    assert len(set(labels)) == len(labels) and all(x.startswith('//') for x in labels)
    return set(labels)

text = replay.read_text()
tests = block('e02', text)
assert len(tests)==344 and tests==block('r02',text) and not block('base-again',text)
try:
    before, after = text.split('==> main-after-r02.count.txt <==')
    bad = before+'==> main-after-r02.count.txt <=='+after.replace('//packages/dispatch:e2e_visual','//packages/dispatch:__control',1)
    assert tests==block('r02',bad)
except AssertionError:
    print('Control: rejected equal-size revert with substituted label')
else:
    raise RuntimeError('substituted revert label was not detected')

xml = scratch / 'rules.xml'
if '--query' in sys.argv:
    with xml.open('wb') as f:
        subprocess.run(['bazel','query','--noimplicit_deps','--order_output=no','--output=xml',f'kind(rule, //...) + {leaf}'],stdout=f,check=True)
root = ET.parse(xml).getroot()
nodes={n.get('name'):n for n in root}
assert leaf in nodes and model in nodes
forward={k:{v.get('name') for v in n.findall('rule-input') if v.get('name') in nodes} for k,n in nodes.items()}
reverse=defaultdict(set)
for a, deps in forward.items():
    for b in deps: reverse[b].add(a)

def upstream(start, edges=(), omit=()):
    seen={start}; queue=deque(seen); edges=set(edges); omit=set(omit)
    while queue:
        child=queue.popleft()
        for parent in reverse[child]-seen-omit:
            if (parent,child) not in edges:
                seen.add(parent); queue.append(parent)
    return seen

def at(name, label, field='label'):
    return [x.get('value') for x in nodes[name].findall(f'./list[@name="{label}"]/{field}')]

def labelpath(x):
    return x.removeprefix('//').replace(':','/',1).lstrip('/')

def imports(x):
    path=Path(labelpath(x))
    return path.is_file() and re.search(r'^\s*(?:import\s+)?(?:[a-zA-Z0-9_.]+\s+)?["`]([^"`\n]*/internal/dispatch/model)["`]\s*(?://.*)?$',path.read_text(errors='replace'),re.M)

samepkg = {t for t in tests if t in reverse[model] and t.startswith(pkg) and nodes[t].get('class')=='go_test'}
own={t for t in tests & nodes.keys() if nodes[t].get('class')=='go_test' and any(imports(x) for x in at(t,'srcs') if x.endswith('.go'))}
via=tests & upstream(model)
base=tests & upstream(leaf)
parents={p:tests & upstream(p) for p in reverse[model]}
print('nodes',len(nodes),'reachable',len(base),'via-library',len(via),'own-import',len(own),'same-package',len(samepkg),'source-only',len(base-via),'both',len(via & upstream(leaf,omit={model})))
print('unmatched',sorted(tests-base))
print('Other direct readers of source',sorted(reverse[leaf]-{model}))
for p, ts in sorted(parents.items(),key=lambda it:(-len(it[1]),it[0])):
    if ts:
        print(len(ts),len(ts&own),len(base-upstream(leaf,edges=[(p,model)])),nodes[p].get('class'),p)
for name in ['all_files','go_tree','tree','dispatch_e2e_binaries']:
    for path in [pkg.split(':')[0],'//packages/envoy','//']:
        p=path+':'+name
        if p in nodes:
            print('collection',p,len(tests&upstream(p)),len(base-upstream(leaf,omit={p})))
for t in sorted(base-via):
    print('source-only',t)

def path(start,end,edges=(),omit=()):
    can=upstream(end,edges,omit); q=deque([(start,)]); seen={start}
    while q:
        lead=q.popleft(); n=lead[-1]
        if n==end: return lead
        for d in sorted(forward.get(n,set()) & can - seen):
            if (n,d) not in edges and d not in omit:
                seen.add(d); q.append(lead+(d,))
    return ()

with (scratch/'attribution.tsv').open('w') as f:
    print('test\tclass\town-import\tmodel-package-test\timmediate-go-parents\tshortest-file-path\tshortest-model-path\tshortest-noncompile-path',file=f)
    for t in sorted(tests):
        print(t,nodes[t].get('class') if t in nodes else '?',int(t in own),int(t in samepkg),' '.join(sorted(p for p,ts in parents.items() if t in ts)),*( ' > '.join(p) for p in [path(t,leaf), path(t,model), path(t,leaf,omit={model})]),sep='\t',file=f)

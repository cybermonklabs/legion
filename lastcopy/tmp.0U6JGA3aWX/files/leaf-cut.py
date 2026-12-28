from collections import defaultdict
from pathlib import Path
import re, subprocess, sys
counted='--counted' in sys.argv
if counted: sys.argv.remove('--counted')
from cohort import *

move={'GraphEdgeKinds','BlockAttributeValue'}
model_p='github.com/sjawhar/envoy/internal/dispatch/model'
selected=re.compile(r'^\s*(?:import\s+)?(?:([A-Za-z0-9_.]+)\s+)?["`]'+re.escape(model_p)+r'["`]\s*(?://.*)?$',re.M)
source_deps={}

def read_src(label):
    if label not in source_deps:
        p=Path(label.removeprefix('//').replace(':','/'))
        if p.is_file():
            text=p.read_text()
            imp=selected.search(text)
            stripped=re.sub(r'(?m)//[^\n]*|/\*[\s\S]*?\*/', '',text)
            uses=set(re.findall(r'\b'+re.escape(imp[1] or 'model')+r'\.([A-Z][A-Za-z0-9_]*)\b',stripped)) if imp else set()
            source_deps[label]=(bool(imp), uses)
        else:
            source_deps[label]=(False, set())
    return source_deps[label]

cut=set(); changed=defaultdict(set)
for rule,n in nodes.items():
    srcs=[t.get('value') for t in n.findall('./list[@name="srcs"]/label') if t.get('value','').endswith('.go')]
    if n.get('class') not in {'go_binary','go_library','go_test'} or not srcs: continue
    if m not in forward[rule] and m!=rule and not rule.startswith(m.split(':')[0]+':'): continue
    seen={p:read_src(p) for p in srcs}
    used=set().union(*(used for _,used in seen.values()))
    for p,(_,file_uses) in seen.items():
        if move & file_uses: changed[rule.split(':')[0]].add(p)
    deps={l.get('value') for l in n.findall('./list[@name="deps"]/label')}
    if rule.endswith(':pmdoc') or rule.endswith(':pmdoc_test') or rule.endswith(':pmdoc_test_inner'):
        print('pmdoc model dependency probe',rule,m in deps,sorted(used),[(k, sorted(v)) for k,(imp,v) in seen.items() if imp])
    if m in deps and used and used <= move and all(used for x,used in seen.values() if x): cut.add(rule)

print('Proposed removable model deps:',*sorted(cut),sep='\n')
for pkg, files in sorted(changed.items()):
    print('Touched existing package:',pkg)
    for p in sorted(files): print('  ',p)
print('  ',m+'.go',m.split(':')[0]+':block_attribute_wire_test.go')
# The counted test compiles the same migrated Go sources with host Go coverage.
# Its manually declared source collector must stop carrying the old import as well.
if counted:
    collector=m.split('/model:')[0]+'/pmdoc:counted_go_srcs'
    assert m in forward[collector]
    cut.add(collector)
seen={f}; q=[f]
for d in q:
    for n in reverse[d]-seen:
        if d==m and n in cut: continue
        seen.add(n); q.append(n)
freed=(filehits-seen)&cohort
print('Original file cohort',len(filehits&cohort),'freed',len(freed),'remaining',len(cohort&seen))
print('Freed:',*sorted(freed),sep='\n')

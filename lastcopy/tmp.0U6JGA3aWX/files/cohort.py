from collections import defaultdict
from pathlib import Path
import argparse, re, subprocess, xml.etree.ElementTree as ET
p=argparse.ArgumentParser();p.add_argument('mode',choices=['baseline','head','replay']);p.add_argument('--collect',action='store_true');a=p.parse_args()
root=Path(__file__).parent
m='//packages/envoy/internal/dispatch/model:model'
f=m+'.go'
target=root/(a.mode+'.xml')
if a.mode=='replay': target=root/'rules.xml'
if a.collect:
    with target.open('wb') as output:
        subprocess.run(['bazel','query','--noimplicit_deps','--order_output=no','--output=xml',f'kind(rule, //...) + {f}'],stdout=output,check=True)
nodes={n.get('name'):n for n in ET.parse(target).getroot()}
assert f in nodes and m in nodes
forward={k:{v.get('name') for v in n.findall('rule-input') if v.get('name') in nodes} for k,n in nodes.items()}
reverse=defaultdict(set)
for k, ds in forward.items():
    for d in ds: reverse[d].add(k)
def upstream(n):
    seen={n}; q=[n]
    for d in q:
        for k in reverse[d]-seen: seen.add(k); q.append(k)
    return seen
src=Path('/work/infra9347/phase2/jobs/reach-after-20261222t205855z-m8ntl/log.txt').read_text()
cohort=set(src.split('==> main-after-e02.count.txt <==')[1].split('-- run, cacheable\n')[1].split('-- run, external')[0].splitlines()); assert len(cohort)==344
filehits=upstream(f); modelhits=upstream(m)
for names, hits in [('file',filehits),('library',modelhits)]:
    print(a.mode,names,'exact replay cohort:',len(hits&cohort),'absent on branch',len(cohort-nodes.keys()))
    (root/(a.mode+'-'+names+'.txt')).write_text('\n'.join(sorted(hits&cohort))+'\n')
for t in ('//packages/envoy/cmd/cipher-refgen:cipher-refgen_test','//packages/envoy/cmd/event-jobs:event-jobs_test','//packages/envoy/cmd/event-jobs:event_jobs_code_survival_containers_test','//packages/envoy/cmd/event-jobs:event_jobs_git_facts_containers_test','//packages/envoy/internal/dispatch/model:model_test','//packages/envoy/internal/cipher:go_tree','//packages/envoy/cmd/cipherd:go_tree','//packages/envoy/cmd/cipher:go_tree','//packages/envoy/cmd/cipher-helper:go_tree','//packages/envoy/internal/cipher:go_tree_srcs'):
    print(t,'exists',t in nodes,'file',t in filehits,'model',t in modelhits)

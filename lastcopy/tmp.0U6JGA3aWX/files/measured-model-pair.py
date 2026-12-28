from datetime import datetime
from decimal import Decimal
from pathlib import Path
import json, re

work=Path('/work/infra9347/phase2')
jobs=work/'jobs'
base_dir=jobs/'reach-model-20261223t020142z-mergebase-5dtnm'
head_dir=jobs/'reach-model-20261223t020142z-b-zx2jg'
basepin='6ac1341446a047250606ddaf6729e42c0ccca2f7'
headpin='45df7ee44dcac84ed95cdea7641fe92711d70247'
model='packages/envoy/internal/dispatch/model/model.go'
wire='packages/envoy/internal/dispatch/blockwire/blockwire.go'
missing_expected={'//bazel/tools:tool_prepush_strace_test','//bazel/tools:tool_prepush_strace_x86_64_test','//packages/daemon/internal/leakguard:leakguard_prepush_step_test','//scripts:convert_uncached_tests_test'}


def parse(text,label,pin,edits):
    assert re.search(rf'^== \S+ checkout {label} {pin}$',text,re.M)
    assert re.search(r'^== \S+ done$',text,re.M)
    summary=list(dict.fromkeys(re.findall(rf'^BASE {label} {pin} (.+)$',text,re.M)))
    assert len(summary)==1, summary
    status=re.search(r'^population=(\d+) external=(\d+) cacheable=(\d+) built=(\d+) positive=(\d+)/(\d+) unchanged-rerun=(\d+) verdict=(.*)$',summary[0])
    assert status, summary
    pop, n_ext, n_cache, n_measured, n_forced, n_forced_expected, n_unchanged=map(int,status.groups()[:7])
    assert (n_forced_expected-n_forced, n_unchanged)==(4,0)
    assert n_cache==n_forced_expected and pop==n_ext+n_cache and n_measured==n_ext+n_forced and n_measured+4==pop
    assert status[8].startswith('UNKNOWN:') and '(0 served from cache, 4 with no result)' in status[8]
    stages={}
    for match in re.finditer(rf'^==> {label}-([^.]+)\.count\.txt <==\n(.*?)(?=^==> |^== \S+ summaries)',text,re.M|re.S):
        name,body=match.groups(); assert name not in stages
        numbers=re.search(r'^run (\d+): cacheable (\d+) \(public \d+\), external (\d+)\ncached (\d+)$',body,re.M)
        assert numbers
        total,nc,ne,hit=map(int,numbers.groups())
        assert total==nc+ne and total+hit==n_measured
        assert re.search(rf'^given {pop} results {n_measured} no-result 4$',body,re.M)
        lines=re.search(r'^-- run, cacheable\n(.*?)^-- run, external\n(.*?)^-- no result\n(.*)$',body,re.M|re.S)
        assert lines, name
        items=[portion.strip().splitlines() for portion in lines.groups()]
        assert [len(x) for x in items]==[nc,ne,4]
        assert all(len(x)==len(set(x)) and all(v.startswith('//') for v in x) for x in items)
        cache,ext,missing=map(set,items)
        assert not (cache&ext or cache&missing or ext&missing)
        assert missing==missing_expected and len(ext)==n_ext
        stages[name]=(cache,ext,missing)
    assert len(stages)==3+2*len(edits)
    measured_cache,external,missing=stages['positive']
    assert len(measured_cache)==n_forced and len(measured_cache|external|missing)==pop
    assert not stages['base-again'][0] and stages['base']==stages['positive']
    assert all(c<=measured_cache and e==external and m==missing for c,e,m in stages.values())
    timing={phase:datetime.strptime(time,'%H:%M:%SZ') for time,phase in re.findall(rf'^== (\S+) {label} (\S+)$',text,re.M)}
    elapsed={}
    for n,path in enumerate(edits,1):
        e,r=f'e{n:02}',f'r{n:02}'
        assert stages[e]==stages[r],f'{label}: {e}/{r} label mismatch'
        count=len(stages[e][0]);
        summary=list(dict.fromkeys(re.findall(rf'^RESULT {label} {pin} {re.escape(path)} (.+)$',text,re.M)))
        assert len(summary)==1 and summary[0].startswith(f'cacheable={count} public={count} external={n_ext} revert={count} verdict=UNKNOWN:')
        elapsed[e]=int((timing[r]-timing[e]).total_seconds())%86400
    return stages,elapsed

base_text=(base_dir/'log.txt').read_text(); head_text=(head_dir/'log.txt').read_text()
base,bt=parse(base_text,'model-mergebase',basepin,[model]); head,ht=parse(head_text,'model-b',headpin,[model,wire])
# A size-preserving mutation of one revert label to a different measured cacheable label
# must be rejected as a label-identity mismatch, not just a count failure.
old=min(head['r01'][0]); substitute=min(head['positive'][0]-head['r01'][0]); before,after=head_text.split('==> model-b-r01.count.txt <==',1)
try:
    parse(before+'==> model-b-r01.count.txt <=='+after.replace(old+'\n',substitute+'\n',1),'model-b',headpin,[model,wire])
except AssertionError as error:
    assert str(error)=='model-b: e01/r01 label mismatch',str(error)
else:
    raise AssertionError('same-size corrupted revert was not rejected')

basemeas=base['positive'][0]|base['positive'][1]; headmeas=head['positive'][0]|head['positive'][1]
common=basemeas&headmeas
bc,hc=base['e01'][0]&common,head['e01'][0]&common
print('Controls passed for observed labels; injected same-count wrong revert rejected')
print('common measured',len(common),'common measured cacheable',len(base['positive'][0]&head['positive'][0]),'left',len(bc-hc),'joined',len(hc-bc),'shared reruns',len(bc&hc),'net change',len(hc)-len(bc))
for title, labels in [('base only population',basemeas-headmeas),('head only population',headmeas-basemeas),('base only rerun (outside common)',base['e01'][0]-common),('head only rerun (outside common)',head['e01'][0]-common),('joined rerun on common',hc-bc),('changed external tag',(base['positive'][1]^head['positive'][1])&common),('four missing',missing_expected)]:
    print(title,len(labels),*sorted(labels),sep='\n')
metrics=json.loads((work/'baseline-tests.json').read_text(),parse_float=Decimal)['tests']

def duration(labels):
    known=[metrics.get(t,{}).get('median_executed_seconds') for t in labels]
    known=[t for t in known if t is not None]
    return sum(known),len(known)

for name, (cache, ext, missing), elapsed in [('base:model',base['e01'],bt['e01']),('head:model',head['e01'],ht['e01']),('head:blockwire',head['e02'],ht['e02'])]:
    print('ROW',name,'cacheable (count,sum,known)',(len(cache),*duration(cache)),'external',(len(ext),*duration(ext)),'total',(len(cache|ext),*duration(cache|ext)),'edit phase wall seconds',elapsed)
for title, branch in [('base',base),('head',head)]:
    print('CONTROL',title,'unchanged',len(branch['base-again'][0]),'forced',len(branch['positive'][0]),'eligible',len(branch['positive'][0])+len(branch['positive'][2]),'external',len(branch['positive'][1]))

import sys,re,csv,collections,json
from pathlib import Path
from xml.etree import ElementTree as ET
inp,out,mode=Path(sys.argv[1]),Path(sys.argv[2]),sys.argv[3]
def read(name):return list(csv.DictReader((inp/name).open(),delimiter="\t"))
def attr(rule,name,kind='list'):
    x=rule.find(f"{kind}[@name='{name}']")
    return [] if x is None else [a.get('value')for a in x]
def source(xml):
    rs=ET.parse(out/xml).getroot().findall('rule');assert rs
    return {x.get('name').lstrip('@'):x for x in rs}
def closure(ru):
    args=attr(ru,'args');assert args
    return re.search(r'rlocationpath :(.*)\)',args[args.index('--overlay')+1])[1]
def specs(ru):return [x for x in attr(ru,'args')if x.endswith('.e2e.ts')]
if mode=='base':
    orig=source('base.xml');wanted={r['label']:r for r in read('targets.tsv')};assert orig.keys()==wanted.keys(),orig.keys()^wanted.keys()
    for label,rule in orig.items():
        w=wanted[label];assert sorted(specs(rule))==sorted(w['files'].split(', ')),label
        assert closure(rule)==w['closure'];argv=attr(rule,'args');assert argv[argv.index('--target')+2]==w['mode'],label
    assert any(len(specs(x))>1 for x in orig.values())
    print('CONTROL main actual Bazel',len(orig),'labels',sum(len(specs(x))>1 for x in orig.values()),'multi-file labels',sum(len(specs(x)) for x in orig.values()if len(specs(x))>1),'grouped specs',len(set(closure(x)for x in orig.values())),'closures')
    sys.exit(0)
head=source('head.xml');expected={r['proofNamingOnly']:r for r in read('candidate-map.tsv')};cls=source('closures.xml')
def compare(loaded):
    if not loaded or loaded.keys()!=expected.keys():raise ValueError('unexpected labels '+repr(sorted(loaded.keys()^expected.keys())))
    used=set();ids=set();count=collections.Counter();parts=collections.defaultdict(list)
    for label,rule in loaded.items():
        row=expected[label];path=row['spec'];mode=row['mode'];argv=attr(rule,'args');data=attr(rule,'data');tags=set(attr(rule,'tags'));name=closure(rule);used.add(name);num=argv[argv.index('--target')+1]
        assert '@' not in path and specs(rule)==[path] and argv[argv.index('--target')+2]==mode,(label,specs(rule),mode)
        assert num==row['proofIdentityOnly'] and num not in ids and 'e2e-shard:'+num in tags,(label,num,tags);ids.add(num)
        assert {'browser','block-network','e2e-lane:full'}<=tags and not tags.intersection({'manual','local','ci-excluded','requires-network','external','no-sandbox'}),(label,tags)
        assert data and not any('e2e_harness_data'in t for t in data),label
        assert any(t.endswith(':layout_postgres_template')for t in data)==(mode=='real'),(label,mode,'template')
        assert any(t.endswith(':dispatch_e2e_binaries')for t in data)==(mode=='real'),(label,mode,'binaries')
        split=argv[argv.index('--split')+1] if '--split'in argv else '1/1';parts[path].append(split)
        assert any(t.endswith(':e2e/shard-weights.json')for t in data)==(split!='1/1'),label
        assert any(t.endswith(':legacy-web-dist.tgz')for t in data)==(path=='e2e/live-socket.e2e.ts'),label
        cr=cls['//packages/dispatch:'+name];paths=attr(cr,'specs');assert len(paths)==1 and paths[0].endswith(':'+path),(label,paths)
        count[mode]+=1
    assert used and len(used)==len(cls)==len(parts)
    for p,u in parts.items():assert sorted(u)==sorted(f'{i}/{len(u)}'for i in range(1,len(u)+1)),(p,u)
    print('actual Bazel',len(loaded),'targets',dict(count),len(parts),'specs',len(used),'closures',sum(len(u)>1 for u in parts.values()),'split specs')
neg=dict(head);neg.pop('//packages/dispatch:e2e_spec_reference_picker_part_2')
try:compare(neg)
except ValueError as e:print('CONTROL withheld',e)
else:raise AssertionError('blind to omitted target')
compare(head)

import sys,tarfile,collections,csv,copy
from pathlib import Path
from xml.etree import ElementTree as ET
src,store=map(Path,sys.argv[1:]);fmt='//packages/dispatch:'
def attrs(rule,name):return [e.get('value')for e in rule.find('list[@name="'+name+'"]')]
def env(rule):return {x[0].get('value'):x[1].get('value')for x in rule.find('dict[@name="env"]')}
def attr(rule,name):return rule.find('string[@name="'+name+'"]').get('value')
with tarfile.open(src)as t:
 base,head,cls=[ET.fromstring(t.extractfile('mainwatch/'+p+'.xml').read()).findall('rule') for p in ('base','head','closures')]
assert all((base,head,cls))
closures={r.get('name'):r for r in cls};assert len(closures)==len(cls)
def slot(r):
 args=attrs(r,'args');kind=args[args.index('--target')+2];count=int(env(r)['DISPATCH_E2E_CPU_BUDGET']);return kind,count
def inspect(rs):
 used=set();records=[];datareads=collections.defaultdict(set)
 for r in rs:
  name=r.get('name');args=attrs(r,'args');data=attrs(r,'data');kind,workers=slot(r);actual=env(r);tags=attrs(r,'tags');specs=[p for p in args if p.endswith('.e2e.ts')];assert len(specs)==1,(name,specs);path=specs[0];real=kind=='real';assert real== (not path.endswith('.stub.e2e.ts'));key=next(x for x in data if x.startswith(fmt+'e2e_spec_')and x.endswith('_closure'));cl=closures[key];used.add(key)
  assert attrs(cl,'specs')==[fmt+path] and attr(cl,'stack')==kind,(name,'wrong closure')
  assert ('BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE' in actual)==real and ('PGBIN' in actual)==real,(name,'PG template or PGBIN')
  assert ('BUN_RUNNER_RUNFILE_ONLY_BINARIES'in actual)==real,(name,'server binary')
  assert ('cpu:'+str(workers+int(real)))in tags,(name,'cpu')
  recording=[p for p in data if '__recordings__/'in p];assert not recording or not real
  for key2 in recording:
   assert key2.split('__recordings__/')[1].split('/')[1]==path[4:-len('.stub.e2e.ts')],(name,'foreign recording');datareads[key2].add(path)
  records.append(dict(label=name,spec=path,mode=kind,workers=workers,slot=next(t for t in tags if t.startswith('cpu:')),size=attr(r,'size'),timeout=attr(r,'timeout'),closure=key,recordings=len(recording)))
 assert used==closures.keys();return records,datareads
fault=copy.deepcopy(head);first=next(t for t in fault if slot(t)[0]=='real');pg=first.find('dict[@name="env"]');pair=next(q for q in pg if q[0].get('value')=='BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE');pg.remove(pair)
try:inspect(fault)
except AssertionError as ex:
 assert 'PG template' in str(ex);print('CONTROL',ex)
else:raise AssertionError('no template control')
records,recordings=inspect(head);assert records
for who,rs in [('main',base),('A1',head)]:
 slots=collections.Counter();sizes=collections.Counter()
 for r in rs:
  kind,count=slot(r);slots[kind]+=count;sizes[attr(r,'size')]+=1
 print(who,len(rs),'worker capacity',slots,'size',sizes)
print('isolated recordings',len(recordings),'inputs with more than one owner',sum(len(a)>1 for a in recordings.values()))
with (store/'resources.tsv').open('w')as f:
 w=csv.DictWriter(f,fieldnames=list(records[0]),delimiter='\t');w.writeheader();w.writerows(records)

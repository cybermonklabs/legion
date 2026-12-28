import sys, json, csv, io, pathlib, tarfile, zipfile
from collections import Counter
prior=pathlib.Path(sys.argv[1]);new=pathlib.Path(sys.argv[2]);out=pathlib.Path(sys.argv[3]);out.mkdir(exist_ok=True)
def count(filename):
    blobs=attempts=attached=0;names=Counter()
    with tarfile.open(filename)as tar:
        for entry in tar:
            if '/blob-report/' not in entry.name or not entry.name.endswith('.zip'):continue
            blobs+=1
            with zipfile.ZipFile(io.BytesIO(tar.extractfile(entry).read()))as z:
                for line in z.open('report.jsonl'):
                    e=json.loads(line);kind=e['method'];p=e.get('params',{});attempts+=int(kind=='onTestEnd');
                    if kind in ('onAttach','onTestEnd'):
                        for obj in p.get('attachments',[])+p.get('result',{}).get('attachments',[]):
                            names[obj.get('name')]+=1;attached+=int(obj.get('name')=='dispatch-first-page-v1')
    print(filename.name,blobs,attempts,attached,names);return blobs,attempts,attached
assert count(new)==(24,116,116)
assert count(prior)==(60,290,0)
with (out/'results-2'/'arms.tsv').open()as f:base_5=list(csv.DictReader(f,delimiter='\t'))
with (out/'results-2'/'shards.tsv').open()as f:sh=list(csv.DictReader(f,delimiter='\t'))
assert len(base_5)==10 and len(sh)==60
assert all(int(x['loads'])==21 and int(x['seeds'])==7 for x in sh if x['arm'].startswith('head'))
print('prepared, unused within target, loads',*(sum(int(v[key]) for v in sh) if key!='unused' else sum(int(v['seeds'])-int(v['used']) for v in sh) for key in ['seeds','unused','loads']))
pooled=[]
for excluded in range(6):
    for mode in ['base','head']:
        vs=[x for x in base_5 if x['arm'].startswith(mode)and x['arm']!=mode+'-'+str(excluded)];summed={k:sum(int(x[k]) for x in vs) for k in ['ms','paid','wrapper','other','wait','sqlcall','sqlBody']}; pooled.append(dict(side=mode,omittedPair=excluded or 'none',**summed,seedPct=summed['paid']*100/summed['ms'],restorePct=summed['wrapper']*100/summed['ms']))
with (out/'pooled.tsv').open('w')as f:
    wrp=csv.DictWriter(f,fieldnames=list(pooled[0].keys()),delimiter='\t');wrp.writeheader();wrp.writerows(pooled)
print('head, pair omitted, diagnostic seed share, wrapper share',[(v['omittedPair'], round(v['seedPct'],2),round(v['restorePct'],2))for v in pooled if v['side']=='head'])

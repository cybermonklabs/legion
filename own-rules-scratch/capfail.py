import gzip,json,re,sys
def fails(p):
    out={};f=set()
    for l in gzip.open(p,'rt'):
        if '"Action":"fail"' in l:
            d=json.loads(l)
            if d.get('Test'): f.add(d['Test'])
    return sorted(x for x in f if not any(y.startswith(x+'/') for y in f))
for n in ('capture','capture-plain'):
    f=fails(f'res5/res/{n}.json.gz'); print(n,len(f)); print('\n'.join(f[:25]))
t={}
for l in gzip.open('res5/res/capture.jsonl.gz','rt'):
    d=json.loads(l); t[d['markdown']]=1
print(len(t),sum(map(len,t)))
bad=[x for x in t if re.search(r':::(claim|draft|loose|timed|poll|future)\b',x)]
print('staged',[b[:80] for b in bad])
json.dump([{'markdown':x} for x in sorted(t) if x not in bad],open('variants/texts.json','w'),ensure_ascii=False,separators=(',',':'))

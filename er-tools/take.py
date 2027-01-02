import json,re,sys
U=re.compile(r'[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}')
def plain(l):
    seen={}
    return U.sub(lambda m: seen.setdefault(m[0],'id%d'%len(seen)),l)
new=open(sys.argv[1]).read().splitlines(); old=open(sys.argv[2]).read().splitlines()
assert [json.loads(l)['name'] for l in new]==[json.loads(l)['name'] for l in old]
out=[]; kept=0
for n,o in zip(new,old):
    same=n!=o and plain(n)==plain(o); kept+=same; out.append(o if same else n)
    if n!=o and not same:
        r=json.loads(n); a=r['answer']; print(r['name'],'|',json.dumps(r['ops'],ensure_ascii=False)[:120],'|',('REFUSED '+json.loads(a['refusal'])[0]['message'][:230]) if a.get('refusal') else repr(a['markdown'])[:200])
open(sys.argv[2],'w').write('\n'.join(out)+'\n'); print('only random ids differ:',kept)

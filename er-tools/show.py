import json,sys
kind,n=sys.argv[1],int(sys.argv[2])
r=json.loads(open('/legion/scratch/tmp/er-tools/gen/gen-%s.jsonl'%kind).read().split('\n')[n])
def out(n,d=0):
    a={k:v for k,v in (n.get('attrs') or {}).items() if k in('blockId','spread','label','checked','listType','alt','link','alignment','level')}
    t=''.join((c.get('text') or '<'+c['type']+'>')+('{'+','.join(m['type'] for m in c['marks'])+'}' if c.get('marks') else '') for c in n.get('content',[])) if n.get('content') and n['content'][0]['type'] in('text','hardbreak','image','footnote_reference','inlineCode','html_inline') else None
    print('  '*d+n['type'],json.dumps(a,ensure_ascii=False),repr(t) if t is not None else '')
    if t is None:
        for c in n.get('content',[]): out(c,d+1)
print('times',r.get('times')); out(r['document'])
for o in r['ops']: print(json.dumps(o,ensure_ascii=False)[:400])
print('--- Go'); a=r['answer']
if 'blocks' in a: out({'type':'doc','content':a['blocks']})
else: print(a)

import json,sys
new=[json.loads(l) for l in open(sys.argv[1])]; old={json.loads(l)['name']:json.loads(l) for l in open(sys.argv[2])}
def text(b): return ''.join(c.get('text','<%s>'%c['type']) for c in b.get('content',[]))
for r in new:
    o=old.get(r['name'])
    if o==r: continue
    a=r.get('answer') or {}
    print('##',r['name'],'| ops',json.dumps(r['ops'])[:260])
    if 'refusal' in a: print('   NOW refused',a['refusal'][:420])
    else:
        for b in a.get('blocks',[]): t=text(b); print('   NOW',b['type'],len(t),t[:60].replace('\n','/'),'...',t[-90:])
    if o and 'refusal' in (o.get('answer')or{}): print('   WAS refused',o['answer']['refusal'][:200])
print(len(new),len(old))

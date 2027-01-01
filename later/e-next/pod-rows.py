import json,sys,re,glob,os
base=sys.argv[1]
def rows(p):
    out=[]
    for l in open(p,errors='replace'):
        try: r=json.loads(l)
        except Exception: continue
        t=r.get('type'); txt=None
        if t=='user' and isinstance(r.get('message'),dict):
            c=r['message'].get('content'); txt=c if isinstance(c,str) else '\n'.join(x.get('text','') for x in c or [] if x.get('type')=='text')
        elif t=='attachment' and (r.get('attachment') or {}).get('type') in('queued_command','plugin_note'):
            a=r['attachment']; c=a.get('prompt') or a.get('content'); txt=c if isinstance(c,str) else '\n'.join(x if isinstance(x,str) else x.get('text','') for x in c or [])
        elif t in('custom_message','message'):
            m=r.get('message') or {}
            if t=='message' and m.get('role')!='user': continue
            c=r.get('content') or m.get('content'); txt=c if isinstance(c,str) else '\n'.join(x.get('text','') for x in c or [] if x.get('type')=='text')
        if txt: out.append((r.get('timestamp'),t,bool(r.get('isMeta')),txt))
    return out
for p in sorted(glob.glob(base+'/*transcript*.jsonl')+glob.glob(base+'/*journal*.jsonl')):
    if 'sql' in p and '--sql' not in sys.argv: continue
    print('##',os.path.basename(p))
    seen={}
    for ts,t,meta,txt in rows(p):
        for m in sorted(set(re.findall(r'[A-Za-z-]*[a-z]-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}',txt))):
            seen.setdefault(m,[]).append((ts,t,'quote' if 'Reference, not a new request' in txt else 'note' if meta or t=='attachment' else ('card' if 'envoy:' in txt else 'typed')))
    for m,v in seen.items(): print('  ',m[:70],len(v),v[:4])

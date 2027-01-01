import json,glob,sys
for d in sys.argv[1:]:
    e=glob.glob(d+'/evidence/*')[0]; print('==',d)
    for l in open(glob.glob(e+'/claude/outage/records-removed/final-transcript.jsonl')[0],errors='replace'):
        try:o=json.loads(l)
        except Exception: continue
        s=json.dumps(o); ty=o.get('type'); t=(o.get('timestamp') or '')[11:23]
        a=o.get('attachment') or {}
        if 'inbound unavailable' in s or 'can use' in s and 'plugin_note' in s:
            n='missing' if 'file is missing' in s else 'damaged' if 'Invalid complete' in s else '?'
            print(' ',t,ty,a.get('type'),n,'content',len(a.get('content') or []),'held',len(a.get('heldContent') or []))
        elif ty in('user','assistant'):
            m=o.get('message') or {}; c=m.get('content'); c=c if isinstance(c,str) else ' '.join(str(x.get('text') or x.get('type')) for x in (c or []) if isinstance(x,dict))
            print(' ',t,ty,c[:90].replace('\n',' '))

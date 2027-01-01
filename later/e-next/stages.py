import json,re,sys,glob,os,collections
TAG=re.compile(r'HOST-RECORDS-(?!START|MODEL|SHELL|COUNT)[A-Za-z-]*?[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}')
def kind(r):
    t=r.get('type'); p=r.get('payload') if isinstance(r.get('payload'),dict) else {}
    if t=='attachment': return 'att:'+str((r.get('attachment') or {}).get('type'))
    if t=='custom' or t=='custom_message': return t+':'+str(r.get('customType'))
    if t=='message': return 'message:'+str((r.get('message') or {}).get('role'))
    if t=='response_item': return 'item:'+str(p.get('type'))+':'+str(p.get('role',''))
    if t=='event_msg': return 'event:'+str(p.get('type'))
    if t=='system': return 'system:'+str(r.get('subtype'))
    return str(t)
SKIP=('api-request','last-prompt','file-history','queue-operation','custom:envoy-host','custom:committed','custom:envoy-dispatch','event:','custom:envoy-card','custom:session','compacted','atis','mode')
for f in sorted(sys.argv[1:],key=os.path.getmtime):
    c=collections.OrderedDict()
    for l in open(f,errors='replace'):
        try: r=json.loads(l)
        except Exception: continue
        k=kind(r)
        if k.startswith(SKIP) or k in('assistant','message:assistant','item:message:assistant'): continue
        s=json.dumps(r,ensure_ascii=False); rep='may be a repeat' in s; ref='Reference, not a new request' in s
        for t in dict.fromkeys(TAG.findall(s)): c.setdefault(t,[]).append(k+('+REPEAT' if rep else '')+('+REFERENCE' if ref else ''))
    print('==',os.path.basename(os.path.dirname(f))[:60],os.path.basename(f)[:60])
    for t,v in c.items(): print('  ',t[13:60],dict(collections.Counter(v)))

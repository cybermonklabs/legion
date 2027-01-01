import json,sys,re
for p in sys.argv[1:]:
    print('##',p[-90:])
    for l in open(p,errors='replace'):
        try: r=json.loads(l)
        except Exception: continue
        t=json.dumps(r,ensure_ascii=False)
        if re.search(r'notice: Envoy|took the place|list was lost|may be missing',t):
            at=r.get('timestamp') or r.get('at') or (r.get('entry') or {}).get('timestamp')
            m=re.findall(r'notice: Envoy\\n([^"]{0,170})|(Session [0-9a-f-]{36} took the place[^"]{0,40})|(Messages to this session since [^"]{0,60})|(This session follows no topic[^"]{0,50})',t)
            print(at,r.get('type'),(r.get('sessionId') or '')[:8],[next(x for x in y if x)[:150] for y in m][:3])

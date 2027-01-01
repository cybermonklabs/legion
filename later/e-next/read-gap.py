import json,sys
for p in sys.argv[1:]:
    print("==",p)
    for l in open(p):
        try: e=json.loads(l)
        except Exception: continue
        s=json.dumps(e)
        c=e.get("customType") or e.get("type")
        t=e.get("timestamp")
        if "missing" in s or "recreated" in s or "before-the-loss" in s or "after-" in s or "notice" in s.lower():
            d=e.get("details") or e.get("data") or {}
            txt=e.get("content") or (e.get("message") or {}).get("content") or d
            print(t,c,json.dumps(d)[:330],"|",json.dumps(txt)[:330])

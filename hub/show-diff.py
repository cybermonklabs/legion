import json,sys
for l in sys.stdin:
    r=json.loads(l)
    print("=====", r["name"], "|", r["scenario"], "| returnAt", r.get("returnAt"))
    for b in ("head","main"):
        for i,s in enumerate(r[b]):
            print("  %s[%d] %s: reg=%s noted=%s follows=%s frame=%s active=%s" % (b,i,s["event"],s["registered"],s["noted"],s["follows"],s.get("frame"),s["active"]))
    print("  unexplained:", json.dumps(r["unexplained"])[:1500])

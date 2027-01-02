import json,subprocess,sys,urllib.parse
want=sys.argv[1]; since=sys.argv[2]; cont=""
K=["kubectl","--context","theorem-us-central1","-n","builds","get","--raw"]
n=0
while True:
    q="/api/v1/namespaces/builds/pods?limit=25&labelSelector="+urllib.parse.quote("batch.kubernetes.io/job-name,lane")+""+("&continue="+urllib.parse.quote(cont) if cont else "")
    out=subprocess.run(K+[q],capture_output=True,text=True).stdout
    try: d=json.loads(out)
    except ValueError:
        print("bad answer",len(out),out[:200]); break
    for p in d["items"]:
        n+=1; m=p["metadata"]
        if m["name"].startswith("legion-rt") and m["creationTimestamp"]>=since:
            s=json.dumps(p)
            if want in s: print(m["name"],m["creationTimestamp"],p["status"].get("phase"),[c.get("reason") for c in p["status"].get("conditions",[]) if c.get("status")=="False"])
    cont=d["metadata"].get("continue","")
    if not cont: break
print("read",n)

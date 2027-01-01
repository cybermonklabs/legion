import json,sys
for p in sys.argv[1:]:
    print('##',p[:60],p[-60:])
    for i,l in enumerate(open(p,errors='replace')):
        if i>=7: break
        x=json.loads(l); print(x.get('recordedAt'),x.get('kind'),json.dumps(x.get('payload'))[:330])

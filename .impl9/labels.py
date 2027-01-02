import re,sys,os
root=sys.argv[1]; pk=[l.strip()[2:] for l in open(sys.argv[2]) if l.strip() and not l.startswith('#')]+['cmd/dispatch-seed']
for p in pk:
    f=root+'/packages/envoy/'+p+'/BUILD.bazel'
    try: s=open(f).read()
    except OSError as e: print('NO',p); continue
    for m in re.finditer(r'^(\w+)\(\n(.*?)^\)',s,re.S|re.M):
        k,b=m.groups(); n=re.search(r'name = "([^"]+)"',b)
        if not n or 'test' not in k: continue
        sh=re.search(r'shard_count = (\d+)',b); sz=re.search(r'size = "(\w+)"',b)
        print(f"//packages/envoy/{p}:{n.group(1)}",k,sh.group(1) if sh else 1,sz.group(1) if sz else '-','manual' if 'manual' in b else '', 'excl' if 'exclusive' in b else '')

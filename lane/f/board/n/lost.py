import re,os,subprocess,collections
diff=subprocess.run(['git','diff','acccc34fa64','HEAD' if os.environ.get('HEADONLY') else '--','--','packages/envoy'] if False else ['git','diff','acccc34fa64','--','packages/envoy'],capture_output=True,text=True).stdout
gone=set()
for l in diff.split('\n'):
    if l.startswith('-') and not l.startswith('---'): gone|=set(re.findall(r'\b[A-Za-z_]\w{3,}\b',l))
count=collections.Counter(); where=collections.defaultdict(set); decl={}
for root in ('packages/envoy',):
    for d,_,fs in os.walk(root):
        for f in fs:
            if f.endswith('.go'):
                p=os.path.join(d,f); s=open(p,errors='replace').read()
                c=re.sub(r'(?m)^\s*//.*$','',s)
                for w in re.findall(r'\b[A-Za-z_]\w{3,}\b',c):
                    if w in gone: count[w]+=1; where[w].add(p)
                for w in re.findall(r'^(?:func (?:\([^)]*\) )?|type |var |const |\t)(\w{4,})\b(?= |\(|\[)',c,re.M):
                    if w in gone: decl.setdefault(w,p)
for w in sorted(gone):
    if count[w]==1 and w in decl: print('ONE',w,decl[w].split('dispatch/')[-1])

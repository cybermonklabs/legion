import re,os,subprocess,collections
A='packages/envoy/internal/dispatch/'
diff=subprocess.run(['git','diff','6b382cd5cfa','HEAD','--',A],capture_output=True,text=True).stdout
gone=set()
for l in diff.split('\n'):
    if l[:1]=='-' and l[:3]!='---': gone|=set(re.findall(r'\b[A-Za-z_]\w{3,}\b',l))
decl={}
def scan(d):
    for f in sorted(os.listdir(d)):
        if f.endswith('.go'):
            for w in re.findall(r'^(?:func (?:\([^)]*\) )?|type |var |const )(\w{4,})\b',open(d+'/'+f).read(),re.M):
                if w in gone: decl[w]=d.split('dispatch/')[-1]+'/'+f
for d in ('api/apitest','api/apitest/testserver','api/core','api','legion','legion/legionbench','legion/legionbench/cmd','legion/legionseed','api/access'): scan(A+d)
open('/tmp/cand.txt','w').write('\n'.join(decl)+'\n')
print(len(gone),len(decl))
r=subprocess.run(['grep','-rohwF','--include=*.go','-f','/tmp/cand.txt','packages/envoy/internal/dispatch','packages/envoy/clock','packages/envoy/cmd'],capture_output=True,text=True,timeout=800).stdout.split()
c=collections.Counter(r)
for w in sorted(decl):
    if c[w]<=1: print('ONE',w,decl[w])
    elif c[w]==2: print('two',w,decl[w])

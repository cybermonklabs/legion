import re,sys
B='/legion/scratch/tmp/impl/judge-prog/b8/packages/envoy/cmd/cipherd/'
b=open(B+'BUILD.bazel').read()
t=b[b.index('    embed = [":cipherd_lib"],\n    env = {\n        "CIPHERD_RELEASED'):]
deps=t[t.index('    deps = ['):]; deps=deps[:deps.index('\n    ]')]
for f in sys.argv[1:]:
    s=open(B+f).read(); i=s.index('import ('); j=s.index('\n)',i); body=s[j:]
    for p in re.findall(r'"([^"]+)"',s[i:j]):
        n=p.split('/')[-1]; n={'v5':'pgx','nats.go':'nats','boot':'identityboot'}.get(n,n)
        if not re.search(r'\b'+n+r'\.',body): print(f,'not used:',p)
        if p.startswith('github.com/sjawhar/envoy/'):
            l='//packages/envoy/'+p[len('github.com/sjawhar/envoy/'):]
            if '"'+l+'"' not in deps: print(f,'no dep',l)
        elif '.' in p.split('/')[0] and p.split('/')[1].replace('-','_') not in deps: print(f,'no dep',p)
    used=set(re.findall(r'\b([a-z][a-z0-9]*)\.[A-Z]',body))
    names={ {'v5':'pgx','nats.go':'nats'}.get(p.split('/')[-1],p.split('/')[-1]) for p in re.findall(r'"([^"]+)"',s[i:j])}
    print(f,'maybe not imported:',sorted(u for u in used-names))

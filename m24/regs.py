import re,subprocess,sys
G='/legion/repos/github.com/cybermonklabs/legion'; X='2ebd1003528025ff0a32b25f8afb87c87ba690f2'; R=open('/legion/scratch/tmp/m24/tree').read().strip()
def git(*a): return subprocess.run(['git','-C',G,*a],check=True,capture_output=True,text=True).stdout
def flagged(t):
    out={}
    fs=[l.split(':',1)[1] for l in subprocess.run(['git','-C',G,'grep','-lE','server_processes|Instance\\{|schema_version|SchemaVersion',t,'--','packages/envoy/*.go','packages/daemon/*.go','scripts/*','packages/dispatch/e2e/*'],capture_output=True,text=True).stdout.splitlines()]
    for f in fs:
        s=git('show',f'{t}:{f}')
        for m in re.finditer(r'insert into (?:public\.)?server_processes\s*\(([^)]*)\)',s):
            if 'schema_version' not in m[1]: out.setdefault(f,[]).append((s[:m.start()].count('\n')+1,'insert lacks it: '+' '.join(m[1].split())[:110]))
        for m in re.finditer(r'(?<![\w])(?:processes\.)?Instance\{([^{}]*(?:\{[^{}]*\}[^{}]*)*)\}',s):
            v=re.search(r'SchemaVersion:\s*([\w.]+)',m[1])
            if m[1].strip() and (not v or v[1].isdigit() and int(v[1])<25): out.setdefault(f,[]).append((s[:m.start()].count('\n')+1,'Instance '+(v[0] if v else 'lacks it')+': '+' '.join(m[1].split())[:90]))
    return out
r,x=flagged(R),flagged(X)
for f in sorted(r):
    have=[w for _,w in x.get(f,[])]
    for n,w in r[f]:
        if w in have: have.remove(w); continue
        print(f'{f.replace("packages/envoy/internal/dispatch/","…/")}:{n} {w}')
print('same in #22458:',sum(len(v) for v in x.values()))

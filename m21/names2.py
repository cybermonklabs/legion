import subprocess,re,sys
G='/legion/repos/github.com/cybermonklabs/legion'; C,O=sys.argv[1:3]
def git(*a): return subprocess.run(['git','-C',G,*a],capture_output=True,text=True,check=True).stdout
fs=sorted({l.strip() for l in open('/legion/scratch/tmp/m18/solved') if l.strip().endswith('_test.go')}|{'packages/envoy/cmd/dispatch/twobuild_reference_queue_test.go','packages/envoy/internal/dispatch/store/refs_forms_owed_rule_migrations_test.go'})
diff=git('diff','-U0',O,C,'--',*fs); ch={}
cur=None
for l in diff.split('\n'):
    if l.startswith('+++ '): cur=l[6:] if l.startswith('+++ b/') else None
    m=re.match(r'@@ -\S+ \+(\d+)(?:,(\d+))? @@',l)
    if m and cur:
        a,n=int(m[1]),int(m[2] or 1); ch.setdefault(cur,set()).update(range(a,a+max(n,1)))
for f in fs:
    if f not in ch: print(f.replace('packages/envoy/',''),'-- same as main or gone'); continue
    lines=git('show',f'{C}:{f}').split('\n'); st=[(i+1,re.match(r'func (?:\([^)]*\) )?(\w+)\(',l)[1]) for i,l in enumerate(lines) if re.match(r'func (?:\([^)]*\) )?\w+\(',l)]
    hit=[n for (i,n),e in zip(st,[s[0] for s in st[1:]]+[len(lines)+1]) if any(i<=c<e for c in ch[f])]
    print(f.replace('packages/envoy/',''),'|',' '.join(hit[:14]) or '(top)')

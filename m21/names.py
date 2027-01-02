import subprocess,re,sys
G='/legion/repos/github.com/cybermonklabs/legion'; C,O=sys.argv[1:3]
git=lambda *a: subprocess.run(['git','-C',G,*a],capture_output=True,text=True).stdout
solved=[l.strip() for l in open('/legion/scratch/tmp/m18/solved') if l.strip().endswith('_test.go')]
solved+=['packages/envoy/cmd/dispatch/twobuild_reference_queue_test.go']
names={}
for f in sorted(set(solved)):
    t=git('show',f'{C}:{f}')
    lines=t.split('\n'); starts=[(i,re.match(r'func (Test\w+)\(',l).group(1)) for i,l in enumerate(lines) if re.match(r'func (Test\w+)\(',l)]
    d=git('diff','-U0',O,C,'--',f)
    changed=set()
    for m in re.finditer(r'^@@ -\S+ \+(\d+)(?:,(\d+))? @@',d,re.M):
        a,n=int(m[1]),int(m[2] or 1); changed|=set(range(a,a+max(n,1)))
    ends=[s[0] for s in starts[1:]]+[len(lines)]
    hit=[n for (i,n),e in zip(starts,ends) if any(i<c<=e for c in changed)]
    helper=any(c<=(starts[0][0] if starts else 10**9) for c in changed)
    names[f]=hit
    print(f.replace('packages/envoy/',''),len(starts),'tests; changed in',hit[:12],'helpers changed' if helper else '')

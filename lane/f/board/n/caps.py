"""caps.py: from the worktree: rows of bazel/*.tsv whose Go test of the dispatch module no longer exists."""
import re,subprocess,json
r=subprocess.run(['grep','-rhoE','^func (Test[A-Za-z0-9_]+)','packages/envoy','--include=*_test.go'],capture_output=True,text=True).stdout
have={l.split()[1] for l in r.split('\n') if l}
for f in ('bazel/test-case-exceptions.tsv','bazel/slow-tests.tsv','bazel/test-size-exceptions.tsv'):
    for n,l in enumerate(open(f),1):
        if 'packages/envoy' not in l: continue
        c=l.rstrip('\n').split('\t')
        names=set(re.findall(r'\bTest[A-Z][A-Za-z0-9_]+',c[2] if len(c)>2 else l))
        gone=[x for x in names if x not in have]
        if gone: print(f,n,gone,c[0][-60:])

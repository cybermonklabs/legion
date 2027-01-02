import re,sys
p,path=sys.argv[1:3]; s=open(p).read()
H=re.compile(r'(?ms)^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n')
def f(m):
    a,b=m.groups()
    if path.endswith('startup_state.go'):
        assert 'itemClaimMarks' in b
        return a+'\titemClaimMarks                             <-chan struct{}\n'
    if path.endswith('intake.go'):
        assert a.count('applyGitHubAuthority(ctx, envelope, payload["repo"])')==1
        return a.replace('applyGitHubAuthority(ctx, envelope, payload["repo"])','applyGitHubAuthority(ctx, envelope)')
    raise SystemExit('unknown conflict in '+path)
open(p,'w').write(H.sub(f,s))

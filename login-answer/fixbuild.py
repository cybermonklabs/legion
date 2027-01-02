import sys
r,p=int(sys.argv[1]),sys.argv[2]; s=open(p).read(); i=s.index('    name = "cipherd_lib",'); j=s.index('\n)\n',i); b=s[i:j]; l='        "//packages/envoy/internal/cipher/sessionpath",\n'
assert b.count(l)==1; s=s[:i]+b.replace(l,'')+s[j:]; open(p,'w').write(s)

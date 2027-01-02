import re
b='/legion/scratch/tmp/impl/judge-prog/'
h=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
s=open(b+'p8/arch.in').read(); assert len(h.findall(s))==1
s=h.sub(lambda m:m.group(1).replace("token service nor its API, and","token service nor its API directly, and"),s); assert 'nor its API directly, and' in s
open(b+'j4r/packages/envoy/ARCHITECTURE.md','w').write(s)
s=open(b+'p8/build.in').read(); assert len(h.findall(s))==1
open(b+'j4r/packages/envoy/cmd/cipherd/BUILD.bazel','w').write(h.sub('',s))

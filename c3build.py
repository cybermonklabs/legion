import os,subprocess,re
R=os.environ['TMPDIR']+'/c3/'; A='packages/envoy/internal/dispatch/api/'; X='        "//packages/envoy/internal/dispatch/'
G='/legion/repos/github.com/cybermonklabs/legion'
T=open(os.environ['TMPDIR']+'/st/m3.tree').read().strip()
p=R+A+'asks/BUILD.bazel'; s=open(p).read(); assert s.count(X+'itemblocks",\n')==1; open(p,'w').write(s.replace(X+'itemblocks",\n',''))
for d in ('core/legionkit','delivery','legion'):
    p=R+A+d+'/BUILD.bazel'; s=open(p).read(); L=X+'doctext",\n'
    if L in s: continue
    i=s.index('go_library('); j=s.index('\n)\n',i); part=s[i:j]
    lines=part.split('\n'); deps=[k for k,l in enumerate(lines) if l.startswith('        "//packages/envoy')]
    k=next(k for k in deps if lines[k]>L.rstrip('\n'))
    lines.insert(k,L.rstrip('\n')); s=s[:i]+'\n'.join(lines)+s[j:]; open(p,'w').write(s)
    print(d,lines[k-1:k+2])
names=[]
for root,_,fs in os.walk(R):
    for f in fs: names.append(os.path.relpath(os.path.join(root,f),R))
names.sort()
h=subprocess.run(['git','-C',G,'hash-object','--stdin-paths'],input='\n'.join(R+n for n in names),capture_output=True,text=True,check=True).stdout.split()
t=subprocess.run(['git','-C',G,'ls-tree','-r','-z',T,'packages/envoy'],capture_output=True,text=True,check=True).stdout.split('\0')
base={l.split('\t',1)[1]:l.split()[2] for l in t if l}
ch=[n for n,x in zip(names,h) if base.get(n)!=x]
open(os.environ['TMPDIR']+'/st/c3.changed','w').write('\n'.join(ch)+'\n'); print(len(names),len(ch))
for n in ch: print(n.replace('packages/envoy/internal/dispatch/','D/'))

import os,re,sys
R=os.environ['TMPDIR']+'/c3/packages/envoy/'; D=R+'internal/dispatch/'
H=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
for root,_,fs in os.walk(R):
    for f in fs:
        p=os.path.join(root,f); s=open(p).read()
        if '<<<<<<< ' in s and not f.endswith('.yml'):
            n=len(H.findall(s)); s=H.sub(lambda m:m.group(2),s); open(p,'w').write(s); print(n,p[len(R):])

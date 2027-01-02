import os
os.chdir(os.environ.get('ROOT','/legion/scratch/tmp/impl/w-login')+'/packages/envoy')
C='cmd/cipherd/'; I='internal/cipher/identity/boot/boot.go'
def rd(p): return open(p).read()
def wr(p,s): open(p,'w').write(s)
def sub(s,a,b,n=None):
    c=s.count(a); assert c and (n is None or c==n),(a,c); return s.replace(a,b)
m=rd(C+'main.go')
a=m.index('func issuerKeys(arm oidc.WaitArm) identityboot.KeysFunc {\n'); b=m.index('\n}\n',a)+4
f=m[a:b].rstrip()+'\n'; m=m[:a]+m[b:]
m=sub(m,'issuerKeys(giveUp)','identityboot.KeysOf(giveUp)',1); wr(C+'main.go',m)
t=rd(C+'pod_audiences_test.go'); t=sub(t,'issuerKeys(nil)','identityboot.KeysOf(nil)',1); wr(C+'pod_audiences_test.go',t)
b=rd(I); K='type KeysFunc func(ctx context.Context, issuer string) (*oidc.Keys, error)\n'
b=sub(b,K,K+"\n// KeysOf reads an issuer's keys from where its discovery document names them. arm is the limit of each wait, and nil is oidc's own.\n"+f.replace('issuerKeys(','KeysOf(').replace('identityboot.KeysFunc','KeysFunc'),1); wr(I,b)
print('oidc used in main',rd(C+'main.go').count('oidc.'))

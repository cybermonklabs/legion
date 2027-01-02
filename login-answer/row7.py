import os
os.chdir('/legion/scratch/tmp/impl/w-login/packages/envoy')
p='ARCHITECTURE.md'; s=open(p).read()
def sub(s,a,b): assert s.count(a)==1,(a,s.count(a)); return s.replace(a,b)
s=sub(s,'each on a connection of its own (`cmd/cipherd/nats_sets.go`).','each on a connection of its own (`internal/cipher/natslogin/sets.go`).')
a='- The tables by which the auth service decides a login (`internal/cipher/logindb`:'
s=sub(s,a,'''- What a program needs to decide the hub's sign-ins has one place, `internal/cipher/natslogin`, so that two programs decide them the same way: the login's database with its pools, the paths and lists of the sessions, and the auth services at the sets of servers.
  Who answers what a token stands for is the program's own matter, so the package imports neither the broker's token service nor its API, and `checks/subject-order` refuses such an import.

'''+a)
open(p,'w').write(s)
p='checks/subject-order/depguard.yml'; os.makedirs(os.path.dirname(p),exist_ok=True); s=open('/legion/scratch/tmp/impl/login-answer/dg/depguard.yml').read()
d='natslogin serves each program that decides the sign-ins of the hub, so it imports neither the token service nor the API of the broker'
r='        natslogin:\n          list-mode: lax\n          files:\n            - "**/internal/cipher/natslogin/**"\n            - "!$test"\n          deny:\n'
for x in ('oauth','api','oauthstore'):
    for e in '$/': r+='            - {pkg: "github.com/sjawhar/envoy/internal/cipher/%s%s", desc: "%s"}\n'%(x,e,d)
a='        platform:\n          list-mode: lax\n'; s=sub(s,a,r+a); open(p,'w').write(s)

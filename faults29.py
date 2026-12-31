import subprocess,re
RS=('^TestEachRoleStoreIsLostAlone$','./rolescenarios/')
A=('^TestAnActEndsThirtySecondsAfterThatAnswer$','./internal/roleservice/')
B=('^TestARecordThatCannotBeReadIsNotAbsent$','./internal/rolestore/')
PR=('^TestRecordsOfOthers$','./internal/rolestore/')
SP=('^TestStoreContract$','./internal/rolestore/')
P='packages/envoy/internal/rolestore/projects.go'
ACT='packages/envoy/internal/roleservice/act.go'
F=[
('nobody gets a role for two minutes after the loss','packages/envoy/rolelease/claim.go','const lossWait = 30 * time.Second','const lossWait = 120 * time.Second',RS),
('a lease that only notes a gap counts as released','packages/envoy/rolelease/act.go','	case !h.Holds && f.Lease.None():','	case !h.Holds && f.Lease.None() && f.Lease.GapAt.IsZero():',RS),
('an act has 20 seconds too few',ACT,'ActLimit-e.now().Sub(asked))','ActLimit-20*time.Second-e.now().Sub(asked))',A),
('an act has a second too few',ACT,'ActLimit-e.now().Sub(asked))','ActLimit-time.Second-e.now().Sub(asked))',A),
('an act has a second too many',ACT,'ActLimit-e.now().Sub(asked))','ActLimit+time.Second-e.now().Sub(asked))',A),
('the list is never read',P,'	names, err := p.list.Keys(ctx, ">")\n','	names, err := p.list.Keys(ctx, ">")\n	if err == nil {\n		err = bus.ErrUnreadableSubject\n	}\n',B),
('any value counts as the mark','packages/envoy/internal/bus/private_projects_writer.go','	return !fromServer && err == nil\n','	return !fromServer && (err == nil || len(value) > 0)\n',PR),
('a mark of the server counts','packages/envoy/internal/bus/private_projects_writer.go','	return !fromServer && err == nil\n','	return err == nil\n',SP),
('a mark that was written again in between counts',P,'	if err == nil && mark.Seq != synced {','	if err == nil && mark.Seq < synced {',PR),
]
def run(what):
    p=subprocess.run(['go','test','-tags','testhooks','-count=1','-timeout','600s','-v','-run',what[0],what[1]],cwd='packages/envoy',capture_output=True,text=True)
    o=p.stdout+p.stderr
    red=re.findall(r'--- FAIL: (.*?) \(',o)
    bad=[l for l in o.splitlines() if re.search(r'^\S+\.go:\d+:\d+: |^panic|\[build failed\]',l)]
    return p.returncode,red,bad,re.findall(r'--- PASS: (.+?) \(([\d.]+)s\)',o),o
for what in dict.fromkeys(f[4] for f in F):
    code,red,bad,ok,o=run(what); print('PLAIN',code,red,bad[:3],[x for x in ok if x[0].count('/')<=1],flush=True)
    if code: print(o[-6000:],flush=True)
for name,path,a,b,what in F:
    t=open(path).read()
    if t.count(a)!=1: print('NOT APPLIED',name,t.count(a),flush=True); continue
    open(path,'w').write(t.replace(a,b))
    code,red,bad,_,_=run(what); open(path,'w').write(t)
    leaves=[x for x in red if not any(y!=x and y.startswith(x+'/') for y in red)]
    print('BUILD ' if bad else 'RED ' if code else 'GREEN ',name,'|',len(leaves),leaves[:4],bad[:2],flush=True)

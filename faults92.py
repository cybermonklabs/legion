import subprocess,sys,os
R='packages/envoy/'
F={
'a limited session sees a public project':(R+'rolelease/caller.go','	case c.Limited:\n		return No\n',''),
'a limited session hears of a holder without a project':(R+'rolelease/caller.go',' && !c.Ceiling.Known && !c.Limited:',' && !c.Ceiling.Known:'),
'the lease forgets that its holder is limited':(R+'rolelease/caller.go',', Limited: c.Limited}','}'),
'the stored lease leaves the word out':(R+'rolelease/lease.go','Context: h.Context, Limited: h.Sees.Limited,','Context: h.Context,'),
'a lease may limit to nothing known':(R+'rolelease/lease.go','case h.Sees.Limited && !h.Sees.Known:','case false:'),
'a push goes by the projects alone':(R+'rolelease/see.go',', Limited: h.Sees.Limited}','}'),
'a holder that is limited now stays as it was':(R+'rolelease/claim.go',' && h.Sees.Limited == sight.Limited &&',' &&'),
'a limited reader is judged as a full member':(R+'internal/roleservice/read.go','		by.Member = visible.LimitedMember','		by.Member = visible.FullMember'),
'a page never reads the list of private projects':(R+'internal/roleservice/read.go','	if verdict.Answer == visible.NotNow || verdict.Answer != visible.Whole && !r.by.Limited {\n		verdict = visible.Judge(by, r.private(ctx), copied)\n	}\n',''),
'a cut text is not judged again with the list':(R+'internal/roleservice/read.go','	if verdict.Answer == visible.NotNow || verdict.Answer != visible.Whole && !r.by.Limited {\n','	if verdict.Answer == visible.NotNow {\n'),
'a text that names its role is refused':(R+'internal/roleservice/read.go','copyrules.ReadStoredFrame(r.facts.Lease.Role.Mailbox(), body)','copyrules.ReadStoredFrame(contracts.RoleTopicPrefix+r.facts.Lease.Role.Key(), body)'),
'a missing word counts as full':(R+'internal/roleservice/server/calls.go','verified.Scope.Member != native.TokenMemberFull','verified.Scope.Member == native.TokenMemberLimited'),
'nobody is limited':(R+'internal/roleservice/server/calls.go','by.Context, by.Limited = caller.Subject.ContextID, verified.Scope.Member != native.TokenMemberFull','by.Context = caller.Subject.ContextID'),
}
P=['./rolelease/','./internal/roleservice/','./internal/roleservice/server/']
def run():
    r=subprocess.run(['go','test','-tags','testhooks','-count=1','-run',os.environ.get('RE','.'),*P],cwd='packages/envoy',capture_output=True,text=True)
    out=r.stdout+r.stderr
    return r.returncode,[l for l in out.splitlines() if '--- FAIL' in l or '.go:' in l][:6]
rc,l=run(); print('PLAIN',rc,l,flush=True)
for name,(f,a,b) in F.items():
    t=open(f).read()
    if t.count(a)!=1: print('NOT APPLIED',name,t.count(a),flush=True); continue
    open(f,'w').write(t.replace(a,b)); rc,l=run(); open(f,'w').write(t)
    print('RED' if rc else 'GREEN',name,'|',' '.join(x.strip()[:150] for x in l),flush=True)

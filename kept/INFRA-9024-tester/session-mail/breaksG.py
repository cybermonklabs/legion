import subprocess,os,sys,re
base=os.environ['TMPDIR']+'/t9024rows/repo/packages/envoy/nativeclient/'
M=[
('1b loss of the replaced mailbox is not told','GP7_TwoLossesOfTheReplacedMailbox',[('inbox.go','		if b.knows(g.GapID) || b.knownGaps[g.GapID] ||\n','		if g.Session != b.session || b.knows(g.GapID) || b.knownGaps[g.GapID] ||\n')]),
('1a mail of the replaced session is dropped','SU1_TheUnreadMailOfAReplacedSessionComesFirst$',[('inbox.go','	if b.isOwnRemoval(c) {\n		return\n	}\n	item :=','	if b.isOwnRemoval(c) || c.Session != b.session {\n		return\n	}\n	item :=')]),
('5a live text of another mailbox','LV15_ACopyOfAnotherSessionsMailbox$',[('mailloop.go','if !strings.HasPrefix(text.header.Get(native.HeaderNatsSubject), native.SessionMailboxPrefix+session+".") {','if false && !strings.HasPrefix(text.header.Get(native.HeaderNatsSubject), native.SessionMailboxPrefix+session+".") {')]),
('7b what went back is shown here too','^Test(SessionMail|Inbox|MailCore)_',[('otherboxes.go','isIts := func(i *boxItem) bool { return i.state != open && i.copy != nil && i.session() == session }','isIts := func(i *boxItem) bool { return false }')]),
('7c the newest move has no number','MV4_ANewerTokenBringsTheNumberOfTheLastMove$',[('mailloop.go','	m.core.list.pathChange = present.PathChange\n','	_ = present.PathChange\n')]),
]
only=sys.argv[1:]
for name,run,edits in M:
    if only and name.split()[0] not in only: continue
    was={}
    ok=True
    for f,a,b in edits:
        s=open(base+f).read(); was.setdefault(f,s)
        if s.count(a)!=1: print('NOT APPLIED',name,f,s.count(a)); ok=False; break
        open(base+f,'w').write(s.replace(a,b))
    try:
        if ok:
            r=subprocess.run(['go','test','-count=1','-run',run,'./nativeclient'],cwd=base+'..',env=dict(os.environ,GOWORK='off',GOMEMLIMIT='5GiB'),capture_output=True,text=True,timeout=400)
            out=(r.stdout+r.stderr).splitlines()
            fails=[l.split(' (')[0][10:] for l in out if l.startswith('--- FAIL')]
            first=next((l.strip()[:260] for l in out if '_test.go:' in l),'')
            print(('RED  ' if fails else 'GREEN' if r.returncode==0 else 'BROKEN BUILD'),name,'->',len(fails),fails[:4],'|',first if fails else ('' if r.returncode==0 else '\n'.join(out)[:600]))
    finally:
        for f,s in was.items(): open(base+f,'w').write(s)

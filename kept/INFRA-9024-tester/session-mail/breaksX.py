import subprocess,os,sys,re
base=os.environ['TMPDIR']+'/t9024rows/repo/packages/envoy/nativeclient/'
M=[
('X1 after a move back the host gets what was held','^Test(SessionMail|Inbox|MailCore|ZZ|EveryMailRun)',[
 ('inbox.go','type inbox struct {','type inbox struct {\n	zzLeft []*boxItem\n	zzMoved bool'),
 ('inbox.go','func (b *inbox) disconnect() {\n','func (b *inbox) disconnect() {\n	if b.online {\n		b.zzLeft = nil\n		for _, i := range b.items {\n			if i.state != open {\n				b.zzLeft = append(b.zzLeft, i)\n			}\n		}\n	}\n'),
 ('session.go','			s.mail.isOnOldPath = true\n','			s.mail.isOnOldPath = true\n			s.mail.core.box.items = append(s.mail.core.box.items, s.mail.core.box.zzLeft...)\n')]),
('X2 after a move there one message is lost','^Test(SessionMail|Inbox|MailCore|ZZ|EveryMailRun)',[
 ('inbox.go','type inbox struct {','type inbox struct {\n	zzMoved bool'),
 ('inbox.go','	if b.isOwnRemoval(c) {\n		return\n	}\n	item :=','	if b.isOwnRemoval(c) {\n		return\n	}\n	if b.zzMoved {\n		b.zzMoved = false\n		return\n	}\n	item :='),
 ('mailloop.go','		m.core.list.pathChange = rights.PathChange\n','		if p := m.core.list.pathChange; rights.PathChange != nil && (p == nil || *p != *rights.PathChange) {\n			m.core.box.zzMoved = true\n		}\n		m.core.list.pathChange = rights.PathChange\n')]),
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
            r=subprocess.run(['go','test','-count=1','-run',run,'./nativeclient'],cwd=base+'..',env=dict(os.environ,GOWORK='off',GOMEMLIMIT='5GiB'),capture_output=True,text=True,timeout=700)
            out=(r.stdout+r.stderr).splitlines()
            fails=[l.split(' (')[0][10:] for l in out if l.startswith('--- FAIL')]
            first=next((l.strip()[:260] for l in out if '_test.go:' in l),'')
            print(('RED  ' if fails else 'GREEN' if r.returncode==0 else 'BROKEN BUILD'),name,'->',len(fails),fails[:12],'|',first if fails else ('' if r.returncode==0 else '\n'.join(out)[:600]))
    finally:
        for f,s in was.items(): open(base+f,'w').write(s)

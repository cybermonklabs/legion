import subprocess,os,sys,re
base=os.environ['TMPDIR']+'/t9024rows/repo/packages/envoy/nativeclient/'
M=[
('7c no number of a move','MV4_',[('mailloop.go','	m.core.list.pathChange = present.PathChange\n','	_ = present.PathChange\n'),('mailloop.go','	m.core.list.pathChange = rights.PathChange\n','	_ = rights.PathChange\n')]),
('2c a taken-off topic is not told','(FO12_ATopicIsTakenOff|RealMailService_TakesAProjectAwayAndBringsItsMailAgain)$',[('follows_removal.go','n.removals = append(n.removals, f.removals[t])','_ = n')]),
('7d own play: what waits stays','ZZ_MoveBack',[('inbox.go','func (b *inbox) restart(now time.Time, sameConnection bool) {\n	b.dropWaiting()','func (b *inbox) restart(now time.Time, sameConnection bool) {')]),
('6b open role message holds session mail','ZZ_AnOpenRole',[('inbox.go','type inbox struct {','type inbox struct {\n	zzHeld bool'),('inbox.go','	if b.handing != nil {\n		return nil\n	}\n	if at','	if b.handing != nil || b.zzHeld {\n		return nil\n	}\n	if at'),('mailloop.go','	for m.carriesOut(m.core.next(now), now) {','	m.core.box.zzHeld = false\n	for _, h := range m.s.holders() {\n		h.row.mu.Lock()\n		for _, e := range h.row.entries {\n			m.core.box.zzHeld = m.core.box.zzHeld || e.state == open\n		}\n		h.row.mu.Unlock()\n	}\n	for m.carriesOut(m.core.next(now), now) {')]),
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
            r=subprocess.run(['go','test','-tags','natslive','-count=1','-run',run,'./nativeclient'],cwd=base+'..',env=dict(os.environ,GOWORK='off',GOMEMLIMIT='5GiB'),capture_output=True,text=True,timeout=400)
            out=(r.stdout+r.stderr).splitlines()
            fails=[l.split(' (')[0][10:] for l in out if l.startswith('--- FAIL')]
            first=next((l.strip()[:260] for l in out if '_test.go:' in l),'')
            print(('RED  ' if fails else 'GREEN' if r.returncode==0 else 'BROKEN BUILD'),name,'->',len(fails),fails[:4],'|',first if fails else ('' if r.returncode==0 else '\n'.join(out)[:600]))
    finally:
        for f,s in was.items(): open(base+f,'w').write(s)

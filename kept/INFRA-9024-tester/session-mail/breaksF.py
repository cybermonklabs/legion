import subprocess,os,sys,re
base=os.environ['TMPDIR']+'/t9024rows/repo/packages/envoy/nativeclient/'
M=[
('1a own mail first','SU1_TheUnreadMailOfAReplacedSessionComesFirst$',[('inbox.go','return i.session() != b.session && other.session() == b.session','return i.session() == b.session && other.session() != b.session')]),
('1b loss of the replaced mailbox is not told','GP7_TwoLossesOfTheReplacedMailbox',[('otherboxes.go','if g.Session == m.session && g.MailboxID == p.MailboxID {','if false && g.Session == m.session && g.MailboxID == p.MailboxID {')]),
('2a lost project is not told','RI3_ALostProjectShowsNothingMore$',[('mailloop.go','m.s.tell(Word{Kind: WordProjectGone, Project: project})','_ = project')]),
('2b its waiting mail is still shown','RI3_ALostProjectShowsNothingMore$',[('withheld.go','if i.state == open || i.copy == nil || !b.isGone(i.copy.OriginProject) {','if true || i.state == open || i.copy == nil || !b.isGone(i.copy.OriginProject) {')]),
('3 CI text is not taken','CI2_WhatBecameOfAnEventReachesTheHost$',[('cievents.go','c.Body, *event = r.Message.Body, nil','*event = (*event).without(CIEventEnded)')]),
('4a given again is not shown','RC10_WhatAnOperatorGivesAgainComesOnce$',[('inbox.go','i := b.regiven.next(now)\n		if i == nil {','i := b.regiven.next(now)\n		if true {')]),
('4b given again without its mark','RC10_WhatAnOperatorGivesAgainComesOnce$',[('inbox.go','givenAt: i.copy.GivenAt, event','givenAt: 0, event')]),
('5a live text of another mailbox','LV15_ACopyOfAnotherSessionsMailbox$',[('mailloop.go','if !strings.HasPrefix(text.header.Get(native.HeaderNatsSubject), native.SessionMailboxPrefix+session+".") {','if false {')]),
('5b false daemon instruction','NF3_',[('mailjudge.go','; errors.As(err, &input) {','; errors.As(err, &input) && false {')]),
('6a open session message holds roles','H1_OneCallNeverEnds$',[('session.go','type Session struct {','type Session struct {\n	zzMail atomic.Bool'),('mailloop.go','	m.watch(now)\n	m.publish()','	m.s.zzMail.Store(m.core.box.count(open) > 0)\n	m.watch(now)\n	m.publish()'),('holder.go','return h.readWanted && h.isReading() && !h.row.holds() }','return h.readWanted && h.isReading() && !h.row.holds() && !h.s.zzMail.Load() }')]),
('6b open role message holds session mail','EN1_BothEndsGoAfterTheRolesAndTheOwnMail$',[('inbox.go','type inbox struct {','type inbox struct {\n	zzHeld bool'),('inbox.go','	if b.handing != nil {\n		return nil\n	}\n	if at','	if b.handing != nil || b.zzHeld {\n		return nil\n	}\n	if at'),('mailloop.go','	for m.carriesOut(m.core.next(now), now) {','	m.core.box.zzHeld = false\n	for _, h := range m.s.holders() {\n		h.row.mu.Lock()\n		for _, e := range h.row.entries {\n			m.core.box.zzHeld = m.core.box.zzHeld || e.state == open\n		}\n		h.row.mu.Unlock()\n	}\n	for m.carriesOut(m.core.next(now), now) {')]),
('7a the old path is not taken as one','MV5_BackOnTheOldPathTheConnectionIsTheLastOne$',[('session.go','if errors.Is(err, ErrOldPath) {','if false {')]),
('7b what went back is shown here too','SU22_TheGapOfAMailboxThatWentStillReachesTheHost$',[('otherboxes.go','isIts := func(i *boxItem) bool { return i.state != open && i.copy != nil && i.session() == session }','isIts := func(i *boxItem) bool { return false }')]),
('7c the newest move has no number','MV4_ANewerTokenBringsTheNumberOfTheLastMove$',[('mailloop.go','	m.core.list.pathChange = present.PathChange\n	m.core.connect','	m.core.connect')]),
('7d what waits stays after a connection','(SessionMail|Inbox|MailCore)_(MV|LV|P|RI|RD|SU|RC)',[('inbox.go','func (b *inbox) restart(now time.Time, sameConnection bool) {\n	b.dropWaiting()','func (b *inbox) restart(now time.Time, sameConnection bool) {')]),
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

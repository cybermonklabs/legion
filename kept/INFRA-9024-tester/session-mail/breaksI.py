import subprocess,os,sys,re
base=os.environ['TMPDIR']+'/t9024rows/repo/packages/envoy/nativeclient/'
M=[
('7e waiting mail is never dropped','(ZZ_MoveBack.*|RI8_NewRightsDropThePageAndPutOffCopies|SU12_OneMailboxGoesAndTheOtherStays)$',[('inbox.go','	b.drops(func(i *boxItem) bool { return i.state != open })\n','	b.drops(func(i *boxItem) bool { return false })\n')]),
('7c number of a move, own test alone','MV4_ANewerTokenBringsTheNumberOfTheLastMove$',[('mailloop.go','	m.core.list.pathChange = present.PathChange\n','	_ = present.PathChange\n'),('mailloop.go','		m.core.list.pathChange = rights.PathChange\n','		_ = rights.PathChange\n')]),
('2d a taken-off topic stays in the list','(FO12_ATopicIsTakenOff|RealMailService_TakesAProjectAwayAndBringsItsMailAgain)$',[('follows_removal.go','	has.topics = slices.DeleteFunc(slices.Clone(has.topics), func(t string) bool { return has.takenOff[t] != "" })','	has.topics = append(slices.Clone(has.topics), slices.Sorted(maps.Keys(has.takenOff))...)')]),
('T1 rights test, forced order','.*',[('service_test.go','	r.Session = s\n','	time.Sleep(1)\n	r.Session = s\n')]),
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

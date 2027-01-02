import subprocess,os,sys,re
base=os.environ['TMPDIR']+'/t9024rows/repo/packages/envoy/nativeclient/'
M=[
('R1 the refused sign-in is not told','RI14_TheMailComesOnceARefusedSignInIsLetIn$',[('session.go','					s.tell(word)\n','					_ = word\n')]),
('R2 it is told at every try','RI14_TheMailComesOnceARefusedSignInIsLetIn$',[('session.go','				if !told[once] {\n					told[once] = true\n','				if told[once] = true; true {\n')]),
('R3 it is never told again after a connection stood','RI14_TheMailComesOnceARefusedSignInIsLetIn$',[('session.go','		clear(told)\n','')]),
('R4 the reason is lost','RI14_TheMailComesOnceARefusedSignInIsLetIn$',[('session.go','Reason: held.reason()}','}')]),
('R5 the unknown path is not told','MV6_AnUnknownPathIsAskedForAgain$',[('session.go','	word.Kind = WordPathUnknown\n	if','	return Word{}, string(WordPathUnknown)\n	if')]),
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

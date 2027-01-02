import subprocess,sys,os,re
root=sys.argv[1]+'/packages/envoy'
env=dict(os.environ,GOWORK='off',GOFLAGS='')
N='nativeclient/newer.go'; H='nativeclient/heartbeat.go'; C='internal/catchup/newer.go'; P='presence/newer.go'; W='listenerwire/native/heartbeat.go'; I='listenerwire/native/presence.go'
client=('./nativeclient','Newer|EarlyHeartbeat','testhooks'); svc=('./internal/catchup','Copies|NewerCopy|OtherCopies|OlderOfTwo','testhooks'); wire=('./listenerwire/native','Heartbeat|OrderedInstance','testhooks,natslive')
F=[
 ('client-age-from-the-answer',N,'maxAge > 0 && called.Sub(b.at) <= maxAge','maxAge > 0 && !called.IsZero() && b.number == last',client),
 ('client-age-0-takes-the-one-under-way',N,'return b.number > last ||','return b.number >= last ||',client),
 ('client-early-in-a-pause',N,'c.phase == beatPauses, ctx.Err()','ctx.Err()',client),
 ('client-pause-shortened',N,'	s.beatMoves(beatPauses)\n	_ = s.clock.Sleep(ctx, pause)','	s.restBeat(ctx, s.clock.Now().Add(pause))',client),
 ('client-unknown-word-is-no-newer',N,'	if answer.Newer != nil {\n		c.told, c.isNewer = c.sent, *answer.Newer\n	}','	c.told, c.isNewer = c.sent, answer.Newer != nil && *answer.Newer',client),
 ('client-logs-every-word',N,'case is && !was:','case is:',client),
 ('client-no-early-beat',N,'case c.early <- struct{}{}:','case make(chan struct{}) <- struct{}{}:',client),
 ('service-takes-the-first-newer',P,'return strings.Compare(ids[b], ids[a])','return strings.Compare(ids[a], ids[b])',svc),
 ('service-counts-itself',P,'id > own &&','id >= own &&',svc),
 ('service-takes-any-id',P,' && native.OrderedInstanceID(id)',' && (native.OrderedInstanceID(id) || id != "")',svc),
 ('service-counts-old-presences',P,'ok && !entry.StoredAt.Before(since)','ok',svc),
 ('service-answers-who-did-not-ask',C,'return request.NewerWanted && ','return request.Presence != nil && ',svc),
 ('service-compares-random-ids',C,' && native.OrderedInstanceID(request.Presence.ClientInstanceID)','',svc),
 ('service-says-no-newer-when-unread',C,'			heard <- newerWord{}\n			return\n','			heard <- newerWord{newer: new(bool)}\n			return\n',svc),
 ('service-word-lost-beside-mail','internal/catchup/heartbeat_mail.go','	answer = (<-newer).in(answer)\n','	<-newer\n',svc),
 ('service-counts-a-copy-for-an-hour',C,'-session.LiveWindow','-session.GoneHorizon',svc),
 ('presence-skips-an-unread-copy',P,'				return "", listedUnread(op, some[i])\n','				_ = some[i]\n				continue\n',('./presence','TestANewerProcess','natslive')),
 ('wire-any-uuid',I,'-7[0-9a-f]{3}-','-[0-9a-f]{4}-',wire),
 ('wire-unreadable-word-refuses',W,'	if r.failed() != nil {\n		return nil, ""\n	}\n	return &isNewer, id','	return &isNewer, id',wire),
]
only=sys.argv[2:]
for name,f,a,b,(pkg,run,tags) in F:
    if only and name not in only: continue
    p=root+'/'+f; s=open(p).read()
    if s.count(a)!=1: print('NOT APPLIED',name,s.count(a)); continue
    open(p,'w').write(s.replace(a,b))
    try:
        o=subprocess.run(['go','test','-count=1','-tags',tags,'-run',run,pkg],cwd=root,env=env,capture_output=True,text=True,timeout=900); out=o.stdout+o.stderr
    finally: open(p,'w').write(s)
    fails=re.findall(r'^--- FAIL: (\S+)',out,re.M)
    print('BUILD' if 'build failed' in out else 'CAUGHT' if fails else 'CRASHED' if o.returncode else 'MISSED',name,fails[:4],flush=True)
    if 'build failed' in out: print(out[:400])

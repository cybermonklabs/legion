import subprocess,sys,re
E='packages/envoy/'; D=E+'internal/dispatch/'; T='./internal/dispatch/'
C={
'agentread':(D+'api/going/going_agent_call.go',[('accesslog.AsBackground(withGoingCaller(core.WithoutAuthTime(ctx), caller))','withGoingCaller(core.WithoutAuthTime(ctx), caller)')],T+'api/tests/going','^TestAnAgentsReadWaits'),
'stream':(D+'accesslog/accesslog.go',[('	rec.status = status\n	rec.timing.Unbound()\n','	rec.status = status\n')],T+'api/tests/going','^TestAnOpenAnswerStream'),
'nearcopy':(D+'api/graph/graphkit/duplicates.go',[('clock.WithTimeout(connwait.Apart(ctx), bound)','clock.WithTimeout(ctx, bound)')],T+'api/tests/issues','^TestACreateWhoseWaitIsRefused'),
'keylater':(D+'api/core/requestkit/request_keys.go',[('	release := func() { s.freeRequestKey(accesslog.Detached(context.WithoutCancel(ctx)), claim) }\n','	release := func() {\n		ctx, cancel := s.Clock().WithTimeout(accesslog.Detached(context.WithoutCancel(ctx)), core.KeyedBookkeeping)\n		defer cancel()\n		s.freeRequestKey(ctx, claim)\n	}\n')],T+'api/tests/routes','^TestAKeyedWriteRefusedAfterItsClaim'),
'proof':(D+'api/core/broker_token.go',[('	if _, refused := connwait.Refused(err); refused {\n		return err\n	}\n	if refusal, refused := s.BrokerTokenRefusal','	_, _ = connwait.Refused(err)\n	if refusal, refused := s.BrokerTokenRefusal')],T+'api/tests/issues','^TestARefusedWaitGivesNoOtherAnswerAnd'),
'closeread':(D+'api/issues/issuekit/issue_close.go',[('	ctx = store.AsideFromRequest(ctx)\n	ctx, endReads := connwait.EndOnRefusal(ctx)\n	defer endReads()\n','	ctx = store.AsideFromRequest(ctx)\n')],T+'api/tests/issues','^TestARefusedWaitGivesNoOtherAnswerToA'),
'closeconfirm':(D+'api/issues/issuekit/issue_close.go',[('	ctx, endReads := connwait.EndOnRefusal(ctx)\n	defer endReads()\n	if githubrate','	if githubrate')],T+'api/tests/issues','^TestARefusedWaitGivesNoOtherAnswerToA'),
'recoverylog':(D+'api/usecases/request_keys.go',[('if _, refused := connwait.Refused(readErr); readErr != nil && !refused {','if _, _ = connwait.Refused(readErr); readErr != nil {')],T+'api/tests/routes','^TestAWriteThatConflictsAnswersARefusedWait'),
'heldanswer':(D+'api/core/requestkit/refused_wait_answer.go',[('	refused := connwait.RefusedBefore(r.Context())\n	if refused != nil && !answer.Passed {','	var refused error\n	if refused != nil && !answer.Passed {')],T+'api/tests/routes','^TestAKeyKeepsNoAnswerOfAWrite|^TestAWriteThatConflictsAnswersARefusedWait'),
'settle':(D+'api/usecases/request_keys.go',[('		if refusedWait {\n			requestkit.Of(s.Server).ReleaseRequestKeyLater(detached, claim)\n		}\n','		_ = refusedWait\n')],T+'api/tests/issues','^TestAKeyedWriteThatStoresNothing'),
}
names=sys.argv[1:] or list(C)
for n in ['none']+names:
    if n=='none':
        runs=sorted({(C[m][2],C[m][3]) for m in names}); f=None
    else:
        f,reps,pkg,pat=C[n]; s=open(f).read()
        for a,b in reps:
            assert s.count(a)==1,(n,s.count(a),a)
            s=s.replace(a,b)
        open(f,'w').write(s); runs=[(pkg,pat)]
    for pkg,pat in runs:
        r=subprocess.run(['go','test','-tags','testhooks','-v','-count=1','-timeout','4m','-run',pat,pkg],cwd='packages/envoy',capture_output=True,text=True)
        out=r.stdout+r.stderr
        print('== CONTROL',n,pkg,pat,'exit',r.returncode)
        for l in out.split('\n'):
            if re.search(r'^ *--- (PASS|FAIL)|^panic|^(ok|FAIL)\b|_test\.go:\d+:|connection_waits\.go:\d+:|^\S+\.go:\d+:\d+:',l) and 'storetest: dispatch' not in l and 'wait %d'%0 not in l and not re.search(r'wait \d+: .* 0 after the refusal',l): print(l[:300])
    if f: subprocess.run(['git','checkout','--',f],check=True)
    sys.stdout.flush()
print('== END')

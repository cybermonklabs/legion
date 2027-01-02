import os,re,subprocess,sys,json
W='/legion/scratch/tmp/i10462/c-board/'
B={1:"""TestAResetChangeLogIsCaught TestAHubThatReadNothingForADay TestAChangeLogResetDuringARead TestAResetEventLog TestAReconnectCatchesUp TestAtMostThreeViews TestAViewOfAnIssueThatDoesNotExist TestAReaderWhoWaits TestResumeFromBeforeTheKeptDay TestAFailedLegionReadLeavesTheHub TestAHubWhoseCursorReadFails TestAHubWhoseEventLogReadFails TestAnIssuesLegionReadDrops TestAnIssuesLegionReadShowsTheStateOfADaemonWithNoStateSequence TestARecordPostgresRefuses TestAnIssuesLegionReadShowsAFailedWholeReadWhileTheReadIsOwed TestEachProjectsDaemon WhetherAWorkerIsInATurn TestPhaseWorkFollows TestATitlelessEvent TestALegionIssueKeepsEqualDependencySpellings TestAnIssueThatAHiddenIssueBlocks TestAnIssuesReaderWhoIsGivenABlockersProject TestALegionWaitForADocument TestTheWordsOfAFailedRead TestTheTimeOfADaemonsRead""",
2:"""TestAnEventAnotherTaskCommittedReachesThisHub TestAFreshHubServes TestALegionIssuesSnapshotAndDelta TestTheSocketAnswersAnIssuesSubscribe TestIdenticalViews TestABurst TestAChangeACrashLeftPending TestAViewThatWentIsUnknown TestAPIOnlyBootWithTheReadLoginAlone TestShutdownWaitsForDeliveryWork TestEachAppliedBatchWakes TestEachWholeReadIsAnnounced TestTheLiveFixtures TestAHubActsOnACommittedEvent TestAHubThatStartsInAResetLog TestAHubBehindTheLog TestASlowViewDelaysNoOther""",
3:"""TestALegionIssuesSubscriberWhoLoses TestAPrivateProjectsLegionViewOpens TestALegionIssueReadHoldsItsIssueToTheGrants TestAReaderTakenOut TestALegionBodyRead TestAnIssueReadAgainWithNothingMoved TestResumeWithRevs TestTheHubDrainsBefore TestAHubActsWhileAWriteHoldsTheChangeLog publicIssueUsesOneView TestTheHubsCloseWaits""",
4:"""TestASubscriberWhoJoins TestEventsNoViewReads TestTheHubRecomputesAViewAgainAfterAnEvent TestAHubWithNoViewReadsNothing TestASubscribeAfterTheHubClosed TestALegionViewIsJudgedForEachCredential TestABrowserAndAToken TestAPlanReviewRefusesAnotherPersons"""}
dirs=['packages/envoy/internal/dispatch/api/tests/'+d for d in os.listdir(W+'packages/envoy/internal/dispatch/api/tests') if os.path.isdir(W+'packages/envoy/internal/dispatch/api/tests/'+d)]+['packages/envoy/internal/dispatch/legion','packages/envoy/cmd/dispatch','packages/envoy/dispatchwire','packages/envoy/internal/dispatch/api/core','packages/envoy/internal/dispatch/apirefusal']
fn={}
for d in dirs:
    for f in os.listdir(W+d):
        if f.endswith('_test.go'):
            s=open(W+d+'/'+f).read()
            for m in re.findall(r'^func (Test\w+|\w*publicIssueUsesOneView\w*)\(',s,re.M): fn.setdefault(m,[]).append((d,f))
            if 'publicIssueUsesOneView' in s: fn.setdefault('publicIssueUsesOneView',[]).append((d,f))
def part(d,t):
    r=W+d+'/test_membership'
    if os.path.isdir(r):
        for p in os.listdir(r):
            if os.path.exists(f'{r}/{p}/{t}'): return p
    r=W+d+'/no_database_tests'
    return 'no_database' if os.path.exists(f'{r}/{t}') else 'MAIN'
for n,l in B.items():
    print('##',n); targets={}
    for k in l.split():
        hit=[t for t in fn if t.startswith(k) or k in t]
        if not hit: print('   NONE',k)
        for t in hit:
            for d,f in fn[t]: targets.setdefault((d.split('/dispatch/')[-1],part(d,t)),[]).append(t)
    for k,v in sorted(targets.items()): print('  ',k,len(v),' '.join(v) if len(v)<4 else '')

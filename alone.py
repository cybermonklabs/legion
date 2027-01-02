import subprocess
A='packages/daemon/internal/agentrun/'
NEW=['TestACommandWaitsForALostMessageThatIsOnItsWay', 'TestALostMessageGoesOnlyIntoWorkThatAskedTheModel', 'TestALostMessageThatAStopHoldsWaitsForTheEndOfTheNextTurn', 'TestALostMessageThatAStopMeetsOnItsWayWaitsForTheNextPrompt', 'TestALostMessageThatGetsNoAnswerGetsATurnOfItsOwn', 'TestALostMessageThatTheRunningTurnDoesNotTakeGetsATurnOfItsOwn', 'TestAMessageOfACancelledTurnGoesIntoTheNextOneWhileItRuns', 'TestAMessageOfAFailedTurnGoesIntoTheNewTryWhileItRuns', 'TestAMessageOfATurnThatDiedGoesIntoTheOneThatGoesOn', 'TestAMessageOfTwoCancelledTurnsGetsATurnOfItsOwn', 'TestAMessageThatComesBeforeTheProgramBeganTheTurnGoesIntoIt', 'TestAMessageThatDiedTwiceUnderTheReleaseBeforeGetsATurnOfItsOwn', 'TestAMessageThatTheConversationShowsSoonAfterTheRestartGoesInOnce', 'TestAMessageWithWhichTheProgramHangsEachTimeComesToAnEnd', 'TestARepeatGoesIntoTheTurnThatGoesOnWithANewDisk', 'TestARepeatWhileALostMessageIsOnItsWayBringsNoSecondOne', 'TestAStopKeepsALostMessageInTheProgramAsItKeepsANewOne', 'TestAStopOfTheTurnThatTookACancelledMessageDropsIt', 'TestATryThatTheProgramRefusesIsNoDeathOfTheMessage', 'TestFailedTurnsOfItsOwnDoNotRefuseAMessage', 'TestNoLostMessageGoesIntoATurnThatTheLauncherCancels', 'TestNoNewTryGoesInWhenTheTurnTakesNoInputAnyMore', 'TestOfTwoLostMessagesOnlyTheOneThatEndsTheProgramIsRefused', 'TestTheEndOfTheProgramIsNoDeathOfAMessageThatComesDueThen', 'TestTheNextLostMessageGoesInWhenTheConversationShowsTheOneBefore', 'TestTheWorkEndsWithoutAMessageThatMakesEachTurnFail']
def build(): return subprocess.run(['go','test','-c','-o','/tmp/alone.test','./internal/agentrun'],cwd='packages/daemon',capture_output=True,text=True)
for at in ('old-main','old-head','first'):
    files=[(f'{at}/{f}.txt',A+f) for f in ('messages.go','runner.go','journal/save.go','journal/journal.go')]
    kept={to:open(to).read() for _,to in files}
    for src,to in files: open(to,'w').write(open(src).read())
    b=build()
    print('BUILD',at,b.returncode,(b.stdout+b.stderr)[-800:],flush=True)
    for name in NEW:
        try:
            r=subprocess.run(['/tmp/alone.test','-test.run','^'+name+'$','-test.timeout','120s','-test.v'],cwd=A,capture_output=True,text=True,timeout=180)
        except subprocess.TimeoutExpired:
            print('ALONE',at,name,'NO PROOF timeout',flush=True); continue
        out=r.stdout+r.stderr
        failed='--- FAIL: '+name in out; died='panic:' in out
        ran='=== RUN   '+name in out
        v='NOT RUN' if not ran else 'GREEN' if r.returncode==0 else 'RED' if failed else 'NO PROOF'
        print('ALONE',at,name,v,'with a panic' if died else '',flush=True)
        if v=='NO PROOF' or died: print('\n'.join('   '+l[:220] for l in out.splitlines() if '_test.go:' in l or 'panic:' in l or 'FAIL' in l)[:1200],flush=True)
    for to,text in kept.items(): open(to,'w').write(text)

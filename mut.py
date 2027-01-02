import subprocess, sys
A='packages/daemon/internal/agentrun/'
M=A+'messages.go'; J=A+'journal/save.go'
W='TestALostMessageGoesOnlyIntoWorkThatAskedTheModel'
muts=[
('looks',M,'	case looks < missedLooks:\n','	case looks < 1:\n','TestAMessageThatTheConversationShowsSoonAfterTheRestartGoesInOnce'),
('order',M,' && !r.alone(id, m.blocks) && !r.behind(id)\n',' && !r.alone(id, m.blocks)\n','TestTheNextLostMessageGoesInWhenTheConversationShowsTheOneBefore|TestOfTwoLostMessagesOnlyTheOneThatEndsTheProgramIsRefused|TestAMessageOf'),
('running older one',M,'		if m.steered && cmp.Or','		if m.steered && !m.turn.runs() && cmp.Or','TestTheNextLostMessageGoesInWhenTheConversationShowsTheOneBefore|TestOfTwoLostMessagesOnlyTheOneThatEndsTheProgramIsRefused'),
('two deaths',M,' || saved.Alone || saved.Lost >= mostLost-1\n',' || saved.Alone\n','TestOfTwoLostMessagesOnlyTheOneThatEndsTheProgramIsRefused|TestAMessageThatDiedTwiceUnderTheReleaseBeforeGetsATurnOfItsOwn|TestAMessageThatATurnDidNotTakeGoesInOnlyAsAPrompt'),
('alone',M,' || saved.Alone || saved.Lost',' || saved.Lost','TestAMessageThatDiedTwiceUnderTheReleaseBeforeGetsATurnOfItsOwn|TestAMessageThatATurnDidNotTakeGoesInOnlyAsAPrompt|TestAMessageOfTwoCancelledTurnsGetsATurnOfItsOwn'),
('limit',M,'	case read && r.journal.Message(id).Lost >= mostLost:\n','	case read && r.journal.Message(id).Lost > mostLost:\n','TestOfTwoLostMessagesOnlyTheOneThatEndsTheProgramIsRefused|TestAMessageWithWhichTheProgramHangsEachTimeComesToAnEnd'),
('work',M,' && t.kind == journal.KindWork && t.asked',' && t.asked',W),
('asked',M,' && t.kind == journal.KindWork && t.asked',' && t.kind == journal.KindWork',W),
('back',M,'			r.messages[m.ID] = before\n','','TestALostMessageThat|TestATryThatTheProgramRefusesIsNoDeathOfTheMessage'),
('own message first',M,'		r.messages[t.message] == nil && r.journal','		r.journal','TestOfTwoLostMessagesOnlyTheOneThatEndsTheProgramIsRefused'),
('once in a turn',M,' && r.journal.Message(id).Turn != t.id && !r.alone',' && !r.alone','TestALostMessageThatTheRunningTurnDoesNotTakeGetsATurnOfItsOwn'),
('halted',M,'	case m.lost && r.journal.Halted():\n','	case m.lost && r.journal.Halted() && r.turn == nil:\n','TestALostMessageThatAStop'),
('still lost',M,'going: true, steered: true}\n','going: true, steered: true, lost: r.messages[m.ID] != nil}\n','TestAStopKeepsALostMessageInTheProgramAsItKeepsANewOne'),
('stopped turn',M,'!r.rewinding && !t.stopped && t.ending','!r.rewinding && t.ending','TestAStopKeepsALostMessageInTheProgramAsItKeepsANewOne|TestALostMessage|TestNoMessageGoesIntoATurnThatIsStopped'),
('no new try',M,'again == missedLooks ||','again == 0 ||','TestAMessageThatComesBeforeTheProgramBeganTheTurnGoesIntoIt'),
('tries without end',M,'again == missedLooks || ','','TestALostMessageThatTheRunningTurnDoesNotTakeGetsATurnOfItsOwn'),
('tries after a stop',M,' || !r.stillTakes(t) {',' {','TestNoNewTryGoesInWhenTheTurnTakesNoInputAnyMore'),
('off the list',M,'	r.messages[m.ID], r.gave[sent] = steered, t\n','	r.gave[sent] = t\n	delete(r.messages, m.ID)\n','TestACommandWaitsForALostMessageThatIsOnItsWay|TestARepeatWhileALostMessageIsOnItsWayBringsNoSecondOne|TestALostMessageThat'),
('refused counts',M,'		if notTaken(err) {\n','		if false && notTaken(err) {\n','TestATryThatTheProgramRefusesIsNoDeathOfTheMessage'),
('overdue',J,'		case died && (own || open.Overdue == nil):\n','		case died:\n','TestAMessageOfACancelledTurn|TestAMessageOfTwoCancelledTurns|TestAMessageWithWhich'),
('journal own overdue',J,'		case died && (own || open.Overdue == nil):\n','		case died && open.Overdue == nil:\n','TestACancelForAnOverdueCallCountsAsADeathOnlyInTheTurnOfTheMessage'),
('journal not in',J,' || !own && !m.Inside {\n',' {\n','TestTheEndOfATurnSaysNothingOfAMessageThatDidNotGetIn'),
('journal death counts',J,'		case died && (own || open.Overdue == nil):\n','		case died && own:\n','TestADeathCountsForEachMessageThatTheConversationDoesNotShow|TestTheEndOfATurnDecidesOnTheMessagesOfClients'),
('gate',M,' && !r.gate.closed && !r.closing\n',' && !r.closing\n',W+'|TestNoNewTryGoesInWhenTheTurnTakesNoInputAnyMore'),
('closing',M,' && !r.gate.closed && !r.closing\n',' && !r.gate.closed\n','TestTheEndOfTheProgramIsNoDeathOfAMessageThatComesDueThen'),
('overdue turn',M,' && t.asked && t.overdue == nil &&\n',' && t.asked &&\n','TestNoLostMessageGoesIntoATurnThatTheLauncherCancels'),
('no answer',M,'			_ = backoff.Sleep(ctx, lastAnswer)\n','			<-ctx.Done()\n','TestALostMessageThatGetsNoAnswerGetsATurnOfItsOwn'),
('missed',J,'		case well, m.Missed:\n','		case well:\n','TestAMessageOfTwoCancelledTurns|TestAMessageWithWhich|TestTheWorkEndsWithoutAMessageThatMakesEachTurnFail'),
('journal overdue',J,'		case died && (own || open.Overdue == nil):\n','		case died:\n','TestAMessageThatTwoTurnsDidNotReadGoesInOnlyAsAPrompt|TestACancelForAnOverdueCallCountsAsADeathOnlyInTheTurnOfTheMessage'),
('journal missed',J,'		case well, m.Missed:\n','		case well:\n','TestAMessageThatTwoTurnsDidNotReadGoesInOnlyAsAPrompt|TestACancelForAnOverdueCallCountsAsADeathOnlyInTheTurnOfTheMessage'),
('journal own turn keeps missed',A+'journal/journal.go',', Alone: m.Alone, Lost: m.Lost, Missed: m.Missed, Since',', Alone: m.Alone, Lost: m.Lost, Since','TestAMessageThatTwoTurnsDidNotReadGoesInOnlyAsAPrompt'),
('journal steer keeps missed',A+'journal/journal.go','Words: words, Lost: m.Lost, Missed: m.Missed, Since','Words: words, Lost: m.Lost, Since','TestAMessageThatTwoTurnsDidNotReadGoesInOnlyAsAPrompt'),
('own failed turn is a death',J,'		case own || reason == launcherwire.EndReasonStopped:\n','		case own:\n			m.Lost++\n		case reason == launcherwire.EndReasonStopped:\n','TestFailedTurnsOfItsOwnDoNotRefuseAMessage'),
('journal own failed turn is missed',J,'		case own || reason == launcherwire.EndReasonStopped:\n','		case reason == launcherwire.EndReasonStopped:\n','TestAFailedTurnOfItsOwnCountsForNothing'),
]
only=sys.argv[1:]
def go(name,pkg,run):
    r=subprocess.run(['go','test',pkg,'-count=1','-run',run],cwd='packages/daemon',capture_output=True,text=True)
    out=r.stdout+r.stderr
    print(name,pkg,'->','GREEN' if not r.returncode else 'RED' if '--- FAIL: Test' in out else 'NO PROOF',flush=True)
    for l in [l.strip() for l in out.splitlines() if '--- FAIL' in l or '_test.go:' in l and not 'level=' in l or 'build failed' in l or l.startswith('ok') or 'panic' in l][:120]: print('   ',l[:230],flush=True)
def files(at): return [(f'{at}/{f}.txt',A+f) for f in ('messages.go','runner.go','journal/save.go','journal/journal.go')]
if not only or 'head' in only: go('THE HEAD','./internal/agentrun','.')
for at in ('first','old-main','old-head'):
    if only and at not in only: continue
    kept={to:open(to).read() for _,to in files(at)}
    for src,to in files(at): open(to,'w').write(open(src).read())
    go('CODE OF '+at,'./internal/agentrun/journal','.')
    go('CODE OF '+at,'./internal/agentrun','.')
    for to,text in kept.items(): open(to,'w').write(text)
for name,path,a,b,run in muts:
    if only and name not in only: continue
    src=open(path).read()
    if src.count(a)!=1: print('MUTATION',name,'does not apply',src.count(a),flush=True); continue
    open(path,'w').write(src.replace(a,b))
    try:
        pkg='./internal/agentrun/journal' if name.startswith('journal') else './internal/agentrun'
        r=subprocess.run(['go','test',pkg,'-count=1','-timeout','180s','-run','^('+run+')'],cwd='packages/daemon',capture_output=True,text=True)
        out=r.stdout+r.stderr
        fails=[l.strip() for l in out.splitlines() if '--- FAIL' in l or '_test.go:' in l and not 'level=' in l or 'build failed' in l or l.startswith('ok') or 'panic' in l]
        print('MUTATION',name,'->','GREEN' if not r.returncode else 'RED' if any(l.startswith('--- FAIL: Test') for l in out.splitlines()) and 'panic: test timed out' not in out else 'NO PROOF',flush=True)
        for l in fails[:14]: print('   ',l[:230],flush=True)
        if r.returncode and not fails: print(out[-1500:],flush=True)
    finally:
        open(path,'w').write(src)

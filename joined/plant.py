import subprocess, sys, time, os
E = 'internal/roleservice/'
PLANTS = [
 dict(id='running', what='a refused lease write is repeated on whatever revision stands: no revision guards the lease', pkg='./rolescenarios', run='^TestOneOfAHundredClaimsWins$',
  edits=[(E+'records.go', "\treturn e.stores.Leases.Write(ctx, next.Role.Key(), value, read)\n",
   "\tfor {\n\t\tlanded, err := e.stores.Leases.Write(ctx, next.Role.Key(), value, read)\n\t\tif landed || err != nil {\n\t\t\treturn landed, err\n\t\t}\n\t\tstands, err := e.stores.Leases.Read(ctx, next.Role.Key())\n\t\tif err != nil {\n\t\t\treturn false, err\n\t\t}\n\t\tread = stands.Revision\n\t}\n")]),
 dict(id='former', what='MayAct takes any session as the holder (the second half of lc-v-running)', pkg='./rolescenarios', run='^TestAFormerHolderIsRefused$',
  edits=[('rolelease/act.go', "case h != nil && h.Session == by.Session && f.Lease.Epoch == epoch:", "case h != nil:")]),
 dict(id='faults', what='the copy is deleted before the notice of its end is stored', pkg='./internal/roleservice', run='^TestEveryStoreFaultOfEveryAct$',
  edits=[('internal/rolemailbox/rolemailbox.go', "\tdecided := stands.Sequence == c.Sequence\n\tif decided && !stands.Confirmed {", "\tdecided := stands.Sequence == c.Sequence\n\terr := b.Store.End(ctx, subject, c.Sequence)\n\tif err != nil && !errors.Is(err, ErrGone) {\n\t\treturn err\n\t}\n\tif decided && !stands.Confirmed {"),
         ('internal/rolemailbox/rolemailbox.go', "\terr := b.Store.End(ctx, subject, c.Sequence)\n\tswitch {\n\tcase err == nil && decided && b.Ended != nil:", "\tswitch {\n\tcase err == nil && decided && b.Ended != nil:")]),
 dict(id='lastend', what='an end is written over the one that stands: the last of a receipt and the pass decides', pkg='./rolescenarios', run='^TestZZA(Receipt|Pass)',
  edits=[(E+'end.go', "\t\tcase rolelease.CopyDecided, rolelease.CopyAgain:\n\t\t\treturn endIn(before), nil\n\t\t}\n\t\tstored, err", "\t\tcase rolelease.CopyAgain:\n\t\t\treturn endIn(before), nil\n\t\t}\n\t\tstored, err")]),
 dict(id='order', what='a read from the start gives the newest copy alone: a new holder starts behind the newest message', pkg='./rolescenarios', run='^(TestAClaimAndASendAtTheSameMoment|TestARoleMailboxIsReadInOrder)$',
  edits=[(E+'read.go', "\tanswer := native.RoleCatchupAnswer{\n", "\tif ask.After == 0 && len(page.Copies) > 1 {\n\t\tpage.Copies = page.Copies[len(page.Copies)-1:]\n\t}\n\tanswer := native.RoleCatchupAnswer{\n")]),
 dict(id='private', what="only the role's own project is tested at a read, by the record and by the event", pkg='./rolescenarios', run='^TestARoleMessageOfAPrivateProjectStaysPrivate$',
  edits=[(E+'read.go', "\tif answer := rolelease.MaySee(record.Mentions, r.by, r.public(ctx)); answer != rolelease.Yes {\n", "\tif answer := r.by.Sees(r.facts.Lease.Role.Project, r.public(ctx)); answer != rolelease.Yes {\n"),
         (E+'read.go', "\tverdict := r.judge(ctx, record.Projects, c.Body)\n", "\tverdict := r.judge(ctx, record.Projects, c.Body)\n\tif verdict.Answer == visible.Withheld && verdict.Err == nil {\n\t\tverdict = visible.Verdict{Answer: visible.Whole, Data: c.Body}\n\t}\n")]),
 dict(id='lostlease', what='a role without a lease answers its former holder with superseded: no agent claims again after a loss of the leases', pkg='./rolescenarios', run='^TestEachRoleStoreIsLostAlone$',
  edits=[('rolelease/act.go', "\tcase f.Lease.None():\n\t\treturn StandingClaimAgain\n", "\tcase f.Lease.None():\n\t\treturn StandingSuperseded\n")]),
 dict(id='loss', what='the chain follows the links of the asking session alone', pkg='./rolescenarios', run='^TestASuccessorKnowsTheWholeChain$',
  edits=[('rolelease/link.go', "\t\t\tif err := follow(l.Replaced); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n", "")]),
 dict(id='lategap', what='the gap has the time of the end again: nobody is pushed for an end that is finished late', pkg='./rolescenarios', run='^TestZZAnEndThatIsFinishedLateIsPushed$',
  edits=[(E+'end.go', "\t\tif !how.At.After(lease.GapAt) {\n\t\t\treturn nil\n\t\t}\n\t\tlanded, err := e.writeLease(ctx, lease.WithGap(rolelease.Latest(how.At, e.now())), record.Revision)\n", "\t\tlanded, err := e.writeLease(ctx, lease.WithGap(how.At), record.Revision)\n")]),
 dict(id='gapmoves', what='each call for one end writes the present time: one loss moves the gap twice', pkg='./rolescenarios', run='^TestZZAGapThatWasNotedDoesNotMoveAtTheLateDelete$',
  edits=[(E+'end.go', "\t\tif !how.At.After(lease.GapAt) {\n\t\t\treturn nil\n\t\t}\n", "")]),
 dict(id='hiddenreceipt', what='a receipt and a refusal go by the stored record alone, and not by the text', pkg='./rolescenarios', run='^TestZZAHolderThatLostTheProjectEndsNoMessageOfIt$',
  edits=[(E+'message.go', "range read.UndeliveredProjects(frameprojects.Reader{}) {\n", "range read.UndeliveredProjects(frameprojects.Reader{})[:0] {\n"),
         (E+'read.go', "\t\treturn rolemailbox.Answer(answer)\n\t}\n\tif _, err := native.ParsePublicationDigest", "\t\treturn rolemailbox.Answer(answer)\n\t}\n\tif r.page == nil {\n\t\treturn rolemailbox.Yes\n\t}\n\tif _, err := native.ParsePublicationDigest")]),
 dict(id='unseenrecord', what='the stored record leaves out what an undelivered event and a receipt are of', pkg='./rolescenarios', run='^TestZZAPushAndAWakeGoWhereAReadGoes$',
  edits=[(E+'message.go', "range read.UndeliveredProjects(frameprojects.Reader{}) {\n", "range read.UndeliveredProjects(frameprojects.Reader{})[:0] {\n")]),
 dict(id='publicnamed', what='the page asks the token for a public project too', pkg='./rolescenarios', run='^TestZZAPushAndAWakeGoWhereAReadGoes$',
  edits=[(E+'read.go', "TokenProjects: named, ", "")]),
 dict(id='mentions', what='the stored record leaves out the projects of an undelivered event', pkg='./rolescenarios', run='^TestZZAMessageThatNobodyMaySeePushesAndWakesNobody$',
  edits=[(E+'message.go', "range read.UndeliveredProjects(frameprojects.Reader{}) {\n", "range read.UndeliveredProjects(frameprojects.Reader{})[:0] {\n")]),
 dict(id='lostid', what='after a loss of the mailbox the id of a message is free for other words', pkg='./rolescenarios', run='^TestZZAnotherTextAfterALostMailboxIsRefused$',
  edits=[('rolelease/send.go', "\tcase in.Recorded != nil:\n\t\tfirst = in.Recorded.Words\n", "\tcase in.Recorded != nil && in.Recorded.Mailbox == in.Mailbox:\n\t\tfirst = in.Recorded.Words\n")]),
]
def sh(*a, **k): return subprocess.run(a, capture_output=True, text=True, **k)
only = sys.argv[1:]
bad = 0
for p in PLANTS:
    if only and p['id'] not in only: continue
    edits = p['edits']
    misfit = [(path, open(path).read().count(old)) for path, old, new in edits if open(path).read().count(old) != 1]
    if misfit: print('CONTROL', p['id'], 'DOES NOT FIT', misfit); bad += 1; continue
    for path, old, new in edits:
        s = open(path).read()
        open(path, 'w').write(s.replace(old, new))
    print('DIFF', p['id']); print(sh('git', 'diff').stdout)
    t = time.time()
    r = sh('go', 'test', '-tags', 'natslive,testhooks', '-count=1', '-v', '-timeout', '420s', '-run', p['run'], p['pkg'])
    out = r.stdout + r.stderr
    open(f"/work/out/{p['id']}.log", 'w').write(out) if os.path.isdir('/work/out') else None
    lines = [l for l in out.splitlines() if l.lstrip().startswith(('--- ', 'FAIL', 'ok ', 'PASS', '#')) or '_test.go:' in l or 'build failed' in l]
    print(f"CONTROL {p['id']} exit {r.returncode} in {time.time()-t:.0f}s: {p['what']}")
    lines = [l for l in lines if 'testnats:' not in l]; told = [l for l in lines if ': FACT ' not in l]; lines = told[:60] + [l for l in lines if ': FACT ' in l][:40]
    print('\n'.join('  ' + l[:400] for l in lines))
    sh('git', 'checkout', '--', '.')
    if r.returncode == 0: bad += 1
print('CONTROLS NOT CAUGHT', bad, 'tree', sh('git', 'status', '--short').stdout[:300])

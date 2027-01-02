import json,glob,sys
for r in sys.argv[1:]:
  for f in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{r}/**/lost-record.jsonl',recursive=True)):
    for z in open(f):
        o=json.loads(z); print('##',r,f.split('cfinal/')[1].split('/')[1])
        for k in('untrueAtTheFirstStart','namedBefore','namedAtTheStart','placesAtTheStart','comesAgain','shownAfterMs','atTheStart','counts','commands','signs','recordLost','stillOwed','isRecordLossRead','isOtherSignRead','ofTheOldRecord','frames'): print('  ',k,json.dumps(o.get(k))[:700])
        print('   waitingCommand',json.dumps(o.get('waitingCommand'))[:700])
        print('   losses',[s[:420] for s in o.get('losses',[])])
        print('   outages',[s[:200] for s in o.get('outages',[])])

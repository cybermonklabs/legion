import difflib,re
exec(open('/legion/scratch/tmp/i10462/f/board/n/tests3.py').read().split('for k in sorted')[0])
for k in ['TestALegionBoardsSnapshotAndDeltasLandOnItsGET','TestALegionBoardOfAProjectWithNoDaemonIsRefusedOnceUntilOneIsNamed']:
    print('#####',k); print('\n'.join(l[:230] for l in list(difflib.unified_diff(b[k].split('\n'),t[k].split('\n'),lineterm='',n=2))[2:]))
print('== OURS'); print(o['TestALegionIssuesSnapshotAndDeltaLandOnItsGET'])
J='/legion/scratch/tmp/i10462/f/board/n/j20302/packages__envoy__internal__dispatch__api__tests__delivery__delivery_live_hub_events_test.go.'
o,b,t=(fns(J+x) for x in('ours','base','main'))
print(t['TestAHubWhoseReadOfTheEventsFailsReadsThemAgain'])
for k in sorted(set(o)|set(t)|set(b)):
    f=lambda d:'-' if k not in d else ('same' if k in b and d[k]==b[k] else 'changed')
    print(f'{k:70} ours={f(o):8} main={f(t):8}')
k='TestAReadThatGoesOnFailingHasOneRetryWaiting'
print('\n'.join(difflib.unified_diff(b[k].split('\n'),t[k].split('\n'),lineterm='',n=2)))

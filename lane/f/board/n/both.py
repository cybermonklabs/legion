import difflib,sys
sys.argv=['x']; exec(open('/legion/scratch/tmp/i10462/f/board/n/tests3.py').read().split('for k in sorted')[0])
for k in ['TestResumeWithRevsGetsOnlyWhatChanged','TestAReconnectCatchesUpWhatTheListenerMissed','TestAHubWhoseEventLogReadFailsReadsAgainOnThePollClock','TestAHubWithNoViewReadsNothingAndAViewStartsNoRelay','TestIdenticalViewsShareOneRecompute','TestABurstCoalescesIntoOneRecompute','TestAtMostThreeViewsAreReadAtOnce']:
    print('#####',k,'-- main against base'); print('\n'.join(l[:210] for l in list(difflib.unified_diff(b[k].split('\n'),t[k].split('\n'),lineterm='',n=1))[2:]))
    print('== OURS'); print(o[k][:2600])
for k in ['passAnnouncedQuiet']: print(t[k])
for k in ['beginHubChange','changeHub','commitHubChange','recordReadUnannounced','logChanges']: print(o[k])

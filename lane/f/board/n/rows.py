import json,subprocess
A='packages/envoy/internal/dispatch/api/tests/'
NEW={ # old -> new
'TestAFreshHubServesDeliveryChangesWhileATransactionHoldsTheEventHorizon':'TestAFreshHubServesLegionChangesWhileATransactionHoldsTheEventHorizon',
'TestALegionBoardsSnapshotAndDeltasLandOnItsGET':'TestALegionIssuesSnapshotAndDeltasLandOnItsGET',
'TestALegionBoardsSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt':'TestALegionIssuesSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt',
'TestASubscriberWhoJoinsALegionBoardWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead':'TestASubscriberWhoJoinsALegionViewWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead',
'TestALimitedMemberIsRefusedAHiddenProjectsBoardAtBothDoors':'TestALimitedMemberIsRefusedAHiddenProjectsBoard',
'TestALimitedMembersBoardShowsNoNumberOfAHiddenProject':'TestABoardShowsNobodyTheNumbersOfAPrivateProject'}
gone=set(open('../f/board/n/gone').read().split())
def order(lines,key):
    return lines
p='bazel/test-case-exceptions.tsv'; L=open(p).read().split('\n'); out=[]; touched=set()
col=lambda l:l.split('\t')
was={}
for l in L: was.setdefault(col(l)[0],[]).append(l)
for l in L:
    c=col(l)
    if len(c)>=5 and c[1]=='go' and c[0].startswith('//'+A[:-1]):
        n=json.loads(c[2])
        if n[0] in gone:
            touched.add(c[0])
            if n[0] not in NEW: continue
            l='\t'.join([c[0],c[1],json.dumps([NEW[n[0]]]+n[1:]),c[3],json.dumps([c[0],'go',n],separators=(',',':'))]+c[5:])
    out.append(l)
for t in touched:
    k=lambda l:col(l)[2]
    srt=was[t]==sorted(was[t],key=k); print(t,'sorted before:',srt)
    if srt:
        at=[i for i,l in enumerate(out) if col(l)[0]==t]; assert at==list(range(at[0],at[-1]+1))
        out[at[0]:at[-1]+1]=sorted(out[at[0]:at[-1]+1],key=k)
open(p,'w').write('\n'.join(out))
for f in ('delivery/delivery_test','legion/legion_test','legion/board_telemetry_containers_test'):
    p='bazel/casecap/fragments/'+A+f+'.tsv'; L=open(p).read().rstrip('\n').split('\n'); keep=[]; add=[]
    for l in L:
        n,c=l.split('\t',1); t=json.loads(n)[0]
        if t in gone:
            if t in NEW: add.append(json.dumps([NEW[t]])+'\t'+c)
        else: keep.append(l)
    s=keep+add
    was=L==sorted(L)
    s=sorted(s) if was else s
    print(f,'sorted before:',was,len(L),len(s)); open(p,'w').write('\n'.join(s)+'\n')

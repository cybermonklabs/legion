import sys,os,xml.etree.ElementTree as E
root=sys.argv[1]+'/ordinary/testlogs/packages/envoy/'
W=[('lc-v-running','rolescenarios/rolescenarios_test',['TestOneOfAHundredClaimsWins','TestAFormerHolderIsRefused','TestClaimOutcomesOfToday']),
('lc-v-faults','internal/roleservice/roleservice_test',['TestEveryStoreFaultOfEveryAct']),
('lc-v-mail-order','rolescenarios/rolescenarios_order_test',['TestARoleMailboxIsReadInOrder','TestAClaimAndASendAtTheSameMoment']),
('lc-v-private','rolescenarios/rolescenarios_private_test',['TestARoleMessageOfAPrivateProjectStaysPrivate']),
('lc-v-private','internal/roleservice/server/server_lost_cases_test',['TestALostProjectEndsWithItsLastToken','TestALostProjectEndsWithinTenMinutes']),
('lc-v-loss','rolescenarios/rolescenarios_loss_test',['TestEachRoleStoreIsLostAlone']),
('lc-v-loss','rolescenarios/rolescenarios_test',['TestASuccessorKnowsTheWholeChain']),
('lc-v-loss','rolescenarios/rolescenarios_groups_test',['TestARoleGoesOnWithOneStoreOfTheGroups']),
('lc-v-model','modelreplay/roleservice/roleservice_test',['TestTheRulesFollowTheModel']),
('lc-v-model','modelreplay/roleservice/formal_model_role_service_searches',[]),('lc-v-model','modelreplay/roleservice/formal_model_role_service_tests',[])]
for check,t,names in W:
    files=[t] if os.path.exists(root+t+'/test.xml') else []
    d=os.path.dirname(t); b=os.path.basename(t)
    if not files: files=[d+'/'+x for x in sorted(os.listdir(root+d)) if x.startswith(b+'_shard_')]
    cases=[]
    for f in files: cases+=list(E.parse(root+f+'/test.xml').getroot().iter('testcase'))
    bad=lambda c:any(k.tag in('failure','error','skipped') for k in c)
    print(check,b,'files',len(files),'cases',len(cases),'bad',[c.get('name') for c in cases if bad(c)])
    for n in names:
        mine=[c for c in cases if c.get('name')==n or c.get('name','').startswith(n+'/')]
        print('   ',n,'top',sum(c.get('name')==n for c in mine),'parts',len(mine)-sum(c.get('name')==n for c in mine),'time',[c.get('time') for c in mine if c.get('name')==n],'bad',[c.get('name') for c in mine if bad(c)])

import re,subprocess
def rd(p): return open(p).read()
def wr(p,s): open(p,'w').write(s)
def hunks(p,choices):
    s=rd(p); out=[];i=0;n=0
    pat=re.compile(r'<<<<<<< HEAD\n(.*?)=======\n(.*?)>>>>>>> [0-9a-f]+\n',re.S)
    def f(m):
        nonlocal n
        c=choices[n];n+=1
        return c(m[1],m[2])
    s=pat.sub(f,s); assert n==len(choices),(p,n); assert '<<<<<<<' not in s; wr(p,s)
def sub(p,*pairs):
    s=rd(p)
    for a,b in pairs:
        assert s.count(a)==1,(p,a,s.count(a)); s=s.replace(a,b)
    wr(p,s)
theirs=lambda o,t:t
ours=lambda o,t:o
both_gone=lambda o,t:''.join(l for l in o.splitlines(True) if l in t.splitlines(True))
D='packages/envoy/internal/dispatch/delivery/'; S='packages/envoy/internal/dispatch/store/'
hunks('.dispatch/architecture/dispatch-delivery.md',[both_gone])
hunks('docs/site/src/content/docs/dispatch/server/metrics.md',[lambda o,t:o.replace(' `merge_window`, `merge_group` or',' `merge_window` or')])
def dep(o,t):
    a=re.search(r'\((.*)\)',o)[1].split('|'); b=re.search(r'\((.*)\)',t)[1].split('|')
    print('only ours',[x for x in a if x not in b],'only theirs',[x for x in b if x not in a])
    gone={'delivery/linearhistory'}
    keep=[x for x in b if x not in gone]
    return t.replace('|'.join(b),'|'.join(keep))
hunks('packages/envoy/checks/subject-order/depguard.yml',[dep,dep])
hunks('packages/envoy/cmd/dispatch/startup_delivery.go',[lambda o,t:o.replace('\t\t\t\tCancels:     boot.MergeGroupCancels,\n','')])
hunks('packages/envoy/cmd/dispatch/startup_state.go',[lambda o,t:o.replace('\tmergeGroupCancel                           <-chan struct{}\n','')])
hunks(D+'deploys.go',[ours])
hunks(D+'event_outcome.go',[lambda o,t:o.replace('partMergeGroup, ','')])
hunks(D+'intakes.go',[lambda o,t:o.replace('\tCancels     []cancel.Entry\n','')])
def nf(o,t):
    i=o.index('func newIntake('); return o[i:]
hunks(D+'intake.go',[lambda o,t:'',nf,lambda o,t:'\treturn failures\n'])
sub(D+'intake.go',('case "review", "merge_group", "workflow":','case "review", "merge_group":'))
hunks(D+'event_kept_test.go',[lambda o,t:'\t\tNewAttributor())\n\tintake.windowRepos = []string{deliveryRepo}\n'])
hunks(D+'event_outcome_test.go',[lambda o,t:t.replace('events.NewBroker(), nil, NewAttributor()','events.NewBroker(), NewAttributor()'),
  lambda o,t:''.join(l for l in t.splitlines(True) if 'workflowRunCase' not in l)])
hunks(S+'advisorystore/README.md',[theirs])
def classes(o,t):
    return ''.join(l for l in o.splitlines(True) if '"delivery_' in l)+''.join(l for l in t.splitlines(True) if '"doc_' in l)
hunks(S+'row_security_classes.go',[classes])
hunks(S+'row_security_closed_later.go',[lambda o,t:''])
hunks(S+'row_security_comment_acts_migrations.go',[lambda o,t:'\tclasses := contentLeftThrough(beforeDeployedEnded(RowSecurityClasses), "20270102002800_comment_act_tables")\n'])
hunks(S+'storetest/outside_turn.txt',[lambda o,t:''])

import re,sys
D=sys.argv[1]+'/packages/daemon/internal/daemon/'
T='''approved_version_news_seed_live_test.go:414
blockers_scratch_dispatch_test.go:1056
broker_boot_recovery_live_test.go:306
check_states_live_done_reads_checks_test.go:146
composed_tree_stop_event_dump_live_test.go:104
composed_workflows_dependency_order_live_test.go:38
composed_workflows_dependency_order_live_test.go:195
composed_workflows_outside_live_test.go:493
composed_workflows_worker_live_test.go:877
dispatch_broker_live_test.go:340
document_versions_scratch_dispatch_test.go:186
document_versions_scratch_dispatch_test.go:222
earlier_release_scratch_dispatch_test.go:82
first_message_live_test.go:328
handoff_records_live_test.go:1965
handoff_records_live_test.go:1988
handoff_records_live_test.go:1999
handover_scratch_dispatch_test.go:87
message_key_scratch_dispatch_test.go:701
outbox_scratch_dispatch_test.go:198
outbox_scratch_dispatch_test.go:1397
outbox_scratch_dispatch_test.go:1770
person_handover_scratch_dispatch_test.go:75
rig_daemon_pane_test.go:191
step_models_live_test.go:1697
step_models_live_test.go:1962
step_records_rig_test.go:637
step_records_rig_test.go:727'''.split()
by={}
for t in T: f,n=t.split(':'); by.setdefault(f,[]).append(int(n))
for f,ns in by.items():
    L=open(D+f).read().split('\n')
    for n in sorted(ns,reverse=True):
        m=re.match(r'^(\t+)(\w+), err :?= http\.NewRequest',L[n-1]); assert m,(f,n,L[n-1])
        i=n
        while not L[i].startswith(m[1]+'if err != nil {'): i+=1; assert i<n+3,(f,n)
        while L[i]!=m[1]+'}': i+=1
        L.insert(i+1,f'{m[1]}{m[2]}.Header.Set("X-Dispatch-Test-Call", "1")')
    open(D+f,'w').write('\n'.join(L))
print(len(T),'builders in',len(by),'files')

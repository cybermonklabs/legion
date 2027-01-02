import sys,os
sys.path.insert(0,'/legion/scratch/tmp/impl9')
from ed import F,ROOT
f=F('internal/dispatch/api/apitest/testserver/post_writers.go')
f.cut('\t{"", "the role-undelivered note"','\t{"", "the Ask Rewrite side question"').save()
print('uuid uses',f.t.count('uuid.'),'model uses',f.t.count('model.'),'context uses',f.t.count('context.'),'api uses',f.t.count('api.'))
M=ROOT+'internal/dispatch/store/migrations/'
for a,b in (('20270102050100_session_fill_mark_unread','20270102055100_session_fill_mark_unread'),('20270102050200_server_process_last_facts','20270102055200_server_process_last_facts'),('20270102050300_github_answers_ended','20270102055300_github_answers_ended')):
    for s in ('.up.sql','.down.sql'):
        if os.path.exists(M+a+s): os.rename(M+a+s,M+b+s); print(b+s)

import re,os
S='/legion/scratch/tmp/impl9/g5x/packages/envoy/internal/dispatch/api/tests/'; I='/legion/scratch/tmp/impl9/'
def w(src,dst,f):
    t=open(I+src).read(); t=f(t); assert 'session_projects_filled' not in t; os.makedirs(os.path.dirname(S+dst),exist_ok=True); open(S+dst,'w').write(t)
w('a1.go','inbox/agent_states_test.go',lambda t:t.replace("\t\t`insert into session_projects_filled default values on conflict do nothing`,\n","").replace(",\n\t\t`insert into session_projects_filled default values on conflict do nothing`)",")"))
w('a2.go','sight/as_of_files_test.go',lambda t:re.sub(r'\tc\.seed\("the agents\' projects marked filled"[^\n]*\n','',t))
w('a3.go','writes/failed_attempt_reads_test.go',lambda t:re.sub(r'\tapitest\.SeedExec\(t, rig\.database, "mark the session pairs filled"[^\n]*\n','',t))

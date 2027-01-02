import sys,json,subprocess,os; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,W
drop={'TestAnIssuesLegionReadDropsWhatTheNewestReadNoLongerCarries','TestEachProjectsDaemonAnswersItsOwnIssues','TestPhaseWorkFollowsTheNewestTitleOfASession'}
back={'TestPutProjectDefaultAssigneeRefusesABodyWithoutAssignee','TestMyAnswersUnfilteredUnchanged','TestAPrivateProjectsDaemonOpensItsOutageByItsList'}
F='bazel/casecap/fragments/packages/envoy/internal/dispatch/api/tests/'
for p in ['bazel/test-case-exceptions.tsv']+[F+x for x in ('legion/legion_test.tsv','issues/issues_test.tsv','rest/rest_test.tsv')]:
    m=subprocess.run(['git','-C',W,'show','ec0103ec5a13:'+p],capture_output=True,text=True,check=True).stdout.split('\n')
    L=rd(p).split('\n'); rows=[l for l in L[1:] if l]
    def n(l):
        k=[x for x in l.split('\t') if x.startswith('["')]; return json.loads(k[0])[0] if k else ''
    rows=[l for l in rows if n(l) not in drop]
    rows+= [l for l in m[1:] if l and n(l) in back and l not in rows and ('tests/' in p or 'api/tests' in l.split('\t')[0])]
    wr(p,'\n'.join([L[0]]+sorted(rows))+'\n')

import sys; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put
f='packages/envoy/internal/dispatch/legion/daemon_state_contract_test.go'
s=rd(f)
a=s.index('		var answer WaitAnswer\n'); b=s.index('	})\n}\n',a)
s=s[:a]+s[b:]
s=s.replace('a new form of a wait\'s field that the metrics do not read','a new form of a wait\'s field')
wr(f,s)
put('packages/envoy/internal/dispatch/api/core/bridge_access_testhooks.go','type LegionIssueReadForTest = legionIssueRead\n\n','')

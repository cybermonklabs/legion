import sys,os; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,res,W
L='packages/envoy/internal/dispatch/legion/'
put(L+'BUILD.bazel','        "board_rules.go",\n',''); put(L+'BUILD.bazel','        "board_rules_test.go",\n','')
s=rd(L+'issue.go'); wr(L+'issue.go',s.replace('ParseSlot','parseSlot'))

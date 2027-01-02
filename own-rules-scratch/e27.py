import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
s=open(P+'block_work_hooks_test.go').read()
a=s.index('func paragraphsOf('); b=s.index('\n}\n',a)+4
fn=s[a:b]; s=s[:a]+s[b:]
open(P+'block_work_hooks_test.go','w').write(s)
print(fn); 
d=open(P+'drawn_blocks_test.go').read().rstrip()+'\n\n'+fn.rstrip()+'\n'
open(P+'drawn_blocks_test.go','w').write(d)

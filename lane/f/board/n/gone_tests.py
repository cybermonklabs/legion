import subprocess,re,sys
B='ec0103ec5a13'
d=subprocess.run(['git','diff','--no-renames','-U0',B,'--','packages/envoy'],capture_output=True,text=True).stdout
gone=set(re.findall(r'(?m)^-func (Test\w+|Benchmark\w+)\(',d)); new=set(re.findall(r'(?m)^\+func (Test\w+|Benchmark\w+)\(',d))
open('/legion/scratch/tmp/i10462/f/board/n/gone_tests.txt','w').write('\n'.join(sorted(gone-new))+'\n')
open('/legion/scratch/tmp/i10462/f/board/n/new_tests.txt','w').write('\n'.join(sorted(new-gone))+'\n')
print(len(gone-new),len(new-gone)); print('\n'.join(sorted(new-gone)))

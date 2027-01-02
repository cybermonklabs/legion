"""lp8.py: the loop's next head, over the head that is on origin now, with the loop's own job"""
from carry import *
F = open(S + '/fz.head').read().strip(); L = open(S + '/lp.head').read().strip(); up = heads()
j = show(L, '.job.sh')
j = j.replace(b' ./internal/dispatch/pmdoc 2>&1', b' 2>&1')
if b'dispatch/pmdoc' not in j:
    j = sub(j, [('echo "LOOP new tests"\n', """go -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/pmdoc 2>&1 | grep -E '^ *--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+:' | grep -v level= | cut -c1-400 | head -60
echo "LOOP new tests"
""")])
t = tree(up['stored'], {'.job.sh': j})
N = git('commit-tree', t, '-p', F, '-p', up['stored'], data=('scratch: the top of the six' + TR).encode()).decode().strip()
open(S + '/lp.head', 'w').write(N); print('loop', N)
git('push', '-q', 'origin', f'{N}:refs/heads/legion/INFRA-8402.small-texts-loop')

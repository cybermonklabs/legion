import os, sys, subprocess, re, base64, gzip, json, tempfile
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
X = '5d1fdbab831a2ebff11ca85ae331f83dba49230d'
lines = open(S + '/loop.txt', errors='replace').read().split(f'LOOP {X} begins')[1].split('\n')
patch = gzip.decompress(base64.b64decode(''.join(l[7:] for l in lines if l.startswith('OADIFF '))))
ix = tempfile.mktemp(dir=S); git('read-tree', X, index=ix)
git('apply', '--cached', '-', data=patch, index=ix)
t = git('write-tree', index=ix).decode().strip(); os.remove(ix)
oa = [p for p in git('-c', 'core.quotepath=off', 'diff', '--name-only', '-z', X, t).decode().split('\0') if p]
print('openapi files', len(oa), {os.path.dirname(os.path.dirname(p)) for p in oa})
files = {p: git('show', f'{t}:{p}') for p in oa}
h = D + 'api/apitest/testserver/task_dependent_notices.go'
files[h] = sub(show(X, h), [('ForTest(ctx, tx, broker, issue, ', 'ForTest(ctx, tx, broker, nil, issue, ')])
e = 'packages/envoy/cmd/dispatch-seed/expert_press_test.go'
files[e] = sub(show(X, e), [('targets, seedOrigins)', 'targets, seedOrigins, nil)')])
p = D + 'itemblocks/place.go'; files[p] = show('053fd35fd13aabe020a398c0a491bed83d570ea1', p)
j = D + 'text/testdata/cases/small-texts.json'; raw = show(X, j).decode()
i = raw.index('a backtick in a paragraph and one in the table under it'); print(raw[i-60:i+700])
k = raw.index('a table under a paragraph, and a line under the table'); print(raw[k-60:k+520])
open(S + '/lp2.json', 'w').write('')
import pickle; pickle.dump((files, oa), open(S + '/lp2.pkl', 'wb'))

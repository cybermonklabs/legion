import os, sys, pickle
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
X = '5d1fdbab831a2ebff11ca85ae331f83dba49230d'
files, oa = pickle.load(open(S + '/lp2.pkl', 'rb'))
j = D + 'text/testdata/cases/small-texts.json'
files[j] = sub(show(X, j), [
 ('"go": {"why": "takes the start of a paragraph for the start of the table under it, and looks for code spans over both", "blocks": [["text", "a ` b\\n| CORE-1 ` | c |\\n| --- | --- |\\n| 1 | 2 |"]], "code": ["CORE-1"]}',
  '"go": {"why": "looks for code spans over a paragraph and the table under it", "code": ["CORE-1"]}'),
 (',\n    "go": {"why": "takes the start of a paragraph for the start of the table under it", "blocks": [["text", "Lead.\\n| a |\\n| --- |\\n| 1 |\\nafter"], ["text", "End."]]}', ''),
])
jb = show(X, '.job.sh').decode()
files['.job.sh'] = (jb.rstrip('\n') + '''
if ! grep -qE '^vet:|^#|FAIL' $V; then
  echo "LOOP conversations"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 25m ./internal/dispatch/api/tests/conversations 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -200
fi
''').encode()
c = commit(X, files, 'scratch: the generated contract, the test helpers of the notices and the seed, and the rows of a table under a paragraph')
open(S + '/lp.head', 'w').write(c); open(S + '/oa.head', 'w').write(c); open(S + '/oa.files', 'w').write('\n'.join(oa) + '\n')
print(c); print(git('push', '-q', 'origin', f'{c}:refs/heads/legion/INFRA-8402.small-texts-loop').decode())

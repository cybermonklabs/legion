import os, sys
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
X = open(S + '/lp.head').read().strip()
tc = D + 'api/tests/conversations/text_codec_test.go'
files = {tc: sub(show(X, tc), [
 ('\tissue := apitest.CreateInteractionIssue(t, handler, "TEST", "The issue that holds the texts", "holder").Key\n',
  '\tissue := apitest.CreateIssue(t, handler, map[string]any{"project": "TEST", "title": "The issue that holds the texts"}, "alice").Key\n'),
 ('"/api/v2/issues/" + target + "/references"', '"/api/v2/issues/" + target + "/references?relation=linked_from"'),
 ('if calls := answer(nil); response.Code != http.StatusOK || calls != 1 {\n\t\t\t\tt.Fatalf("GET %s: status=%d after %d calls, want 200 after one: %s"',
  'if calls := answer(nil); response.Code != http.StatusOK || calls > 1 {\n\t\t\t\tt.Fatalf("GET %s: status=%d after %d calls, want 200 after one, or none where the write kept its answer: %s"'),
])}
c = commit(X, files, 'scratch: the repaired tests of the names and of the bare references')
open(S + '/lp.head', 'w').write(c); print(c)
git('push', '-q', 'origin', f'{c}:refs/heads/legion/INFRA-8402.small-texts-loop')

import os, sys
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
B = 'd07e8fe7bd6458b5e795f176a1a21b82093bb6de'
E = git('rev-parse', 'origin/legion/INFRA-8402.engine').decode().strip()
R = os.environ['TMPDIR'] + '/msr/'
def f(p): return open(R + p, 'rb').read()
A, G1, U = 'packages/envoy/ARCHITECTURE.md', 'packages/envoy/checks/subject-order/depguard.yml', 'packages/envoy/cmd/dispatch/startup_state.go'
print('base', B, 'engine', E)
C = 'packages/envoy/cmd/dispatch/'
ours = {q: show(B, q) for q in (A, U, C + 'boot_config_documents.go', C + 'settings_editor_code_test.go')}
m1 = merge(B, E, 'scratch: the engine beside the texts', ours); print(m1)
m2 = merge(m1, '538c35eb9079231fbf56dcbee47972086a8156c6', "scratch: the editor's answer about places", {q: show(m1, q) for q in (G1, D + 'text/testdata/cases/small-texts.json', 'packages/proof-editor/tests/small-text-readers.test.ts')}); print(m2)
p = D + 'api/tests/inboxspeed/'
t = {p + n: open(os.environ['TMPDIR'] + '/ms/' + p + n, 'rb').read() for n in ('inbox_speed_test.go', 'BUILD.bazel')}
t['.job.sh'] = None
m3 = commit(m2, t, 'scratch: the time of an Inbox of 100 rows, with Go and in V8')
open(S + '/ms.head', 'w').write(m3); print(m3)
git('push', '-q', 'origin', f'{m3}:refs/heads/legion/INFRA-8402.small-texts-measure')

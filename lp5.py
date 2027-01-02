import os, sys
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
X = open(S + '/lp.head').read().strip()
b = D + 'api/apitest/testserver/BUILD.bazel'
q = '        "//packages/envoy/internal/dispatch/'
files = {
 b: sub(show(X, b), [('        "kept_delivery_expiry.go",\n', '        "kept_blocks_switch.go",\n        "kept_delivery_expiry.go",\n'),
   (q + 'duty",\n', q + 'doctext",\n' + q + 'duty",\n'), (q + 'legion",\n', q + 'itemblocks",\n' + q + 'legion",\n')]),
 D + 'api/apitest/testserver/kept_blocks_switch.go': open(S + '/kbs.go').read().replace('b1:text:0-34:1:', 'b1:text:0-35:1:').replace('b2:text:36-41:1:', 'b2:text:37-42:1:').encode(),
 D + 'api/tests/conversations/kept_blocks_switch_test.go': open(S + '/kbs_test.go', 'rb').read(),
 '.job.sh': show(X, '.job.sh').replace(b'ReplyQuote|', b'ReplyQuote|AcrossTheSwitch|'),
}
c = commit(X, files, 'scratch: stored comments, questions and messages keep their blocks across the switch')
open(S + '/lp.head', 'w').write(c); print(c)
git('push', '-q', 'origin', f'{c}:refs/heads/legion/INFRA-8402.small-texts-loop')

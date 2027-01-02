from carry import *
p = D + 'api/documents/BUILD.bazel'
up = carry({'checks': (lambda at: {p: sub(show(at, p), [('        "//packages/envoy/internal/dispatch/docs/roombus",\n        "//packages/envoy/internal/dispatch/duty",\n', '        "//packages/envoy/internal/dispatch/docs/roombus",\n        "//packages/envoy/internal/dispatch/doctext",\n        "//packages/envoy/internal/dispatch/duty",\n')])}, 'build: the documents package names the codec that it imports (INFRA-8402)')}, loop=False)
git('push', '-q', 'origin', *[f'{up[n]}:refs/heads/legion/INFRA-8402.small-texts-{n}' for n in ORDER])
print('pushed')
M = merge(open(S + '/ms.head').read().strip(), up['stored'], 'scratch: the measurement on the newer head')
open(S + '/ms.head', 'w').write(M); git('push', '-q', 'origin', f'{M}:refs/heads/legion/INFRA-8402.small-texts-measure-2'); print('measured', M)

"""c9.py: the repaired Place of #22224 and the compat test of pmdoc, on the checks branch and up"""
from carry import *
K = open(S + '/k6.head').read().strip()
P, T, C = D + 'itemblocks/place.go', D + 'itemblocks/place_test.go', D + 'pmdoc/lone_cr_compat_test.go'
up = heads()
mine = lambda b: b.replace(b'range Split(body) {', b'range splitOf(t, body) {')
t = mine(show(K, T)); assert t.count(b'splitOf(t, body)') == 1
up['checks'] = merge(up['checks'], K, 'Merge the repaired places of stored blocks (INFRA-8402)', {P: show(K, P), T: t})
open(S + '/up.out', 'w').write(''.join(f'{n} {up[n]}\n' for n in ORDER))
import carry as m
m.FORCE = ('references',)
def checks(at):
    s = show(at, C).decode()
    a = s.index('	parse := readings["Parse"]\n'); b = s.index('	switch {\n', a)
    s = s[:a] + s[b:]
    s = s.replace('func loneCRReadersDisagree(markdown string, readings', 'func loneCRReadersDisagree(readings')
    s = s.replace('loneCRReadersDisagree(input.markdown, readings)', 'loneCRReadersDisagree(readings)')
    s = s.replace('!loneCRSameTree(parse, readings["ParseWithSourceStarts"])', '!loneCRSameTree(readings["Parse"], readings["ParseWithSourceStarts"])')
    s = s.replace('	"github.com/sjawhar/envoy/internal/dispatch/text"\n', '')
    assert 'text.' not in s.replace('context.', ''), [l for l in s.split('\n') if 'text.' in l]
    return {C: s.encode()}
m.carry({'checks': (checks, 'test(dispatch): both readings of a stored text drop its byte order mark')}, loop=False)

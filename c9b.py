from carry import *
import carry as m
C = D + 'pmdoc/lone_cr_compat_test.go'
m.FORCE = ('references',)
def checks(at):
    s = show(at, C).decode()
    a = s.index('	parse := readings["Parse"]\n'); b = s.index('	switch {\n', a)
    s = s[:a] + s[b:]
    for o, n in [('func loneCRReadersDisagree(markdown string, readings', 'func loneCRReadersDisagree(readings'),
                 ('loneCRReadersDisagree(input.markdown, readings)', 'loneCRReadersDisagree(readings)'),
                 ('!loneCRSameTree(parse, readings["ParseWithSourceStarts"])', '!loneCRSameTree(readings["Parse"], readings["ParseWithSourceStarts"])'),
                 ('\n\n	"github.com/sjawhar/envoy/internal/dispatch/text"\n)', '\n)')]:
        assert o in s, o
        s = s.replace(o, n)
    return {C: s.encode()}
m.carry({'checks': (checks, 'test(dispatch): both readings of a stored text drop its byte order mark')}, loop=False)

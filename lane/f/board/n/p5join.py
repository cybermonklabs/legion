"""Solves the three texts that the board's branch and #20737 both change."""
import re
H=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def pick(f):
    def g(t,m):
        if '<<<<<<< ' not in t: return t
        t,n=H.subn(lambda x:f(x[1],x[2]),t); assert n==1,n; return t
    return g
def clock(o,m):
    assert 'ReadWindowTail' in o and 'getLegionBoard' in m
    return '\t// reader of those records counts them on. Nil, which every deployment leaves it, is clock.Real(),\n\t// for a server Register builds and for one built directly alike\n'
def fixture(o,m):
    assert o.split()==['CiStamps:','StampedCIStamps{},'] and m.split()==['Telemetry:','eventStore.Reader(),'],(o,m); return ''
def ten(o,m):
    assert 'legion/observations`, call `GET /api/v2/issues/{key}/runs`' in o
    a="Six keep their path under `/api/v2`: "; b=" `GET /projects/{key}/privacy-state`, `GET /projects/{key}/legion/observations` and "; c="Nothing takes the place of "
    assert m.count(a)==m.count(b)==m.count(c)==1,m
    return m.replace(a,a.replace('Six','Five')).replace(b," `GET /projects/{key}/privacy-state` and ").replace(c,"In place of `GET /api/v1/projects/{key}/legion/observations`, call `GET /api/v2/issues/{key}/runs`, which answers the runs of one issue. "+c)
A='packages/envoy/internal/dispatch/api/'
SOLVE={A+'core/server.go':pick(clock),A+'apitest/testserver/routes_v2_tour_fixtures.go':pick(fixture),'packages/envoy/.changes/unreleased/api-v1-first-ten-routes-go-Removed-20261231-033500.yaml':pick(ten)}

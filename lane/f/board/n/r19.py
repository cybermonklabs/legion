import sys; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr
import re as _r
H=_r.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',_r.S)
def res(p,outs):
    s=rd(p); o=iter(outs)
    def f(m):
        x=next(o); return m.group(1) if x=='O' else m.group(2) if x=='T' else x
    s=H.sub(f,s); assert '<<<<<<<' not in s,p; wr(p,s)
P='packages/envoy/internal/dispatch/'
res(P+'api/core/bridge_legion_testhooks.go',[''])
s=rd(P+'api/core/bridge_legion_testhooks.go'); 
import re
wr(P+'api/core/bridge_legion_testhooks.go',re.sub(r'\n\n\n+','\n\n',s))
res(P+'api/core/server.go',['''	// CheckInClock judges check-ins: their due times, next due times, marks and the now a check-in
	// answer gives. Nil is Clock. A testhooks build moves it alone, so a test moves due times without
	// moving the database's clock that orders a reminder against posts. It gives the time alone
	// (checkins.Clock): no check-in waits on a timer or a deadline of its own.
	CheckInClock checkins.Clock
	// Telemetry reads the event store's views (cmd/dispatch: DISPATCH_CLICKHOUSE_READ_USER beside
	// DISPATCH_CLICKHOUSE_URL; telemetry.NewReader), nil in a deployment with no ClickHouse or no read
	// user. No route reads it.
'''])
res(P+'legion/issue.go',['']); res(P+'legion/observations.go',['T']); res(P+'legion/store.go',['T'])

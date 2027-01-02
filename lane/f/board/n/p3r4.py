A='packages/envoy/internal/dispatch/'
p=A+'api/tests/legion/legion_issue_blocker_privacy_test.go'
s=open(p).read()
def r(a,b,n=1):
    global s
    assert s.count(a)==n,(a,s.count(a)); s=s.replace(a,b)
r('''func newBlockedAcrossProjects(t''','''// newBlockedAcrossProjects makes a world whose live views of a reader who does not see every row run in the role of requests. Its
// routes run as the tables' owner, so a test that reads a value in both proves the server's own checks too.
func newBlockedAcrossProjects(t''')
r("	storetest.TurnRowSecurityOn(t, database)\n","	deps.Requests = storetest.Request(t, database)\n")
r('deps, "limited@example.com", "restricted"','deps, limitedReader, "restricted"')
r('''	return world
}
''','''	return world
}

const limitedReader = "limited@example.com"

func (world blockedAcrossProjects) live(t *testing.T, login, issue string) []byte {
	t.Helper()
	return world.subscribe(t, login, issue).Snapshot(t, legionIssueSub).Body
}

func (world blockedAcrossProjects) subscribe(t *testing.T, login, issue string) *testserver.FakeLiveConn {
	t.Helper()
	conn := testserver.NewFakeLiveConn()
	world.rig.Hub.Subscribe(conn, readerFrame(t, world.rig, login, legionIssueSub, issue))
	passLegionDue(t, world.rig)
	return conn
}
''')
r('''	conn := testserver.NewFakeLiveConn()
	world.rig.Hub.Subscribe(conn, readerFrame(t, world.rig, login, legionIssueSub, issue))
	passLegionDue(t, world.rig)
	return map''','''	return map''')
r('conn.Snapshot(t, legionIssueSub).Body,\n','world.live(t, login, issue),\n')
r('"full@example.com", "limited@example.com"}','"full@example.com", limitedReader}')
r('login == "limited@example.com" ||','login == limitedReader ||')
for i in ('	"github.com/sjawhar/envoy/internal/dispatch/api"\n','	"github.com/sjawhar/envoy/internal/dispatch/api/core"\n','	"github.com/sjawhar/envoy/internal/dispatch/model"\n'): r(i,'')
open(p,'w').write(s)

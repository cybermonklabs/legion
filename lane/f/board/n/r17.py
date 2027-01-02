import sys,os,re; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,W
T='packages/envoy/internal/dispatch/api/tests/legion/'
tree=rd(T+'legion_tree_test.go')
def fn(s,start,end=None):
    i=s.index(start); j=s.index('\n}\n',i)+3; return s[i:j]
hubtest='''
// TestAFailedLegionReadLeavesTheHubHearingEvents renames a table that the Legion read of an issue needs, while a live view of the
// issue is open. The view's read fails, and the hub still hears every event.
'''+fn(tree,'func TestAFailedLegionReadLeavesTheDeliveryFeedRunning').replace('TheDeliveryFeedRunning','TheHubHearingEvents').replace('''	issue, timeline := testserver.NewFakeLiveConn(), testserver.NewFakeLiveConn()
''','''	issue := testserver.NewFakeLiveConn()
''').replace('''	rig.Hub.Subscribe(timeline, testserver.SubscribeFrame("timeline", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	testcleanup.Add(t, func() {
		rig.Hub.Close(issue)
		rig.Hub.Close(timeline)
	})
''','''	testcleanup.Add(t, func() { rig.Hub.Close(issue) })
''')
live=rd(T+'legion_issue_live_test.go'); wr(T+'legion_issue_live_test.go',live.rstrip('\n')+'\n'+hubtest)
new=fn(tree,'// TestPhaseWorkFollowsTheNewestTitleOfASession')
new=new.replace('''// issue below under a title that names that one. The newest title decides, so the tracking issue carries no phase work and the issue
// below it is the root of its own tree.
''','''// issue below under a title that names that one. The newest title decides, so the issue below carries phase work and the tracking
// issue carries none.
''')
i=new.index('	apitest.NameLegionDaemon'); j=new.index('	seedLegionRoleEvent(')
new=new[:i]+'''	now := time.Now().UTC()
	tracking := apitest.SeedLegionIssue(t, database, "INFRA", 861, "The tracking issue the renamed session wrote on", "a", nil, "")
	below := apitest.SeedLegionIssue(t, database, "INFRA", 862, "The issue below it", "b", nil, tracking)

	seedLegionRoleEvent(t, database, tracking, "s-860", "implementer", tracking, now.Add(-time.Hour))
	requirePhaseWork(t, database, []string{tracking, below}, tracking)

	seedLegionRoleEvent(t, database, below, "s-860", "implementer", below, now.Add(-30*time.Minute))
	requirePhaseWork(t, database, []string{tracking, below}, below)
}
'''
second=fn(tree,'// TestATitlelessEventOfARoleSessionGivesItsIssuePhaseWork')
i=second.index('	apitest.NameLegionDaemon')
second=second[:i].replace('''has a role session write on the middle issue of a chain with no title. The
// event counts under the newest title of the session, which is on an event of another issue, so it gives the middle issue phase work
// and the chain climbs through it.
''','''has a role session write on an issue with no title. The event counts under the
// newest title of the session, which is on an event of another issue, so it gives its issue phase work.
''')+'''	now := time.Now().UTC()
	named := apitest.SeedLegionIssue(t, database, "INFRA", 991, "The issue that the session's title names", "a", nil, "")
	other := apitest.SeedLegionIssue(t, database, "INFRA", 992, "The issue that the session wrote on first", "b", nil, named)

	seedLegionRoleEvent(t, database, other, "s-990", "implementer", named, now.Add(-45*time.Minute))
	requirePhaseWork(t, database, []string{named, other})

	seedSessionEvent(t, database, named, "s-990", "", now.Add(-30*time.Minute))
	requirePhaseWork(t, database, []string{named, other}, named)
}
'''
head='''//go:build testhooks

package legion_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requirePhaseWork(t *testing.T, database *store.Store, asked []string, want ...string) {
	t.Helper()
	worked, err := legion.PhaseWorkOf(t.Context(), database.Pool, asked)
	if err != nil {
		t.Fatalf("read which of %v carry Legion phase work: %v", asked, err)
	}
	if got := slices.Sorted(maps.Keys(worked)); !slices.Equal(got, want) {
		t.Errorf("of %v the issues %v carry Legion phase work, want %v", asked, got, want)
	}
}

'''
wr(T+'legion_phase_work_test.go',head+new+'\n'+second)
os.remove(W+'/'+T+'legion_tree_test.go')
f=T+'legion_issue_daemon_test.go'; s=rd(f)
def put1(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
put1('''// of a chain, nor the claim of the root's implementer. Neither is in the answers any more, and the metrics still put the bottom issue
// in the tree of the root, since Dispatch observed a phase of the middle issue.
''','''// of a chain, nor the claim of the root's implementer. Neither is in the answers any more.
''')
put1('	requireTreeRoots(t, database, time.Now().UTC(), map[string]string{"INFRA-3": "INFRA-1"})\n','')
i=s.index('// TestEachProjectsDaemonAnswersItsOwnIssuesAndMetrics'); j=s.index('\n}\n',i)+3
b=s[i:j]
b=b.replace('''// TestEachProjectsDaemonAnswersItsOwnIssuesAndMetrics reads the daemons of two projects. A worker of LINUX files an issue into INFRA,
// and the daemon of LINUX names an issue of INFRA in review. The issue's state is what the daemon of its own project reports, and the
// metrics of each project count its own issue, the filings of its own sessions and the observations of its own daemon.
''','''// TestEachProjectsDaemonAnswersItsOwnIssues reads the daemons of two projects. The daemon of LINUX names an issue of INFRA in review.
// The issue's state is what the daemon of its own project reports.
''').replace('AnswersItsOwnIssuesAndMetrics','AnswersItsOwnIssues')
a=b.index('	seedLegionRoleEvent('); c=b.index('	infra.Read('); b=b[:a]+'\n'+b[c:]
b=b.replace('	start := time.Now().UTC()\n','')
a=b.index('\n	closeLegionIssue('); b=b[:a]+'}\n'
s=s[:i]+b+s[j:]
i=s.index('func closeLegionIssue('); j=s.index('\n}\n',i)+4; s=s[:i]+s[j:]
wr(f,s)
f=T+'legion_issue_blocker_privacy_test.go'
put(f,'''	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	world := blockedAcrossProjects''','''	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	storetest.TurnRowSecurityOn(t, database)
	world := blockedAcrossProjects''')
put(f,'	"github.com/sjawhar/envoy/internal/dispatch/model"\n','	"github.com/sjawhar/envoy/internal/dispatch/model"\n	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"\n')

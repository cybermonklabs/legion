import sys,re,subprocess; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,res
I='packages/envoy/internal/dispatch/'
def main(p): wr(p,subprocess.run(['git','show','c4421d02896a:'+p],capture_output=True,text=True,check=True).stdout)
def cut(p,a,b):
    s=rd(p); assert s.count(a)==1,(p,a,s.count(a)); i=s.index(a); j=s.index(b,i+len(a)); wr(p,s[:i]+s[j:])
f=I+'api/core/bridge_shared_testhooks.go'
put(f,'''func DeliveryLiveClassesOutForTest(v *deliveryLiveClasses) []string { return v.out }

func DeliveryLiveClassesWholeForTest(v *deliveryLiveClasses) map[string][]string { return v.whole }

''','')
f=I+'api/apitest/testserver/delivery_live_diff.go'
s=rd(f); i=s.index('func LiveComparable('); wr(f,s[:i].rstrip('\n')+'\n')
put(f,'func liveDecoded(t','func LiveDecoded(t')
put(f,'func LiveApply(t *testing.T, held core.DeliveryLiveEncodedForTest, delta core.DeliveryLiveDelta) apitest.LiveApplied {','func LiveApply(t *testing.T, held core.DeliveryLiveEncodedForTest, delta core.DeliveryLiveDelta) map[string]any {')
put(f,'body := liveDecoded(t, held)','body := LiveDecoded(t, held)')
put(f,'	return apitest.LiveApplied{Kind: core.DeliveryLiveEncodedKindForTest(&held), Body: body}\n','	return body\n')
put(f,'	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"\n','')
f=I+'api/apitest/testserver/delivery_live_hub.go'; main(f)
put(f,'''	var shape struct {
		Issue   string `json:"issue"`
		Project string `json:"project"`
	}
''','''	var shape struct {
		Issue string `json:"issue"`
	}
''')
put(f,'''	if kind == core.LegionBoardViewForTest {
		return apitest.GetBody(t, handler, "/api/v1/projects/"+shape.Project+"/legion/board")
	}
''','')
put(f,'LiveComparable(t, MustEncodeLive(t, kind, applied)), LiveComparable(t, want)','LiveDecoded(t, MustEncodeLive(t, kind, applied)), LiveDecoded(t, want)')
cut(f,'func RequireBoardTitles','func ApplyLiveDelta')
s=rd(f); i=s.index('\nfunc LegionView('); wr(f,s[:i])
f=I+'api/tests/delivery/delivery_live_diff_test.go'; main(f)
cut(f,'func liveLegionBoard(','func liveDiff(')
put(f,'func liveDiff(','''func liveLegionIssue(phase string, since time.Time, role string, readAt time.Time) core.LegionIssueResponse {
	return core.LegionIssueResponse{
		Issue: "ACME-2", Project: "ACME", Configured: true, RunsRevision: 7,
		State: &core.LegionIssueStateForTest{
			Phase: phase, PhaseSince: since, PhaseStartSeen: true, Roles: []legion.RoleClaim{{Role: role, State: "working", InTurn: true}},
			Slot: new(0), BlockedBy: []string{}, Needs: []string{},
		},
		Read: &core.LegionIssueReadForTest{At: readAt, OK: true},
	}
}

func liveDiff(''')
put(f,'testserver.LiveComparable(t, testserver.LiveApply(t, held, delta)), testserver.LiveComparable(t, next)','testserver.LiveApply(t, held, delta), testserver.LiveDecoded(t, next)')
cut(f,'func TestABoardReadAgainWithNothingMovedSendsNothing','// TestTheLiveFixturesAreWhatTheDiffWrites holds')
put(f,'// TestTheLiveFixturesAreWhatTheDiffWrites holds','''func TestAnIssueReadAgainWithNothingMovedSendsNothing(t *testing.T) {
	t.Parallel()
	issue := liveLegionIssue(legion.PhaseImplementing, liveLegionAt, "implementer", liveLegionAt)
	held := testserver.MustEncodeLive(t, core.LegionIssueViewForTest, issue)
	if delta, ok := liveDiff(t, held, testserver.MustEncodeLive(t, core.LegionIssueViewForTest, issue)); ok {
		t.Fatalf("an unchanged issue sent %+v", delta)
	}
}

func TestAPageThatHoldsARevisionOfEachFieldIsSentOnlyTheOnesThatMoved(t *testing.T) {
	t.Parallel()
	issue := liveLegionIssue(legion.PhaseImplementing, liveLegionAt, "implementer", liveLegionAt)
	page := testserver.MustEncodeLive(t, core.LegionIssueViewForTest, issue)
	issue.RunsRevision++
	now := testserver.MustEncodeLive(t, core.LegionIssueViewForTest, issue)
	delta, ok := liveDiff(t, page, now)
	if set := slices.Sorted(maps.Keys(delta.Set)); !ok || !slices.Equal(set, []string{"runs_revision"}) {
		t.Fatalf("an issue whose runs alone moved sets %v, want the runs' revision alone", set)
	}
	if more, ok := core.DiffDeliveryBodyForTest(now, liveRevsAfter(page, delta)); ok {
		t.Errorf("after the delta the page is sent %+v more", more)
	}
}

// TestTheLiveFixturesAreWhatTheDiffWrites holds''')
put(f,'''frames this package writes: a Legion board's
// snapshot, the delta of a root that starts, which sends the columns, the header and the event
// store's numbers that moved, each whole, and the snapshot a page subscribing afterwards gets, whose
// body the delta gives when it is applied to the first; an error,''','''frames this package writes: the
// snapshot of one issue's Legion state, the delta of a phase that starts, which sends the state and
// the daemon's read, each whole, and the snapshot a page subscribing afterwards gets, whose body the
// delta gives when it is applied to the first; an error,''')
put(f,'''	legionHeld := testserver.MustEncodeLive(t, core.LegionBoardViewForTest, liveLegionBoard(liveLegionAt, false))
	legionNextAt := liveLegionAt.Add(90 * time.Minute)
	legionNext := testserver.MustEncodeLive(t, core.LegionBoardViewForTest, liveLegionBoard(legionNextAt, true))
''','''	legionNextAt := liveLegionAt.Add(90 * time.Minute)
	legionHeld := testserver.MustEncodeLive(t, core.LegionIssueViewForTest,
		liveLegionIssue(legion.PhaseImplementing, liveLegionAt.Add(-3*time.Hour), "implementer", liveLegionAt.Add(-30*time.Second)))
	legionNext := testserver.MustEncodeLive(t, core.LegionIssueViewForTest,
		liveLegionIssue(legion.PhaseReviewing, legionNextAt.Add(-time.Minute), "reviewer", legionNextAt.Add(-30*time.Second)))
''')
put(f,"the Legion board's change sent no delta","the Legion issue's change sent no delta")
put(f,'''[]string{"columns", "header", "telemetry"}) {
		t.Fatalf("the Legion board's delta sends the fields %v, want the columns, the header and the telemetry", set)''','''[]string{"read", "state"}) {
		t.Fatalf("the Legion issue's delta sends the fields %v, want the read and the state", set)''')
put(f,'legionDelta.ChangedAt = "legion-1", "42"','legionDelta.ChangedAt = "legion-issue-1", "42"')
put(f,'''		"legion_snapshot.json": core.DeliveryLiveEncodedSnapshotForTest(legionHeld, "legion-1", 41, &legionSnapshotAt),
		"legion_delta.json":    legionDelta,
		"legion_after.json":    core.DeliveryLiveEncodedSnapshotForTest(legionNext, "legion-1", 42, &legionChangedAt),
		"heartbeat.json":       core.LiveHeartbeatForTest,
		"error.json": dispatchwire.LiveError{
			Type: "error", Sub: "legion-1", Code: "LEGION_NOT_CONFIGURED",
			Message: core.LegionNotConfigured(core.ApiV2),
		},
		"events_start.json": access''','''		"legion_issue_snapshot.json": core.DeliveryLiveEncodedSnapshotForTest(legionHeld, "legion-issue-1", 41, &legionSnapshotAt),
		"legion_issue_delta.json":    legionDelta,
		"legion_issue_after.json":    core.DeliveryLiveEncodedSnapshotForTest(legionNext, "legion-issue-1", 42, &legionChangedAt),
		"heartbeat.json":             core.LiveHeartbeatForTest,
		"error.json": dispatchwire.LiveError{
			Type: "error", Sub: "legion-issue-1", Code: "NOT_FOUND",
			Message: "not found",
		},
		"events_start.json": access''')
put(f,'	"github.com/sjawhar/envoy/internal/dispatch/delivery"\n','')
put(f,'	"github.com/sjawhar/envoy/internal/dispatch/telemetry"\n','')
L=I+'legion/'
res(L+'state_wire_generated.go',[''])
res(L+'legiontest/legiontest.go',[''])
res(L+'issue.go',['''// not decode as one: the daemon owns the wire shape, and a reader of one names what it expects
// rather than trusting it.
'''])
res(L+'observations.go',['O'])
res(L+'session_title.go',['O','O','O'])
res(L+'store.go',['''// The `null` row is what makes the newest row of every field the newest good read's own: ReadCurrent
// reads a field the read no longer carries as absent, and the record keeps when it left.
''','''// open on it so its other reads of what the intake writes answer the same moment.
'''])

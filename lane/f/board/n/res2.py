import re
C=re.compile(r'<<<<<<< ours\n(.*?)=======\n(.*?)>>>>>>> theirs\n',re.S)
A='packages/envoy/internal/dispatch/api/'
def conf(p,*picks,post=()):
    s=open(p).read(); ms=C.findall(s); assert len(ms)==len(picks),(p,len(ms),len(picks))
    it=iter(picks)
    def f(m):
        k=next(it); return k(m.group(1),m.group(2)) if callable(k) else k
    s=C.sub(f,s)
    for a,b in post:
        assert s.count(a)==1,(p,s.count(a),a[:90]); s=s.replace(a,b)
    open(p,'w').write(s)
ours=lambda o,t:o
theirs=lambda o,t:t
def drop(*ls):
    def f(o,t):
        for l in ls:
            assert t.count(l)==1,l; t=t.replace(l,'')
        return t
    return f
conf(A+'apitest/delivery_live_diff.go',lambda o,t:o.split('\ntype LiveApplied')[0])
conf(A+'tests/checks/e3_delivery_epoch_test.go',theirs)
conf(A+'tests/conversations/live_socket_test.go',theirs)
conf(A+'tests/legion/legion_live_access_test.go','')
conf(A+'tests/legion/legion_issue_socket_test.go',lambda o,t:t.replace('"/api/v1/issues/LIVE-1/legion"','"/api/v2/issues/LIVE-1?include=legion"'))
conf(A+'tests/delivery/delivery_live_diff_test.go',lambda o,t:t.split('\n',1)[1]
  .replace('legionDelta.Sub, legionDelta.Seq, legionDelta.ChangedAt = "legion-issue-1", "42", &legionChangedAt','legionDelta.Sub, legionDelta.Seq = "legion-issue-1", "0"')
  .replace(', 41, &legionSnapshotAt)',')').replace(', 42, &legionChangedAt)',')'))
conf(A+'tests/delivery/delivery_live_hub_events_test.go',drop('\t"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"\n'),'')
conf(A+'tests/delivery/delivery_live_hub_read_test.go',theirs,'''	changeHub(t, rig, "The first failure")
	rig.PassQuiet(t)
	point.Wait(t, "recompute read")
	apitest.SeedLegionObservation(t, rig.Database, "HUB", hubIssue, legion.FieldPhase, `"reviewing"`, rig.Clock.Now())
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "HUB")
	rig.WaitFor(t, start, "the hub to take the notice of the new phase while the read is held", func(note core.DeliveryHubNoteForTest) bool {
		return testserver.NoteIs("notified")(note) && core.DeliveryHubNoteChannelForTest(&note) == legion.StateChannel
	})
	point.proceed()

	held = testserver.ApplyLiveDelta(t, core.LegionIssueViewForTest, held, conn.Delta(t, "b"))
	requireReadFailure(t, "the issue after the first recompute", held, "The first failure")
	if phase := apitest.DecodeLegionIssue(t, held).State.Phase; phase == legion.PhaseReviewing {
		t.Fatalf("the issue after the first recompute is in %s, which was recorded after its read", phase)
	}
	rig.PassQuiet(t)
	requireReviewing(t, landsOnIssue(t, rig, held, conn.Delta(t, "b")))
''','')
H=A+'tests/delivery/delivery_live_hub_test.go'
conf(H,'','''@@GONE@@
''',theirs,'''func TestAReconnectCatchesUpWhatTheListenerMissed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openIssue(t, rig)
	rig.Notices.StopWaker()
	rig.SettlePastQuiet(t)

	reconnect := rig.Notices.Drop(t)
	missed := changeHub(t, rig, "What the listener missed")
	if taken, owes := rig.EventsThrough(), rig.IntakeOwes(); taken >= missed || owes != "" {
		t.Fatalf("while the listener has no connection: the hub's events through %d with the change at %d, the intake owes %q; want them below the change and nothing owed", taken, missed, owes)
''',theirs,theirs,theirs,'',
 lambda o,t:t+o.split('\n',1)[1],
 drop('\t\tlogChanges(t, database, 1)\n'),
 drop('\tlogChanges(t, database, 1)\n','\trig.WaitChangeCursor(t, latestChange(t, database))\n'),
 theirs,theirs,theirs,
 '''// TestALegionIssuesSnapshotAndDeltasLandOnItsGET holds the Legion view of an issue to the hub's own rule:
// the snapshot, with each delta that a page applies, is the body of the GET route. A page that resumes is
// sent a delta by the revisions that it holds, whatever seq it names and when it names none. Every frame's
// seq is "0" and its changed_at null, whatever the log of changes holds.
func TestALegionIssuesSnapshotAndDeltasLandOnItsGET(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	if _, err := rig.Database.Pool.Exec(t.Context(), `insert into delivery_changes (kind, repo, ref, at) select 'issue_facts', 'HUB', 'HUB-4', now() from generate_series(1, 3)`); err != nil {
		t.Fatalf("log three changes: %v", err)
	}
	requireNoPosition := func(what, seq string, changedAt *time.Time) {
		t.Helper()
		if seq != "0" || changedAt != nil {
			t.Errorf("%s: seq %q and changed_at %v, want \\"0\\" and null", what, seq, changedAt)
		}
	}

	conn, snapshot := openIssue(t, rig)
	requireNoPosition("the snapshot", snapshot.Seq, snapshot.ChangedAt)
	apitest.RequireSameBody(t, "the issue's first snapshot", snapshot.Body,
		testserver.FreshViewBody(t, rig.Handler, core.LegionIssueViewForTest, snapshot.Body))
''',
 lambda o,t:t.split('\tresumed, frame :=')[0]+'''	for _, seq := range []string{"", "0", "1", "9000", "-1"} {
		resumed, frame := testserver.NewFakeLiveConn(), testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue))
		frame.Resume = &core.DeliveryLiveResume{Seq: seq, Revs: snapshot.Revs}
		rig.Hub.Subscribe(resumed, frame)
		delta := resumed.Delta(t, "b")
		requireNoPosition("the delta of a resume with the seq "+strconv.Quote(seq), delta.Seq, delta.ChangedAt)
		landsOnIssue(t, rig, snapshot.Body, delta)
	}
''',theirs,theirs,post=[('@@GONE@@\n}\n\n','')])
s=open(H).read()
i=s.index('func logChanges('); j=s.index('func recomputeOfView('); s=s[:i]+s[j:]
open(H,'w').write(s)
conf('packages/dispatch/e2e/delivery-live-probe.ts',lambda o,t:o.replace('type LegionBoardResponse, ',''),ours)

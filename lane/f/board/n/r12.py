import sys,re,subprocess,os; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,res,W
A='packages/envoy/internal/dispatch/api/'
T=A+'tests/delivery/'
def main(p): return subprocess.run(['git','-C',W,'show','c4421d02896a:'+p],capture_output=True,text=True,check=True).stdout
# shared helpers
f=A+'apitest/testserver/delivery_live_hub.go'
put(f,'json.Marshal(applied.Body)','json.Marshal(applied)')
put(f,'''	switch {
	case view.Kind == core.LegionBoardViewForTest && view.Project != nil:
		frame.Visible, frame.Caller = []string{*view.Project}, model.BrowserActor("alice")
	case view.Kind == core.LegionIssueViewForTest:
		frame.Caller = model.BrowserActor("alice")
	}
''','''	if view.Kind == core.LegionIssueViewForTest {
		frame.Caller = model.BrowserActor("alice")
	}
''')
wr(f,rd(f).rstrip('\n')+'''

func LegionIssueView(issue string) core.DeliveryLiveView {
	return core.DeliveryLiveView{Kind: core.LegionIssueViewForTest, Issue: apitest.IssueMember(issue)}
}
''')
f=A+'apitest/legion_state.go'
s=rd(f); i=s.index('func SeedLegionBoards('); s=s[:i]+'''func SeedLegionStates(t *testing.T, handler http.Handler, database *store.Store, now time.Time, projects ...string) {
	t.Helper()
	SeedLegionProjects(t, handler, projects...)
	for _, project := range projects {
		NameLegionDaemon(t, handler, project, "http://legion-hub.invalid:13370")
		SeedLegionState(t, database, project, now)
	}
}

// RecordLegionRead records a read of project's daemon that failed with failure, and announces it as the
// intake does, so each open view of an issue of the project shows failure.
func RecordLegionRead(t *testing.T, database *store.Store, project, failure string) {
	t.Helper()
	SeedLegionRead(t, database, project, time.Now(), failure)
	AnnounceLegionRead(t, database, project)
}
'''
wr(f,s)
# hub_test
s=main(T+'delivery_live_hub_test.go')
def rep(a,b,n=1):
    global s
    assert s.count(a)==n,(a,s.count(a)); s=s.replace(a,b)
def cut(a,b):
    global s
    assert s.count(a)==1,(a,s.count(a)); i=s.index(a); j=s.index(b,i+len(a)) if b else len(s); s=s[:i]+s[j:]
i=s.index('func openBoard('); j=s.index('func truncateChanges(')
s=s[:i]+'''const hubIssue = "HUB-4"

func openIssue(t *testing.T, rig *testserver.HubRig) (*testserver.FakeLiveConn, core.DeliveryLiveSnapshot) {
	t.Helper()
	conn := testserver.NewFakeLiveConn()
	frame := testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue))
	frame.ReaderEpoch = rig.Hub.Server.SocketAccess.Epoch()
	rig.Hub.Subscribe(conn, frame)
	return conn, conn.Snapshot(t, "b")
}

func landsOnIssue(t *testing.T, rig *testserver.HubRig, held json.RawMessage, delta core.DeliveryLiveDelta) json.RawMessage {
	t.Helper()
	return testserver.RequireLandsOnRead(t, rig.Handler, core.LegionIssueViewForTest, held, delta)
}

func requireReadFailure(t *testing.T, what string, body json.RawMessage, failure string) {
	t.Helper()
	if read := apitest.DecodeLegionIssue(t, body).Read; read == nil || read.Error == nil || *read.Error != failure {
		t.Fatalf("%s holds the daemon's read %+v, want one that failed with %q", what, read, failure)
	}
}

func recordReadUnannounced(t *testing.T, database *store.Store, project, failure string) {
	t.Helper()
	apitest.SeedLegionRead(t, database, project, time.Now(), failure)
}

// beginHubChange begins a write that appends the event which marks each Legion view of project, and runs
// write in it. It leaves the write open.
func beginHubChange(t *testing.T, database *store.Store, broker *events.Broker, project, write string, args ...any) (open pgx.Tx, event int64) {
	t.Helper()
	open, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a change of %s: %v", project, err)
	}
	testcleanup.Add(t, func() { _ = open.Rollback(context.Background()) })
	appended, err := broker.Append(t.Context(), open, core.OwnerEventForTest(issuekit.ProjectOwnerForTest(project), "project.access_changed",
		model.BrowserActor("alice"), model.ProjectAccessEventPayload{Project: project, Change: model.AccessVisibilityChanged, Visibility: "public"}))
	if err != nil {
		t.Fatalf("append the event of a change of %s: %v", project, err)
	}
	if _, err := open.Exec(t.Context(), write, args...); err != nil {
		t.Fatalf("write a change of %s: %v", project, err)
	}
	return open, appended.ID
}

func commitHubChange(t *testing.T, database *store.Store, broker *events.Broker, project, failure string) (event int64) {
	t.Helper()
	open, event := beginHubChange(t, database, broker, project,
		`insert into legion_reads (project, read_at, ok, error, bytes) values ($1, $2, false, $3, 1024)`, project, time.Now(), failure)
	if err := open.Commit(t.Context()); err != nil {
		t.Fatalf("commit a change of %s: %v", project, err)
	}
	return event
}

func changeHub(t *testing.T, rig *testserver.HubRig, failure string) (event int64) {
	t.Helper()
	return commitHubChange(t, rig.Database, rig.Deps.Events, "HUB", failure)
}

func logChanges(t *testing.T, database *store.Store, count int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(),
		`select delivery_change_log('issue_facts', null, 'HUB', 'HUB-' || n, null, null) from generate_series(1, $1::int) n`, count); err != nil {
		t.Fatalf("log %d changes: %v", count, err)
	}
}

func recomputeOfView(t *testing.T, frame core.DeliveryLiveView) func(core.DeliveryHubNoteForTest) bool {
	t.Helper()
	key := keyOfView(t, frame)
	return func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && core.DeliveryHubNoteViewForTest(&note) == key && core.DeliveryHubNoteCauseForTest(&note) == core.DeliveryCauseChangeForTest
	}
}

func keyOfView(t *testing.T, frame core.DeliveryLiveView) string {
	t.Helper()
	spec, refusal := core.ParseDeliveryLiveViewForTest(frame)
	if refusal != nil {
		t.Fatalf("read the %s view: %+v", frame.Kind, refusal)
	}
	return core.DeliveryLiveSpecKeyForTest(&spec)
}

'''+s[j:]
cut('func patchHubIssue(','func TestAResetChangeLogIsCaught')
i=s.index('func TestAResetChangeLogIsCaught'); j=s.index('// The hub\'s cursor decides where the first')
s=s[:i]+'''// TestAResetChangeLogIsCaughtAndEveryViewRecomputed: a change log that was reset under the hub makes it
// recompute every view, which reads what changed beside the reset, and go on from the new log. A second
// reset is caught although the new log already holds more changes than the hub had read.
func TestAResetChangeLogIsCaughtAndEveryViewRecomputed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB", "OTHER")
	logChanges(t, rig.Database, 40)
	if seq := latestChange(t, rig.Database); seq < 40 {
		t.Fatalf("changes before the reset reach seq %d, want at least 40", seq)
	}
	conn := testserver.NewFakeLiveConn()
	other := testserver.LegionIssueView("OTHER-4")
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue)))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("o", other))
	issue := conn.FirstSnapshots(t, "b", "o")["b"].Body
	rig.SettlePastQuiet(t)

	truncateChanges(t, rig.Database)
	recordReadUnannounced(t, rig.Database, "HUB", "After the reset")
	start := rig.Mark()
	logChanges(t, rig.Database, 1)
	testwait.Until(t, "the hub's change cursor to come down to 1, the reset log's one change (where it stands)", func() (int64, bool) {
		seq := rig.ChangeCursor()
		return seq, seq == 1
	})
	rig.PassQuiet(t)
	issue = landsOnIssue(t, rig, issue, conn.Delta(t, "b"))
	requireReadFailure(t, "the issue after the reset", issue, "After the reset")
	rig.WaitFor(t, start, "the other issue's recompute", recomputeOfView(t, other))
	rig.SettlePastQuiet(t)

	truncateChanges(t, rig.Database)
	recordReadUnannounced(t, rig.Database, "HUB", "After the second reset")
	start = rig.Mark()
	logChanges(t, rig.Database, 3)
	rig.PassQuiet(t)
	issue = landsOnIssue(t, rig, issue, conn.Delta(t, "b"))
	requireReadFailure(t, "the issue after the second reset", issue, "After the second reset")
	rig.WaitFor(t, start, "the other issue's recompute after the second reset", recomputeOfView(t, other))
	if seq := rig.ChangeCursor(); seq != 3 {
		t.Fatalf("the hub's change cursor after the second reset = %d, want 3", seq)
	}
}

func TestResumeWithRevsGetsOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	clock := testserver.NewStillHubClock()
	apitest.SeedLegionStates(t, handler, database, clock.Now(), "HUB")
	first := testserver.HubOn(t, handler, database, deps, clock, nil)
	_, snapshot := openIssue(t, first)
	first.Stop()
	recordReadUnannounced(t, database, "HUB", "A failure the page has not seen")

	second := testserver.HubOn(t, handler, database, deps, clock, nil)
	resumed := testserver.NewFakeLiveConn()
	frame := testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue))
	frame.Resume = &core.DeliveryLiveResume{Seq: snapshot.Seq, Revs: snapshot.Revs}
	second.Hub.Subscribe(resumed, frame)
	delta := resumed.Delta(t, "b")
	if set := slices.Sorted(maps.Keys(delta.Set)); !slices.Equal(set, []string{"read"}) {
		t.Fatalf("the resume's delta sets %v, want the daemon's read alone, which is all that changed", set)
	}
	landsOnIssue(t, second, snapshot.Body, delta)
}

'''+s[j:]
# kept day
rep('''	for n := 1; n <= 3; n++ {
		apitest.LogRetitle(t, rig.Database, "Title "+strconv.Itoa(n), "HUB-4")
	}
''','''	logChanges(t, rig.Database, 3)
''')
# day with no read
rep('it) finds the change its cursor rests on pruned, and with it a change of its board that it never\n// read. It reads the log as lost and recomputes every view, so the change reaches the board. Read\n// as a change pruned in its time, the cursor would read only the change the prune kept after it,\n// which touches no board, and the board would never learn of the other.\n',
'it) finds the change its cursor rests on pruned, and with it a change that it never read. It reads the\n// log as lost and recomputes every view, so what changed meanwhile reaches the page. Read as a change\n// pruned in its time, the cursor would read only the change the prune kept after it.\n')
rep('	apitest.LogRetitle(t, rig.Database, "The title the hub read", "HUB-4")\n	conn, _ := openBoard(t, rig)\n','	logChanges(t, rig.Database, 1)\n	conn, snapshot := openIssue(t, rig)\n')
rep('	apitest.LogRetitle(t, rig.Database, "The title the prune took", "HUB-4")\n','	recordReadUnannounced(t, rig.Database, "HUB", "A failure while the hub read nothing")\n	logChanges(t, rig.Database, 1)\n')
rep('	testserver.RequireBoardTitles(t, "the delta after a day with no read", conn.Delta(t, "b").Set["columns"], map[string]string{"HUB-4": "The title the prune took"})\n','	requireReadFailure(t, "the issue after a day with no read", landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b")), "A failure while the hub read nothing")\n')
# reconnect
rep('	apitest.LogRetitle(t, rig.Database, "What the listener missed", "HUB-4")\n','	recordReadUnannounced(t, rig.Database, "HUB", "What the listener missed")\n	logChanges(t, rig.Database, 1)\n')
rep('''	delta := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the delta after the reconnection", delta.Set["columns"], map[string]string{"HUB-4": "What the listener missed"})
	landsOnBoard(t, rig, snapshot.Body, delta)
''','''	requireReadFailure(t, "the issue after the reconnection", landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b")), "What the listener missed")
''')
# event during read
rep('''// TestTheHubRecomputesAViewAgainAfterAnEventDuringItsRead: a view's first read finishes before an
// issue it shows is retitled, and the retitle's event reaches the hub while that recompute still
// holds no issue of the view's. The view is recomputed once more and its page gets the new title.
''','''// TestTheHubRecomputesAViewAgainAfterAnEventDuringItsRead: a view's first read finishes before a change,
// and the change's event reaches the hub before that recompute ends. The view is recomputed once more and
// its page gets the change.
''')
rep('core.LegionBoardViewForTest+"|HUB|"','core.LegionIssueViewForTest+"|"+hubIssue+"|"')
rep('testwait.Receive(t, "the board\'s first recompute, held','testwait.Receive(t, "the issue\'s first recompute, held')
rep('testserver.SubscribeFrame("o", testserver.LegionView("OTHER"))','testserver.SubscribeFrame("o", testserver.LegionIssueView("OTHER-4"))')
i=s.index('	patchHubIssue(t, rig.Handler, "HUB-4", map[string]any{"title": "Retitled during the read"})'); j=s.index('// TestAResetEventLogIsCaughtAndEveryViewRecomputed:')
s=s[:i]+'''	rig.WaitForEvent(t, start, "the change on the hub's feed", testserver.EventIs(changeHub(t, rig, "Failed during the read")))
	releaseOnce()

	snapshot := conn.Snapshot(t, "b")
	if read := apitest.DecodeLegionIssue(t, snapshot.Body).Read; read == nil || read.Error != nil {
		t.Fatalf("the snapshot, read before the change, holds the daemon's read %+v, want one that did not fail", read)
	}
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the change", landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b")), "Failed during the read")
}

'''+s[j:]
# reset event log
rep('	const key = "HUB-4"\n','')
i=s.index('	old := apitest.EventHead(t, rig.Database)\n'); j=s.index('// TestEventsNoViewReadsRecomputeNothing:')
s=s[:i]+'''	old := apitest.EventHead(t, rig.Database)
	firstReset := rig.Mark()
	recordReadUnannounced(t, rig.Database, "HUB", "Failed beside the reset")
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		truncate events restart identity cascade;
		select pg_notify('`+events.EventsChannel+`', '');
	`); err != nil {
		t.Fatalf("truncate events: %v", err)
	}
	rig.WaitForEvent(t, firstReset, "the hub's start in the reset log", testserver.NoteIs("events seeded"))
	rig.PassQuiet(t)
	held = landsOnIssue(t, rig, held, conn.Delta(t, "b"))
	requireReadFailure(t, "the issue after the event log's reset", held, "Failed beside the reset")

	changed := rig.Mark()
	first := changeHub(t, rig, "Failed in the new log")
	if first >= old {
		t.Fatalf("the new log's first event has the id %d, want one below %d, where the hub stood in the old log", first, old)
	}
	rig.WaitForEvent(t, changed, "the hub's take of the new log's first event", testserver.EventIs(first))
	rig.PassQuiet(t)
	held = landsOnIssue(t, rig, held, conn.EventDelta(t, rig.Database, "b"))
	requireReadFailure(t, "the issue after the new log's first event", held, "Failed in the new log")

	reset := rig.Mark()
	recordReadUnannounced(t, rig.Database, "HUB", "Failed beside the second reset")
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		truncate events restart identity cascade;
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		select 'HUB', n, 'user_state.updated', '{"kind":"user","id":"alice"}', '{}', false, now() - interval '1 hour'
		from generate_series(1, 5) n;
		update projects set last_seq = 5 where key = 'HUB';
	`); err != nil {
		t.Fatalf("reset and refill the event log: %v", err)
	}
	rig.WaitForEvent(t, reset, "the hub's start in the log that was reset and refilled", testserver.NoteIs("events seeded"))
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the second reset", landsOnIssue(t, rig, held, conn.Delta(t, "b")), "Failed beside the second reset")
}

'''+s[j:]
# fresh hub under open event write
rep('''// it likes. A fresh hub serves its pages meanwhile: the delivery change log has nothing to do with
// that horizon, and the hub's start in the event log does not wait for it. So the hub is ready at
// once, answers a page its snapshot, and carries a delivery change to it while the write is open.
func TestAFreshHubServesDeliveryChangesWhileATransactionHoldsTheEventHorizon(''','''// it likes. A fresh hub serves its pages meanwhile: what the daemon reports has nothing to do with that
// horizon, and the hub's start in the event log does not wait for it. So the hub is ready at once,
// answers a page its snapshot, and carries a change of Legion's state to it while the write is open.
func TestAFreshHubServesLegionChangesWhileATransactionHoldsTheEventHorizon(''')
i=s.index('	apitest.LogRetitle(t, rig.Database, "Changed while a write is open", "HUB-4")'); j=s.index('// TestAHubWhoseCursorReadFailsReadsAgainOnThePollClock:')
s=s[:i]+'''	start := rig.Mark()
	apitest.RecordLegionRead(t, rig.Database, "HUB", "Failed while a write is open")
	rig.WaitFor(t, start, "the hub hearing of the daemon's read", testserver.NoteIs("notified"))
	rig.Clock.Advance(core.ViewQuietForTest)
	requireReadFailure(t, "the issue after the change", landsOnIssue(t, rig, held, conn.Delta(t, "b")), "Failed while a write is open")
}

'''+s[j:]
# idle hub
rep('''		patchHubIssue(t, handler, "HUB-4", map[string]any{"title": "Retitled " + when})
		apitest.LogRetitle(t, database, "Logged "+when, "HUB-5")
''','''		commitHubChange(t, database, deps.Events, "HUB", "Failed "+when)
		logChanges(t, database, 1)
''')
i=s.index('	apitest.LogRetitle(t, database, "Logged in the new generation", "HUB-5")'); j=s.index('func subscribeOnItsOwn(')
s=s[:i]+'''	logChanges(t, database, 1)
	rig.WaitChangeCursor(t, latestChange(t, database))
	commitHubChange(t, database, deps.Events, "HUB", "Failed in the new generation")
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the new generation's event", landsOnIssue(t, rig, snapshot.Body, second.EventDelta(t, database, "b")), "Failed in the new generation")
}

'''+s[j:]
# another task
i=s.index('	other := events.NewBroker()\n'); j=s.index('// TestACloseThatRetitlesReachesAnOpenLegionBoard:')
s=s[:i]+'''	commitHubChange(t, storetest.SecondProcess(t, rig.Database), events.NewBroker(), "HUB", "Failed in another task")
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the other task's event", landsOnIssue(t, rig, snapshot.Body, conn.EventDelta(t, rig.Database, "b")), "Failed in another task")
}

'''+s[j:]
cut('// TestACloseThatRetitlesReachesAnOpenLegionBoard:','func TestIdenticalViewsShareOneRecompute')
rep('	apitest.LogRetitle(t, rig.Database, "Shown to both", "HUB-4")\n','	changeHub(t, rig, "Shown to both")\n')
# burst
rep('''	for n := 1; n <= 50; n++ {
		apitest.LogRetitle(t, rig.Database, "Title "+strconv.Itoa(n), "HUB-4")
	}
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
''','''	for n := 1; n <= 50; n++ {
		changeHub(t, rig, "Failure "+strconv.Itoa(n))
	}
''')
rep('	conn, _ := openBoard(t, rig)\n\n	rig.SettlePastQuiet(t)\n	start := rig.Mark()\n	for n := 1','	conn, snapshot := openIssue(t, rig)\n\n	rig.SettlePastQuiet(t)\n	start := rig.Mark()\n	for n := 1')
rep('	testserver.RequireBoardTitles(t, "the burst\'s delta", conn.Delta(t, "b").Set["columns"], map[string]string{"HUB-4": "Title 50"})\n','	requireReadFailure(t, "the issue after the burst", landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b")), "Failure 50")\n')
# three at once
rep('''	issues := make([]string, len(projects))
	for i, project := range projects {
		issues[i] = project + "-4"
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame(project, testserver.LegionView(project)))
	}
''','''	for _, project := range projects {
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame(project, testserver.LegionIssueView(project+"-4")))
	}
''')
rep('''	apitest.LogRetitle(t, rig.Database, "On every board", issues...)
''','''	for _, project := range projects {
		commitHubChange(t, rig.Database, rig.Deps.Events, project, "Failed in every project")
	}
''')
rep("three of the change's recomputes, held open","three of the recomputes, held open")
rep("the worker to rest with the change's other two views due","the worker to rest with the other two views due")
# waiting reader
rep('''// TestAReaderWhoWaitsForAReadIsToldNothingOfTheReadBefore: a read finds no daemon of the project, and
// one is named before the hub answers it. A page whose reader's access was checked in another epoch
// joins meanwhile, so it waits for a read of its own. The page that asked is told that Legion is not
// configured. The one that joined gets the board.
''','''// TestAReaderWhoWaitsForAReadIsToldNothingOfTheReadBefore: a read finds no issue, and the issue is filed
// before the hub answers it. A page whose reader's access was checked in another epoch joins meanwhile,
// so it waits for a read of its own. The page that asked is told that the issue is not found. The one
// that joined gets the issue.
''')
rep('"of the read without a daemon"','"of the read without an issue"')
rep('''	refused.Wait(t, "of the read without an issue")
	apitest.NameLegionDaemon(t, rig.Handler, "HUB", "http://legion-hub.invalid:13370")
''','''	refused.Wait(t, "of the read without an issue")
	apitest.SeedLegionIssue(t, rig.Database, "HUB", 4, "Filed during the read", "a", nil, "")
''')
i=s.index('	asked.Refusal(t, "b", "LEGION_NOT_CONFIGURED")')
s=s[:i]+'''	asked.Refusal(t, "b", "NOT_FOUND")
	joined.Snapshot(t, "b")
}

// TestALegionIssuesSnapshotAndDeltaLandOnItsGET holds the Legion view of an issue to the hub's own rule:
// the snapshot, with each delta that a page applies, is the body of the GET route. A reader who does not
// see every project resumes the view with a delta, as each other reader does.
func TestALegionIssuesSnapshotAndDeltaLandOnItsGET(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openIssue(t, rig)
	apitest.RequireSameBody(t, "the issue's first snapshot", snapshot.Body,
		testserver.FreshViewBody(t, rig.Handler, core.LegionIssueViewForTest, snapshot.Body))
	rig.SettlePastQuiet(t)

	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "HUB", hubIssue, legion.FieldPhase, `"reviewing"`, now)
	apitest.SeedLegionObservation(t, rig.Database, "HUB", hubIssue, legion.ClaimFieldPrefix+"implementer", `"idle"`, now)
	apitest.SeedLegionRead(t, rig.Database, "HUB", now, "")
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "HUB")
	rig.Clock.AwaitArmedAt(t, "the hub's timer for the view's recompute, due a quiet after the notification's mark", now.Add(core.ViewQuietForTest))
	rig.Clock.Advance(core.ViewQuietForTest)
	held := landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b"))
	if phase := apitest.DecodeLegionIssue(t, held).State.Phase; phase != legion.PhaseReviewing {
		t.Fatalf("the issue that a page holds after the delta is in %s, want %s", phase, legion.PhaseReviewing)
	}

	resumed, frame := testserver.NewFakeLiveConn(), testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue))
	frame.MissesProject, frame.Resume = true, &core.DeliveryLiveResume{Seq: snapshot.Seq, Revs: snapshot.Revs}
	rig.Hub.Subscribe(resumed, frame)
	landsOnIssue(t, rig, snapshot.Body, resumed.Delta(t, "b"))
}

// TestAViewOfAnIssueThatDoesNotExistIsRefusedOnceUntilItIsFiled: the view is told NOT_FOUND once and stays
// open. A change of the project reads it again and tells it nothing more, and the first read after the
// issue is filed sends it the issue.
func TestAViewOfAnIssueThatDoesNotExistIsRefusedOnceUntilItIsFiled(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue)))
	conn.Refusal(t, "b", "NOT_FOUND")
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	changeHub(t, rig, "Failed before the issue was filed")
	rig.PassQuiet(t)
	rig.WaitFor(t, start, "a recompute of the change", testserver.RecomputeBegin(core.DeliveryCauseChangeForTest))
	rig.RequireNothingSentPastQuiet(t, conn, "a second recompute while the issue does not exist")

	apitest.SeedLegionIssue(t, rig.Database, "HUB", 4, "Filed at last", "a", nil, "")
	changeHub(t, rig, "Failed once the issue was filed")
	rig.PassQuiet(t)
	snapshot := conn.Snapshot(t, "b")
	apitest.RequireSameBody(t, "the first snapshot once the issue is filed", snapshot.Body,
		testserver.FreshViewBody(t, rig.Handler, core.LegionIssueViewForTest, snapshot.Body))
}
'''
s=s.replace('apitest.SeedLegionBoards(','apitest.SeedLegionStates(').replace('openBoard(t, ','openIssue(t, ').replace('testserver.LegionView("HUB")','testserver.LegionIssueView(hubIssue)').replace('core.LegionBoardViewForTest','core.LegionIssueViewForTest')
wr(T+'delivery_live_hub_test.go',s)
import re
for m in re.finditer(r'.*(oard|LegionView|Retitle|patchHub|docstest|docs\.|LEGION_NOT).*',s): print(m.group(0)[:200])

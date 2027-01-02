import sys,re,subprocess,os; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,res,W
A='packages/envoy/internal/dispatch/api/'
T=A+'tests/delivery/'
def main(p): return subprocess.run(['git','-C',W,'show','c4421d02896a:'+p],capture_output=True,text=True,check=True).stdout
s=main(T+'delivery_live_hub_events_test.go')
def rep(a,b,n=1):
    global s
    assert s.count(a)==n,(a,s.count(a)); s=s.replace(a,b)
i=s.index('// TestAHubActsOnACommittedEventWhileALowerWriteIsOpen:'); j=s.index('func requireBelowOpenWrite(')
s=s[:i]+'''// TestAHubActsOnACommittedEventWhileALowerWriteIsOpen: a write draws an event id and stays open, which
// holds the safe horizon below every later id. Another write's event reaches its view within a second all
// the same, in the hub that ran when the write began and in one that starts while it is open. Once the
// write commits, its event reaches the view too, though its id lies below the ones that the hub has taken.
// Until then each hub's position stays below that id.
func TestAHubActsOnACommittedEventWhileALowerWriteIsOpen(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	now := testserver.NoonToday()
	apitest.SeedLegionStates(t, handler, database, now, "HUB")
	meter := testwait.StartStallMeter(t)

	watch := func() (*testserver.HubRig, *testserver.FakeLiveConn, json.RawMessage) {
		t.Helper()
		rig := testserver.HubOn(t, handler, database, deps, testserver.NewNoonHubClock(), nil)
		conn, snapshot := openIssue(t, rig)
		rig.Settle(t)
		return rig, conn, snapshot.Body
	}

	first, conn, body := watch()
	open, low := beginReview(t, database, deps.Events, now)

	high := commitHubChange(t, database, deps.Events, "HUB", "Failed once")
	committed := time.Now()
	if high <= low {
		t.Fatalf("the event of the open write has the id %d and the committed one %d, want the open one below", low, high)
	}
	body = requireIssueWithin(t, handler, meter, conn, body, committed, "an event above an open write")
	requireReadFailure(t, "the issue after an event above an open write", body, "Failed once")
	requireBelowOpenWrite(t, first, high, low)
	first.Stop()

	restarted, conn, body := watch()
	high = commitHubChange(t, database, deps.Events, "HUB", "Failed twice")
	body = requireIssueWithin(t, handler, meter, conn, body, time.Now(), "an event above an open write, in a hub that started while it was open")
	requireReadFailure(t, "the issue in a hub that started while a write was open", body, "Failed twice")
	restarted.Settle(t)
	requireBelowOpenWrite(t, restarted, high, low)

	if err := open.Commit(t.Context()); err != nil {
		t.Fatalf("commit the write that stayed open: %v", err)
	}
	requireReviewing(t, requireIssueWithin(t, handler, meter, conn, body, time.Now(), "the event of the write that was open"))
	restarted.RequireNothingSent(t, conn, "the three changes")
}

// beginReview begins a write that moves the issue of the view to its review, and leaves it open.
func beginReview(t *testing.T, database *store.Store, broker *events.Broker, at time.Time) (open pgx.Tx, event int64) {
	t.Helper()
	return beginHubChange(t, database, broker, "HUB", legionseed.One, "HUB", hubIssue, legion.FieldPhase, strconv.Quote(legion.PhaseReviewing), at)
}

func requireReviewing(t *testing.T, body json.RawMessage) {
	t.Helper()
	if phase := apitest.DecodeLegionIssue(t, body).State.Phase; phase != legion.PhaseReviewing {
		t.Fatalf("the issue after the write that was open is in %s, want %s", phase, legion.PhaseReviewing)
	}
}

'''+s[j:]
rep('''			const held, other = "HUB-4", "HUB-5"
			apitest.SeedLegionBoards(t, handler, database, testserver.NoonToday(), "HUB")
''','''			now := testserver.NoonToday()
			apitest.SeedLegionStates(t, handler, database, now, "HUB")
''')
rep('''			open, low := openRetitle(t, database, deps, held, "Held no more")
			patchHubIssue(t, handler, other, map[string]any{"title": "Other, once"})
			if high, safe := apitest.EventHead(t, database), horizon.Proven(); low''','''			open, low := beginReview(t, database, deps.Events, now)
			high := commitHubChange(t, database, deps.Events, "HUB", "Failed once")
			if safe := horizon.Proven(); low''')
i=s.index('			patchHubIssue(t, handler, other, map[string]any{"title": "Other, twice"})'); j=s.index('// TestAHubBehindTheLogGoesOnFromItsPosition:')
s=s[:i]+'''			high = commitHubChange(t, database, deps.Events, "HUB", "Failed twice")
			body = requireIssueWithin(t, handler, meter, conn, body, time.Now(), "an event above an open write of a reset log")
			requireReadFailure(t, "the issue after an event above an open write of a reset log", body, "Failed twice")
			rig.Settle(t)
			requireBelowOpenWrite(t, rig, high, low)

			if err := open.Commit(t.Context()); err != nil {
				t.Fatalf("commit the write that stayed open: %v", err)
			}
			requireReviewing(t, requireIssueWithin(t, handler, meter, conn, body, time.Now(), "the event of the reset log's write that was open"))
		})
	}
}

func requireIssueWithin(t *testing.T, handler http.Handler, meter *testwait.StallMeter, conn *testserver.FakeLiveConn, body json.RawMessage, committed time.Time, what string) json.RawMessage {
	t.Helper()
	delta, shown := conn.DeltaSent(t, "b")
	testwait.EndedOnTime(t, meter, what+" on the view", committed, shown, hubActsWithin, 0)
	return testserver.RequireLandsOnRead(t, handler, core.LegionIssueViewForTest, body, delta)
}

// TestAHubActsWhileAWriteHoldsTheChangeLog: a write holds the change log's lock, and a change waits for
// it, so the hub cannot move that change into the log. An event reaches the view within a second all the
// same, in the hub that ran when the write took the lock and in one that starts while it holds it. The
// change that waits reaches the log once the write commits.
func TestAHubActsWhileAWriteHoldsTheChangeLog(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.SeedLegionStates(t, handler, database, testserver.NoonToday(), "HUB")
	meter := testwait.StartStallMeter(t)

	watch := func() (*testserver.HubRig, *testserver.FakeLiveConn, json.RawMessage) {
		t.Helper()
		rig := testserver.HubOn(t, handler, database, deps, testserver.NewNoonHubClock(), nil)
		conn, snapshot := openIssue(t, rig)
		rig.Settle(t)
		return rig, conn, snapshot.Body
	}
	acts := func(conn *testserver.FakeLiveConn, body json.RawMessage, failure, hub string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `select delivery_change_log_pending('issue_facts', null, 'HUB', 'HUB-1', null, null)`); err != nil {
			t.Fatalf("leave a change waiting for the change log: %v", err)
		}
		commitHubChange(t, database, deps.Events, "HUB", failure)
		what := "an event while a write holds the change log, in " + hub
		requireReadFailure(t, what, requireIssueWithin(t, handler, meter, conn, body, time.Now(), what), failure)
	}

	first, conn, body := watch()
	write := deliverytest.HoldChangeLog(t, database)
	acts(conn, body, "Failed once", "the hub that ran before")
	first.Stop()
	_, conn, body = watch()
	acts(conn, body, "Failed twice", "a hub that started meanwhile")

	if err := write.Commit(t.Context()); err != nil {
		t.Fatalf("commit the write that held the change log: %v", err)
	}
	deliverytest.AwaitNoWaitingChange(t, database)
}

'''+s[j:]
rep('// intake is held. The hub then takes each of them once, in the order of their ids, and recomputes\n// only the view whose issue one of them changed.','// intake is held. The hub then takes each of them once, in the order of their ids, and recomputes\n// only the view whose project one of them changed.')
rep('testserver.SubscribeFrame("o", testserver.LegionView("OTHER"))','testserver.SubscribeFrame("o", testserver.LegionIssueView("OTHER-4"))')
rep('	patchHubIssue(t, rig.Handler, "HUB-4", map[string]any{"title": "Ship the widgets"})\n','	changeHub(t, rig, "Failed while the intake was held")\n')
rep('''	delta := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the delta after the retitle", delta.Set["columns"], map[string]string{"HUB-4": "Ship the widgets"})
	landsOnBoard(t, rig, held, delta)
	rig.RequireNothingSentPastQuiet(t, conn, "the retitled issue's delta")
''','''	requireReadFailure(t, "the issue after the change", landsOnIssue(t, rig, held, conn.Delta(t, "b")), "Failed while the intake was held")
	rig.RequireNothingSentPastQuiet(t, conn, "the change's delta")
''')
rep('want the one that shows the retitled issue','want the one of the changed project')
# slow view
rep('''// changes, or for five seconds after the last of them committed. Meanwhile the issue of each of four
// other views changes once, and each view shows its change within a second of the commit. Each view
// is the board of a project of its own, so it shows no issue of another view's.
''','''// changes, or for five seconds after the last of them committed. Meanwhile the project of each of four
// other views changes once, and each view shows its change within a second of the commit. Each view is of
// an issue of a project of its own, so no change marks two views.
''')
rep('keyOfView(t, testserver.LegionView(projects[0]), projects[1:]...)','keyOfView(t, testserver.LegionIssueView(projects[0]+"-4"))')
rep('		issue string\n		conn  *testserver.FakeLiveConn\n		body  json.RawMessage\n','		project string\n		conn    *testserver.FakeLiveConn\n		body    json.RawMessage\n')
rep('testserver.SubscribeFrame("b", testserver.LegionView(project))','testserver.SubscribeFrame("b", testserver.LegionIssueView(project+"-4"))')
rep('page{issue: project + "-4", conn','page{project: project, conn')
rep('	patchHubIssue(t, rig.Handler, pages[0].issue, map[string]any{"title": "Slow"})\n','	commitHubChange(t, rig.Database, rig.Deps.Events, pages[0].project, "Slow")\n')
rep('		patchHubIssue(t, rig.Handler, pages[n].issue, map[string]any{"title": "Changed"})\n','		commitHubChange(t, rig.Database, rig.Deps.Events, pages[n].project, "Changed")\n')
i=s.index('		testserver.RequireBoardTitles(t, "the delta of view "')
s=s[:i]+'''		requireReadFailure(t, "view "+strconv.Itoa(n), landsOnIssue(t, rig, pages[n].body, deltas[n]), "Changed")
	}
	requireReadFailure(t, "the slow view", landsOnIssue(t, rig, pages[0].body, pages[0].conn.Delta(t, "b")), "Slow")
}
'''
s=s.replace('apitest.SeedLegionBoards(','apitest.SeedLegionStates(').replace('openBoard(t, ','openIssue(t, ').replace('testserver.LegionView("HUB")','testserver.LegionIssueView(hubIssue)').replace('core.LegionBoardViewForTest','core.LegionIssueViewForTest')
wr(T+'delivery_live_hub_events_test.go',s)
for m in re.finditer(r'.*(oard|LegionView|itle|patchHub|LEGION_NOT).*',s): print(m.group(0)[:200])

# hub_read_test
s=main(T+'delivery_live_hub_read_test.go')
rep('''			apitest.LogRetitle(t, rig.Database, "The first change", "HUB-4")
			rig.PassQuiet(t)
			note := point.Wait(t, hold.name)
			apitest.LogRetitle(t, rig.Database, "The second change", "HUB-5")
			second := latestChange(t, rig.Database)
			core.DeliveryHubCatchUpNowForTest(rig.Hub)
			if changeSeq, _ := rig.Cursors(); changeSeq != second {
				t.Fatalf("the hub's change cursor while the read is held = %d, want the second change's %d", changeSeq, second)
			}
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute position" && core.DeliveryHubNoteThroughForTest(&note) >= second {
				t.Fatalf("the read's position %d already holds the second change (%d): the window was not forced", core.DeliveryHubNoteThroughForTest(&note), second)
			}
			point.proceed()

			delta := conn.Delta(t, "b")
			testserver.RequireBoardTitles(t, "the recompute's delta", delta.Set["columns"], map[string]string{"HUB-4": "The first change", "HUB-5": "The second change"})
			landsOnBoard(t, rig, held, delta)
			rig.SettlePastQuiet(t)
			holdsSecond := func(note core.DeliveryHubNoteForTest) bool {
				return core.DeliveryHubNoteWhatForTest(&note) == "recompute position" && core.DeliveryHubNoteThroughForTest(&note) >= second
			}
			if n := rig.Count(start, holdsSecond); core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && n != 1 {
				t.Fatalf("reads whose position holds the second change = %d, want the held read's 1", n)
			}
''','''			changeHub(t, rig, "The first failure")
			rig.PassQuiet(t)
			point.Wait(t, hold.name)
			rig.WaitForEventCursor(t, changeHub(t, rig, "The second failure"), "the second change while the read is held")
			point.proceed()

			requireReadFailure(t, "the issue after the recompute", landsOnIssue(t, rig, held, conn.Delta(t, "b")), "The second failure")
			rig.SettlePastQuiet(t)
''')
rep('''	apitest.LogRetitle(t, rig.Database, "The first change", "HUB-4")
	rig.PassQuiet(t)
	note := point.Wait(t, "recompute read")
	apitest.LogRetitle(t, rig.Database, "The second change", "HUB-5")
	second := latestChange(t, rig.Database)
	if core.DeliveryHubNoteThroughForTest(&note) >= second {
		t.Fatalf("the read's position %d holds the second change (%d)", core.DeliveryHubNoteThroughForTest(&note), second)
	}
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	point.proceed()

	first := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the first recompute's delta", first.Set["columns"], map[string]string{"HUB-4": "The first change", "HUB-5": "The person's root"})
	held = testserver.ApplyLiveDelta(t, core.LegionBoardViewForTest, held, first)
	rig.PassQuiet(t)
	again := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the second recompute's delta", again.Set["columns"], map[string]string{"HUB-4": "The first change", "HUB-5": "The second change"})
	landsOnBoard(t, rig, held, again)
''','''	changeHub(t, rig, "The first failure")
	rig.PassQuiet(t)
	point.Wait(t, "recompute read")
	rig.WaitForEventCursor(t, changeHub(t, rig, "The second failure"), "the second change while the read is held")
	point.proceed()

	held = testserver.ApplyLiveDelta(t, core.LegionIssueViewForTest, held, conn.Delta(t, "b"))
	requireReadFailure(t, "the issue after the first recompute", held, "The first failure")
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the second recompute", landsOnIssue(t, rig, held, conn.Delta(t, "b")), "The second failure")
''')
i=s.index('	conn, snapshot := openBoard(t, rig)',s.index('func TestAChangeLogResetDuringAReadKeepsTheViewDirty')); j=s.index('	rig.SettlePastQuiet(t)\n	if n := rig.RecomputesSince(start); n != 2 {\n		t.Fatalf("recomputes across a reset')
s=s[:i]+'''	logChanges(t, rig.Database, 1)
	conn, snapshot := openIssue(t, rig)
	held := snapshot.Body
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	position := pause.At(testserver.NoteIs("recompute position"))
	changeHub(t, rig, "The first failure")
	rig.PassQuiet(t)
	position.Wait(t, "recompute position")
	truncateChanges(t, rig.Database)
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	if changeSeq := rig.ChangeCursor(); changeSeq != 0 {
		t.Fatalf("the hub's change cursor after the reset = %d, want 0", changeSeq)
	}
	read := pause.At(testserver.NoteIs("recompute read"))
	position.proceed()
	read.Wait(t, "recompute read")
	recordReadUnannounced(t, rig.Database, "HUB", "The second failure")
	read.proceed()

	held = testserver.ApplyLiveDelta(t, core.LegionIssueViewForTest, held, conn.Delta(t, "b"))
	requireReadFailure(t, "the issue after the first recompute", held, "The first failure")
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the recompute that the reset asked for", landsOnIssue(t, rig, held, conn.Delta(t, "b")), "The second failure")
'''+s[j:]
i=s.index('\nfunc TestAnIssueTitleChangeDuringTheReadThatFirstNamesItRecomputesAgain'); s=s[:i]
s=s.replace('apitest.SeedLegionBoards(','apitest.SeedLegionStates(').replace('openBoard(t, ','openIssue(t, ')
wr(T+'delivery_live_hub_read_test.go',s)
for m in re.finditer(r'.*(oard|LegionView|itle|patchHub|LEGION_NOT).*',s): print(m.group(0)[:200])

# outbox
s=main(T+'delivery_live_outbox_test.go')
i=s.index('// TestAChangeACrashLeftPendingWakes')
s=s[:i]+'''// TestAChangeACrashLeftPendingReachesTheHubOnceTheBootDrains leaves a change in the outbox of the change
// log, as a writer that is killed between its commit and its drain leaves it. The row alone wakes nothing.
// The boot of the next server drains the outbox before it serves, and the drain's notification wakes the
// hub, which reads the moved change.
func TestAChangeACrashLeftPendingReachesTheHubOnceTheBootDrains(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	openIssue(t, rig)
	rig.Settle(t)

	mark, read := rig.Mark(), rig.ChangeCursor()
	leaveChangePending(t, rig.Database)
	rig.Clock.Advance(core.ViewMaxWaitForTest)
	for _, later := range []string{"OTHER", "ANOTHER"} {
		apitest.NotifyChannel(t, rig.Database, legion.StateChannel, later)
		rig.WaitFor(t, mark, "the hub hearing of project "+later+" after the pending change's commit", func(note core.DeliveryHubNoteForTest) bool {
			return testserver.NoteIs("notified")(note) && core.DeliveryHubNoteChannelForTest(&note) == legion.StateChannel &&
				core.DeliveryHubNotePayloadForTest(&note) == later
		})
	}
	if passed := rig.ChangeCursor() - read; passed != 0 {
		t.Fatalf("before any drain, once the hub had finished with a later notification, it had read %d changes, so this test cannot tell what woke it", passed)
	}

	moved, refused, err := rig.Hub.Server.DeliveryChanges.Move(t.Context())
	if err != nil || refused || moved != 1 {
		t.Fatalf("the boot's drain moved %d (refused %t), %v; want the one pending change", moved, refused, err)
	}
	rig.WaitChangeCursor(t, latestChange(t, rig.Database))
	requireChangesPending(t, rig.Database, 0, "after the boot's drain")
}

// TestTheHubDrainsBeforeItReadsTheLog leaves a change in the outbox of the change log, with a listener that
// never dials, so nothing wakes the hub meanwhile. The hub drains the outbox before it reads the log, so
// once it is woken the change is in the log and the hub has read it.
func TestTheHubDrainsBeforeItReadsTheLog(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDeafHubRig(t, testserver.NewNoonHubClock(), nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	openIssue(t, rig)
	rig.Settle(t)

	read := rig.ChangeCursor()
	leaveChangePending(t, rig.Database)
	requireChangesPending(t, rig.Database, 1, "before the hub wakes")
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	requireChangesPending(t, rig.Database, 0, "after the hub woke to read the log")
	if passed := rig.ChangeCursor() - read; passed != 1 {
		t.Fatalf("the hub read %d changes, want the one that waited in the outbox", passed)
	}
}

func leaveChangePending(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into delivery_changes_pending (kind, repo, ref) values ('issue_facts', 'HUB', 'HUB-1')`); err != nil {
		t.Fatalf("leave a pending change as a crash between commit and drain leaves it: %v", err)
	}
}

func requireChangesPending(t *testing.T, database *store.Store, want int, when string) {
	t.Helper()
	var pending int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_changes_pending`).Scan(&pending); err != nil {
		t.Fatalf("count the pending changes %s: %v", when, err)
	}
	if pending != want {
		t.Fatalf("%d changes are pending %s, want %d", pending, when, want)
	}
}
'''
s=s.replace('	"testing"\n	"time"\n','	"testing"\n').replace('	"github.com/sjawhar/envoy/internal/dispatch/legion"\n','	"github.com/sjawhar/envoy/internal/dispatch/legion"\n	"github.com/sjawhar/envoy/internal/dispatch/store"\n')
wr(T+'delivery_live_outbox_test.go',s)
os.remove(W+T+'delivery_live_issue_facts_test.go')

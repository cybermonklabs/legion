import sys,re,subprocess,os; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,res,W
T='packages/envoy/internal/dispatch/api/tests/'
def sub(p,pairs):
    for x in pairs: put(p,*x)
SEED=('apitest.SeedLegionBoards(','apitest.SeedLegionStates(')
f=T+'conversations/live_socket_test.go'
s=rd(f)
s=s.replace(*SEED).replace('testserver.LegionView("HUB")','testserver.LegionIssueView("HUB-4")').replace('LEGION_NOT_CONFIGURED','NOT_FOUND').replace('core.LegionBoardViewForTest','core.LegionIssueViewForTest')
wr(f,s)
sub(f,[('''// A board's subscribe answers a fresh read's snapshot, and a change after it reaches the page as
''','''// An issue's subscribe answers a fresh read's snapshot, and a change after it reaches the page as
'''),
('TestTheSocketAnswersABoardsSubscribeWithASnapshot','TestTheSocketAnswersAnIssuesSubscribeWithASnapshot'),
('''	if _, ok := snapshot.Revs.Fields["columns"]; !ok {
		t.Fatalf("the snapshot's revisions %v hold no revision of the columns", snapshot.Revs.Fields)
	}

	apitest.LogRetitle(t, rig.Database, "Ship the widgets", "HUB-4")
	head, err := delivery.ChangesHead(t.Context(), rig.Database.Pool)
	if err != nil {
		t.Fatalf("read the newest change of the log: %v", err)
	}
	hub.WaitChangeCursor(t, head.Seq)
	hub.PassQuiet(t)
	delta := client.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the change's delta", delta.Set["columns"], map[string]string{"HUB-4": "Ship the widgets"})
	testserver.RequireLandsOnRead(t, rig.Handler, core.LegionIssueViewForTest, snapshot.Body, delta)
''','''	if _, ok := snapshot.Revs.Fields["state"]; !ok {
		t.Fatalf("the snapshot's revisions %v hold no revision of the state", snapshot.Revs.Fields)
	}

	mark := hub.Mark()
	apitest.RecordLegionRead(t, rig.Database, "HUB", "The daemon did not answer")
	hub.WaitFor(t, mark, "the hub hearing of the daemon's read", testserver.NoteIs("notified"))
	hub.PassQuiet(t)
	held := testserver.RequireLandsOnRead(t, rig.Handler, core.LegionIssueViewForTest, snapshot.Body, client.Delta(t, "b"))
	if read := apitest.DecodeLegionIssue(t, held).Read; read.Error == nil || *read.Error != "The daemon did not answer" {
		t.Fatalf("the issue after the change holds the daemon's read %+v, want its failure", read)
	}
'''),
('"view":{"kind":"legion","project":"HUB","density":"compact"}','"view":{"kind":"legion_issue","issue":"HUB-4","density":"compact"}'),
('// An open page of a build from before the views of the deliveries went asks for them again with the\n','// An open page of a build from before a view went asks for it again with the\n'),
('''		`{"kind":"pipeline","at":"not a time"}`,
''','''		`{"kind":"pipeline","at":"not a time"}`,
		`{"kind":"legion","project":"HUB"}`,
''')])
f=T+'conversations/live_subscriptions_test.go'
s=rd(f)
s=s.replace('testserver.LegionView("HUB")','testserver.LegionIssueView("HUB-4")').replace('LEGION_NOT_CONFIGURED','NOT_FOUND')
s=s.replace('const boards = 4','const views = 4').replace('range boards','range views').replace('MaxSubscriptions - boards','MaxSubscriptions - views').replace('held != boards','held != views').replace('held, boards)','held, views)')
s=s.replace('	board := core.LiveView{','	issue := core.LiveView{').replace('LiveSubscribe("a", board,','LiveSubscribe("a", issue,').replace('LiveSubscribe("i", board,','LiveSubscribe("i", issue,')
wr(f,s)
f=T+'rest/public_sockets_e3_hooks_test.go'
s=rd(f); s=s.replace('publicBoardUsesOneView','publicIssueUsesOneView').replace(*SEED).replace('testserver.LegionView("OPEN")','testserver.LegionIssueView("OPEN-4")').replace('DeliverySubscribe("board"','DeliverySubscribe("issue"').replace('Snapshot(t, "board")','Snapshot(t, "issue")').replace('one board','one issue').replace("the shared board's snapshot","the shared issue's snapshot").replace('core.LegionBoardViewForTest','core.LegionIssueViewForTest'); wr(f,s)
f=T+'rest/response_compression_test.go'
s=rd(f); wr(f,s.replace(*SEED).replace('testserver.LegionView("HUB")','testserver.LegionIssueView("HUB-4")'))
f=T+'issues/display_trees_routes_test.go'
put(f,'	{core.LegionBoardColumnForTest{}, "Label", plainProgramWords},\n',''); put(f,'	{core.LegionBoardWaitingForTest{}, "Reason", plainProgramWords},\n',''); put(f,'	{core.LegionBoardHeaderForTest{}, "ReadError", plainProgramWords},\n','')
f=T+'checks/e3_delivery_epoch_test.go'
sub(f,[('''// TestABoardsReaderWhoIsGivenABlockersProjectIsToldTheBlocker: OPEN-1 waits for VAULT-1, whose project
// is hidden from bob, so his live board of OPEN names no blocker. He is given VAULT and OPEN-1 changes
// its title: the frame that shows the new title names the blocker.
func TestABoardsReader''','''// TestAnIssuesReaderWhoIsGivenABlockersProjectIsToldTheBlocker: OPEN-1 waits for VAULT-1, whose project
// is hidden from bob, so his live view of OPEN-1 names no blocker. He is given VAULT, and a later read of
// the daemon fails: the frame that shows the failure leaves him with a view that names the blocker.
func TestAnIssuesReader'''),
('"board", "VAULT-1"','"issue", "VAULT-1"'),
('testserver.LegionView("OPEN")','testserver.LegionIssueView(issue)'),
])
s=rd(f); i=s.index('	if body := string(client.Snapshot(t, sub).Body)'); j=s.index('	hub.Settle(t)\n',i)
s=s[:i]+'''	held := client.Snapshot(t, sub).Body
	if strings.Contains(string(held), blocker) {
		t.Fatalf("the issue for a reader outside VAULT = %s, want one that does not name %s", held, blocker)
	}
'''+s[j:]
i=s.index('	const retitled = ')
s=s[:i]+'''	const failure = "The daemon did not answer once bob sees why"
	mark := hub.Mark()
	apitest.RecordLegionRead(t, database, "OPEN", failure)
	hub.WaitFor(t, mark, "the hub hearing of the daemon's read", testserver.NoteIs("notified"))
	hub.PassQuiet(t)
	for !strings.Contains(string(held), failure) {
		switch frame := client.Next(t, "the view of "+issue+" with the daemon's failure").(type) {
		case core.DeliveryLiveSnapshot:
			held = frame.Body
		case core.DeliveryLiveDelta:
			held = testserver.ApplyLiveDelta(t, core.LegionIssueViewForTest, held, frame)
		default:
			t.Fatalf("frame = %+v; want the issue", frame)
		}
	}
	if !strings.Contains(string(held), blocker) {
		t.Fatalf("the issue after bob was given VAULT = %s, want it to name %s", held, blocker)
	}
}
'''
wr(f,s)
# legion
f=T+'legion/legion_issue_socket_test.go'
s=rd(f)
s=s.replace('	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, time.Now(), "HUB")\n','')
a='''		t.Run("a legion view with "+issue.what+" is answered its snapshot", func(t *testing.T) {
			subscribe(t, "b", `{"kind":"legion","project":"HUB"`+issue.member+`}`).Snapshot(t, "b")
		})
'''
assert s.count(a)==1; s=s.replace(a,''); wr(f,s)
f=T+'legion/legion_issue_test.go'
res(f,['','	t.Run("a view of no kind Dispatch serves is told the one kind", func(t *testing.T) {\n','@@\n','@@END\n'])
s=rd(f)
i=s.index('@@\n'); j=s.index('		}\n	})\n',i)
s=s[:i]+'''		if !strings.Contains(refusal.Message, issueLegionKind) {
			t.Errorf("the refusal of a forecast view says %q, which does not name the kind %s", refusal.Message, issueLegionKind)
		}
	})
'''+s[j+len('		}\n	})\n'):]
i=s.index('@@END\n'); j=s.index('\n}\n',i); s=s[:i].rstrip('\t')+s[j+1:]
wr(f,s)
f=T+'legion/legion_live_access_test.go'
s=rd(f)
def unloop(s,name):
    i=s.index('func '+name+'('); j=s.index('\n}\n',i)
    b=s[i:j]
    a=b.index('	for name, view := range map'); c=b.index('			t.Parallel()\n',a)
    body=b[c+len('			t.Parallel()\n'):b.rindex('		})\n	}')]
    body=''.join(l[2:] if l.startswith('\t\t') else l for l in body.splitlines(True))
    b=b[:a]+'	view := legionIssueSubscription("LIVE-1")\n'+body.rstrip('\n')
    return s[:i]+b+s[j:]
for n in ('TestAReaderWhoLeavesAPrivateProjectWhileACheckMovesThemIsSentNothingOfIt','TestALegionViewTellsTheLogsPositionOnlyToAReaderWhoSeesEveryProject'): s=unloop(s,n)
wr(f,s)
sub(f,[('			t.Fatalf("the first snapshot of %s on bob\'s page names VAULT-1: %t, want %t: %s", name, !names, names, body)','			t.Fatalf("the first snapshot on bob\'s page names VAULT-1: %t, want %t: %s", !names, names, body)'),
('		t.Errorf("bob\'s first page is sent VAULT-1 in %s after he left VAULT\'s list: %s", name, body)','		t.Errorf("bob\'s first page is sent VAULT-1 after he left VAULT\'s list: %s", body)'),
('and bob does not. Each has a live view open, of LIVE-1 or of LIVE\'s board. Alice\'s snapshot','and bob does not. Each has a live view of LIVE-1 open. Alice\'s snapshot'),
('	apitest.LogRetitle(t, world.rig.Database, "The issue both pages show", "LIVE-1")\n','	apitest.LegionExec(t, world.rig.Database, `select delivery_change_log(\'issue_facts\', null, \'LIVE\', \'LIVE-1\', null, null)`)\n')])
res(T+'legion/BUILD.bazel',[''])
res(T+'parts.bzl',['@@\n']); s=rd(T+'parts.bzl'); i=s.index('@@\n'); print(repr(s[i-200:i+120]))
f=T+'projects/issue_resolved_priority_test.go'
res(f,['','''// its thread; the replies route's row of its thread, the open asks of a session and the
// architecture tree's issue each carry resolved_priority 0 and priority_from M0. Each
// reader is its own subtest, so a reader left on the own priority, or on the root's, fails by name.
'''])
s=rd('packages/envoy/internal/dispatch/api/tests/delivery/BUILD.bazel')

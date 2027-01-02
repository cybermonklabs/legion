import re
A='packages/envoy/internal/dispatch/api/'; L=A+'tests/legion/'
def rd(p): return open(p).read()
def wr(p,s): open(p,'w').write(s)
def sub(p,*prs):
    s=rd(p)
    for a,b in prs:
        assert s.count(a)==1,(p,s.count(a),a[:90]); s=s.replace(a,b)
    wr(p,s)
def dropfunc(p,*names):
    s=rd(p)
    for n in names:
        m=re.search(r'(?:^//[^\n]*\n)*^func (?:\([^)]*\) )?'+n+r'\(.*?^}\n\n?',s,re.S|re.M); assert m,(p,n)
        s=s[:m.start()]+s[m.end():]
    wr(p,s.rstrip('\n')+'\n')
T=L+'legion_board_telemetry_test.go'
dropfunc(T,'TestALiveBoardIsNotSentWhereTheVisibilityCannotBeRead','requireTelemetryAlone','requireBothCardsTimes','TestAnOpenLiveBoardFollowsItsProjectsVisibility',
 'TestAnOpenLiveBoardFollowsTheVisibilityOfACardsProject','TestALiveBoardHearsACardsProjectTurnPrivateDuringItsRead','TestALiveBoardShowsACardOnceItsProjectTurnsPublic',
 'TestALiveBoardsReaderWhoLostItsProjectIsNotToldThatItsDaemonIsGone','TestALegionBoardsSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt',
 'TestASubscriberWhoJoinsALegionBoardWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead','newDeafSocketRig')
s=rd(T); i=s.index('\n	caller := model.BrowserActor(bob)\n'); j=s.index('\n}\n',i); s=s[:i]+s[j+1:]
s=s.replace('''// restricted member named on INFRA is answered one 403 RESTRICTED_MEMBER for both boards. A live
// legion view of VAULT, held to the projects the same resolution reads (subscribeLive's viewerOf),
// is refused the restricted member PROJECT_NOT_FOUND, while one of INFRA is answered its snapshot.
// VAULT's owner reads its board.
''','''// restricted member named on INFRA is answered one 403 RESTRICTED_MEMBER for both boards. VAULT's
// owner reads its board.
''')
assert 'live' not in s[s.index('// TestALimitedMemberIsRefused'):s.index('func TestALimitedMemberIsRefused')]
s=s.replace('TestALimitedMemberIsRefusedAHiddenProjectsBoardAtBothDoors','TestALimitedMemberIsRefusedAHiddenProjectsBoard')
wr(T,s)
dropfunc(L+'legion_board_tree_test.go','TestAFailedBoardReadLeavesTheHubHearingEvents')
P=L+'legion_board_blocker_privacy_test.go'
dropfunc(P,'liveBoard')
sub(P,('	bodies := map[string][]byte{"the live view": world.liveBoard(t, login)}\n','	bodies := map[string][]byte{}\n'),
 (', frame.Visible = caller, ',' = caller, '),('.Epoch(), viewer.Sees\n','.Epoch()\n'),
 ('''// blocker's project is private. A card keeps its column and the word for its wait for every reader, on the route, which refuses a
// limited member, and in the live view, whether or not the daemon's line names the blocker. A reader outside the blocker's project
// finds it nowhere in the answer.
''','''// blocker's project is private. A card keeps its column and the word for its wait for every reader, whether or not the daemon's line
// names the blocker. A reader outside the blocker's project finds it nowhere in the answer. The route refuses a limited member.
'''))
V=L+'legion_board_viewer_filter_test.go'
dropfunc(V,'liveInfraBoard')
sub(V,('''		requireVaultRows(t, when+", live", boardMember, liveInfraBoard(t, handler, database, deps, boardMember), 0)
		requireVaultRows(t, when+", live", "alice", liveInfraBoard(t, handler, database, deps, "alice"), alices)
		requireVaultRows(t, when+", on the route", "alice", infraBoardFor(t, handler, "/api/v2", "alice"), alices)
''','''		requireVaultRows(t, when, "alice", infraBoardFor(t, handler, "/api/v2", "alice"), alices)
'''))
I=L+'legion_issue_test.go'
s=rd(I)
i=s.index('	t.Run("a legion view with an issue of any type is that view without one"'); j=s.index('\n	})\n',i)+len('\n	})\n'); s=s[:i]+s[j:]
a='''		for _, kind := range []string{core.LegionBoardViewForTest, issueLegionKind} {
			if !strings.Contains(refusal.Message, kind) {
				t.Errorf("the refusal of a forecast view says %q, which does not name the kind %s", refusal.Message, kind)
			}
		}
'''
assert s.count(a)==1
s=s.replace(a,'''		if !strings.Contains(refusal.Message, issueLegionKind) {
			t.Errorf("the refusal of a forecast view says %q, which does not name the kind %s", refusal.Message, issueLegionKind)
		}
''').replace('a view of no kind Dispatch serves is told the two kinds','a view of no kind Dispatch serves is told the kind')
wr(I,s)
sub(A+'tests/rest/response_compression_test.go',('	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, time.Now(), "HUB")','	apitest.SeedLegionStates(t, rig.Handler, rig.Database, time.Now(), "HUB")'),('testserver.LegionView("HUB")','testserver.LegionIssueView("HUB-4")'))
C=A+'core/legion_board.go'
s=rd(C)
for a,b in (('	misses    bool\n	times     legionBoardReadTimes\n}\n\ntype legionBoardReadTimes struct {\n	cards, priority, telemetry, wait time.Duration\n}\n','	misses    bool\n}\n'),):
    assert s.count(a)==1,a; s=s.replace(a,b)
i=s.index('// ReadLegionBoard reads'); j=s.index('func readLegionBoardSetting(')
s=s[:i]+'''// ReadLegionBoard reads what a project's board shows.
func (s *Server) ReadLegionBoard(ctx context.Context, project string, visible []string, now time.Time) (*legionBoardPopulation, error) {
	pool := s.Deps.Store.Pool
	private, err := readLegionBoardSetting(ctx, pool, project)
	if err != nil {
		return nil, err
	}
	population := &legionBoardPopulation{
		project: project, private: private, issues: map[string]*legionBoardIssue{}, parents: map[string]string{},
	}
	if err := poolguard.ReadSideBySide(ctx,
		func(ctx context.Context) error { return population.readRecorded(ctx, pool) },
		func(ctx context.Context) error { return population.readIssues(ctx, pool) },
	); err != nil {
		return nil, err
	}
	ctx = WithHeldViewer(ctx, population.Reader)
	if _, err := population.describe(ctx, pool); err != nil {
		return nil, err
	}
	if err := population.hidePrioritySources(ctx, pool); err != nil {
		return nil, err
	}
	if err := population.readPhaseWork(ctx, pool); err != nil {
		return nil, err
	}
	population.cards = population.placeCards()
	population.readTelemetry(ctx, s.Telemetry, visible, now)
	return population, nil
}

'''+s[j:]
wr(C,s)
dropfunc(C,'issueKeys','ancestors')
sub(A+'legion/legion_board.go',('s.ReadLegionBoard(r.Context(), s.Deps.Store.Pool, project,','s.ReadLegionBoard(r.Context(), project,'))
sub(A+'bridge_legion_testhooks.go',('var ServerReadLegionBoardForTest = (*server).ReadLegionBoard\n\n',''))
sub(A+'core/bridge_shared_testhooks.go',('const LegionBoardViewForTest = LegionBoardView\n\n',''),('var DeliveryLiveSpecSeenByForTest = (*deliveryLiveSpec).seenBy\n\n',''))

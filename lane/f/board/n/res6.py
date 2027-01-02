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
C=A+'core/legion_board.go'
dropfunc(C,'resolvePriorities')
sub(C,('	if _, err := population.describe(ctx, pool); err != nil {','	if err := population.describe(ctx, pool); err != nil {'),
 ('readRecorded(ctx context.Context, content *store.Pool)','readRecorded(ctx context.Context, pool *store.Pool)'),('	tx, err := content.Snapshot(ctx)','	tx, err := pool.Snapshot(ctx)'),
 ('readIssues(ctx context.Context, content *store.Pool)','readIssues(ctx context.Context, pool *store.Pool)'),
 ('describe(ctx context.Context, content *store.Pool) (described []string, err error) {\n	if len(p.issues) == 0 {\n		return nil, nil\n	}','describe(ctx context.Context, pool *store.Pool) error {\n	if len(p.issues) == 0 {\n		return nil\n	}'),
 ('slices.Collect(maps.Keys(p.issues)))\n	if err != nil {\n		return nil, err\n	}','slices.Collect(maps.Keys(p.issues)))\n	if err != nil {\n		return err\n	}'),
 ('&resolved, &from); err != nil {\n			return nil, err\n		}','&resolved, &from); err != nil {\n			return err\n		}'),
 ('			described = append(described, key)\n',''),('	return described, rows.Err()\n','	return rows.Err()\n'))
s=rd(C); s=s.replace('rows, err := content.Query(','rows, err := pool.Query('); assert 'content' not in s; wr(C,s)
R=L+'legion_live_row_rules_test.go'
s=rd(R)
i=s.index('// TestTheLegionViewsAreReadUnderTheRowRules')
s=s[:i]+'''// TestTheLegionViewsAreReadUnderTheRowRules has a limited member read the live Legion part of two issues of their project. The row
// rules then hide one row of each table that these views read, in the role of requests alone, so the server's own checks still find
// it. A second limited member, who sees as much, gets none of what those rows hold. Once the rows of the project and of its Legion
// settings are hidden too, a third is told that an issue's project has no daemon.
func TestTheLegionViewsAreReadUnderTheRowRules(t *testing.T) {
	t.Parallel()
	world := newBlockedAcrossProjects(t)
	database := world.rig.Database
	at := time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC)
	hidden := apitest.SeedLegionIssue(t, database, "SEEN", 2, "Is hidden by a rule", "b", nil, "")
	asking := apitest.SeedLegionIssue(t, database, "SEEN", 5, "Waits for an answer", "e", nil, "")
	approving := apitest.SeedLegionIssue(t, database, "SEEN", 6, "Waits for an approval", "f", nil, "")
	ask := apitest.CreateSessionAsk(t, world.rig.Handler, asking, "Which of the two?")
	document := testserver.CreateProjectDocument(t, world.rig.Handler, "SEEN", "seen.md", "Seen").ID
	for issue, wait := range map[string]string{
		asking: fmt.Sprintf(`{"kind":"ask","ask":%q}`, ask), approving: fmt.Sprintf(`{"kind":"gate","artifactId":%q,"gateVersion":1}`, document),
	} {
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldPhase, `"implementing"`, at.Add(-time.Minute))
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldPhase, `"awaiting_person"`, at)
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldWaitingOn, wait, at)
	}
	apitest.SeedLegionRead(t, database, "SEEN", at, "")
	const second, third = "limited-too@example.com", "limited-three@example.com"
	for _, login := range []string{second, third} {
		testserver.SeedMember(t, database, world.rig.Deps, login, "restricted", "SEEN")
	}

	require := func(login string, shown bool) {
		t.Helper()
		values := map[string]bool{}
		for _, issue := range []string{asking, approving} {
			part := apitest.DecodeLegionIssue(t, world.live(t, login, legionIssueSubscription(issue)))
			if part.State == nil {
				t.Fatalf("the Legion part of %s gives %s no state", issue, login)
			}
			values["the wait of "+issue] = string(part.State.WaitingOn) != "null"
			values["the phase before this one of "+issue] = part.State.PhaseStartSeen
			values["the read of the daemon in the part of "+issue] = part.Read != nil
		}
		for what, got := range values {
			if got != shown {
				t.Errorf("%s is shown to %s as %t, want %t", what, login, got, shown)
			}
		}
	}
	require(limitedReader, true)
	for table, rows := range map[string]string{
		"issues":              `key = '` + hidden + `'`,
		"legion_observations": `value = '"implementing"'::jsonb`,
		"legion_reads":        `project = 'SEEN'`,
		"asks":                `id = '` + ask + `'`,
		"artifacts":           `id = '` + document + `'`,
	} {
		storetest.HideFromRequests(t, database, table, rows)
	}
	require(second, false)
	world.subscribe(t, second, legionIssueSubscription(hidden)).Refusal(t, legionIssueSub, "NOT_FOUND")

	storetest.HideFromRequests(t, database, "projects", `key = 'SEEN'`)
	storetest.HideFromRequests(t, database, "legion_settings", `project = 'SEEN'`)
	if part := apitest.DecodeLegionIssue(t, world.live(t, third, legionIssueSubscription(asking))); part.Configured || part.State != nil {
		t.Errorf("the Legion part of %s tells %s of a daemon that a rule hides: %+v", asking, third, part)
	}
}
'''
wr(R,s)
V=L+'legion_board_viewer_filter_test.go'
s=rd(V); i=s.index("// A limited member's board shows no number"); j=s.index('//\n//nolint:paralleltest',i)
s=s[:i]+'''// INFRA's daemon reports INFRA-1 and VAULT-1, an issue of another project. While VAULT is public, INFRA's
// board gives alice the segment and the stage visit of each. Once VAULT is private the board shows
// VAULT-1's to nobody: alice still sees the card, and reads INFRA-1's rows alone. The read reaches the
// event store as Dispatch's read login.
'''+s[j:]
s=s.replace('TestALimitedMembersBoardShowsNoNumberOfAHiddenProject','TestABoardShowsNobodyTheNumbersOfAPrivateProject')
s=s.replace('''	requireBoards := func(when string, alices int) {
		t.Helper()
		requireVaultRows(t, when, "alice", infraBoardFor(t, handler, "/api/v2", "alice"), alices)
	}
	requireBoards("while VAULT is public", 2)
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	requireBoards("once VAULT is private", 0)
''','''	requireVaultRows(t, "while VAULT is public", infraBoardFor(t, handler, "/api/v2", "alice"), 2)
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	requireVaultRows(t, "once VAULT is private", infraBoardFor(t, handler, "/api/v2", "alice"), 0)
''')
i=s.index('func requireVaultRows('); j=s.index('\n}\n',i)+3
s=s[:i]+'''func requireVaultRows(t *testing.T, when string, board core.LegionBoardResponseForTest, want int) {
	t.Helper()
	if board.Telemetry.State != core.TelemetryConfiguredForTest {
		t.Fatalf("%s, alice's read of INFRA's board: telemetry state %q note %v, want configured", when, board.Telemetry.State, board.Telemetry.Note)
	}
	testserver.LegionCard(t, board, "INFRA-1")
	testserver.LegionCard(t, board, "VAULT-1")
	rows := rowsByIssue(board.Telemetry)
	if rows["INFRA-1"] != 2 {
		t.Errorf("%s, INFRA's board shows alice %d rows of INFRA-1's numbers, want its segment and its stage visit", when, rows["INFRA-1"])
	}
	if rows["VAULT-1"] != want {
		t.Errorf("%s, INFRA's board shows alice %d rows of VAULT-1's numbers, want %d", when, rows["VAULT-1"], want)
	}
}
'''+s[j:]
s=s.replace('	testserver.SeedMember(t, database, deps, boardMember, "restricted", "INFRA")\n','').replace('const boardMember = "bob@example.com"\n\n','')
wr(V,s)

import re,subprocess,os
C='/legion/scratch/tmp/impl9/clone'; X='/legion/scratch/tmp/impl9/g5x/'; T=open('/legion/scratch/tmp/impl9/g5mt.out').readline().strip()
S='packages/envoy/internal/dispatch/'
pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def show(p): return subprocess.run(['git','-C',C,'show',f'{T}:{p}'],capture_output=True,text=True,check=True).stdout
def put(p,t):
    assert '<<<<<<<' not in t,p; os.makedirs(os.path.dirname(X+p),exist_ok=True); open(X+p,'w').write(t); print(p)
def res(p,fn,after=lambda t:t):
    t=show(p); h=pat.findall(t); out=fn(h); assert len(out)==len(h),(p,len(h)); it=iter(out); put(p,after(pat.sub(lambda m:next(it),t)))
def sub(a,b,t): assert t.count(a)==1,(a[:70],t.count(a)); return t.replace(a,b)
res('docs/site/src/content/docs/dispatch/running-dispatch.md',lambda h:[sub('the workflow step order fill, ','',h[0][0])])
res('packages/envoy/ARCHITECTURE.md',lambda h:[sub('but for the two changes below.','but for the change below.',re.sub(r'  `asks\.RespellAnchor`[^\n]*\n','',h[0][0]))])
res(S+'api/tests/legion/agents_list_test.go',lambda h:[h[0][0]])
res(S+'api/tests/search/search_keyword_list_setting_test.go',lambda h:[h[0][1]])
res(S+'inbox/integration/read_test.go',lambda h:[re.sub(r'\texec\(t, s\.db, `insert into session_projects_filled default values`\)\n','',h[0][0])])
res(S+'processes/processes.go',lambda h:['',sub(', SessionRecording)',')',h[1][0])])
res(S+'store/pool_leases.go',lambda h:[re.sub(r'//   - anchor-artifact-spelling-fill:[^\n]*\n[^\n]*\n','',h[0][0])])
res(S+'store/table_statements.txt',lambda h:[x[0] for x in h])
res(S+'upkeep/gate_test.go',lambda h:[h[0][1]])
def access(t):
    t=sub('''	scalar := `select id from unnest($1::text[]) as roster(id) where ` + SessionClause("id", "$2")
	content := `select id from unnest($1::text[]) as roster(id) where ` + SessionContentClause("id", "$2")
''','''	alone := ` select id from unnest($1::text[]) as roster(id) where `
	scalar, content := alone+SessionClause("id", "$2"), alone+SessionContentClause("id", "$2")
	askedOf := map[string]string{
		"every agent":      `select unnest($1::text[])`,
		"every other one":  `select id from unnest($1::text[]) with ordinality as named(id, n) where n % 2 = 0`,
		"none":             `select null::text`,
		"agents and nulls": `select unnest($1::text[] || null::text)`,
	}
''',t)
    t=sub('''					if got := rowsOf(t, content, viewer); open && !slices.Equal(got, want) {
''','''					judged := rowsOf(t, alone+PartyClause("array['session:' || id]", "$2"), viewer)
					for asked, sessions := range askedOf {
						if got := rowsOf(t, `with `+AskedSessions(sessions, "$2")+alone+SessionClauseAmongAsked("id", "$2"), viewer); !slices.Equal(got, judged) {
							t.Errorf("a statement that asks about %s passes %v, and PartyClause passes %v", asked, got, judged)
						}
					}
					if got := rowsOf(t, content, viewer); open && !slices.Equal(got, want) {
''',t)
    a=t.index('	plans := map[string]json.RawMessage{\n'); b=t.index('	for name, plan := range plans {')
    return t[:a]+'''	plans := map[string]json.RawMessage{}
	for name, statement := range map[string]string{
		"roster_sessions": RosterSessionsSQL,
		"asked_sessions":  `with ` + AskedSessions(`select named.id from unnest($1::text[]) named(id)`, "$2") + ` select id from visible_session`,
	} {
		plans["a fresh plan of "+name] = explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, []string{seqScanOff}, []string{"no-record-one", "no-record-two"}, viewer)
		plans["a reused plan of "+name] = explaintest.AnalyzedGenericPlan(t, ctx, database.Pool, name, statement,
			[]string{"text[]", "jsonb"}, []string{"'{no-record-one,no-record-two}'", "'" + string(viewer) + "'"}, seqScanOff)
	}
'''+t[b:]
put(S+'access/session_clause_test.go',access(show(S+'access/session_clause_test.go')))

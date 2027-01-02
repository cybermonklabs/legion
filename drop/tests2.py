import re
exec(open('/legion/scratch/tmp/drop/tests1.py').read().split("D='delivery/'")[0])
D='delivery/'
# many rows
p=D+'item_claim_marks_many_rows_test.go'; s=rd(p)
i=s.index('		{"delivery_pull_requests", `insert'); j=s.index('		{"pull_request_heads", `insert'); s=s[:i]+s[j:]; wr(p,s)
# provenance
cut(D+'item_claim_marks_provenance_test.go',"func (r *itemProtectionRig) readWhole(","func TestARepeatedGitSuffixNamesItsOwnItem(",'''func (r *itemProtectionRig) readWhole(t *testing.T, repo string, number int, issue string) {
	t.Helper()
	storetest.StoreWholeRead(t, r.pool, repo, number, storetest.ItemWords{BranchKeys: []string{issue}})
}

''')
# links
p=D+'item_claim_links_test.go'
cut(p,"func citingDelivery(","func TestEveryAddressOfACitedIssueClaimsThePullRequest(",'')
s=rd(p); s=re.sub(r'citingDelivery\(t, rig\.pool, number, (\[\]string\{cited\})\)',r'keepWords(t, rig.pool, gadgetsRepo, number, keptWords{cited: \1, unread: true})',s); wr(p,s)
# marks lock
p=D+'item_claim_marks_lock_test.go'
cut(p,"// A new issue with a link locks its key and then the link's address, so a write that leaves marks","func sharedValueLocksHeld(",'')
ed(p,("			citingDelivery(t, rig.pool, number, []string{marked})\n","			keepWords(t, rig.pool, gadgetsRepo, number, keptWords{cited: []string{marked}, unread: true})\n"),
("	citingDelivery(t, tx, number, cited)\n","	keepWords(t, tx, gadgetsRepo, number, keptWords{cited: cited, unread: true})\n"),
('''			claimMarkExec(t, pool, `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
					attribution_branch_keys, attribution_commit_keys)
				values ($1, $2, 'Work', $3, 'octocat', '{}', array['https://github.com/acme/gadgets/issues/9'], '{}', '{}')`, forkRepo, number, parentURL(number))
''','''			keepWords(t, pool, forkRepo, number, keptWords{cited: []string{"https://github.com/acme/gadgets/issues/9"}, unread: true})
'''))
# search
ed(D+'item_search_test.go',("	storeDeliveryRow(t, rig.pool, citing, \"Work\", nil, &AttributionInputs{CitedIssues: cited, HeadRepo: new(gadgetsRepo)})\n","	rig.keepSettledWords(t, citing, keptWords{cited: cited})\n"),
("				storeDeliveryRow(t, rig.pool, number, head.Title, nil, &AttributionInputs{TitleKeys: []string{unknown}, CitedIssues: []string{address}, HeadRepo: new(gadgetsRepo)})\n","				rig.keepSettledWords(t, number, keptWords{keys: []string{unknown}, cited: []string{address}})\n"))
ed(D+'head_lock_crossing_test.go',("AttributionInputs{CitedIssues: []string{url}, HeadRepo: new(deliveryRepo)}","AttributionInputs{CitedIssues: []string{url}}"))
# marks test
p=D+'item_claim_marks_test.go'
ed(p,('''	claimMarkExec(t, database.Pool, `alter table pull_request_heads disable trigger user;
		alter table delivery_pull_requests disable trigger user`)
''','''	claimMarkExec(t, database.Pool, `alter table pull_request_heads disable trigger user`)
'''),
('''	claimMarkExec(t, database.Pool, `insert into delivery_pull_requests (repo, number, title, url, author)
		values ('acme/marks', 2, 'Work', 'https://github.com/acme/marks/pull/2', 'carol')`)
	claimMarkExec(t, database.Pool, `alter table pull_request_heads enable trigger user;
		alter table delivery_pull_requests enable trigger user`)
''','''	claimMarkExec(t, database.Pool, `alter table pull_request_heads enable trigger user`)
'''))
s=rd(p)
i=s.index("// A row can name an issue that nobody has made yet."); j=s.index("// TestAStoredKeyCountsUntilThePullRequestWasReadWhole writes"); b=s[i:j]
def r(a,c,n=1):
    global b
    assert b.count(a)==n,(b.count(a),a[:90]); b=b.replace(a,c)
r("// A row can name an issue that nobody has made yet. Once the row is removed, only the item knows what it named.\nfunc TestAnIssueClaimsThePullRequestThatARemovedRowNamed(","// A head can name an issue that nobody has made yet. Once the head is removed, only the item knows what it named.\nfunc TestAnIssueClaimsThePullRequestThatARemovedHeadNamed(")
k=b.index("	for _, row := range []struct{"); m=b.index("		for _, settled := range []bool{true, false} {")
b=b[:k]+'''	const head = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source)
		values ($1::text, $2, 'removed-head', 'legion/' || $4::text, 'main', 'open', $3::text || ': work', $4::text, 'branch')`
'''+b[m:]
assert b.endswith("			})\n		}\n	}\n}\n\n"),b[-60:]
b=b[:-len("		}\n	}\n}\n\n")]+"		}\n}\n\n"
r('fmt.Sprintf("%s, its removal settled before the issue %t", row.table, settled)','fmt.Sprintf("its removal settled before the issue %t", settled)')
r("row.statement, repo","head, repo"); r("`delete from `+row.table+` where repo","`delete from pull_request_heads where repo")
r("while the row stands","while the head stands",2); r("with the row removed","with the head removed",2)
s=s[:i]+b+s[j:]
i=s.index("	const staleDelivery = `"); j=s.index('	const cited = "https://github.com/acme/gadgets/issues/60"',i); s=s[:i]+'''	const unreadWords = `select maintain_pull_request_item_claims('[{"repo": "acme/removed", "number": 932, "head_sha": "", "own_issue_keys": ["OWN-KEY", "HIDE-7"],
		"own_unread": true, "own_words_unread": true}]', true)`
'''+s[j:]
i=s.index("	const deliveryThatCites = `"); j=s.index("\n	for _, tc := range []struct {",i); s=s[:i]+'''	const unreadWordsThatCite = `select maintain_pull_request_item_claims('[{"repo": "acme/removed", "number": 932, "head_sha": "", "own_cited_issues": ["` + cited + `"],
		"own_unread": true, "own_words_unread": true}]', true)`
'''+s[j:]
i=s.index('		{name: "a stale delivery", writes'); j=s.index('		{name: "a commit that a whole read found gone, then a second push"',i); s=s[:i]+'''		{name: "a key of unread words", writes: []string{unreadWords}, closed: true},
		{name: "a key of unread words beside a head", writes: []string{headWithoutCommits, unreadWords}, hidden: true},
		{name: "a key of unread words beside a head, read whole", writes: []string{headWithoutCommits, unreadWords, read}},
'''+s[j:]
i=s.index('		{name: "a push after a whole read, then a commit of an unread delivery"'); j=s.index('	} {\n		t.Run(tc.name',i); s=s[:i]+'''		{name: "a push after a whole read, then a key of unread words", writes: []string{headWithoutCommits, read, pushed, unreadWords}, hidden: true},
		{name: "a push after a whole read, then a linked citation of unread words", writes: []string{uncreditedHead, read, pushed, unreadWordsThatCite}, linked: true, hidden: true, unread: true},
		{name: "a linked citation of unread words", writes: []string{uncreditedHead, unreadWordsThatCite}, linked: true, hidden: true, unread: true},
		{name: "a linked citation of unread words, then a whole read", writes: []string{uncreditedHead, unreadWordsThatCite, read}, linked: true},
'''+s[j:]
wr(p,s)
# words owed
p=D+'item_words_owed_test.go'
ed(p,("func TestADeliveryRowIsNoProofThatEveryCommitWasRead(","func TestKeptWordsAreNoProofThatEveryCommitWasRead("),
('''		name                    string
		head, dropHead, dropRow bool
	}{
		{"beside its head row", true, false, false},
		{"alone", false, false, false},
		{"once its head row is deleted", true, true, false},
		{"once it is deleted itself", false, false, true},
		{"once both rows are deleted", true, true, true},
	} {''','''		name           string
		head, dropHead bool
	}{
		{"beside a head", true, false},
		{"alone", false, false},
		{"once the head is deleted", true, true},
	} {'''),
('t.Run("the row "+state.name+", and the commit that it lacks "+oldest.name,','t.Run("the words "+state.name+", and the commit that they lack "+oldest.name,'),
("				storeFirstSourceDelivery(t, rig.pool, unreadRemovalNumber, listed, nil)\n","				keepWords(t, rig.pool, gadgetsRepo, unreadRemovalNumber, keptOf(wordsOfFirstSource(unreadRemovalNumber, listed)))\n"),
('''				if state.dropRow {
					claimMarkExec(t, rig.pool, `delete from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, unreadRemovalNumber)
				}
''',''),
("func TestADeliveryRowTakesNoClaimOfAnEarlierRead(","func TestKeptWordsTakeNoClaimOfAnEarlierRead("),
("	storeFirstSourceDelivery(t, rig.pool, unreadRemovalNumber, pull, nil)\n","	keepWords(t, rig.pool, gadgetsRepo, unreadRemovalNumber, keptOf(wordsOfFirstSource(unreadRemovalNumber, pull)))\n"),
('"with a delivery row that lacks the commit that was read"','"with words that lack the commit that was read"'))
# late source
p=D+'late_source_lock_test.go'
cut(p,"func storingNewPullRequest(","func targetsOfNewPullRequest(",'''func storingNewPullRequest(title string) crossingWriter {
	return crossingWriter{"a head", func(ctx context.Context, pool *store.Pool) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if err := LockPullRequestHead(ctx, tx, gadgetsRepo, newPullRequest); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source, event_at)
				values ($1, $2, $3, 'work', 'main', 'open', $4, 'none', now())`, gadgetsRepo, newPullRequest, formerCommit, title)
			return err
		})
	}}
}

''')
s=rd(p)
s=s.replace("database *store.Store, _ string) []string {","database *store.Store) []string {").replace("targetsOfNewPullRequest(t, ctx, database, write.name)","targetsOfNewPullRequest(t, ctx, database)").replace("targetsOfNewPullRequest(t, ctx, database, tc.table)","targetsOfNewPullRequest(t, ctx, database)").replace('targetsOfNewPullRequest(t, ctx, database, "pull_request_heads")',"targetsOfNewPullRequest(t, ctx, database)").replace('storingNewPullRequest("Work")[0].run(','storingNewPullRequest("Work").run(')
i=s.index("	for _, write := range storingNewPullRequest("); j=s.index("\n}\n",i); b=s[i:j].split("\n"); assert b[-1]=="	}",b[-1]
s=s[:i]+"	write := storingNewPullRequest(hiddenIssueKey + \": work\")\n"+"\n".join(l[1:] if l.startswith("	") else l for l in b[1:-1])+s[j:]
i=s.index("	const delivered = `insert into delivery_pull_requests"); j=s.index("	const byKey = ",i); s=s[:i]+s[j:]
i=s.index('		{name: "the title of a delivery row", table'); j=s.index('		{name: "in a visible project"',i); s=s[:i]+s[j:]
i=s.index('		{name: "without the search, a delivery row"'); j=s.index('	} {\n',i); s=s[:i]+s[j:]
s=s.replace('		name, table string\n		before      []string\n		want        []string\n		unsearched  bool\n','		name       string\n		before     []string\n		want       []string\n		unsearched bool\n').replace(', table: "pull_request_heads", unsearched',', unsearched').replace(', table: "pull_request_heads",\n',',\n').replace('"without the search, a head"','"without the search"')
wr(p,s)
# p first
ed(D+'p_first_lock_order_test.go',('''		for _, table := range []string{"pull_request_heads", "delivery_pull_requests"} {
			if rowLockedByAnother(t, ctx, pool, `select 1 from `+table+` where repo = $1 and number = $2`, repo, number) {
				t.Fatalf("moveParentRow locked %s row %s#%d before acquiring higher P", table, repo, number)
			}
		}
''','''		if rowLockedByAnother(t, ctx, pool, `select 1 from pull_request_heads where repo = $1 and number = $2`, repo, number) {
			t.Fatalf("moveParentRow locked the head row %s#%d before acquiring higher P", repo, number)
		}
'''))
ed(D+'reconcile_item_claims_test.go',('''			var deliveries int
			if err := rig.pool.QueryRow(rig.ctx, `select count(*) from delivery_pull_requests where lower(repo) = $1 and number = $2`, gadgetsRepo, number).Scan(&deliveries); err != nil || deliveries != 0 {
				t.Errorf("open PR repair fabricated %d delivery rows, err=%v, want 0", deliveries, err)
			}
''',''))
ed(D+'stored_keys_move_test.go',('''		"pull_request_heads": "update pull_request_heads" + claims, "delivery_pull_requests": "update delivery_pull_requests" + claims,
''','''		"pull_request_heads": "update pull_request_heads" + claims,
'''))
# several items
p=D+'several_items_lock_test.go'
s=rd(p)
i=s.index("			if _, err := pool.Exec(ctx, `insert into delivery_pull_requests"); j=s.index("			pass, err := pool.Begin(ctx)",i)
s=s[:i]+"			keepWords(t, pool, gadgetsRepo, cites, keptWords{cited: []string{link}})\n			keepWords(t, pool, gadgetsRepo, names, keptWords{keys: []string{issue}})\n\n"+s[j:]
wr(p,s)
ed(p,("`update delivery_pull_requests set attribution_inputs_stale = true where repo = $1 and number = $2`, gadgetsRepo, number)\n				return err","`select settle_pull_request_item_claim_marks($1, $2)`, gadgetsRepo, number)\n				return err"),
('''		"the title of an unread delivery":   `update delivery_pull_requests set title = $3::text || ': work', attribution_head_repo = null where repo = $1 and number = $2`,
		"the commits of an unread delivery": `update delivery_pull_requests set attribution_commit_keys = array[$3::text], attribution_head_repo = null where repo = $1 and number = $2`,
''',''),
('''			claimMarkExec(t, pool, `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
					attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys,
					attribution_title_only_keys, attribution_head_repo)
				values ($1, $2, 'Work', 'https://github.com/' || $1 || '/pull/' || $2::integer, 'octocat', '{}', '{}', '{}', '{}', '{}', '{}', '{}', $1)`, gadgetsRepo, number)
			storetest.StoreWholeRead(t, pool, gadgetsRepo, number)
''','''			storetest.StoreWholeRead(t, pool, gadgetsRepo, number, storetest.ItemWords{})
'''),
('''			deliver(t, rig, "Work", nil)
			storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, number)
''','''			storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, number, storetest.ItemWords{})
'''),
('''			claimMarkExec(t, rig.pool, `update delivery_pull_requests set attribution_cited_issues = array[$3::text] where repo = $1 and number = $2`, gadgetsRepo, number, cited)
''','''			keepWords(t, rig.pool, gadgetsRepo, number, keptWords{cited: []string{cited}})
'''))
s=rd(p)
i=s.index("	deliver := func(t *testing.T, rig *itemProtectionRig, title"); j=s.index("	for name, seed := range map[string]func",i); s=s[:i]+s[j:]
i=s.index("	const stored = `insert into delivery_pull_requests"); j=s.index("	} {\n",i)
s=s[:i]+'''	for _, tc := range []struct {
		name    string
		settled bool
		want    int
	}{
		{name: "marks that no item holds", want: 4},
		{name: "marks that their items hold", settled: true},
'''+s[j:]
a='''			for _, statement := range tc.before {
				claimMarkExec(t, pool, statement, gadgetsRepo, numbers)
			}
'''
assert s.count(a)==1; s=s.replace(a,'''			for _, number := range numbers {
				keepWords(t, pool, gadgetsRepo, number, keptWords{keys: []string{fmt.Sprintf("GDGT-%d", number)},
					cited: []string{fmt.Sprintf("https://github.com/%s/issues/%d", gadgetsRepo, number)}})
			}
''')
s=s.replace("The first settlement finds the address that a server of the release before stored. Only\n// the second shows the key.","The first settlement finds the address that its item keeps. Only the second shows the key.")
wr(p,s)
# migration test
p=D+'item_claims_migration_test.go'
s=rd(p); i=s.index("// A server of the release before writes the table beside this release, and after a roll back."); s=s[:i].rstrip("\n")+"\n"; wr(p,s)
ed(p,('''			if err := database.Migrate(rig.ctx); err != nil {
				t.Fatal(err)
			}
''','''			if err := database.MigrateThrough(rig.ctx, claimsWithoutTheRecord); err != nil {
				t.Fatal(err)
			}
'''),('''			claimMarkExec(t, rig.pool, `alter table delivery_pull_requests disable trigger user; delete from delivery_pull_requests`)
''','''			if err := database.Migrate(rig.ctx); err != nil {
				t.Fatal(err)
			}
'''),('"without the row"','"without the table"'))
# api tests
p='api/tests/issues/save_crossing_test.go'
ed(p,('deferrable initially deferred`\n				case otherEnds:\n					trigger = `create constraint trigger zz_hold after insert on delivery_pull_requests deferrable initially deferred`','deferrable initially deferred`\n				case otherEnds:\n					trigger = `create constraint trigger zz_hold after insert on pull_request_items deferrable initially deferred`'))
cut(p,"// storeDeliveryOfAnEarlierServer writes","func linksGivenAgainstTheirOrder(",'''// storeWordsOf gives the item of a pull request what its words name and cite, in the locks of a write of its head.
func storeWordsOf(ctx context.Context, database *store.Store, repo string, number int, keys, cited []string) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into pull_request_item_claim_marks (repo, number, head_sha, own_issue_keys, own_cited_issues, own_words_unread)
			values ($1, $2, '', $3, $4, true)`, repo, number, keys, cited); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select settle_pull_request_item_claim_marks($1, $2)`, repo, number)
		return err
	})
}

''')
for q in (p,'api/tests/issues/issue_links_write_test.go'):
    s=rd(q); s=s.replace("storeDeliveryOfAnEarlierServer(","storeWordsOf("); wr(q,s)
s=rd(p); s=s.replace("TestASaveAndADeliveryThatNamesWhatItStoresDoNotDeadlock","TestASaveAndAPullRequestThatNamesWhatItStoresDoNotDeadlock").replace('"the delivery held before its commit"','"the pull request held before its commit"').replace('"the delivery to be held", "the delivery", delivered','"the pull request to be held", "the pull request", stored').replace('"the save to wait for the delivery"','"the save to wait for the pull request"').replace('"the delivery to wait for the save", "the delivery", delivered','"the pull request to wait for the save", "the pull request", stored').replace('testwait.Receive(t, "the delivery to end", delivered)','testwait.Receive(t, "the pull request to end", stored)').replace('t.Errorf("the delivery: %v", err)','t.Errorf("the pull request: %v", err)').replace("saved, delivered := make","saved, stored := make").replace("				delivers := func() {\n					delivered <- ","				stores := func() {\n					stored <- ").replace("go delivers()","go stores()")
assert "deliver" not in s, [l for l in s.split("\n") if "deliver" in l]
wr(p,s)
ed('api/tests/legion/task_pull_item_locks_test.go',('''		insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys)
		values ($1, 72, 'Work', 'https://github.com/' || $1 || '/pull/72', 'octocat', '{}', array[$2::text], '{}', '{}')`, planRepo, planLink)
''','''		insert into pull_request_item_claim_marks (repo, number, head_sha, own_cited_issues, own_unread, own_words_unread)
		values ($1, 72, '', array[$2::text], true, true)`, planRepo, planLink)
'''))

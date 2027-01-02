import re
def rd(p): return open(p).read()
def wr(p,s): open(p,'w').write(s)
def ed(p,*rs):
    s=rd(p)
    for a,b in rs:
        assert s.count(a)==1,(p,s.count(a),a[:110]); s=s.replace(a,b)
    wr(p,s)
def cut(p,a,b,new=''):
    s=rd(p); assert s.count(a)==1,(p,s.count(a),a[:90]); i=s.index(a); j=s.index(b,i+len(a)); wr(p,s[:i]+new+s[j:])
D='delivery/'
# --- storetest
wr('store/storetest/whole_read.go','''package storetest

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ItemWords is what the words of a pull request name and cite, in the form in which its item stores them.
type ItemWords struct {
	TitleOnlyKeys, TitleKeys, CitedIssues, BranchKeys, CommitKeys, BodyTrailerKeys, CommitTrailerKeys []string
}

// StoreWholeRead stores on the item of a pull request what Dispatch's own read of all its words stores, and makes the item
// where none stands.
func StoreWholeRead(t testing.TB, pool *store.Pool, repo string, number int, words ItemWords) {
	t.Helper()
	for _, list := range []*[]string{&words.TitleOnlyKeys, &words.TitleKeys, &words.CitedIssues, &words.BranchKeys, &words.CommitKeys, &words.BodyTrailerKeys, &words.CommitTrailerKeys} {
		if *list == nil {
			*list = []string{}
		}
	}
	inputs, err := json.Marshal(words)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `select public.fill_pull_request_item_claims($1, $2)`, repo, number); err != nil {
		t.Fatalf("settle the item of %s#%d: %v", repo, number, err)
	}
	if _, err := pool.Exec(t.Context(), `
		update public.pull_request_items i
		set own_inputs = jsonb_build_object('version', $3::integer, 'head_sha', h.head_sha, 'base_ref', h.base_ref, 'head_ref', h.head_ref,
				'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'url', 'https://github.com/' || $1::text || '/pull/' || $2::integer, 'inputs', $4::jsonb),
			own_issue_keys = '{}', own_cited_issues = '{}', own_claims_unread = false, own_words_unread = false
		from (values (1)) item left join public.pull_request_heads h on lower(h.repo) = lower($1) and h.number = $2
		where i.repo = regexp_replace(lower($1), '\\.git$', '') and i.number = $2`, repo, number, attributiontext.Version, inputs); err != nil {
		t.Fatalf("store the words of %s#%d: %v", repo, number, err)
	}
	if _, err := pool.Exec(t.Context(), `select public.refresh_pull_request_item_claims(regexp_replace(lower($1), '\\.git$', ''), $2)`, repo, number); err != nil {
		t.Fatalf("refresh the claims of %s#%d: %v", repo, number, err)
	}
	var unread bool
	if err := pool.QueryRow(t.Context(), `select item_words_unread from public.pull_request_items
		where repo = regexp_replace(lower($1), '\\.git$', '') and number = $2`, repo, number).Scan(&unread); err != nil || unread {
		t.Fatalf("the words of %s#%d are still unread: %t, %v", repo, number, unread, err)
	}
}
''')
ed('store/storetest/request_calls.go',("a stored item with a mark, a head, a delivery, a link and","a stored item with a mark, a head, a link and"),
('''	`insert into public.delivery_pull_requests (repo, number, title, url, author, issue_key)
		values ('acme/catalogue', 2, 'catalogue', 'https://github.com/acme/catalogue/pull/2', 'a', 'CAT-1')`,
''',''))
# --- helpers
A=D+'attribution_item_protection_test.go'
cut(A,"// storeDeliveryRow stores a row that a server","func (r *itemProtectionRig) admits(",'''// keptWords is what the item of a pull request keeps of words that Dispatch did not read whole: the keys that they name and
// the addresses that they cite. Where unread is set, nobody knows whether they name more.
type keptWords struct {
	keys, cited []string
	unread      bool
}

func keepWords(t *testing.T, q claimMarkWriter, repo string, number int, words keptWords) {
	t.Helper()
	claimMarkExec(t, q, `select maintain_pull_request_item_claims(jsonb_build_array(jsonb_build_object(
		'repo', regexp_replace(lower($1::text), '\\.git$', ''), 'number', $2::integer, 'head_sha', '', 'own_issue_keys', $3::text[],
		'own_cited_issues', $4::text[], 'own_unread', $5::boolean, 'own_words_unread', true)), true)`,
		repo, number, nonNil(words.keys), nonNil(words.cited), words.unread)
}

func (r *itemProtectionRig) keepSettledWords(t *testing.T, number int, words keptWords) {
	t.Helper()
	keepWords(t, r.pool, gadgetsRepo, number, words)
	r.settle(t)
}

func wordsOfFirstSource(number int, pull firstSourcePull) AttributionInputs {
	return attributionInputsFrom(attributionFacts{
		Repo: gadgetsRepo, URL: firstSourceURL(number), Title: pull.title, Body: pull.body, HeadRef: pull.branch, CommitMessages: pull.commits,
	})
}

func keptOf(words AttributionInputs) keptWords {
	return keptWords{keys: slices.Concat(words.BranchKeys, words.wordKeys()), cited: words.CitedIssues}
}

func itemWordsOf(words AttributionInputs) storetest.ItemWords {
	return storetest.ItemWords{
		TitleOnlyKeys: words.TitleOnlyKeys, TitleKeys: words.TitleKeys, CitedIssues: words.CitedIssues, BranchKeys: words.BranchKeys,
		CommitKeys: words.CommitKeys, BodyTrailerKeys: words.BodyTrailerKeys, CommitTrailerKeys: words.CommitTrailerKeys,
	}
}

''')
ed(A,('	const otherRepo, forkRepo = "acme/other-repo", "fork/gadgets"\n','	const otherRepo = "acme/other-repo"\n'),
('''		pull       firstSourcePull
		headRepo   string
		credit     *string
		targets    []string
		readable   bool
		ownClaimed bool
''','''		pull       firstSourcePull
		targets    []string
		readable   bool
		ownClaimed bool
'''),
('''body: "Follows up HIDE-1."}, headRepo: gadgetsRepo,
			credit: &rig.own, targets:''','''body: "Follows up HIDE-1."},
			targets:'''),
('''body: "Coordinates with XREPO-1."}, headRepo: gadgetsRepo,
			credit: &rig.own, targets:''','''body: "Coordinates with XREPO-1."},
			targets:'''),
('''			name: "fork pull request names hidden issue in body", number: 743,
			pull: firstSourcePull{branch: "work", body: "Fixes HIDE-1."}, headRepo: forkRepo,
			credit: nil, targets:''','''			name: "only the body names the hidden issue", number: 743,
			pull:    firstSourcePull{branch: "work", body: "Fixes HIDE-1."},
			targets:'''),
('''body: "Mentions NOPE-998."}, headRepo: gadgetsRepo,
			credit: nil, targets:''','''body: "Mentions NOPE-998."},
			targets:'''),
('''			inputs := attributionInputsFrom(attributionFacts{
				Repo: gadgetsRepo, Title: tc.pull.title, Body: tc.pull.body, HeadRef: tc.pull.branch, CommitMessages: tc.pull.commits,
			})
			inputs.HeadRepo = new(tc.headRepo)
			storeDeliveryRow(t, rig.pool, tc.number, tc.pull.title, tc.credit, &inputs)
			storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, tc.number)
''','''			storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, tc.number, itemWordsOf(wordsOfFirstSource(tc.number, tc.pull)))
'''))
# --- item_admission
ed(D+'item_admission_test.go',
("func seedAdmissionItems(","var admissionItemsRead = []int{901, 902, 906, 907}\n\nfunc seedAdmissionItems("),
("	for _, number := range []int{901, 902, 906, 907} {","	for _, number := range admissionItemsRead {"),
("		storeFirstSourceDelivery(t, rig.pool, number, pull, &rig.own)\n",""),
("		rig.link(t, rig.own, firstSourceURL(number))\n	}\n	storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, 901, 902, 906, 907)\n","		rig.link(t, rig.own, firstSourceURL(number))\n		storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, number, itemWordsOf(wordsOfFirstSource(number, pull)))\n	}\n"))
L=D+'item_admission_list_test.go'
cut(L,"func (r *itemProtectionRig) admittedNumbers(","func (r *itemProtectionRig) admittedOf(")
s=rd(L); s=re.sub(r'rig\.admittedNumbers\(t, ([a-z.]+)\)',r'rig.admittedOf(\1, admissionItemsRead)',s); wr(L,s)
# --- item_protection
P=D+'item_protection_test.go'
ed(P,("func TestANullAttributionDeliveryKeepsRetainedOwnClaimsInReaderDecisions(","func TestWordsThatNameNobodyKeepTheRetainedClaimsInReaderDecisions("),
('''		`insert into delivery_pull_requests (repo, number, title, url, author,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
			select 'acme/gadgets', n, 'Unattributed work', 'https://github.com/acme/gadgets/pull/' || n, 'octocat',
				'{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], 'acme/gadgets'
			from unnest(array[893, 895]) n`,
		`insert into delivery_pull_requests (repo, number, title, url, author)
			values ('acme/gadgets', 894, 'Unread unattributed work', 'https://github.com/acme/gadgets/pull/894', 'octocat')`,
''',''),
("	storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, 895)\n","	keepWords(t, rig.pool, gadgetsRepo, 893, keptWords{})\n	keepWords(t, rig.pool, gadgetsRepo, 894, keptWords{unread: true})\n	storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, 895, storetest.ItemWords{})\n"),
('{"retained own without a delivery", 892,','{"retained own alone", 892,'),
('{"retained own with complete null attribution", 893,','{"retained own beside words that name nobody", 893,'),
('{"retained own with unread null attribution", 894,','{"retained own beside unread words", 894,'),
("func TestDeletingADeliveryKeepsTheClaimsOfItsWords(","func TestAnItemKeepsTheClaimsOfItsWordsUntilAWholeRead("),
('''			var issue *string
			if tc.issue != "" {
				issue = &tc.issue
			}
			pull := firstSourcePull{title: "Work", branch: tc.branch, body: tc.body, commits: []string{"feat: work"}, merged: true}
			if tc.read {
				storeFirstSourceDelivery(t, rig.pool, unreadRemovalNumber, pull, issue)
			} else {
				storeDeliveryRow(t, rig.pool, unreadRemovalNumber, pull.title, issue, nil)
			}
			if tc.readByDispatch {
				storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, unreadRemovalNumber)
			}
			rig.requireHidden(t, "while only the delivery row holds the item", tc.hidden)
			claimMarkExec(t, rig.pool, `delete from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, unreadRemovalNumber)
			rig.requireHidden(t, "with the delivery row deleted before drain", tc.hidden)
			rig.drain(t)
			rig.requireHidden(t, "with the delivery row deleted after drain", tc.hidden)
			if tc.presentPull != nil {
				rig.requireUnread(t, "after cited-issue delivery deletion", true)
				reconcile := rig.serve(t, tc.presentPull, nil)
				if err := rig.read(reconcile); err != nil {
					t.Fatalf("complete present-word read after cited-issue deletion: %v", err)
				}
''','''			words := wordsOfFirstSource(unreadRemovalNumber, firstSourcePull{title: "Work", branch: tc.branch, body: tc.body, commits: []string{"feat: work"}})
			if tc.readByDispatch {
				storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, unreadRemovalNumber, itemWordsOf(words))
			} else {
				kept := keptOf(words)
				kept.unread = tc.unread
				keepWords(t, rig.pool, gadgetsRepo, unreadRemovalNumber, kept)
			}
			rig.requireHidden(t, "before drain", tc.hidden)
			rig.drain(t)
			rig.requireHidden(t, "after drain", tc.hidden)
			if tc.presentPull != nil {
				rig.requireUnread(t, "before the read of a linked citation", true)
				reconcile := rig.serve(t, tc.presentPull, nil)
				if err := rig.read(reconcile); err != nil {
					t.Fatalf("complete present-word read: %v", err)
				}
'''),
('''		name, issue, branch, body string
		read, linkCited           bool
		readByDispatch            bool
		hidden                    bool
		presentPull               *firstSourcePull
		hiddenAfterRead           bool
''','''		name, branch, body string
		unread, linkCited  bool
		readByDispatch     bool
		hidden             bool
		presentPull        *firstSourcePull
		hiddenAfterRead    bool
'''),
('{name: "its branch names a hidden issue", issue: hiddenIssue, branch: "legion/HIDE-1", read: true, hidden: true},','{name: "its branch names a hidden issue", branch: "legion/HIDE-1", hidden: true},'),
('{name: "its words are unread", issue: "GDGT-501", branch: "work", hidden: true},','{name: "its words are unread", branch: "legion/GDGT-501", unread: true, hidden: true},'),
('{name: "its read words name nobody", branch: "work", read: true, readByDispatch: true},','{name: "its read words name nobody", branch: "work", readByDispatch: true},'),
('''			branch: "work", body: "Fixes " + citedGitHubIssue, read: true, linkCited: true, hidden: true,
''','''			branch: "work", body: "Fixes " + citedGitHubIssue, linkCited: true, hidden: true,
'''),
('''			name:  "its read words cite a hidden-linked GitHub issue beside a visible own-word pick",
			issue: "GDGT-501", branch: "legion/GDGT-501", body: "Fixes " + citedGitHubIssue, read: true, linkCited: true, hidden: true,
''','''			name:   "its read words cite a hidden-linked GitHub issue beside a visible own-word pick",
			branch: "legion/GDGT-501", body: "Fixes " + citedGitHubIssue, linkCited: true, hidden: true,
'''),
('''				+ (select count(*) from pull_request_items where repo = $1 and number = $2)
				+ (select count(*) from delivery_pull_requests where repo = $1 and number = $2)`,
''','''				+ (select count(*) from pull_request_items where repo = $1 and number = $2)`,
'''),
('''		`insert into delivery_pull_requests (repo, number, title, url, author, issue_key,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		 values ('acme/public-only', 953, 'Own claimed read', 'https://github.com/acme/public-only/pull/953', 'octocat', 'PUB-1',
			'{}', '{}', array['PUB-1'], '{}', '{}', '{}', '{}', 'acme/public-only')`,
''',''),
('	storetest.StoreWholeRead(t, database.Pool, "acme/public-only", 953)\n','	storetest.StoreWholeRead(t, database.Pool, "acme/public-only", 953, storetest.ItemWords{BranchKeys: []string{"PUB-1"}})\n'),
('''		`insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		values
			('acme/shared', 961, 'Work', 'https://github.com/acme/shared/pull/961', 'octocat', now(), 'PUB-1', '{}', '{}', '{PUB-1}', '{}', '{}', '{}', '{}', 'acme/shared'),
			('acme/shared', 962, 'Work', 'https://github.com/acme/shared/pull/962', 'octocat', now(), 'HIDE-1', '{}', '{}', '{HIDE-1}', '{}', '{}', '{}', '{}', 'acme/shared')`,
	} {
		exec(statement)
	}
''','''	} {
		exec(statement)
	}
	named := map[int][]string{961: {"PUB-1"}, 962: {"HIDE-1"}}
	for number, keys := range named {
		keepWords(t, database.Pool, repo, number, keptWords{keys: keys})
	}
'''),
('{"with a delivery row, of an issue the outsider sees", 961,','{"that names an issue the outsider sees", 961,'),
('{"with a delivery row, of a hidden issue", 962,','{"that names a hidden issue", 962,'),
('{"read by Dispatch", true, func() { storetest.StoreWholeRead(t, database.Pool, repo, 961, 962) }},','''{"read by Dispatch", true, func() {
			for number, keys := range named {
				storetest.StoreWholeRead(t, database.Pool, repo, number, storetest.ItemWords{BranchKeys: keys})
			}
		}},'''),
('''	for _, pull := range []struct {
		repo   string
		number int
		issue  string
		read   bool
	}{
		{"acme/old", 7, "PUB-1", true},''','''	pulls := []struct {
		repo   string
		number int
		issue  string
		read   bool
	}{
		{"acme/old", 7, "PUB-1", true},'''),
('''		{"acme/opened", 14, "", false},
	} {
		sha, url''','''		{"acme/opened", 14, "", false},
	}
	for _, pull := range pulls {
		sha, url'''),
('''		if pull.read {
			exec(fmt.Sprintf(`insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key,
				attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
				attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
				values ('%s', %d, 'Work', '%s', 'octocat', now(), '%s', '{}', '{}', '{%[4]s}', '{}', '{}', '{}', '{}', '%[1]s')`,
				pull.repo, pull.number, url, pull.issue))
		}
''',''),
('''	for repo, numbers := range map[string][]int{"acme/old": {7, 8}, "acme/new": {11}, "acme/reused": {7}, "acme/was": {7}, "acme/opened": {7, 12}} {
		storetest.StoreWholeRead(t, database.Pool, repo, numbers...)
	}
''','''	for _, pull := range pulls {
		if pull.read {
			storetest.StoreWholeRead(t, database.Pool, pull.repo, pull.number, storetest.ItemWords{BranchKeys: []string{pull.issue}})
		}
	}
'''))

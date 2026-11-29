package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// mergedPullBody is GitHub's answer for pull request number of repo, merged at head sha, with
// that title and body and a branch that names no issue.
func mergedPullBody(repo string, number int, sha, title, body string) string {
	return fmt.Sprintf(`{"number":%d,"title":%q,"body":%q,"html_url":"https://github.com/%s/pull/%d",
		"state":"closed","merged":true,"merged_at":"2026-11-05T07:15:08Z","updated_at":"2026-11-05T07:15:08Z",
		"head":{"ref":"feature/no-key","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}`,
		number, title, body, repo, number, sha, repo)
}

// mergedPullAt is GitHub's answer for a commit that is the head of one merged pull request with
// that title and body, in whichever repository was asked about.
func mergedPullAt(number int, title, body string) func(repo, sha string) string {
	return func(repo, sha string) string { return "[" + mergedPullBody(repo, number, sha, title, body) + "]" }
}

// linkGitHubIssue replaces the external links of key with one link to the GitHub issue url, the
// kind an import records (githubIssueLink). linkPullRequests (results_linked_test.go) is the same
// write for a pull request's URL, which takes the default kind.
func linkGitHubIssue(t *testing.T, handler http.Handler, key, url string) {
	t.Helper()
	patchLinks(t, handler, key, []map[string]string{{"url": url, "kind": "github_issue"}})
}

// clearExternalLinks takes every external link off key.
func clearExternalLinks(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	patchLinks(t, handler, key, []map[string]string{})
}

// patchLinks replaces the external links of key with links.
func patchLinks(t *testing.T, handler http.Handler, key string, links []map[string]string) {
	t.Helper()
	patchIssue(t, handler, key, map[string]any{"external_links": links})
}

// patchIssue sends one PATCH of an issue and fails the test unless it answers 200. The link
// writes go through patchLinks, linkGitHubIssue and clearExternalLinks; this one is for the
// other fields a tie's set-up writes.
func patchIssue(t *testing.T, handler http.Handler, key string, body map[string]any) {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice"); response.Code != http.StatusOK {
		t.Fatalf("patch %s with %v: status=%d body=%s", key, body, response.Code, response.Body.String())
	}
}

// A tie to the check's issue made after its pull request merged, where the result was recorded
// while its record stored no row for the commit: the merged row is stored by the writer of a read
// of GitHub, with the texts of GitHub's answer. At the results read the statement gives the tie
// from those stored facts, so the result stands at the merged head. The read is held off by an
// answered claim of the commit (holdReadOff), so it asks GitHub nothing and the stored facts
// answer alone. No pass reads a merged row again while its texts are current and its messages
// are read, and the statement needs no read. Four ties no event carries:
//
//   - a link of the check's issue to a GitHub issue the pull request's body cites;
//   - a parent, with the pull request's repository, given to the issue the title names;
//   - the pull request's repository made the default of the issue's project;
//   - a cited GitHub issue's link moved from the row's issue to the check's issue.
func TestATieMadeAfterAMergeIsFollowedAtTheResultsRead(t *testing.T) {
	t.Parallel()
	for _, kase := range []struct {
		name string
		// setUp makes the issues and answers the check's issue, the issue the merged row is
		// stored under ("" for none) and GitHub's title and body; tie makes the tie.
		setUp func(t *testing.T, handler http.Handler) (check, stored, title, body string)
		tie   func(t *testing.T, handler http.Handler, check, stored string)
	}{
		{
			name: "a_link_to_a_github_issue_its_body_cites",
			setUp: func(t *testing.T, handler http.Handler) (string, string, string, string) {
				return issueInRepository(t, handler, "RMTA", "acme/widgets", "Cited").Key, "", "A change", "Fixes #81."
			},
			tie: func(t *testing.T, handler http.Handler, check, _ string) {
				linkGitHubIssue(t, handler, check, "https://github.com/acme/widgets/issues/81")
			},
		},
		{
			// The parent names acme/widgets as its own repository, so the child, which names
			// none, resolves through it to the pull request's repository once it is the
			// parent's child.
			name: "a_parent_with_the_repository_of_the_pull_request",
			setUp: func(t *testing.T, handler http.Handler) (string, string, string, string) {
				child := issueInRepository(t, handler, "RMTB", "acme/gadgets", "Child")
				created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": "RMTB", "title": "Parent", "spec": "A spec\n", "repo": "acme/widgets"}, "alice")
				if created.Code != http.StatusCreated {
					t.Fatalf("create the parent: status=%d body=%s", created.Code, created.Body.String())
				}
				return child.Key, "", child.Key + " the work", ""
			},
			tie: func(t *testing.T, handler http.Handler, check, _ string) {
				patchIssue(t, handler, check, map[string]any{"parent": "RMTB-2"})
			},
		},
		{
			name: "the_repository_of_the_pull_request_made_the_projects_default",
			setUp: func(t *testing.T, handler http.Handler) (string, string, string, string) {
				issue := issueInRepository(t, handler, "RMTC", "acme/gadgets", "Mapped")
				return issue.Key, "", issue.Key + " the work", ""
			},
			tie: func(t *testing.T, handler http.Handler, _, _ string) {
				setDefaultRepository(t, handler, "RMTC", "acme/widgets")
			},
		},
		{
			name: "a_cited_github_issues_link_moved_from_the_rows_issue",
			setUp: func(t *testing.T, handler http.Handler) (string, string, string, string) {
				first := issueInRepository(t, handler, "RMTD", "acme/widgets", "First")
				second := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": "RMTD", "title": "Second", "spec": "A spec\n"}, "alice"))
				linkGitHubIssue(t, handler, first.Key, "https://github.com/acme/widgets/issues/82")
				return second.Key, first.Key, "A change", "Fixes #82."
			},
			tie: func(t *testing.T, handler http.Handler, check, stored string) {
				clearExternalLinks(t, handler, stored)
				linkGitHubIssue(t, handler, check, "https://github.com/acme/widgets/issues/82")
			},
		},
	} {
		t.Run(kase.name, func(t *testing.T) {
			handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
			check, stored, title, body := kase.setUp(t, handler)
			uploadDocument(t, handler, "/api/v1/issues/"+check, "verification.md", twoChecks)
			// GitHub names no pull request for the commit at the record, so the record stores no
			// row for it.
			recorded := decodeBody[recordedResult](t, recordResult(t, handler, check, resultBody("k1", "pass", headCommit, nil)))
			// The pull request merges at that commit, and a read of GitHub stores its row and the
			// texts GitHub answered. The row of the fourth case stores the issue an older rule gave
			// it, which no reader answers for a row with texts.
			storeMergedRowWithTexts(t, served.deps.Attributor, database, 81, title, body, stored)
			kase.tie(t, handler, check, stored)
			fake.answers(mergedPullAt(81, title, body))
			holdReadOff(t, served, "acme/widgets", headCommit)
			spent := fake.asks("acme/widgets")

			read := readResults(t, handler, check)
			asked := fake.asks("acme/widgets") - spent
			t.Logf("tie=%s asks=%d compared_with=%+v", kase.name, asked, checkOf(t, read, "k1").ComparedWith)
			standsAt(t, read, "k1", recorded.Result.ID,
				"a result at the merged head of a pull request tied to the check's issue after its merge", model.CommitAtBasis, false)
			if asked != 0 {
				t.Errorf("the read asked GitHub %d times, want none: the row has its texts, so the statement gives the tie", asked)
			}
		})
	}
}

// storeMergedRowWithTexts stores acme/widgets#number merged at headCommit, with title and body,
// through the writer of a read of GitHub, with the texts that GitHub answered: its branch names
// no issue, and its commit messages are read and empty. stored is the issue the row stores, ""
// for none, which one update writes, as a row of an older release holds it. attributor is the
// server's (Deps.Attributor).
func storeMergedRowWithTexts(t *testing.T, attributor *delivery.Attributor, database *store.Store, number int, title, body, stored string) {
	t.Helper()
	if err := attributor.UpsertPullRequestHead(context.Background(), database.Pool, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: headCommit, HeadRef: "feature/no-key", BaseRef: "main",
		State: "merged", Title: title, URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		Texts: &delivery.PullRequestTexts{HeadRepo: "acme/widgets", BaseRef: "main", Title: title, Body: body,
			CommitMessages: []string{}, MessagesRead: true},
	}); err != nil {
		t.Fatalf("store the merged row of #%d with its texts: %v", number, err)
	}
	if stored == "" {
		return
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update pull_request_heads set issue_key = $2, attribution_source = 'github_issue_link' where repo = 'acme/widgets' and number = $1
	`, number, stored); err != nil {
		t.Fatalf("store the issue of #%d as an older rule gave it: %v", number, err)
	}
}

// A result whose commit heads a merged pull request beside an open pull request of the same head
// commit compares at the first read (B1 of review 5, in this build's form). The merged #81 is
// stored through the writer of a read of GitHub, with the texts of GitHub's answer (body "Fixes
// #81."). In the second subtest an open #91 of another pull request heads the same commit, stored
// by SQL. The check's issue then links GitHub issue #81. The result stands at its basis at the
// first read, in both subtests. The read is held off by a claim of the commit, so it asks GitHub
// nothing and the stored rows answer alone.
func TestAMergedHeadBesideAnOpenRowOfTheSameCommitComparesAtTheFirstRead(t *testing.T) {
	t.Parallel()
	for _, withOpen := range []bool{false, true} {
		name := map[bool]string{false: "the_merged_row_alone", true: "with_an_open_row_of_another_pull_request_at_the_commit"}[withOpen]
		t.Run(name, func(t *testing.T) {
			handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
			check := issueInRepository(t, handler, "RVFA", "acme/widgets", "Cited").Key
			uploadDocument(t, handler, "/api/v1/issues/"+check, "verification.md", twoChecks)
			recorded := decodeBody[recordedResult](t, recordResult(t, handler, check, resultBody("k1", "pass", headCommit, nil)))
			storeMergedRowWithTexts(t, served.deps.Attributor, database, 81, "A change", "Fixes #81.", "")
			if withOpen {
				if _, err := database.Pool.Exec(context.Background(), `
					insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, url, event_at, checked_at)
					values ('acme/widgets', 91, $1, 'feature/no-key', 'release', 'open', 'https://github.com/acme/widgets/pull/91', now(), now())
				`, headCommit); err != nil {
					t.Fatalf("store the open row of #91: %v", err)
				}
			}
			linkGitHubIssue(t, handler, check, "https://github.com/acme/widgets/issues/81")
			fake.answers(func(repo, sha string) string {
				pulls := mergedPullBody(repo, 81, sha, "A change", "Fixes #81.")
				if withOpen {
					pulls += "," + fmt.Sprintf(`{"number":91,"title":"A backport","body":"","html_url":"https://github.com/%s/pull/91",
						"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
						"head":{"ref":"feature/no-key","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"release"}}`, repo, sha, repo)
				}
				return "[" + pulls + "]"
			})
			holdReadOff(t, served, "acme/widgets", headCommit)
			spent := fake.asks("acme/widgets")
			first := readResults(t, handler, check)
			asked := fake.asks("acme/widgets") - spent
			t.Logf("case=%s asks=%d compared_with=%+v", name, asked, checkOf(t, first, "k1").ComparedWith)
			standsAt(t, first, "k1", recorded.Result.ID, "the first read after the tie", model.CommitAtBasis, false)
			if asked != 0 {
				t.Errorf("the first read asked GitHub %d times, want none", asked)
			}
		})
	}
}

// What the read-through costs for a child's merged head on its parent's tab: one GitHub call a
// span. The child's merged pull request has no stored row, so the first read of the parent's
// results reads the commit through, and stores the merged row that GitHub names, credited to the
// child. The claim holds each later read off within the span (delivery.CommitPullReadStaleAfter),
// though the merged row heads the commit. Three reads in a row ask GitHub once.
func TestAChildsMergedHeadOnTheParentsTabIsReadThroughOnceAWindow(t *testing.T) {
	t.Parallel()
	handler, _, served, fake := readThroughGitHub(t, "acme/widgets")
	parent := issueInRepository(t, handler, "RMTE", "acme/widgets", "Parent")
	uploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", siblingChecks)
	child := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RMTE", "title": "Child", "parent": parent.Key, "force": true}, "alice"))
	recorded := decodeBody[recordedResult](t, recordResult(t, handler, child.Key, resultBody("k1", "pass", headCommit, nil)))
	fake.answers(mergedPullAt(98, child.Key+" the work", ""))
	rewindCommitPullReads(t, served)
	spent := fake.asks("acme/widgets")

	for read := 1; read <= 3; read++ {
		standsAt(t, readResults(t, handler, parent.Key), "k1", recorded.Result.ID,
			fmt.Sprintf("read %d of the child's result at the child's merged head", read), model.CommitOtherCommit, false)
	}
	if asked := fake.asks("acme/widgets") - spent; asked != 1 {
		t.Fatalf("three reads of the parent's results asked GitHub %d times for the child's merged head, want 1", asked)
	}
}

// What the read spends on a result at a commit that heads a merged row credited to the check's
// own issue: one GitHub call a span. The row is a basis of the check, so the result stands at it,
// and the read reads the commit through all the same, since GitHub can name a second pull request
// at that head (R6 of the results lookup). Two reads in a row ask once: the claim bounds them.
func TestAMergedHeadOfTheChecksOwnIssueIsReadThroughOnceAWindow(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
	issue := issueInRepository(t, handler, "RMTF", "acme/widgets", "Own")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	writeHead(t, database, "acme/widgets", 83, headCommit, "merged", issue.Key)
	// GitHub's answer below is older than this row. Over a row that no read of GitHub wrote, that
	// answer owes a read (pull_request_heads_older_read), and a head owed a read is no basis. So
	// the row holds the time of a read of GitHub, as a read of this build leaves it.
	if _, err := database.Pool.Exec(context.Background(), `
		update pull_request_heads set github_read_at = now() where repo = 'acme/widgets' and number = 83
	`); err != nil {
		t.Fatalf("mark #83 read by GitHub: %v", err)
	}
	recorded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	fake.answers(mergedPullAt(83, issue.Key+" the work", ""))
	rewindCommitPullReads(t, served)
	spent := fake.asks("acme/widgets")

	for _, read := range []string{"first", "second"} {
		standsAt(t, readResults(t, handler, issue.Key), "k1", recorded.Result.ID,
			"the "+read+" read of a result at the merged head of the check's own pull request", model.CommitAtBasis, false)
	}
	if asked := fake.asks("acme/widgets") - spent; asked != 1 {
		t.Fatalf("two reads asked GitHub %d times for a commit a merged row of the check's own issue heads, want 1", asked)
	}
}

// onePass runs one head pass of the reconcile over database, as each reconcile pass runs it
// (delivery.Reconcile.HeadPass). It holds the owed reads, the open rows, the facts line, the write
// of each answer to its stored rows, and the events of each move. It reads GitHub through
// served's client and attributes with served's Attributor, so it reads by the rename pairs the
// server was built with.
func onePass(t *testing.T, database *store.Store, served *server) {
	t.Helper()
	if err := delivery.NewReconcile(database.Pool, served.deps.GitHub, served.deps.Events, served.deps.Attributor).HeadPass(context.Background()); err != nil {
		t.Fatalf("one head pass: %v", err)
	}
}

// writeReadMergedRow stores the row that a read of the release before leaves for pull request
// number of repo, merged at sha. The row holds its URL, the issue issueKey ("" for none), and
// checked_at now. It stores no texts, because that release stores none. So the statement answers
// the stored issue until the facts line of a pass reads the row from GitHub. Its event_at is
// GitHub's update time as that older read answered it, before the time of the fake's answer
// (mergedPull): a later time on a row that no read of this build wrote would make the pass's own
// write owe one more read (pull_request_heads_older_read), and the head is not read while a read
// is owed.
func writeReadMergedRow(t *testing.T, database *store.Store, repo string, number int, sha, issueKey string) {
	t.Helper()
	var attributed *string
	if issueKey != "" {
		attributed = &issueKey
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, url, event_at, checked_at)
		values ($1, $2, $3, 'feature/no-key', 'main', 'merged', $4, $5, '2026-11-05T07:00:00Z', now())
	`, repo, number, sha, attributed, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)); err != nil {
		t.Fatalf("store the merged row of %s#%d: %v", repo, number, err)
	}
}

// comparedWithPull reports whether a check compares with the head of pull request number.
func comparedWithPull(t *testing.T, read issueResults, blockID string, number int) bool {
	t.Helper()
	for _, basis := range checkOf(t, read, blockID).ComparedWith {
		if basis.PullRequest != nil && *basis.PullRequest == number {
			return true
		}
	}
	return false
}

// A PATCH links an issue to a merged pull request, or unlinks it. The next head pass of the
// reconcile follows it, with no event of the pull request and no result at its head. The PATCH
// asks GitHub nothing. The merged row has no texts, as a row of the release before has none, so
// the statement answers the row's stored issue. Between the PATCH and the pass, the results route
// thus compares the issue's checks with the row as it was. The pass reads the row's facts in its
// facts line, with the batched query. The check then compares with the links as they stand. The
// test fails where the head pass does not read a merged row with no texts. A link to a URL that
// is no pull request's, and one to a pull request with no stored row, store no row. The results
// read reads GitHub for a result at the head of the second, as at main.
func TestALinkWrittenToAMergedPullRequestIsFollowedByTheNextPass(t *testing.T) {
	t.Parallel()
	t.Run("a_link_added", func(t *testing.T) {
		handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
		issue := issueInRepository(t, handler, "RMTG", "acme/widgets", "Linked after the merge")
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
		writeReadMergedRow(t, database, "acme/widgets", 84, headCommit, "")
		fake.pullAnswers(func(repo, number string) string {
			if repo != "acme/widgets" || number != "84" {
				return ""
			}
			return mergedPullBody(repo, 84, headCommit, "A change", "")
		})
		spent := fake.asks("acme/widgets")
		linkPullRequests(t, handler, issue.Key, "https://github.com/acme/widgets/pull/84")
		patchAsks := fake.asks("acme/widgets") - spent
		between := comparedWithPull(t, readResults(t, handler, issue.Key), "k1", 84)
		queried := fake.factsQueries()
		onePass(t, database, served)
		after := comparedWithPull(t, readResults(t, handler, issue.Key), "k1", 84)
		t.Logf("compared_between=%v compared_after_one_pass=%v patch_asks=%d pass_facts_queries=%d", between, after, patchAsks, fake.factsQueries()-queried)
		if between {
			t.Errorf("between the PATCH and the pass the check compares with #84, want the row as it was")
		}
		if !after {
			t.Errorf("after one pass the check does not compare with #84, which the issue links")
		}
	})
	t.Run("a_link_removed", func(t *testing.T) {
		handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
		issue := issueInRepository(t, handler, "RMTH", "acme/widgets", "Unlinked after the merge")
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
		linkPullRequests(t, handler, issue.Key, "https://github.com/acme/widgets/pull/85")
		writeReadMergedRow(t, database, "acme/widgets", 85, headCommit, issue.Key)
		fake.pullAnswers(func(repo, number string) string {
			if repo != "acme/widgets" || number != "85" {
				return ""
			}
			return mergedPullBody(repo, 85, headCommit, "A change", "")
		})
		clearExternalLinks(t, handler, issue.Key)
		queried := fake.factsQueries()
		onePass(t, database, served)
		after := comparedWithPull(t, readResults(t, handler, issue.Key), "k1", 85)
		t.Logf("compared_after_one_pass=%v pass_facts_queries=%d", after, fake.factsQueries()-queried)
		if after {
			t.Errorf("after one pass the check still compares with #85, which the issue no longer links")
		}
	})
	t.Run("a_link_to_no_pull_request_and_one_to_a_pull_request_with_no_row", func(t *testing.T) {
		handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
		issue := issueInRepository(t, handler, "RMTI", "acme/widgets", "Links that store no row")
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
		writeReadMergedRow(t, database, "acme/widgets", 86, newHeadCommit, "")
		patchLinks(t, handler, issue.Key, []map[string]string{
			{"url": "https://example.com/a-design-note"}, {"url": "https://github.com/acme/widgets/pull/87"},
		})
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from pull_request_heads`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 1 {
			t.Errorf("after the PATCH %d rows are stored, want the one row of #86", rows)
		}
		// #87 has no row, so a result at its head is read through, as at main.
		recorded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
		fake.answers(func(repo, sha string) string {
			return "[" + fmt.Sprintf(`{"number":87,"title":"A change","body":"","html_url":"https://github.com/%s/pull/87",
				"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
				"head":{"ref":"feature/no-key","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}`, repo, sha, repo) + "]"
		})
		rewindCommitPullReads(t, served)
		spent := fake.asks("acme/widgets")
		standsAt(t, readResults(t, handler, issue.Key), "k1", recorded.Result.ID,
			"a result at the head of a linked pull request Dispatch stored no row for", model.CommitAtBasis, false)
		if asked := fake.asks("acme/widgets") - spent; asked != 1 {
			t.Errorf("the read asked GitHub %d times for the commit of the linked pull request with no row, want 1", asked)
		}
	})
}

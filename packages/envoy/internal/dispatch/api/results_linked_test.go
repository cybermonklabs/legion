package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func linkPullRequests(t *testing.T, handler http.Handler, issue string, urls ...string) {
	t.Helper()
	links := make([]map[string]string, 0, len(urls))
	for _, url := range urls {
		links = append(links, map[string]string{"url": url})
	}
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"external_links": links}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("link %s to %v: status=%d body=%s", issue, urls, response.Code, response.Body.String())
	}
}

func storedCommitRepo(t *testing.T, database *store.Store, result displaymodel.CheckResult) *string {
	t.Helper()
	var repo *string
	if err := database.Pool.QueryRow(context.Background(),
		`select commit_repo from check_results where id = $1::uuid`, result.ID).Scan(&repo); err != nil {
		t.Fatalf("read the repository stored with result %s: %v", result.ID, err)
	}
	return repo
}

func recordStored(t *testing.T, handler http.Handler, issue, check, commit string) displaymodel.CheckResult {
	t.Helper()
	recorded := recordResult(t, handler, issue, resultBody(check, "pass", commit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("a result of %s at %s: status=%d body=%s", check, commit, recorded.Code, recorded.Body.String())
	}
	return decodeBody[recordedResult](t, recorded).Result
}

func TestAFailedReadOfTheIssuesOwnRepositoryStillReadsTheLinks(t *testing.T) {
	t.Parallel()
	const (
		toolsMerge   = "9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a"
		unheldCommit = "9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b"
	)
	linked := &linkedGitHub{
		held:  map[string][]string{"acme/tools": {toolsMerge}},
		pulls: map[string]string{"acme/tools#9": "merged"},
		merged: map[string]linkedMerge{"acme/tools#9": {title: "The linked work", headRef: "work", headSHA: headCommit,
			base: "main", mergeCommit: toolsMerge, mergedAt: "2026-11-20T12:00:00Z"}},
		branches: map[string][]string{"acme/tools:main": {toolsMerge}},
		failing:  []string{"acme/widgets"},
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELF", "acme/widgets", "Own repository unread").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", afterMergeAndDefaultChecks)
	linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/9")
	writeHeadOnBase(t, database, "acme/tools", 9, headCommit, "merged", "", "main")

	_, toolsAsksBefore := linked.counts("acme/tools")
	_, widgetsAsksBefore := linked.counts("acme/widgets")
	atLinked := recordStored(t, handler, issue, "k4", toolsMerge)
	if repo := storedCommitRepo(t, database, atLinked); repo == nil || *repo != "acme/tools" {
		t.Fatalf("the result at a commit only acme/tools holds stored commit_repo %v, want acme/tools", repo)
	}
	_, toolsAsks := linked.counts("acme/tools")
	_, widgetsAsks := linked.counts("acme/widgets")
	if toolsAsks-toolsAsksBefore != 1 || widgetsAsks-widgetsAsksBefore != 0 {
		t.Errorf("the record read the commit's pull requests through acme/tools %d times and acme/widgets %d times, want once and never",
			toolsAsks-toolsAsksBefore, widgetsAsks-widgetsAsksBefore)
	}

	unheld := recordStored(t, handler, issue, "k4", unheldCommit)
	if repo := storedCommitRepo(t, database, unheld); repo != nil {
		t.Fatalf("the result at a commit no linked repository holds stored commit_repo %q, want none", *repo)
	}
	_, toolsAsksAfter := linked.counts("acme/tools")
	_, widgetsAsksAfter := linked.counts("acme/widgets")
	if toolsAsksAfter-toolsAsks != 0 || widgetsAsksAfter-widgetsAsks != 1 {
		t.Errorf("the record read the unheld commit's pull requests through acme/tools %d times and acme/widgets %d times, want never and once",
			toolsAsksAfter-toolsAsks, widgetsAsksAfter-widgetsAsks)
	}

	stands := standsAt(t, readResults(t, handler, issue), "k4", atLinked.ID,
		"an after_merge result at the linked merge commit recorded while the issue's own repository could not be read",
		model.CommitAtBasis, false)
	if basis := stands.Basis; basis == nil || basis.Branch != "main" || basis.Repo != "acme/tools" {
		t.Fatalf("that result stands at %+v, want the branch main of acme/tools", basis)
	}
}

func TestSupersessionChecksTheForkWithoutRecheckingAnotherRepositoryAtTheSameCommit(t *testing.T) {
	t.Parallel()
	const own, linked, branch = parityRepo, parityLinkedRepo, "main"
	const check = "k5"
	github := &linkedGitHub{
		held:  map[string][]string{own: {branchNewestC}, linked: {branchNewestC}},
		pulls: map[string]string{own + "#31": "merged", linked + "#9": "merged"},
		merged: map[string]linkedMerge{
			own + "#31": {title: "The fork work", headRef: "work", headSHA: headCommit,
				base: branch, mergeCommit: branchNewestC, mergedAt: "2026-11-20T12:00:00Z"},
			linked + "#9": {title: "The linked work", headRef: "work", headSHA: newHeadCommit,
				base: branch, mergeCommit: branchNewestC, mergedAt: "2026-11-19T12:00:00Z"},
		},
		branches:      map[string][]string{own + ":" + branch: {branchNewestC}, linked + ":" + branch: {branchNewestC}},
		exactBranches: map[string]string{own + ":" + branch: branchNewestC},
	}
	handler, database := linkedRepositoriesGitHub(t, github)
	issue := issueInRepository(t, handler, "SUPL", own, "Recover an observation in the issue's fork").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", afterMergeAndDefaultChecks)
	linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/9")
	writeHeadOnBase(t, database, own, 31, headCommit, "merged", issue, branch)
	writeHeadOnBase(t, database, linked, 9, newHeadCommit, "merged", "", branch)
	storeParityParentHead(t, database, 22415, headCommit, issue, databaseNow(t, database.Pool), own, 4242)

	record := func(verdict string) displaymodel.CheckResult {
		t.Helper()
		extra := map[string]any{"run_branch": branch}
		if verdict == "fail" {
			extra["failed"] = 1
		}
		return recordBranchResultAsPerson(t, handler, issue, "bob", resultBody(check, verdict, branchNewestC, extra))
	}
	fail, pass, other := record("fail"), record("pass"), record("pass")
	// Older writers stored the parent on fork results. The linked result is an observation
	// of another repository that independently carries the same commit.
	if _, err := database.Pool.Exec(t.Context(), `
		update check_results set commit_repo = $1 where id in ($2, $3)`, parityParentRepo, fail.ID, pass.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update check_results set commit_repo = $1 where id = $2`, linked, other.ID); err != nil {
		t.Fatal(err)
	}
	assertLinked := func(before string) {
		t.Helper()
		stood := standsAt(t, readResults(t, handler, issue), check, other.ID, before, model.CommitAtBasis, false)
		if stood.Basis == nil || stood.Basis.Repo != linked || stood.Basis.Branch != branch {
			t.Fatalf("%s: linked observation stands at %+v, want %s of %s", before, stood, branch, linked)
		}
	}
	assertLinked("the linked observation before the fork has a supersession")
	annotateTestResult(t, handler, pass.ID, fail.ID)
	assertLinked("the linked observation after the fork has a supersession")
}

func TestABeforeMergeResultAtALinkedCommitIsReadThroughThatRepository(t *testing.T) {
	t.Parallel()
	const pushedCommit = "9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c"
	linked := &linkedGitHub{
		held:  map[string][]string{"acme/widgets": {headCommit}, "acme/tools": {pushedCommit}},
		pulls: map[string]string{"acme/tools#7": "open"},
		heads: map[string]int{},
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELR", "acme/widgets", "Read through the linked repository").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	writeHead(t, database, "acme/widgets", 5, headCommit, "open", issue)

	result := recordStored(t, handler, issue, "k1", pushedCommit)
	if repo := storedCommitRepo(t, database, result); repo == nil || *repo != "acme/tools" {
		t.Fatalf("the result at a commit only acme/tools holds stored commit_repo %v, want acme/tools", repo)
	}

	linked.mu.Lock()
	linked.heads["acme/tools@"+pushedCommit] = 7
	linked.mu.Unlock()
	_, toolsAsksBefore := linked.counts("acme/tools")
	_, widgetsAsksBefore := linked.counts("acme/widgets")

	read := readResults(t, handler, issue)
	stands := standsAt(t, read, "k1", result.ID,
		"a before_merge result at a commit the linked pull request's head reached after the record",
		model.CommitAtBasis, false)
	if basis := stands.Basis; basis == nil || basis.Kind != model.CheckBasisPullRequest || basis.Repo != "acme/tools" ||
		basis.PullRequest == nil || *basis.PullRequest != 7 || basis.Commit != pushedCommit {
		t.Fatalf("that result stands at %+v, want acme/tools#7 at %s", basis, pushedCommit)
	}
	_, toolsAsks := linked.counts("acme/tools")
	_, widgetsAsks := linked.counts("acme/widgets")
	if toolsAsks-toolsAsksBefore != 1 || widgetsAsks-widgetsAsksBefore != 0 {
		t.Errorf("the read read the commit's pull requests through acme/tools %d times and acme/widgets %d times, want once and never",
			toolsAsks-toolsAsksBefore, widgetsAsks-widgetsAsksBefore)
	}
	for _, basis := range checkOf(t, read, "k1").ComparedWith {
		if want := map[int]string{5: "", 7: "acme/tools"}[*basis.PullRequest]; basis.Repo != want {
			t.Errorf("k1 compares with %+v, want #%d to name the repository %q", basis, *basis.PullRequest, want)
		}
	}
}

func TestABeforeMergeResultAtALinkedCommitIsDecidedByThatRepository(t *testing.T) {
	t.Parallel()
	const oldCommit = "9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e"
	linked := &linkedGitHub{
		held:        map[string][]string{"acme/tools": {oldCommit, headCommit}},
		pulls:       map[string]string{"acme/tools#7": "open"},
		heads:       map[string]int{},
		uninstalled: []string{"acme/widgets"},
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELO", "acme/widgets", "Decided by the linked repository").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	writeHead(t, database, "acme/tools", 7, headCommit, "open", "")

	result := recordStored(t, handler, issue, "k1", oldCommit)
	if repo := storedCommitRepo(t, database, result); repo == nil || *repo != "acme/tools" {
		t.Fatalf("the result at a commit only acme/tools holds stored commit_repo %v, want acme/tools", repo)
	}

	stands := standsAt(t, readResults(t, handler, issue), "k1", result.ID,
		"a before_merge result at a commit of the linked repository that heads no pull request",
		model.CommitOtherCommit, false)
	if stands.Reason != "" {
		t.Fatalf("that result stands at another commit with the reason %q, want none", stands.Reason)
	}
}

func TestARecordReadsAtMostTheBoundOfLinkedPullRequests(t *testing.T) {
	t.Parallel()
	const commit = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	linked := &linkedGitHub{held: map[string][]string{}, pulls: map[string]string{}}
	var repos, urls []string
	for index := 1; index <= linkedPullRequestReads+1; index++ {
		repo := fmt.Sprintf("acme/linked-%02d", index)
		repos = append(repos, repo)
		urls = append(urls, "https://github.com/"+repo+"/pull/1")
		linked.pulls[repo+"#1"] = "open"
	}
	last := repos[len(repos)-1]
	linked.held[last] = []string{commit}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELN", "acme/widgets", "Many links").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, handler, issue, urls...)
	eventsBefore := resultEventsOn(t, database, issue)

	recorded := recordResult(t, handler, issue, resultBody("k1", "pass", commit, nil))

	code, text := refusalOf(t, recorded)
	if recorded.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("status=%d body=%s, want 400 RESULT_COMMIT_UNKNOWN", recorded.Code, recorded.Body.String())
	}
	for _, repo := range repos[:len(repos)-1] {
		if !strings.Contains(text, repo) {
			t.Errorf("the refusal reads %q, want %s, which it asked about the commit, named", text, repo)
		}
	}
	if strings.Contains(text, last) {
		t.Errorf("the refusal reads %q, want %s, which the bound left unread, not named", text, last)
	}
	if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
	read := 0
	for _, repo := range repos {
		reads, _ := linked.counts(repo)
		read += reads
		if repo == last && reads != 0 {
			t.Errorf("the record read the state of %s's linked pull request %d times, want none past the bound", repo, reads)
		}
	}
	if read != linkedPullRequestReads {
		t.Errorf("the record read the state of %d linked pull requests, want %d", read, linkedPullRequestReads)
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusalNamesAtMostTheBoundOfLinkedPullRequestsDispatchCannotRead(t *testing.T) {
	t.Parallel()
	const (
		commit = "9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e"
		links  = linkedPullRequestReads + 2
	)
	linked := &linkedGitHub{
		held:        map[string][]string{"acme/widgets": {headCommit}},
		pulls:       map[string]string{},
		uninstalled: []string{"acme/elsewhere"},
	}
	var urls, named []string
	for number := 101; number < 101+links; number++ {
		urls = append(urls, fmt.Sprintf("https://github.com/acme/elsewhere/pull/%d", number))
		if number < 101+linkedPullRequestReads {
			named = append(named, fmt.Sprintf("acme/elsewhere#%d (%s)", number, model.ReasonRepositoryUnreadable))
		}
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELC", "acme/widgets", "Many links of one repository the App cannot read").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, handler, issue, urls...)
	eventsBefore := resultEventsOn(t, database, issue)

	recorded := recordResult(t, handler, issue, resultBody("k1", "pass", commit, nil))

	code, text := refusalOf(t, recorded)
	if recorded.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("status=%d body=%s, want 400 RESULT_COMMIT_UNKNOWN", recorded.Code, recorded.Body.String())
	}
	want := "; Dispatch could not read the linked pull requests " + strings.Join(named, ", ") +
		" and 2 more: grant Dispatch's GitHub App acme/elsewhere, or link a readable pull request"
	if !strings.Contains(text, want) {
		t.Errorf("the refusal reads %q, want it to say %q", text, want)
	}
	for _, past := range []string{"acme/elsewhere#111", "acme/elsewhere#112"} {
		if strings.Contains(text, past) {
			t.Errorf("the refusal reads %q, want %s, past the bound, counted and not named", text, past)
		}
	}
	if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusalNamesALinkedRepositoryGitHubsNamingRuleRefuses(t *testing.T) {
	t.Parallel()
	const commit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	linked := &linkedGitHub{held: map[string][]string{"acme/widgets": {headCommit}}, pulls: map[string]string{}}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELG", "acme/widgets", "A link GitHub's naming rule refuses").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, handler, issue, "https://github.com/acme/.git/pull/3")
	eventsBefore := resultEventsOn(t, database, issue)

	recorded := recordResult(t, handler, issue, resultBody("k1", "pass", commit, nil))

	code, text := refusalOf(t, recorded)
	if recorded.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("status=%d body=%s, want 400 RESULT_COMMIT_UNKNOWN", recorded.Code, recorded.Body.String())
	}
	if want := "; Dispatch set aside the links to pull requests of acme/.git, which GitHub's naming rule refuses as a repository's name"; !strings.Contains(text, want) {
		t.Errorf("the refusal reads %q, want it to say %q", text, want)
	}
	if strings.Contains(text, "could not read") {
		t.Errorf("the refusal reads %q, want acme/.git, which the naming rule refuses, not named as a repository Dispatch could not read", text)
	}
	if asked, _, _ := strings.Cut(text, "; "); strings.Contains(asked, "acme/.git") {
		t.Errorf("the refusal reads %q, want acme/.git, which it never asked about the commit, not named as asked", text)
	}
	if reads, asks := linked.counts("acme/.git"); reads != 0 || asks != 0 {
		t.Errorf("the record asked GitHub about acme/.git %d and %d times, want never", reads, asks)
	}
	if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
}

func TestAResultsDryRunJudgesALinkedCommitAsTheRecordDoes(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	for _, row := range []struct {
		name   string
		github func(*linkedGitHub)
		status int
		code   string
	}{
		{"a commit only the linked repository holds", func(*linkedGitHub) {}, http.StatusCreated, ""},
		{"a commit no repository holds", func(linked *linkedGitHub) { linked.held["acme/tools"] = nil },
			http.StatusBadRequest, "RESULT_COMMIT_UNKNOWN"},
		{"a linked read GitHub answered 500", func(linked *linkedGitHub) { linked.erroring = []string{"acme/tools"} },
			http.StatusBadGateway, "GITHUB_UNREADABLE"},
		{"a linked repository the App cannot read", func(linked *linkedGitHub) { linked.refusing = []string{"acme/tools"} },
			http.StatusBadRequest, "RESULT_COMMIT_UNKNOWN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			linked := &linkedGitHub{
				held:  map[string][]string{"acme/widgets": {headCommit}, "acme/tools": {linkedCommit}},
				pulls: map[string]string{"acme/tools#7": "open"},
			}
			row.github(linked)
			handler, database := linkedRepositoriesGitHub(t, linked)
			issue := issueInRepository(t, handler, "RELD", "acme/widgets", "A dry run at a linked commit").Key
			uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
			linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
			body := resultBody("k1", "pass", linkedCommit, nil)
			eventsBefore := resultEventsOn(t, database, issue)

			dry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results/dry-run", body, "alice")
			if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
				t.Errorf("the dry run appended %d result.recorded events, want none", stored)
			}
			if rows := resultRowsOn(t, database, issue); rows != 0 {
				t.Errorf("the dry run left %d check_results rows, want none", rows)
			}
			recorded := recordResult(t, handler, issue, body)

			if recorded.Code != row.status {
				t.Fatalf("the record: status=%d body=%s, want %d", recorded.Code, recorded.Body.String(), row.status)
			}
			if row.code == "" {
				if dry.Code != http.StatusOK {
					t.Fatalf("the dry run: status=%d body=%s, want 200 where the record is taken", dry.Code, dry.Body.String())
				}
				line := decodeBody[resultDryRun](t, dry).Line
				if want := "pass at " + linkedCommit; !strings.Contains(line, want) {
					t.Errorf("the dry run's line = %q, want it to say %q", line, want)
				}
				if repo := storedCommitRepo(t, database, decodeBody[recordedResult](t, recorded).Result); repo == nil || *repo != "acme/tools" {
					t.Errorf("the record stored commit_repo %v, want acme/tools", repo)
				}
				return
			}
			if dry.Code != row.status {
				t.Fatalf("the dry run: status=%d body=%s, want the record's %d", dry.Code, dry.Body.String(), row.status)
			}
			dryCode, dryText := refusalOf(t, dry)
			code, text := refusalOf(t, recorded)
			if dryCode != row.code || code != row.code {
				t.Errorf("the dry run refused %s and the record %s, want both %s", dryCode, code, row.code)
			}
			if dryText != text {
				t.Errorf("the dry run's refusal reads %q, want the record's %q", dryText, text)
			}
		})
	}
}

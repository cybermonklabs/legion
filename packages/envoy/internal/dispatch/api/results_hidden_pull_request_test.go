package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	linkingOwnRepo    = "acme/widgets"
	linkingOpenRepo   = "acme/tools"
	linkingClosedRepo = "acme/closed"
	unpushedCommit    = "9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a"
)

// linkingRig has a member of the project LINKHIDE, accessOwner, a full member outside it, accessFull, and accessRestricted,
// who sees LINKOPEN alone. LINKOPEN opens linkingOwnRepo and linkingOpenRepo.
type linkingRig struct {
	accessFixture
	github  *linkedGitHub
	broker  *ciphertokentest.StubBroker
	visible string
	hidden  string
}

func newLinkingRig(t *testing.T) linkingRig {
	t.Helper()
	github, broker := &linkedGitHub{held: map[string][]string{}, pulls: map[string]string{}}, ciphertokentest.NewStubBroker(t)
	handler, database, deps := linkedRepositoriesGitHubWith(t, github, testServerOptions{
		deployRecorderRows: mustDeployRecorderRows(t, deploysTokenService+"="+deploysTokenSession+"="+linkingOpenRepo+"=recorded"),
		brokerTokens:       stubBrokerTokens(t, broker),
	})
	rig := linkingRig{accessFixture: accessFixture{handler: handler, database: database, deps: deps}, github: github, broker: broker}
	for email, kind := range map[string]string{accessOwner: "full", accessFull: "full", accessRestricted: "restricted"} {
		seedMember(t, database, deps, email, kind, "")
	}
	rig.visible, rig.hidden = rig.project(t, "LINKOPEN"), rig.project(t, "LINKHIDE")
	seedMember(t, database, deps, accessRestricted, "restricted", "LINKOPEN")
	seedExec(t, database, "the visible project's repository", `update projects set default_repo = $1 where key = 'LINKOPEN'`, linkingOwnRepo)
	seedExec(t, database, "the repository of a visible issue", `update issues set repo = $1 where key = $2`, linkingOpenRepo, rig.visible)
	return rig
}

// linking files an issue of the visible project with a check, which links pull requests.
func (rig linkingRig) linking(t *testing.T, title string, urls ...string) string {
	t.Helper()
	issue := createdIssue(t, "file the issue "+title, rig.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "LINKOPEN", "title": title, "force": true}, accessOwner)).Key
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	for _, url := range urls {
		rig.link(t, issue, url)
	}
	return issue
}

func (rig linkingRig) link(t *testing.T, issue, url string) {
	t.Helper()
	seedExec(t, rig.database, "link "+issue, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url)
}

func pullURL(repo string, number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
}

// hiddenLink is another address of the pull request, since one issue alone holds an address.
func hiddenLink(repo string, number int) string { return pullURL(repo, number) + "/files" }

func headOf(number int) string { return fmt.Sprintf("%040d", number) }

// storeHead stores a pull request whose words nobody has read.
func (rig linkingRig) storeHead(t *testing.T, repo string, number int, attributed string) {
	t.Helper()
	source := "none"
	if attributed != "" {
		source = "branch"
	}
	seedExec(t, rig.database, "store a pull request's head", `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at)
		values ($1, $2, $3, $4, 'main', 'open', nullif($5, ''), $6, 'Work', $7, now(), now())`,
		repo, number, headOf(number), fmt.Sprintf("work-%d", number), attributed, source, pullURL(repo, number))
	rig.github.held[repo] = append(rig.github.held[repo], headOf(number))
}

// storeRead stores a pull request whose words are read. Its branch names the issue it is attributed to, and a commit of it
// names the issues of named.
func (rig linkingRig) storeRead(t *testing.T, repo string, number int, attributed string, named ...string) {
	t.Helper()
	rig.storeHead(t, repo, number, attributed)
	storePullRequestWords(t, rig.database, repo, number, attributed, named...)
}

func storePullRequestWords(t *testing.T, database *store.Store, repo string, number int, attributed string, named ...string) {
	t.Helper()
	branch := []string{}
	if attributed != "" {
		branch = []string{attributed}
	}
	seedExec(t, database, "store a pull request's words", `insert into delivery_pull_requests (repo, number, title, url, author, issue_key,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		values ($1, $2, 'Work', $3, 'octocat', nullif($4, ''), '{}', '{}', $5, $6, '{}', '{}', '{}', $1)`,
		repo, number, pullURL(repo, number), attributed, branch, append([]string{}, named...))
}

func (rig linkingRig) record(t *testing.T, version, issue, commit, login string, dryRun bool) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/" + version + "/issues/" + issue + "/results"
	if dryRun {
		target += "/dry-run"
	}
	return rig.send(t, http.MethodPost, target, resultBody("k1", "pass", commit, map[string]any{"role": ""}), login)
}

// wantUnknown fails unless answer refuses commit as one that none of repos holds, in exactly these words.
func wantUnknown(t *testing.T, what string, answer *httptest.ResponseRecorder, commit, ending string, repos ...string) {
	t.Helper()
	want := fmt.Sprintf("%s no commit %s: record the result once the commit is pushed, or link the issue to an open or merged pull request of the repository that holds it%s",
		repositoriesHold(repos), commit, ending)
	if code, text := refusalOf(t, answer); answer.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" || text != want {
		t.Errorf("%s: %d %s, want 400 RESULT_COMMIT_UNKNOWN %q", what, answer.Code, answer.Body, want)
	}
}

// linkedWithoutTheApp is what a refusal says of a linked pull request in a repository without the App, and in one that is
// closed to the caller.
func linkedWithoutTheApp(repo string, number int) string {
	return fmt.Sprintf("; Dispatch could not read the linked pull request %s#%d (%s): grant Dispatch's GitHub App %s, or link a readable pull request",
		repo, number, model.ReasonRepositoryUnreadable, repo)
}

// askedSince counts the requests after the first ones of GitHub's record that name part.
func (rig linkingRig) askedSince(first int, part string) int {
	asked := 0
	for _, request := range rig.github.requests()[first:] {
		if strings.Contains(request+"/", part) {
			asked++
		}
	}
	return asked
}

func TestARecordedResultTellsNothingOfAHiddenPullRequest(t *testing.T) {
	t.Parallel()
	requireRelationshipSnapshotDatabase(t)
	rig := newLinkingRig(t)
	seedExec(t, rig.database, "the hidden project's repository", `update projects set default_repo = $1 where key = 'LINKHIDE'`, linkingClosedRepo)

	type linkedCase struct {
		name, repo string
		number     int
		issue      string
	}
	cases := []linkedCase{
		{name: "(a) that a hidden issue links", repo: linkingOpenRepo, number: 11},
		{name: "(a) that names a hidden issue", repo: linkingOpenRepo, number: 12},
		{name: "(b) whose words nobody has read", repo: linkingOpenRepo, number: 13},
		{name: "(b) that Dispatch has never stored", repo: linkingOpenRepo, number: 14},
		// The caller's own link names the repository, so only the source rule closes it (opensRepository), and that rule
		// finds nothing closed in a transaction that carries no reader.
		{name: "(c) that only the caller's own link names, in a repository that the hidden project alone opens", repo: linkingClosedRepo, number: 15},
		{name: "(d) of the caller's issue that also names a hidden one", repo: linkingOpenRepo, number: 16},
	}
	for index := range cases {
		linked := &cases[index]
		linked.issue = rig.linking(t, "Links a pull request "+linked.name, pullURL(linked.repo, linked.number))
		switch linked.number {
		case 11:
			rig.storeRead(t, linked.repo, linked.number, "")
			rig.link(t, rig.hidden, hiddenLink(linked.repo, linked.number))
		case 12:
			rig.storeRead(t, linked.repo, linked.number, "", rig.hidden)
		case 13:
			rig.storeHead(t, linked.repo, linked.number, "")
		case 15:
			rig.storeRead(t, linked.repo, linked.number, "")
		case 16:
			rig.storeRead(t, linked.repo, linked.number, linked.issue, rig.hidden)
		}
	}
	const readable, ownHidden, closedCommit = 31, 41, "8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a"
	beside := rig.linking(t, "Links a pull request that everybody may read", pullURL(linkingOpenRepo, readable))
	rig.storeRead(t, linkingOpenRepo, readable, beside)
	rig.storeRead(t, linkingOwnRepo, ownHidden, "", rig.hidden)
	rig.github.held[linkingClosedRepo] = append(rig.github.held[linkingClosedRepo], closedCommit)
	eleven := make([]string, linkedPullRequestReads+1)
	for index := range eleven {
		eleven[index] = pullURL(linkingOpenRepo, 101+index)
		rig.link(t, rig.hidden, hiddenLink(linkingOpenRepo, 101+index))
	}
	many := rig.linking(t, "Links more pull requests than one record reads", eleven...)
	rig.settleClaims(t)

	// The answers of whoever may read every pull request here.
	today := func(t *testing.T, login string) {
		t.Helper()
		for _, linked := range cases {
			for state, repos := range map[string][]string{
				"open": {linkingOwnRepo, linked.repo}, "merged": {linkingOwnRepo, linked.repo}, "closed": {linkingOwnRepo}, "missing": {linkingOwnRepo},
			} {
				rig.github.pulls[fmt.Sprintf("%s#%d", linked.repo, linked.number)] = state
				for _, version := range deployVersions {
					wantUnknown(t, fmt.Sprintf("%s: %s links the %s pull request %s", version, login, state, linked.name),
						rig.record(t, version, linked.issue, unpushedCommit, login, false), unpushedCommit, "", repos...)
				}
			}
		}
	}
	t.Run("everybody while every project is public", func(t *testing.T) { today(t, accessFull) })
	rig.makePrivate(t, "LINKHIDE")
	rig.settleClaims(t)
	t.Run("a member of the hidden project", func(t *testing.T) { today(t, accessOwner) })

	unseen := func(linked linkedCase) (ending, part string) {
		if linked.repo == linkingClosedRepo {
			return linkedWithoutTheApp(linked.repo, linked.number), "/repos/" + linked.repo + "/"
		}
		return "", fmt.Sprintf("/repos/%s/pulls/%d/", linked.repo, linked.number)
	}
	for _, login := range []string{accessFull, accessRestricted} {
		for _, linked := range cases {
			t.Run(login+" links a pull request "+linked.name, func(t *testing.T) {
				ending, part := unseen(linked)
				first := len(rig.github.requests())
				for _, state := range []string{"open", "merged", "closed", "missing"} {
					rig.github.pulls[fmt.Sprintf("%s#%d", linked.repo, linked.number)] = state
					for _, version := range deployVersions {
						wantUnknown(t, version+": the pull request is "+state, rig.record(t, version, linked.issue, unpushedCommit, login, false),
							unpushedCommit, ending, linkingOwnRepo)
					}
				}
				if asked := rig.askedSince(first, part); asked != 0 {
					t.Errorf("GitHub was asked %d times for %s, want never", asked, part)
				}
			})
		}
	}

	rig.github.pulls[fmt.Sprintf("%s#%d", linkingOpenRepo, readable)] = "open"
	rig.github.pulls[fmt.Sprintf("%s#%d", linkingClosedRepo, 15)] = "open"
	type commitCase struct {
		name, issue, commit, holder string
		ending                      string
		repos                       []string
	}
	commits := []commitCase{
		{name: "the head of a hidden pull request in the issue's own repository", issue: beside, commit: headOf(ownHidden), holder: linkingOwnRepo,
			repos: []string{linkingOwnRepo, linkingOpenRepo}},
		{name: "a commit of the closed repository", issue: cases[4].issue, commit: closedCommit, holder: linkingClosedRepo,
			ending: linkedWithoutTheApp(linkingClosedRepo, 15), repos: []string{linkingOwnRepo}},
		{name: "the head of a pull request in the closed repository", issue: cases[4].issue, commit: headOf(15), holder: linkingClosedRepo,
			ending: linkedWithoutTheApp(linkingClosedRepo, 15), repos: []string{linkingOwnRepo}},
	}
	for _, number := range []int{11, 12, 13, 16} {
		commits = append(commits, commitCase{name: fmt.Sprintf("the head of %s#%d", linkingOpenRepo, number), issue: beside,
			commit: headOf(number), holder: linkingOpenRepo, repos: []string{linkingOwnRepo, linkingOpenRepo}})
	}
	for _, recorded := range commits {
		t.Run("a result at "+recorded.name, func(t *testing.T) {
			for _, version := range deployVersions {
				requireTaken(t, version+": the hidden project's member previews it",
					rig.record(t, version, recorded.issue, recorded.commit, accessOwner, true), http.StatusOK)
				first := len(rig.github.requests())
				for _, login := range []string{accessFull, accessRestricted} {
					wantUnknown(t, version+": "+login+" records it", rig.record(t, version, recorded.issue, recorded.commit, login, false),
						recorded.commit, recorded.ending, recorded.repos...)
				}
				if asked := rig.askedSince(first, "/repos/"+recorded.holder+"/commits/"+recorded.commit+"/"); asked != 0 {
					t.Errorf("%s: GitHub was asked %d times whether %s holds the commit, want never", version, asked, recorded.holder)
				}
			}
		})
	}
	t.Run("a result at the head of a pull request that everybody may read", func(t *testing.T) {
		for _, login := range []string{accessFull, accessRestricted} {
			requireTaken(t, login+" previews it", rig.record(t, "v2", beside, headOf(readable), login, true), http.StatusOK)
		}
	})

	t.Run("more links than one record reads", func(t *testing.T) {
		ending := fmt.Sprintf("; 1 linked pull request was left unread, past the %d one record reads", linkedPullRequestReads)
		for _, login := range []string{accessOwner, accessFull, accessRestricted} {
			wantUnknown(t, login, rig.record(t, "v2", many, unpushedCommit, login, false), unpushedCommit, ending, linkingOwnRepo)
		}
	})

	t.Run("a deploy", func(t *testing.T) {
		for _, number := range []int{11, 12, 13, 16} {
			body := map[string]any{"repo": linkingOpenRepo, "program": fmt.Sprintf("program-%d", number), "commit": headOf(number)}
			first := len(rig.github.requests())
			for _, version := range deployVersions {
				refused := rig.send(t, http.MethodPost, "/api/"+version+"/deploys", body, accessFull)
				if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "DEPLOY_COMMIT_UNKNOWN" || text != "the repository holds no such commit" {
					t.Errorf("%s: the outsider's deploy of the head of #%d: %d %s, want 400 DEPLOY_COMMIT_UNKNOWN", version, number, refused.Code, refused.Body)
				}
				wantStatus(t, version+": a limited member's deploy", rig.send(t, http.MethodPost, "/api/"+version+"/deploys", body, accessRestricted), http.StatusForbidden)
			}
			if asked := rig.askedSince(first, headOf(number)); asked != 0 {
				t.Errorf("GitHub was asked %d times for the head of #%d, want never", asked, number)
			}
			wantStatus(t, "the member's deploy of a hidden head", rig.send(t, http.MethodPost, "/api/v2/deploys", body, accessOwner), http.StatusCreated)
		}
		wantStatus(t, "the outsider's deploy of a readable head", rig.send(t, http.MethodPost, "/api/v2/deploys",
			map[string]any{"repo": linkingOpenRepo, "program": "readable", "commit": headOf(readable)}, accessFull), http.StatusCreated)
		closed := rig.send(t, http.MethodPost, "/api/v2/deploys",
			map[string]any{"repo": linkingClosedRepo, "program": "closed", "commit": headOf(15)}, accessFull)
		if code, text := refusalOf(t, closed); closed.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
			t.Errorf("the outsider's deploy in the closed repository: %d %s, want 409 DEPLOY_NOT_NEWEST", closed.Code, closed.Body)
		}
	})
	t.Run("a deploy of the configured recorder", func(t *testing.T) {
		const token = "recorder-token"
		caller := newBrokerCaller(t)
		rig.broker.Says(token, deploysOnlyToken(caller.jkt))
		for index, version := range deployVersions {
			commit, first, answer := headOf(11+index), len(rig.github.requests()), httptest.NewRecorder()
			rig.handler.ServeHTTP(answer, caller.presenting(t, http.MethodPost, "/api/"+version+"/deploys", token,
				map[string]any{"repo": linkingOpenRepo, "program": "recorded", "commit": commit}))
			wantStatus(t, version+": the recorder's deploy of a hidden head", answer, http.StatusCreated)
			var stored bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select from deploys where repo = $1 and program = 'recorded' and commit_sha = $2)`,
				linkingOpenRepo, commit).Scan(&stored); err != nil || !stored {
				t.Errorf("%s: the recorder's deploy is stored: %t (%v), want it stored", version, stored, err)
			}
			if asked := rig.askedSince(first, "/repos/"+linkingOpenRepo+"/commits/"+commit+"/"); asked != 1 {
				t.Errorf("%s: GitHub was asked %d times for the recorder's commit, want once", version, asked)
			}
		}
	})

	// Only GitHub knows how it answers a missing item where it cannot be read, so a hidden one has to read alike there.
	t.Run("where GitHub cannot be read", func(t *testing.T) {
		linked, first := cases[0], len(rig.github.requests())
		rig.github.refusing = []string{linkingOpenRepo}
		for _, login := range []string{accessFull, accessRestricted} {
			wantUnknown(t, login+" links a hidden pull request where the App has no access", rig.record(t, "v2", linked.issue, unpushedCommit, login, false),
				unpushedCommit, linkedWithoutTheApp(linked.repo, linked.number), linkingOwnRepo)
		}
		rig.github.refusing, rig.github.erroring = nil, []string{linkingOpenRepo}
		for _, login := range []string{accessOwner, accessFull} {
			failed := rig.record(t, "v2", linked.issue, unpushedCommit, login, false)
			if _, text := refusalOf(t, failed); failed.Code != http.StatusBadGateway || !strings.Contains(text, fmt.Sprintf("PR #%d:", linked.number)) {
				t.Errorf("%s links a hidden pull request while GitHub fails: %d %s, want 502 with the number that the issue links", login, failed.Code, failed.Body)
			}
		}
		rig.github.erroring, rig.github.failing = nil, []string{linkingOwnRepo}
		for _, commit := range []string{unpushedCommit, headOf(ownHidden)} {
			requireTaken(t, "preview a commit that GitHub cannot be asked for", rig.record(t, "v2", beside, commit, accessFull, true), http.StatusOK)
		}
		rig.github.failing = nil
		if asked := rig.askedSince(first, fmt.Sprintf("/repos/%s/commits/%s/", linkingOwnRepo, headOf(ownHidden))); asked != 0 {
			t.Errorf("GitHub was asked %d times for the head of a hidden pull request, want never", asked)
		}
	})
}

// The caller's own link names the old name, and only the stored rename says that the hidden project uses the repository.
func TestARecordedResultReadsARepositoryClosedByAStoredRenameAsOneWithoutTheApp(t *testing.T) {
	t.Parallel()
	requireRelationshipSnapshotDatabase(t)
	const oldName, newName, number = "acme/renamed", "acme/gadgets", 7
	rig := newLinkingRig(t)
	seedExec(t, rig.database, "the hidden project's repository", `update projects set default_repo = $1 where key = 'LINKHIDE'`, newName)
	issue := rig.linking(t, "Links a pull request by the old name", pullURL(oldName, number))
	seedExec(t, rig.database, "store the rename", `insert into github_repository_observations
		(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at)
		values ('github_delivery', 'renamed', 9, $1, $2, 'renamed', now(), now())`, newName, oldName)
	rig.makePrivate(t, "LINKHIDE")
	rig.settleClaims(t)

	first := len(rig.github.requests())
	for _, state := range []string{"open", "merged", "closed", "missing"} {
		rig.github.pulls[fmt.Sprintf("%s#%d", oldName, number)] = state
		for _, login := range []string{accessFull, accessRestricted} {
			wantUnknown(t, login+": the pull request is "+state, rig.record(t, "v2", issue, unpushedCommit, login, false),
				unpushedCommit, linkedWithoutTheApp(oldName, number), linkingOwnRepo)
		}
	}
	if asked := rig.askedSince(first, "/repos/"+oldName+"/"); asked != 0 {
		t.Errorf("GitHub was asked %d times for the closed repository, want never", asked)
	}
	rig.github.pulls[fmt.Sprintf("%s#%d", oldName, number)] = "open"
	wantUnknown(t, "a member of the hidden project", rig.record(t, "v2", issue, unpushedCommit, accessOwner, false), unpushedCommit, "", linkingOwnRepo, oldName)
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARecordedGitHubReadReachesTheCopyThatHealthzAnswersFrom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	attempts := githubreads.NewAttempts(database.Pool)
	wake := hubtest.Wakes(t, database, githubreads.Channel)[0]
	testwait.Receive(t, "the wake that follows the hub's LISTEN", wake)
	recorded := &githubreads.Copy{}
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		recorded.Run(running, attempts.All, wake, nil)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the copy's loop to return", stopped)
	})
	testwait.Until(t, "the copy's load at its start", func() (int, bool) {
		rows, loaded := recorded.Rows()
		return len(rows), loaded
	})

	const cause = "GraphQL: status 502"
	if err := attempts.Record(t.Context(), githubreads.CIReconcile, false, cause); err != nil {
		t.Fatalf("record the read: %v", err)
	}
	testwait.Until(t, "the recorded read to reach the copy", func() (githubreads.Recorded, bool) {
		rows, _ := recorded.Rows()
		read := rows[githubreads.CIReconcile]
		return read, !read.Succeeded && read.Cause == cause
	})
}

const branchBootRepo = "acme/new-project"

func repositoryBranchBootGitHub(t *testing.T, onRead func()) string {
	t.Helper()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /app/installations":
			fmt.Fprint(w, `[]`)
		case "GET /repos/" + branchBootRepo + "/installation":
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read"}}`)
		case "POST /app/installations/77/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_test","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "GET /repos/" + branchBootRepo:
			onRead()
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, branchBootRepo)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	return github.URL
}

func branchBootDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, default_repo)
		values ('NEWBR', 'New project', 'alice', $1)`, branchBootRepo); err != nil {
		t.Fatal(err)
	}
	return database
}

func TestDispatchBootRecordsTheDefaultBranchOutsideTheMergeWindow(t *testing.T) {
	t.Parallel()
	database := branchBootDatabase(t)
	github := repositoryBranchBootGitHub(t, func() {})
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: githubAppEnv(t, github)})
	process.waitHealthy(t)
	var branch string
	var inWindow bool
	testwait.Until(t, "the boot pass to record acme/new-project's default branch", func() (withOutput[string], bool) {
		err := database.Pool.QueryRow(t.Context(), `select
			coalesce((select default_branch from repository_default_branches where repo = $1), ''),
			exists(select 1 from merge_window_repositories where repo = $1)`, branchBootRepo).Scan(&branch, &inWindow)
		return readWith(fmt.Sprintf("branch=%q in_window=%t err=%v", branch, inWindow, err), process.Output), branch != "" || err != nil
	})
	if branch != "main" || inWindow {
		t.Fatalf("boot stored branch %q, in merge window %t, want main outside the merge window", branch, inWindow)
	}
	t.Logf("boot stored %s on %s outside the merge window", branchBootRepo, branch)
}

func TestDispatchBootRecoversAnUnapprovedVerificationHead(t *testing.T) {
	t.Parallel()
	t.Run("cold window", func(t *testing.T) {
		t.Parallel()
		requireVerificationHeadAtBoot(t, false)
	})
	t.Run("window with a recent complete read", func(t *testing.T) {
		t.Parallel()
		requireVerificationHeadAtBoot(t, true)
	})
}

const verificationBootSameHead = "cccccccccccccccccccccccccccccccccccccccc"

func requireVerificationHeadAtBoot(t *testing.T, warm bool) {
	t.Helper()
	database := branchBootDatabase(t)
	ctx, pool := t.Context(), database.Pool
	if _, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank, repo) values
		('NEWBR-1', 'NEWBR', 1, 'Recover a linked pull request', '{"kind":"user","id":"alice"}', 'U', 'acme/issue-home'),
		('NEWBR-2', 'NEWBR', 2, 'Recover a pull request in its own repository', '{"kind":"user","id":"alice"}', 'V', null)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		values ('NEWBR', $1, 4207)`, branchBootRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values
		('NEWBR-1', $1, 'url'), ('NEWBR-2', $2, 'url')`,
		"https://github.com/"+branchBootRepo+"/pull/7", "https://github.com/"+branchBootRepo+"/pull/8"); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		number int
		linked string
	}{{7, "NEWBR-1"}, {8, ""}} {
		var held bool
		var linked string
		if err := pool.QueryRow(ctx, `select exists (select 1 from pull_request_heads where repo = $1 and number = $2),
			coalesce(verification_pr_issue($1, $2), '')`, branchBootRepo, row.number).Scan(&held, &linked); err != nil || held || linked != row.linked {
			t.Fatalf("before boot, #%d has a head row=%t and link owner=%q (%v); want no head row and link owner %q",
				row.number, held, linked, err, row.linked)
		}
	}
	var priorRead time.Time
	if warm {
		if err := pool.QueryRow(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, complete_read_at)
			values ($1, 'main', $2, '{}', now(), now()) returning complete_read_at`, branchBootRepo, windowOffBase).Scan(&priorRead); err != nil {
			t.Fatalf("seed the recent window read: %v", err)
		}
	}
	_, natsURL := testnats.Start(t)

	github := verificationBootGitHub(t)
	env := githubAppEnv(t, github)
	env["DISPATCH_MERGE_WINDOW_REPOS"] = branchBootRepo
	env["DISPATCH_MERGE_WINDOW_WORKER_URL"] = github
	env["DISPATCH_MERGE_BOT_MODES"] = branchBootRepo + "=off"
	env["DISPATCH_VERIFICATION"] = "on"
	env["DISPATCH_VERIFICATION_REPOS"] = branchBootRepo + "=NEWBR"
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env, NATSURL: natsURL})
	process.waitHealthy(t)
	testwait.Until(t, "the complete boot read of "+branchBootRepo, func() (withOutput[bool], bool) {
		var complete bool
		err := pool.QueryRow(ctx, `select exists (select 1 from merge_window_repositories where repo = $1 and complete_read_at > $2)`,
			branchBootRepo, priorRead).Scan(&complete)
		return readWith(complete, process.Output), err == nil && complete
	})
	for _, row := range []struct {
		number              int
		head, issue, stored string
	}{
		{7, windowOffHead, "NEWBR-1", ""},
		{8, verificationBootSameHead, "NEWBR-2", "NEWBR-2"},
	} {
		var head, owner, stored, state string
		var windowFacts bool
		err := pool.QueryRow(ctx, `select coalesce(h.head_sha, ''), coalesce(verification_pr_issue($1, $2), ''),
			coalesce(h.issue_key, ''), coalesce(h.state, ''),
			exists (select 1 from pull_request_window_facts where repo = $1 and number = $2)
			from (values (1)) as boot(row) left join pull_request_heads h on h.repo = $1 and h.number = $2`, branchBootRepo, row.number).
			Scan(&head, &owner, &stored, &state, &windowFacts)
		if err != nil || head != row.head || owner != row.issue || stored != row.stored || state != "open" || windowFacts {
			t.Fatalf("after the complete boot read, #%d has head %q, issue %q, stored owner %q, state %q, window facts %t (%v); want %s, %s, stored owner %q, open and no window facts",
				row.number, head, owner, stored, state, windowFacts, err, row.head, row.issue, row.stored)
		}
	}
	off := logLineStarting("dispatch: verification writer off:").holding("repositories", branchBootRepo+"=NEWBR")
	if !off.in(process.Output.String()) || logLine("dispatch: verification writer on").in(process.Output.String()) {
		t.Fatalf("boot without an origin must report the verification writer off for %s:\n%s", branchBootRepo, process.Output)
	}
}

func verificationBootGitHub(t *testing.T) string {
	t.Helper()
	const path = "/repos/" + branchBootRepo
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /app/installations":
			fmt.Fprint(w, `[]`)
		case "GET " + path + "/installation":
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
		case "POST /app/installations/77/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_test","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "GET " + path:
			fmt.Fprintf(w, `{"id":4207,"full_name":%q,"default_branch":"main"}`, branchBootRepo)
		case "GET " + path + "/rules/branches/main":
			fmt.Fprint(w, `[]`)
		case "GET " + path + "/pulls/7":
			fmt.Fprintf(w, `{"id":4207007,"number":7,"state":"open","title":"Recover the open head","user":{"login":"alice"},"commits":1,
				"head":{"sha":%q,"ref":"feature","repo":{"full_name":%q}},
				"base":{"ref":"main","sha":%q,"repo":{"id":4207,"full_name":%q}}}`, windowOffHead, branchBootRepo, windowOffBase, branchBootRepo)
		case "GET " + path + "/pulls/7/commits":
			fmt.Fprintf(w, `[{"sha":%q,"commit":{"message":"Recover the open head"}}]`, windowOffHead)
		case "GET " + path + "/pulls/8":
			fmt.Fprintf(w, `{"id":4207008,"number":8,"state":"open","title":"NEWBR-2 Recover the open head","user":{"login":"alice"},"commits":1,
				"head":{"sha":%q,"ref":"same-repository","repo":{"full_name":%q}},
				"base":{"ref":"main","sha":%q,"repo":{"id":4207,"full_name":%q}}}`, verificationBootSameHead, branchBootRepo, windowOffBase, branchBootRepo)
		case "GET " + path + "/pulls/8/commits":
			fmt.Fprintf(w, `[{"sha":%q,"commit":{"message":"Recover the open head"}}]`, verificationBootSameHead)
		case "POST /graphql":
			var request struct {
				Query     string
				Variables struct{ Cursor *string }
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode GraphQL request: %v", err)
				http.Error(w, "invalid request", http.StatusBadRequest)
				return
			}
			const done = `"pageInfo":{"hasNextPage":false}`
			const pull = `{"number":7,"state":"OPEN","headRefOid":"` + windowOffHead + `","headRefName":"feature","baseRefName":"main",
				"isCrossRepository":false,"isDraft":false,"mergeable":"MERGEABLE","labels":{` + done + `,"nodes":[]},
				"latestOpinionatedReviews":{` + done + `,"nodes":[]}}`
			const same = `{"number":8,"state":"OPEN","headRefOid":"` + verificationBootSameHead + `","headRefName":"same-repository","baseRefName":"main",
				"isCrossRepository":false,"isDraft":false,"mergeable":"MERGEABLE","labels":{` + done + `,"nodes":[]},
				"latestOpinionatedReviews":{` + done + `,"nodes":[]}}`
			const repo = `{"data":{"rateLimit":{"cost":1},"repository":{"nameWithOwner":"` + branchBootRepo + `",`
			switch {
			case strings.Contains(request.Query, "pullRequests(states:OPEN") && request.Variables.Cursor == nil:
				fmt.Fprint(w, repo+`"pullRequests":{"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[]}}}}`)
			case strings.Contains(request.Query, "pullRequests(states:OPEN") && *request.Variables.Cursor == "next":
				fmt.Fprint(w, repo+`"pullRequests":{`+done+`,"nodes":[`+pull+`,`+same+`]}}}}`)
			case strings.Contains(request.Query, "mergeQueue"):
				fmt.Fprint(w, repo+`"defaultBranchRef":{"name":"main","target":{"oid":"`+windowOffBase+`"}},
					"mergeQueue":{"entries":{`+done+`,"nodes":[]}}}}}`)
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	return github.URL
}

func TestASecondDispatchDoesNotReadRepositoryBranchesWhileTheFirstHoldsTheLease(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := branchBootDatabase(t)
	databaseURL := databaseURLOf(t, database)
	const signingKey = "repository-branches-test-shared-signing-key"
	entered, release := make(chan struct{}), make(chan struct{})
	end := sync.OnceFunc(func() { close(release) })
	firstRead := sync.OnceFunc(func() { close(entered); <-release })
	firstURL := repositoryBranchBootGitHub(t, firstRead)
	var secondReads atomic.Int32
	secondURL := repositoryBranchBootGitHub(t, func() { secondReads.Add(1) })
	defer end()
	first := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: signingKey, Env: githubAppEnv(t, firstURL)})
	first.waitHealthy(t)
	testwait.Receive(t, "the first replica's GitHub read", entered)
	second := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: signingKey, Env: githubAppEnv(t, secondURL)})
	second.waitHealthy(t)
	testwait.Until(t, "the second replica's pass to meet the held lease", func() (withOutput[int32], bool) {
		reads := secondReads.Load()
		skipped := second.linesMatching(logLine("dispatch duty: leased pass skipped", "lease", "merge-window-reconcile"))
		return readWith(reads, second.Output), len(skipped) > 0 || reads > 0
	})
	if got := secondReads.Load(); got != 0 {
		t.Fatalf("the second replica made %d repository reads while the first read held the pass, want zero", got)
	}
	held, err := duty.LeaseHeld(t.Context(), database.Pool, "merge-window-reconcile")
	if err != nil || !held {
		t.Fatalf("the first replica's reconcile lease is held=%t, error=%v", held, err)
	}
	t.Log("the second replica skipped the held lease and made zero repository reads")
	end()
}

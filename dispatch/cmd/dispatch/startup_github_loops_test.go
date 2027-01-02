package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/githubreads"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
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

	failure := githubreads.Failure{Kind: githubreads.NoAnswer, Cause: "GraphQL: status 502"}
	if err := attempts.Record(t.Context(), githubreads.CIReconcile, false, failure); err != nil {
		t.Fatalf("record the read: %v", err)
	}
	testwait.Until(t, "the recorded read to reach the copy", func() (githubreads.Recorded, bool) {
		rows, _ := recorded.Rows()
		read := rows[githubreads.CIReconcile]
		return read, !read.Succeeded && read.Cause == failure.Public()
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
	_, natsURL := multiprocessNATS(t)
	first := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: natsURL, SkipProvision: true, SigningKey: signingKey, Env: githubAppEnv(t, firstURL)})
	first.waitHealthy(t)
	testwait.Receive(t, "the first replica's GitHub read", entered)
	second := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: natsURL, SkipProvision: true, SigningKey: signingKey, Env: githubAppEnv(t, secondURL)})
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

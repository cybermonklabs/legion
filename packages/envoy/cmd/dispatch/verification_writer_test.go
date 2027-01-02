package main

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recordingVerificationWriter stands in for the writer: it records its run.
type recordingVerificationWriter struct {
	mu     sync.Mutex
	calls  []string
	leases duty.Leases
	wake   <-chan struct{}
	ran    chan struct{}
}

func (w *recordingVerificationWriter) Run(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	w.mu.Lock()
	w.calls = append(w.calls, "run")
	w.leases, w.wake = leases, wake
	w.mu.Unlock()
	close(w.ran)
	<-ctx.Done()
}

// verificationWriterState is a worker's start with DISPATCH_VERIFICATION and
// DISPATCH_VERIFICATION_REPOS as given, its wakes configured and its lease callers reserved.
// Every reservation hands out the one lease pool, so each job that reserved a caller gets a lease
// value of its own here: a run handed another job's lease, or none, is told from the writer's.
func verificationWriterState(t *testing.T, database *store.Store, on bool, repos verification.RepoEntries) *startupState {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	callers := store.NewLeaseCallers(workerRole)
	leases, err := reserveBootLeases(workerRole, callers)
	if err != nil {
		t.Fatalf("reserve the worker's lease callers: %v", err)
	}
	for id, lease := range leases.jobs {
		if lease != nil {
			leases.jobs[id] = new(store.LeasePool)
		}
	}
	state := &startupState{
		ctx: ctx, cancel: cancel, database: database, met: metrics.New(),
		listenerHub: &pglisten.Hub{}, natsClient: &bus.Client{}, appCtx: &routes.AppContext{},
		runner: jobRunner{roles: workerRole}, leaseCallers: callers, leases: leases,
		boot: bootConfig{deliveryBootConfig: deliveryBootConfig{Verification: on, VerificationRepos: repos}},
	}
	state.configureWakes()
	return state
}

// TestTheVerificationWriterStartsOnlyWithItsEntries: with DISPATCH_VERIFICATION off, or on with no
// entry in DISPATCH_VERIFICATION_REPOS, the boot builds no writer, starts no job and listens on no
// owed channel, whatever App client it holds. On with an entry it listens on the owed channel and
// builds the writer on the merge window's primary App client and its App id, with the named check
// publisher of Dispatch verification; its job runs the writer once under its own lease, woken by
// that channel (each pass of the writer catches up first). With an entry but no App key, or an App
// client that names no App id, the boot builds no writer and says why.
func TestTheVerificationWriterStartsOnlyWithItsEntries(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, pem := githubtest.Key(t)
	gitHub, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.verification-writer", ID: 5341305, PEM: pem}, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	noID, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.verification-writer-no-id", PEM: pem}, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	entries := verification.RepoEntries{{Repo: "acme/widgets", Project: "ACME"}}
	name := jobs[jobVerificationWriter].name

	for _, tc := range []struct {
		name  string
		on    bool
		repos verification.RepoEntries
	}{
		{name: "the setting off", repos: entries},
		{name: "on with no entry", on: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := verificationWriterState(t, database, tc.on, tc.repos)
			if state.wakes.verificationOwed != nil {
				t.Errorf("the boot listens on %s", verification.OwedChannel)
			}
			if writer, off := state.verificationWriter(gitHub); writer != nil || off != "" {
				t.Errorf("the boot built the writer %+v (off %q); want none, and no reason to log", writer, off)
			}
			state.startVerificationWriter()
			if slices.Contains(state.runner.started, name) {
				t.Errorf("the boot started %q: %q", name, state.runner.started)
			}
		})
	}

	t.Run("on with an entry", func(t *testing.T) {
		t.Parallel()
		state := verificationWriterState(t, database, true, entries)
		if state.wakes.verificationOwed == nil {
			t.Fatalf("the boot listens on no %s", verification.OwedChannel)
		}
		buildVerificationWriterApp(t, state, "https://dispatch.example.test", nil)
		writer, off := state.verificationWriter(gitHub)
		if writer == nil {
			t.Fatalf("the boot built no writer: %s", off)
		}
		publisher, ok := writer.Publisher.(*mergewindow.CheckPublisher)
		if !ok || publisher.Pool != database.Pool || publisher.GitHub != gitHub || publisher.CheckName != checknames.DispatchVerificationCheck ||
			publisher.Tables != mergewindow.CheckRunTables || publisher.Log == nil || publisher.Clock == nil {
			t.Errorf("the writer's publisher is %#v; want the named check publisher of %q on the primary App client and the check run tables",
				writer.Publisher, checknames.DispatchVerificationCheck)
		}
		if ok && publisher.LogPrefix != "" {
			t.Errorf("the publisher logs under %q; want its own prefix, since the writer logs each post with its pull request and the writer's prefix there logs the post twice",
				publisher.LogPrefix)
		}
		if writer.AppID != 5341305 || writer.Reader == nil || !slices.Equal(writer.Repos, entries) ||
			writer.Log == nil || writer.Clock == nil {
			t.Errorf("the writer is %+v; want App 5341305, a reader and the entries %v", writer, entries)
		}

		recording := &recordingVerificationWriter{ran: make(chan struct{})}
		state.runVerificationWriter(recording)
		testwait.Receive(t, "the writer's run to start", recording.ran)
		recording.mu.Lock()
		defer recording.mu.Unlock()
		if want := []string{"run"}; !slices.Equal(recording.calls, want) {
			t.Errorf("the writer's job called %q; want %q", recording.calls, want)
		}
		if row := jobs[jobVerificationWriter]; !slices.Equal(row.callers, []string{"verification writer"}) || !slices.Equal(row.duties, []string{"verification-writer"}) {
			t.Errorf("the writer's job declares the callers %q and the leases %q; want the caller %q for the writer's lease %q",
				row.callers, row.duties, "verification writer", "verification-writer")
		}
		reserved := 0
		for _, caller := range state.leaseCallers.Reserved() {
			if caller == "verification writer" {
				reserved++
			}
		}
		if reserved != 1 {
			t.Errorf("the worker reserved %d lease callers named %q; want one", reserved, "verification writer")
		}
		if lease := state.leases.jobs[jobVerificationWriter]; lease == nil {
			t.Error("the writer's job holds no lease of its own")
		} else if recording.leases != duty.Leases(lease) {
			took := "no job's lease"
			for id, other := range state.leases.jobs {
				if other != nil && duty.Leases(other) == recording.leases {
					took = "the lease of " + jobs[id].name
				}
			}
			t.Errorf("the run took %s; want the writer's own", took)
		}
		if recording.wake != state.wakes.verificationOwed {
			t.Error("the run is woken by another channel than the owed channel's")
		}
		if !slices.Contains(state.runner.started, name) {
			t.Errorf("the boot did not record %q among its jobs: %q", name, state.runner.started)
		}
	})

	t.Run("an entry without the App", func(t *testing.T) {
		t.Parallel()
		state := verificationWriterState(t, database, true, entries)
		for _, client := range []*githubapp.Client{nil, noID} {
			if writer, off := state.verificationWriter(client); writer != nil || off == "" {
				t.Errorf("with the App client %v the boot built %+v (off %q); want no writer and a reason", client, writer, off)
			}
		}
		state.startVerificationWriter()
		if slices.Contains(state.runner.started, name) {
			t.Errorf("the boot started %q with no App key: %q", name, state.runner.started)
		}
	})
}

type bootVerificationEvidence struct {
	verification.Reader
}

func (bootVerificationEvidence) Checks(context.Context, string, verification.PR) ([]verification.Check, error) {
	return nil, nil
}

func (bootVerificationEvidence) Steps(_ context.Context, issue string) ([]workflowstore.StepRead, error) {
	if issue != "NEWBR-1" {
		return nil, nil
	}
	return []workflowstore.StepRead{{Step: workflowstore.Step{
		ID: "accept-before-restart", Kind: workflowstore.StepKindStep, Role: workflowstore.RoleAcceptance, Generation: 1,
		PullRequest: &workflowstore.StepPullRequest{Repo: branchBootRepo, Number: 7}, Result: workflowstore.ResultPassed,
		EndCommit: verificationBootSameHead, MadeBy: model.Actor{Kind: "user", ID: "alice"},
	}}}, nil
}

func (bootVerificationEvidence) LegionPR(context.Context, string, verification.PR, []workflowstore.StepRead) (bool, error) {
	return false, nil
}

type bootVerificationPosts struct {
	posts []mergewindow.HeadPost
}

func (p *bootVerificationPosts) Publish(ctx context.Context, lease *pgxpool.Conn, _ string, posts []mergewindow.HeadPost) (mergewindow.PublishOutcome, error) {
	outcome := mergewindow.PublishOutcome{Complete: true}
	for _, post := range posts {
		if current, err := post.Current(ctx, lease); err != nil {
			return outcome, err
		} else if !current {
			outcome.Superseded++
			continue
		}
		p.posts = append(p.posts, post)
	}
	return outcome, nil
}

func TestVerificationWriterWaitsForTheBootCensusBeforePublishing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := branchBootDatabase(t)
	pool := database.Pool
	if _, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank) values
		('NEWBR-1', 'NEWBR', 1, 'Accepted before restart', '{"kind":"user","id":"alice"}', 'U'),
		('NEWBR-2', 'NEWBR', 2, 'Unaccepted fork', '{"kind":"user","id":"alice"}', 'V')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key) values
		($1, 7, $2, 'feature', 'main', 'open', 'NEWBR-1'),
		($1, 8, $2, 'same-repository', 'main', 'open', 'NEWBR-2')`, branchBootRepo, verificationBootSameHead); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at, complete_read_at, verification_heads_recovered_at)
		values ($1, 'main', $2, '{}', now(), now(), now() - interval '1 hour')`, branchBootRepo, windowOffBase); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, cross_repository)
		values ($1, 7, $2, false), ($1, 8, $2, true)`, branchBootRepo, verificationBootSameHead); err != nil {
		t.Fatal(err)
	}
	_, pem := githubtest.Key(t)
	github, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.verification-boot", ID: 5341305, PEM: pem}, verificationBootGitHub(t))
	if err != nil {
		t.Fatal(err)
	}
	state := verificationWriterState(t, database, true, verification.RepoEntries{{Repo: branchBootRepo, Project: "NEWBR"}})
	if err := state.captureVerificationHeadRecoveryStart(); err != nil {
		t.Fatalf("capture the writer's boot time: %v", err)
	}
	buildVerificationWriterApp(t, state, "https://dispatch.example.test", nil)
	writer, off := state.verificationWriter(github)
	if writer == nil {
		t.Fatalf("the boot built no writer: %s", off)
	}
	posts := &bootVerificationPosts{}
	writer.Reader, writer.Publisher = bootVerificationEvidence{}, posts
	lease, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	writer.PassForTest(ctx, lease)
	if len(posts.posts) != 0 {
		t.Fatalf("before the new boot census, the writer attempted %+v; want no publication from the stale heads", posts.posts)
	}
	var decisions, owed int
	if err := pool.QueryRow(ctx, `select (select count(*) from verification_decisions),
		(select count(*) from verification_owed where issue_key in ('NEWBR-1', 'NEWBR-2') and failures = 0)`).Scan(&decisions, &owed); err != nil {
		t.Fatal(err)
	}
	if decisions != 0 || owed != 2 {
		t.Fatalf("before the new boot census, the writer stored %d decisions and kept %d marks without failure; want zero decisions and both marks", decisions, owed)
	}
	window := delivery.NewWindowReconcile(pool, github, nil, []string{branchBootRepo}, nil).WithOpenHeadRecovery([]string{branchBootRepo})
	if err := window.Pass(ctx); err != nil {
		t.Fatalf("complete the boot census: %v", err)
	}
	writer.PassForTest(ctx, lease)
	for _, post := range posts.posts {
		if post.Head == verificationBootSameHead {
			if post.Conclusion != "failure" {
				t.Fatalf("after the boot census, the writer attempted %s at the fork's head; want failure", post.Conclusion)
			}
			return
		}
	}
	t.Fatalf("after the boot census, the writer attempted %+v; want a failure at the unaccepted fork's head", posts.posts)
}

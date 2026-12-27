package intake_test

import (
	"context"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	nulProject = "ACME"
	nulIssue   = "ACME-12"
	nulRepo    = drainRepo
	nulNumber  = 12
	nulHead    = "5d2a9c4e7b1f0a3c6e9b2d5f8a1c4e7b0d3f6a9c"
)

// A raw review with untrusted text must be acknowledged once. Its only fact is a
// request to refresh merge state, not a decision or a body to store.
func TestAReviewWhoseBodyHoldsNULIsAcknowledgedAsOnlyAMergeStateRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testpg.ClonePool(t, "legion_intake_nul_test")
	seedNULIssue(t, pool, phase.Reviewing, "needs_review", claim.RoleReviewer)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: nulIssue, Repo: nulRepo,
			Number: nulNumber, Branch: "legion/" + nulIssue, Base: "main", HeadSHA: nulHead})
	}); err != nil {
		t.Fatalf("seed the pull request of %s: %v", nulIssue, err)
	}
	seen := make(reviewFacts, 1)
	js, stream, logs, _ := runNULConsumers(t, pool, seen)

	n := strconv.Itoa(nulNumber)
	// The listener's normalizer marshals the review's fields as strings, so the payload carries
	// the NUL as \u0000 and the envelope, which holds the payload as a string, as \\u0000.
	review := drainWebhookEnvelope("nul-review", drainSubjectPrefix+".pr."+n+".review", "review approved on "+nulRepo+"#"+n, map[string]string{
		"kind": "review", "action": "submitted", "repo": nulRepo, "number": n, "title": "change " + n, "parent_kind": "pr",
		"author": "maintainer", "url": "https://github.com/" + nulRepo + "/pull/" + n + "#review", "state": "approved",
		"review_id": "7012", "submitted_at": "2026-11-19T09:00:00Z", "commit_id": nulHead, "head_sha": nulHead,
		"body": "looks good\x00 ship it",
	})
	sent, err := js.Publish(testwait.Context(t), review.subject, review.data)
	if err != nil {
		t.Fatalf("publish %s: %v", review.subject, err)
	}

	acknowledgedOnce(t, stream, "legion-go-"+nulProject+"-github", sent.Sequence, logs)
	select {
	case got := <-seen:
		want := intake.PullRequestReviewRequests{Repo: nulRepo, Number: nulNumber, HeadSHA: nulHead}
		if got != want {
			t.Errorf("a review produced %#v, want only the refresh %#v", got, want)
		}
	default:
		t.Fatal("the consumer acknowledged the review without applying a refresh")
	}
	var decision, kept bool
	if err := pool.QueryRow(ctx, `select
		exists (select 1 from phases where issue = $1 and role = 'reviewer' and decision is not null),
		exists (select 1 from kept_pull_request_facts where source = 'github' and event_id = $2)`,
		nulIssue, review.id).Scan(&decision, &kept); err != nil {
		t.Fatalf("read the effects of the review: %v", err)
	}
	if decision || kept {
		t.Fatalf("the refresh wrote a decision=%t or kept the review payload=%t, want neither", decision, kept)
	}
}

type reviewFacts chan intake.Fact

func (seen reviewFacts) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	select {
	case seen <- fact:
		return intake.Result{}, nil
	case <-ctx.Done():
		return intake.Result{}, ctx.Err()
	}
}

// An issue's title is a person's own text, and Dispatch carries a NUL in it as the JSON escape
// \u0000, which PostgreSQL refuses in a text column (SQLSTATE 22021). An edit the store refused
// would be nacked and delivered again for as long as the daemon runs, and every later event of
// the issue's would wait behind it on the Dispatch consumer. The consumer applies it instead: the
// record's title holds U+FFFD where the NUL was, and the Dispatch consumer delivered the event
// once and acknowledged it.
func TestAnIssueEventWhoseTitleHoldsNULIsAppliedOnceWithAReplacementCharacter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testpg.ClonePool(t, "legion_intake_nul_test")
	seedNULIssue(t, pool, phase.Implementing, "in_progress", claim.RoleImplementer)
	js, stream, logs, feed := runNULConsumers(t, pool)

	subject := "notifications.dispatch.issue." + nulProject + "." + nulIssue + ".issue.updated"
	// Dispatch marshals the event, so its payload carries the NUL as \u0000 and the envelope,
	// which holds the payload as a string, as \\u0000.
	event := drainJSON(map[string]any{
		"id": 4012, "issue_key": nulIssue, "project": nulProject, "seq": 2, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "someone"}, "notify": true, "created_at": "2026-11-19T09:00:00Z",
		"payload": map[string]any{
			"key": nulIssue, "status": "in_progress", "title": "widgets\x00 renamed", "parent": nil, "rank": "M",
			"labels": []string{"legion"}, "resolved_repo": nulRepo, "blocked_by": []string{}, "claim": nil,
		},
	})
	feed.Store(nulIssue, 4012, event)
	sent, err := js.Publish(testwait.Context(t), subject, drainJSON(map[string]any{
		"event_id": "dispatch-4012", "source": "dispatch", "source_event_id": "4012", "topic": subject,
		"dedupe_key": "dispatch-4012", "issued_at": int64(1_795_510_800_000), "payload_summary": nulIssue + " issue updated",
		"payload": string(event), "trace_id": "dispatch-4012",
	}))
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}

	acknowledgedOnce(t, stream, "legion-go-"+nulProject+"-dispatch", sent.Sequence, logs)
	var title string
	if err := pool.QueryRow(ctx, `select title from issues where key = $1`, nulIssue).Scan(&title); err != nil {
		t.Fatalf("read the title of %s: %v", nulIssue, err)
	}
	if want := "widgets\uFFFD renamed"; title != want {
		t.Errorf("the record's title of %s is %q, want %q", nulIssue, title, want)
	}
}

<<<<<<< HEAD
// runNULConsumers runs the daemon's durable consumers on a stream of their own with the handlers
// the daemon runs, applying facts through store.NewPool(pool), the pool every fact of the daemon
// is written through, and reading each Dispatch fact back from the feed it answers, which a row
// fills before it publishes its event. The consumer and the handlers log at warn and above into
// the returned buffer, which is where a refused fact's error, and its SQLSTATE, is to be read.
func runNULConsumers(t *testing.T, pool *pgxpool.Pool, observers ...intake.Handler) (jetstream.JetStream, jetstream.Stream, *testlog.Buffer, *dispatchtest.Feed) {
||||||| merged common ancestors
// runNULConsumers runs the daemon's durable consumers on a stream of their own with the handlers
// the daemon runs, applying facts through store.NewPool(pool), the pool every fact of the daemon
// is written through, and reading each Dispatch fact back from the feed it answers, which a row
// fills before it publishes its event. The consumer and the handlers log at warn and above into
// the returned buffer, which is where a refused fact's error, and its SQLSTATE, is to be read.
// GitHub answers that every reviewer can write to the repository.
func runNULConsumers(t *testing.T, pool *pgxpool.Pool) (jetstream.JetStream, jetstream.Stream, *testlog.Buffer, *dispatchtest.Feed) {
=======
func runNULConsumers(t *testing.T, pool *pgxpool.Pool) (jetstream.JetStream, jetstream.Stream, *testlog.Buffer, *dispatchtest.Feed) {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	t.Helper()
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	logs := &testlog.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: nulProject, Repositories: drainRepositories{}, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 10, nulProject, log)
	feed := &dispatchtest.Feed{}
<<<<<<< HEAD
	// A short acknowledgement window could turn a slow store read into a redelivery.
	consumers, err := intake.OpenConsumers(testwait.Context(t), js, store.NewPool(pool), intake.ConsumerSpec{
||||||| merged common ancestors
	// The window bounds the review's store read (whether its pull request is recorded) and is not
	// the rows' subject: a fixed one let the machine decide whether a slow read was cut and its
	// message delivered a second time, which these rows count. It is testwait.Remaining, so a read
	// a loaded machine makes slow is waited out.
	consumers, err := intake.OpenConsumers(testwait.Context(t), js, store.NewPool(pool), intake.ConsumerSpec{
=======
	// The window bounds the review's store read (whether its pull request is recorded) and is not
	// the rows' subject: a fixed one let the machine decide whether a slow read was cut and its
	// message delivered a second time, which these rows count. It is testwait.Remaining, so a read
	// a loaded machine makes slow is waited out.
	consumers, err := intake.OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), intake.ConsumerSpec{
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
		Project: nulProject, Repositories: []ghrepo.Repository{ghrepo.MustParse(nulRepo)},
		AckWait: testwait.Remaining(t), NakDelay: time.Second, Logger: log, ReadDispatchEvent: feed.Read,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the NUL consumers"),
		ReadHeadCommits: func(context.Context, string, int, string) (*intake.HeadCommits, error) {
			t.Error("a metadata-only review or Dispatch issue event asked GitHub for commits")
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	run, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	handlers := append([]intake.Handler{blockers.NewMirror(records, nulProject), engine, admission}, observers...)
	go func() { done <- consumers.Run(run, handlers...) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	return js, stream, logs, feed
}

// acknowledgedOnce waits for the durable consumer named to acknowledge the message at stream
// sequence seq, the only one its filter takes here, or to deliver it a second time, and fails the
// test unless it delivered that message once and acknowledged it, with what the consumer logged.
// A fact PostgreSQL refuses is naked and delivered again every NakDelay for as long as the
// consumer runs, so the second delivery ends the wait with the redelivery counted, and the wait's
// bound is testwait.Remaining: a fixed one of its own lets a slow store read fail the row. Its
// reads of the consumer end there too (testwait.Context).
func acknowledgedOnce(t *testing.T, stream jetstream.Stream, consumer string, seq uint64, logs *testlog.Buffer) {
	t.Helper()
	requests := testwait.Context(t)
	item, err := stream.Consumer(requests, consumer)
	if err != nil {
		t.Fatalf("read the %s consumer: %v", consumer, err)
	}
	started := time.Now()
	var info *jetstream.ConsumerInfo
	ended := testwait.Holds(testwait.Remaining(t), 50*time.Millisecond, func() bool {
		info, err = item.Info(requests)
		return err == nil && ((info.AckFloor.Stream >= seq && info.NumAckPending == 0) || info.Delivered.Consumer > 1)
	})
	if err != nil {
		t.Fatalf("read the %s consumer's info: %v", consumer, err)
	}
	if !ended || info.Delivered.Consumer != 1 || info.AckFloor.Stream != seq {
		t.Errorf("after %s the %s consumer delivered %d messages and acknowledged through stream sequence %d, want the event at %d delivered once and acknowledged; the consumer logged:\n%s",
			time.Since(started).Round(time.Millisecond), consumer, info.Delivered.Consumer, info.AckFloor.Stream, seq, logs.String())
	}
}

// seedNULIssue records nulIssue as a root standing in at with the status given, as its walk leaves
// it there (recordtest.SeedAt: its plan, the runs before at ended and at's run open under the
// claim of the role working it), slotted, with its Dispatch mirror row, its tree's lifecycle open
// under the workflow and that role's claim, so the admission pass after each fact that runs one
// finds the tree as a running daemon leaves it (seedRedeliveredIssue says why each row is there).
func seedNULIssue(t *testing.T, pool *pgxpool.Pool, at phase.Phase, status string, role claim.Role) {
	t.Helper()
	ctx := context.Background()
	token, err := claim.ProjectToken(nulProject)
	if err != nil {
		t.Fatalf("the project token of %s: %v", nulProject, err)
	}
	held, err := claim.NewToken(token, nulIssue, role)
	if err != nil {
		t.Fatalf("the %s token of %s: %v", role, nulIssue, err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, record.NewStore(), record.Issue{Key: nulIssue, Tree: nulIssue, Project: nulProject, Title: "widgets",
			Phase: at, Generation: 1, Status: status, DispatchStatus: status, Rank: "M", HandedOver: true, LastDispatchSeq: 1,
			Repo: nulRepo, DefaultBranch: "main", GitHubRepo: nulRepo}, at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into dispatch_issues (key, project, status, blockers, dispatch_seq) values ($1, $2, $3, '{}', 1)`,
			nulIssue, nulProject, status); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`,
			token, nulIssue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, $3, $3, $4, 1, 'ses', '/sessions/ses.jsonl', $5, 1, 0, 0, 0, 0)`,
			string(held), token, nulIssue, string(role), string(supervise.StateWorking)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, nulIssue)
		return err
	}); err != nil {
		t.Fatalf("seed %s: %v", nulIssue, err)
	}
}

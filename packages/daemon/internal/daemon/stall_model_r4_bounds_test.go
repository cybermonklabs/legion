package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The model's bound actions run durable local work; they do not pretend a failed API read succeeded.
func smR4MergeBoundRead(t *testing.T, cause string) {
	t.Helper()
	if record.MergeStallBound != 1800*time.Second || classify.NullMergeableTellAfter != 1800*time.Second || classify.NullMergeableFloor != 90*time.Second {
		t.Fatal("model's 90/1800-second merge evidence regions differ from production constants")
	}
	gh := &checkStartGitHub{}
	runner, pool := checkStartOutbox(t, gh)
	due := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	since := due.Add(-1800 * time.Second)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := runner.records.PullRequest(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		pr.CheckedHead, pr.StateReadAt, pr.EvidenceReadAt = pr.HeadSHA, since, since
		pr.NullMergeableReads, pr.NullMergeableSince = 0, time.Time{}
		stall := record.MergeStall{}
		switch cause {
		case "mergeable-null":
			pr.Mergeability, pr.MergeState = record.MergeabilityUnknown, record.MergeStateUnknown
			pr.NullMergeableReads, pr.NullMergeableSince = 1, since
		case "merge-state-unread":
			stall.UnreadSince, stall.Unread = since, "unavailable"
		case "merge-evidence-incomplete":
			pr.Mergeability, pr.MergeState = record.MergeabilityMergeable, record.MergeStateBlocked
			pr.HeadChecks, pr.ReviewsRequested = record.HeadChecksUnread, nil
			stall.IncompleteSince = since
		default:
			t.Fatalf("unknown model merge bound cause %q", cause)
		}
		if err := runner.records.PutPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
		if err := runner.records.PutMergeStall(ctx, tx, pr.Issue, pr.HeadSHA, stall); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(pr.Issue, record.StallRead{What: record.StallReadMergeBound, Number: pr.Number, Head: pr.HeadSHA, Since: due}, due)
		if err != nil {
			return err
		}
		return runner.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatal(err)
	}
	runAt(t, runner, due.Add(-time.Millisecond))
	if got := stallDetails(t, runner, pool, record.StallCause(cause)); len(got) != 0 {
		t.Fatalf("merge-bound row ran before due: %v", got)
	}
	runAt(t, runner, due)
	if got := stallDetails(t, runner, pool, record.StallCause(cause)); len(got) != 1 {
		t.Fatalf("model owes one %s at durable bound, daemon %v", cause, got)
	}
	if got := gh.took(); len(got) != 0 {
		t.Fatalf("local merge bound made API requests: %v", got)
	}
}

func smR4ObservedClose(t *testing.T) {
	t.Helper()
	runner, pool, due := smR4CheckStartSource(t, &checkStartGitHub{}, "startup")
	pull := githubPullRequest{State: "closed", UpdatedAt: time.Now().UTC().Add(time.Millisecond)}
	pull.Head.SHA = "sha-1"
	runner.readPullRequest = func(context.Context, record.PullRequest) (githubrest.Client, githubPullRequest, error) {
		return githubrest.Client{}, pull, nil
	}
	_, pr, err := issueRecord(t.Context(), pool, runner.records, "LEGION-208")
	if err != nil {
		t.Fatal(err)
	}
	runAt(t, runner, due)
	_, pr, err = issueRecord(t.Context(), pool, runner.records, "LEGION-208")
	if err != nil {
		t.Fatal(err)
	}
	if pr == nil || pr.State != record.PullRequestClosed {
		t.Fatalf("observed close left record %+v", pr)
	}
	var got int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind='notice' and payload->>'kind'='pr-closed-unmerged'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("model owes one historical close warning, daemon queued %d", got)
	}
}

func smR4PartialRequiredRead(t *testing.T) {
	t.Helper()
	gh := &checkStartGitHub{rulesets: `{`, runs: []string{`{"total_count":0,"check_runs":[]}`}, statuses: `[]`}
	runner, pool, due := smR4CheckStartSource(t, gh, "startup")
	runAt(t, runner, due)
	if got := stallDetails(t, runner, pool, record.StallChecksMissing); len(got) != 0 {
		t.Fatalf("incomplete required-check evidence invented absence: %v", got)
	}
	var retry time.Time
	if err := pool.QueryRow(t.Context(), `select next_at from outbox where issue='LEGION-208' and kind=$1 and payload->>'what'=$2`,
		string(record.OutboxKindStallRead), string(record.StallReadCheckStart)).Scan(&retry); err != nil {
		t.Fatal(err)
	}
	if !retry.After(due) {
		t.Fatalf("partial model read was not durably retried: due %s next %s", due, retry)
	}
	gh.rulesets = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"unit"}]}}]`
	runAt(t, runner, retry)
	if got := stallDetails(t, runner, pool, record.StallChecksMissing); len(got) != 1 || got[0] != "unit" {
		t.Fatalf("complete model snapshot owes missing unit, daemon %v", got)
	}
}

func smR4QueueRead(t *testing.T, held bool) {
	t.Helper()
	for _, result := range []string{"unmerged", "five failed", "merged"} {
		t.Run(result, func(t *testing.T) {
			gh := &checkStartGitHub{rulesets: `[]`, runs: []string{`{"total_count":0,"check_runs":[]}`}, statuses: `[]`}
			runner, pool := checkStartOutbox(t, gh)
			w := workflowRuntime{pool: pool, handlers: runner.handlers, log: runner.log}
			runner.applyMergeability = w.applyMergeability
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := runner.records.Issue(ctx, tx, "LEGION-208")
				if err != nil {
					return err
				}
				issue.Phase, issue.Status = phase.Merging, "merging"
				if held {
					issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Merging}
				}
				return runner.records.PutIssue(ctx, tx, *issue)
			}); err != nil {
				t.Fatal(err)
			}
			read := runner.readPullRequest
			calls := 0
			runner.readPullRequest = func(ctx context.Context, pr record.PullRequest) (githubrest.Client, githubPullRequest, error) {
				calls++
				if result == "five failed" {
					return githubrest.Client{}, githubPullRequest{}, errors.New("model unavailable queue read")
				}
				client, _, err := read(ctx, pr)
				pull := githubPullRequest{State: "open", UpdatedAt: time.Now().UTC(), Merged: result == "merged", MergeCommitSHA: "model-merged"}
				pull.Head.SHA = pr.HeadSHA
				return client, pull, err
			}
			attempts := 1
			if result == "five failed" {
				attempts = 5
			}
			for attempt := range attempts {
				err := runner.mergeQueueRead(t.Context(), record.OutboxRow{ID: 907, Issue: "LEGION-208", Attempts: attempt},
					record.MergeQueueRead{Number: 86, Head: "sha-1"})
				if calls != attempt+1 {
					t.Fatalf("model owed read %d, daemon made %d (error %v)", attempt+1, calls, err)
				}
				if attempt < attempts-1 {
					if err == nil {
						t.Fatal("failed queue read forgot its retry")
					}
				} else if err != nil {
					t.Fatal(err)
				}
				var count int
				if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue='LEGION-208' and kind='merge_queue_removal'`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				want := 0
				if attempt == attempts-1 && result != "merged" {
					want = 1
				}
				if count != want {
					t.Fatalf("model queue result %s at attempt %d owes %d removal rows, daemon %d", result, attempt+1, want, count)
				}
			}
			if result == "merged" {
				_, pr, err := issueRecord(t.Context(), pool, runner.records, "LEGION-208")
				if err != nil || pr == nil || pr.State != record.PullRequestMerged {
					t.Fatalf("merged queue read left record %+v, error %v", pr, err)
				}
			} else {
				var unread bool
				if err := pool.QueryRow(t.Context(), `select coalesce((payload->>'unread')::boolean,false) from outbox where issue='LEGION-208' and kind='merge_queue_removal'`).Scan(&unread); err != nil {
					t.Fatal(err)
				}
				if unread != (result == "five failed") {
					t.Fatalf("model queue read %s: daemon unread=%t", result, unread)
				}
			}
		})
	}
}

func smR4AcquisitionRead(t *testing.T, origin string) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "handoff")
	var up atomic.Bool
	var calls atomic.Int32
	w := readRuntime(pool, unavailableGitHub(t, &up, &calls), quietLogger())
	runner := secondReadRunner(w)
	runner.readIssue = w.readIssuePullRequest
	if origin == "handoff" {
		handOff(t, w, "CAPTURE-1")
	} else {
		w.readIssuesAtStart(context.Background())
	}
	testwait.Eventually(t, "the model source action to owe its acquisition", func() bool {
		return len(acquisitions(t, pool)) == 1
	})
	since := acquisitions(t, pool)[0].read.Since
	runAt(t, runner, since.Add(1800*time.Second-time.Millisecond))
	if len(readUnavailableNotices(t, pool)) != 0 {
		t.Fatal("acquisition warned before model boundary")
	}
	runAt(t, runner, since.Add(1800*time.Second))
	runAt(t, runner, since.Add(45*time.Minute))
	if got := readUnavailableNotices(t, pool); len(got) != 1 {
		t.Fatalf("model owes one acquisition history Notice, daemon %q", got)
	}
	if got := acquisitions(t, pool); len(got) != 1 || got[0].read.Head != "" || !got[0].read.Since.Equal(since) {
		t.Fatalf("model keeps no-head acquisition and original clock, daemon %+v", got)
	}
}

// Arm through a real source. The executor must consume this producer's row, not a test's copy.
func smR4CheckStartSource(t *testing.T, gh *checkStartGitHub, origin string) (*outbox, *store.Pool, time.Time) {
	t.Helper()
	runner, pool := checkStartOutbox(t, gh)
	seen := time.Now().UTC().Truncate(time.Millisecond)
	engine := workflow.New(runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: func() time.Time { return seen }}, quietLogger())
	runner.handlers = []intake.Handler{engine}
	if origin == "head" || origin == "reopen" {
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			pr, err := runner.records.PullRequest(ctx, tx, "LEGION-208")
			if err != nil {
				return err
			}
			if origin == "head" {
				pr.HeadSHA = "before-r4-head"
			} else {
				pr.State = record.PullRequestClosed
			}
			return runner.records.PutPullRequest(ctx, tx, *pr)
		}); err != nil {
			t.Fatal(err)
		}
		if origin == "head" {
			applyFact(t, pool, "r4", "source-head", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "sha-1", Before: "before-r4-head", UpdatedAt: seen}, engine)
		} else {
			applyFact(t, pool, "r4", "source-reopen", intake.PullRequestOpened{Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "sha-1", Reopened: true, UpdatedAt: seen}, engine)
		}
	} else if err := (&workflowRuntime{pool: pool, engine: engine, log: runner.log, dispatchProject: "LEGION"}).armCheckStarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(t.Context(), `select payload,next_at from outbox where issue='LEGION-208' and kind=$1 and payload->>'what'=$2`, string(record.OutboxKindStallRead), string(record.StallReadCheckStart))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var found int
	var due time.Time
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload, &due); err != nil {
			t.Fatal(err)
		}
		var read record.StallRead
		if err := json.Unmarshal(payload, &read); err != nil {
			t.Fatal(err)
		}
		if read.Number != 86 || read.Head != "sha-1" || !read.Since.Equal(seen) || !due.Equal(seen.Add(883*time.Second)) {
			t.Fatalf("R4 check-start source queued %+v due %s; model wants this head observed at %s and 883s later", read, due, seen)
		}
		found++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if found != 1 {
		t.Fatalf("R4 check-start source queued %d reads, want exactly one", found)
	}
	_, pr, err := issueRecord(t.Context(), pool, runner.records, "LEGION-208")
	if err != nil {
		t.Fatal(err)
	}
	if pr == nil || pr.CheckStart.Head != "sha-1" || !pr.CheckStart.Since.Equal(seen) {
		t.Fatalf("R4 check-start source row and durable arming disagree: %+v", pr)
	}
	return runner, pool, due
}

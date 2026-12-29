package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A replay, or a second read of the same delivered snapshot, records the run's delivery once: at
// the first protected merge, never moved to a later pull request or a later time.
func TestTheRunDeliveryAtADispatchMergeIsRecordedOnce(t *testing.T) {
	t.Parallel()
	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool := st.Pool()
	records := record.NewStore()
	const key = "LEGION-8"
	admitted := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
		Project: "LEGION", Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", HandedOver: true, Rank: "U"}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	// The method is reached through an interface, so this file still compiles against a product
	// without it; there the test fails at its first delivery instead of breaking the package.
	runDelivery, ok := any(engine).(interface {
		DeliverRunAtMerge(ctx context.Context, tx pgx.Tx, key string, pulls []record.PullRequest) error
	})
	deliver := func(pulls ...record.PullRequest) {
		t.Helper()
		if !ok {
			t.Fatalf("the engine records no run delivery at a Dispatch merge: workflow.Engine has no DeliverRunAtMerge")
		}
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return runDelivery.DeliverRunAtMerge(ctx, tx, key, pulls)
		}); err != nil {
			t.Fatalf("record the delivery of %s: %v", key, err)
		}
	}
	read := func() (at *time.Time, repo *string, number *int) {
		t.Helper()
		if err := pool.QueryRow(context.Background(), `select delivered_at, delivery_pr_repo, delivery_pr_number from flow_runs
			where project = $1 and issue = $2 and ended_at is null`, admitted.Project, key).Scan(&at, &repo, &number); err != nil {
			t.Fatalf("read the open flow run of %s: %v", key, err)
		}
		return at, repo, number
	}
	// Control: an issue with no record and no run takes no delivery and fails nothing.
	deliver(record.PullRequest{Repo: "acme/widgets", Number: 41})
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, admitted); err != nil {
			return err
		}
		return records.OpenFlowRun(ctx, tx, admitted, time.Now().UTC().Add(-time.Hour), "admission", false)
	}); err != nil {
		t.Fatalf("admit %s and open its flow run: %v", key, err)
	}
	if at, _, _ := read(); at != nil {
		t.Fatalf("premise: the open run of %s is already delivered at %v", key, at)
	}
	deliver(record.PullRequest{Repo: "acme/widgets", Number: 41})
	first, repo, number := read()
	if first == nil || repo == nil || *repo != "acme/widgets" || number == nil || *number != 41 {
		t.Fatalf("the run of %s delivered %v %v#%v, want acme/widgets#41", key, first, repo, number)
	}
	deliver(record.PullRequest{Repo: "acme/widgets", Number: 41})
	deliver(record.PullRequest{Repo: "acme/widgets", Number: 42}, record.PullRequest{Repo: "acme/widgets", Number: 41})
	again, repo, number := read()
	if again == nil || !again.Equal(*first) || *repo != "acme/widgets" || *number != 41 {
		t.Fatalf("a replay moved the delivery of %s to %v %v#%v, want %v acme/widgets#41", key, again, repo, number, first)
	}
	var runs int
	if err := pool.QueryRow(context.Background(), `select count(*) from flow_runs where issue = $1 and delivered_at is not null`, key).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("%s has %d delivered runs, want one: %v", key, runs, err)
	}
}

// runDeliveryCase is a sequence of Dispatch reads of the merged pull requests of LEGION-8, in
// acme/widgets. seen and legacy are merges the daemon saw before its run began (a minute before) or
// before the flow record; otherIssue are pull requests Dispatch links to LEGION-9; fork are links of
// LEGION-8 the daemon refused as a fork's. reads holds each read's pull requests in the snapshot's
// order. The run opens an hour before the first read, or after it where opensAfterFirstRead.
type runDeliveryCase struct {
	name                           string
	seen, legacy, otherIssue, fork []int
	reads                          [][]int
	opensAfterFirstRead            bool
	want                           int
}

// runDeliveryOfReads runs tc's reads and answers the pull request the run delivered, 0 for none.
// Once a read records a delivery, a later read that moves it or records another fails the test.
func runDeliveryOfReads(t *testing.T, tc runDeliveryCase) int {
	t.Helper()
	pool := openOutboxStore(t, isolatedOutboxPool(t)).Pool()
	records := record.NewStore()
	const key, other, repo = "LEGION-8", "LEGION-9", "acme/widgets"
	issueOf := func(key string) record.Issue {
		return record.Issue{Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: key, Project: "LEGION", Title: key,
			Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U"}
	}
	began := time.Now().UTC().Add(-time.Hour)
	seed := func(what string, write func(ctx context.Context, tx pgx.Tx) error) {
		t.Helper()
		if err := store.Transact(context.Background(), pool, write); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	links := func(numbers []int) []record.PullRequestLink {
		var linked []record.PullRequestLink
		for _, number := range numbers {
			linked = append(linked, record.PullRequestLink{Repo: repo, Number: number})
		}
		return linked
	}
	seed("admit "+key+" and "+other+" and record the merges and links seen before the run", func(ctx context.Context, tx pgx.Tx) error {
		for _, admitted := range []record.Issue{issueOf(key), issueOf(other)} {
			if err := recordtest.WriteIssue(ctx, tx, records, admitted); err != nil {
				return err
			}
		}
		return seedRunDeliveryRecords(ctx, tx, records, tc, began, links)
	})
	openRun := func() {
		seed("open the flow run of "+key, func(ctx context.Context, tx pgx.Tx) error {
			return records.OpenFlowRun(ctx, tx, issueOf(key), began, "admission", false)
		})
	}
	if !tc.opensAfterFirstRead {
		openRun()
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	runDelivery, ok := any(engine).(interface {
		DeliverRunAtMerge(ctx context.Context, tx pgx.Tx, key string, pulls []record.PullRequest) error
	})
	if !ok {
		t.Fatalf("the engine records no run delivery at a Dispatch merge: workflow.Engine has no DeliverRunAtMerge")
	}
	var firstAt *time.Time
	firstNumber := 0
	for at, read := range tc.reads {
		if at == 1 && tc.opensAfterFirstRead {
			began = time.Now().UTC()
			openRun()
		}
		pulls := make([]record.PullRequest, 0, len(read))
		for _, number := range read {
			pulls = append(pulls, record.PullRequest{Repo: repo, Number: number})
		}
		seed(fmt.Sprintf("read %d of %s's merged pull requests %v", at, key, read), func(ctx context.Context, tx pgx.Tx) error {
			return runDelivery.DeliverRunAtMerge(ctx, tx, key, pulls)
		})
		var runs int
		var deliveredAt *time.Time
		var number *int
		if err := pool.QueryRow(context.Background(), `select (select count(*) from flow_runs where issue = $1 and delivered_at is not null),
			(select delivered_at from flow_runs where issue = $1 and ended_at is null),
			(select delivery_pr_number from flow_runs where issue = $1 and ended_at is null)`, key).Scan(&runs, &deliveredAt, &number); err != nil {
			t.Fatalf("read the runs of %s after read %d: %v", key, at, err)
		}
		switch {
		case runs > 1:
			t.Fatalf("read %d left %d delivered runs of %s, want at most one", at, runs, key)
		case firstAt != nil && (deliveredAt == nil || !deliveredAt.Equal(*firstAt) || number == nil || *number != firstNumber):
			t.Fatalf("read %d moved the delivery of %s from #%d at %v to %v at %v", at, key, firstNumber, firstAt, number, deliveredAt)
		case firstAt == nil && deliveredAt != nil && number != nil:
			firstAt, firstNumber = deliveredAt, *number
		}
	}
	return firstNumber
}

// seedRunDeliveryRecords writes what the daemon holds of tc's pull requests before the first read:
// LEGION-8's merges seen a minute before began, its legacy merges, LEGION-9's links (Dispatch lets one
// pull request link one issue), and LEGION-8's links refused as a fork's.
func seedRunDeliveryRecords(ctx context.Context, tx pgx.Tx, records *record.Postgres, tc runDeliveryCase, began time.Time,
	links func([]int) []record.PullRequestLink) error {
	const key, other, repo = "LEGION-8", "LEGION-9", "acme/widgets"
	for _, number := range tc.seen {
		if err := records.ObserveFlowMerge(ctx, tx, "LEGION", record.PullRequest{Repo: repo, Number: number, Issue: key}, began.Add(-time.Minute)); err != nil {
			return err
		}
	}
	for _, number := range tc.legacy {
		if _, err := tx.Exec(ctx, `insert into flow_merge_observations (project, repo, number, issue, first_recorded_at)
			values ('LEGION', $1, $2, $3, '-infinity')`, repo, number, key); err != nil {
			return err
		}
	}
	if err := records.ReplacePullRequestLinks(ctx, tx, other, links(tc.otherIssue)); err != nil {
		return err
	}
	if err := records.ReplacePullRequestLinks(ctx, tx, key, links(tc.fork)); err != nil {
		return err
	}
	for _, number := range tc.fork {
		if err := records.SetPullRequestLinkRefused(ctx, tx, repo, number, record.LinkRefusedFork); err != nil {
			return err
		}
	}
	return nil
}

// The snapshot links no pull request to an attempt or a run and carries no merge time. A merged pull
// request is the run's delivery only where it is the one pull request of the read that can be the
// run's: the daemon first saw it merged in the run, not before it began or before the flow record (a
// legacy merge), and holds it as no other issue's and no fork's. An ambiguous match gets no credit; a
// wrong pull request never gets it, in either arrival order or list order; a replay moves nothing.
func TestARunDeliveryAtADispatchMergeNeedsTheOnePullRequestOfTheRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []runDeliveryCase{
		{name: "(a) the merge seen before its run opens, then read in the run", reads: [][]int{{42}, {42}}, opensAfterFirstRead: true},
		{name: "(a) control: the run open, then its merge", reads: [][]int{{42}}, want: 42},
		{name: "(b) two merged pull requests", reads: [][]int{{41, 42}}},
		{name: "(b) two merged pull requests in the other order", reads: [][]int{{42, 41}}},
		{name: "(c) a pull request merged before the run began", seen: []int{41}, reads: [][]int{{41}}},
		{name: "(c) a pull request merged before the run, read ahead of the run's own", seen: []int{41}, reads: [][]int{{41, 42}}, want: 42},
		{name: "(c) a pull request merged before the run, read after the run's own", seen: []int{41}, reads: [][]int{{42, 41}}, want: 42},
		{name: "(c) a legacy merge", legacy: []int{41}, reads: [][]int{{41}}},
		{name: "(c) a legacy merge, read ahead of the run's own", legacy: []int{41}, reads: [][]int{{41, 42}}, want: 42},
		{name: "(d) another issue's pull request", otherIssue: []int{41}, reads: [][]int{{41}}},
		{name: "(d) another issue's pull request, read ahead of the run's own", otherIssue: []int{41}, reads: [][]int{{41, 42}}, want: 42},
		{name: "(e) a fork merge", fork: []int{41}, reads: [][]int{{41}}},
		{name: "(e) a fork merge, read ahead of the run's own", fork: []int{41}, reads: [][]int{{41, 42}}, want: 42},
		{name: "(f) the same read twice", reads: [][]int{{42}, {42}}, want: 42},
		{name: "(f) a later read with another merge ahead of the delivered one", reads: [][]int{{42}, {43, 42}}, want: 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := runDeliveryOfReads(t, tc); got != tc.want {
				t.Fatalf("the reads %v (seen before the run %v, legacy %v, another issue's %v, forks %v, run opened after the first read: %t) "+
					"delivered the run at #%d, want #%d (0: no delivery)", tc.reads, tc.seen, tc.legacy, tc.otherIssue, tc.fork, tc.opensAfterFirstRead, got, tc.want)
			}
		})
	}
}

func TestNativeFlowDeliveryAcrossReopen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		oldWasMerged bool
	}{
		{name: "closed_unmerged_can_deliver_in_next_run"},
		{name: "undated_replay_keeps_original_delivery", oldWasMerged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key, project, repo = "LEGION-8", "LEGION", "acme/widgets"
			const firstPull, nextPull = 42, 43
			ctx := t.Context()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			pool, records := st.Pool(), record.NewStore()
			now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
			firstOutcome := now.Add(time.Minute)
			secondOutcome := now.Add(4 * time.Minute)
			log := quietLogger()
			engine := workflow.New(records, workflow.Config{Project: project, Clock: func() time.Time { return now }}, log, workflowtest.Core)
			w := &workflowRuntime{pool: pool, records: records, engine: engine}
			issue := record.Issue{Key: key, Tree: key, Project: project, Title: key, Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Phase: phase.Admitted, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", HandedOver: true, Rank: "U"}
			write := func(what string, f func(context.Context, pgx.Tx) error) {
				t.Helper()
				if err := store.TransactScoped(ctx, pool, what, treelock.Exclusive(), f); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			openRun := func(id *int64) func(context.Context, pgx.Tx) error {
				return func(ctx context.Context, tx pgx.Tx) error {
					if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
						return err
					}
					if err := records.OpenFlowRun(ctx, tx, issue, now, "admission", false); err != nil {
						return err
					}
					return tx.QueryRow(ctx, `select id from flow_runs where project = $1 and issue = $2 and ended_at is null`, project, key).Scan(id)
				}
			}
			var firstRun, nextRun int64
			write("open the first flow run", openRun(&firstRun))
			apply := func(snapshot dispatch.WorkflowSnapshot) {
				t.Helper()
				if err := w.closeDelivered(ctx, snapshot); err != nil {
					t.Fatalf("apply workflow revision %d: %v", snapshot.Revision, err)
				}
			}
			wantRun := func(id int64, ended bool, wantAt time.Time, wantNumber int) {
				t.Helper()
				var wasEnded bool
				var deliveredAt *time.Time
				var repository *string
				var number *int
				err := pool.QueryRow(ctx, `select ended_at is not null, delivered_at, delivery_pr_repo, delivery_pr_number
					from flow_runs where project = $1 and issue = $2 and id = $3`, project, key, id).Scan(&wasEnded, &deliveredAt, &repository, &number)
				if err != nil || wasEnded != ended {
					t.Fatalf("run %d ended = %t, want %t: %v", id, wasEnded, ended, err)
				}
				if wantAt.IsZero() {
					if deliveredAt != nil || repository != nil || number != nil {
						t.Fatalf("run %d recorded delivery at %v for %v#%v, want none", id, deliveredAt, repository, number)
					}
					return
				}
				if deliveredAt == nil || !deliveredAt.Equal(wantAt) || repository == nil || *repository != repo || number == nil || *number != wantNumber {
					t.Fatalf("run %d recorded delivery at %v for %v#%v, want %s#%d at %v", id, deliveredAt, repository, number, repo, wantNumber, wantAt)
				}
			}
			var firstCredit time.Time
			var firstCreditedPull int
			oldPull := record.PullRequest{Issue: key, Repo: repo, Number: firstPull, Branch: "legion/LEGION-8",
				Base: "main", HeadSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", State: record.PullRequestClosed}
			now = firstOutcome
			first := deliveredSnapshot(key, nil)
			if tc.oldWasMerged {
				oldPull.State, oldPull.MergeSHA, oldPull.MergedAsOwn = record.PullRequestMerged, first.PullRequests[0].Merge, true
				firstCredit, firstCreditedPull = firstOutcome, firstPull
			} else {
				first.PullRequests[0].State, first.PullRequests[0].Merge, first.PullRequests[0].Protected = "closed", "", false
				first.Attempts[0].Delivered = false
			}
			write("save the first pull's final state", func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPullRequest(ctx, tx, oldPull)
			})
			apply(first)
			wantRun(firstRun, false, firstCredit, firstCreditedPull)
			now = now.Add(time.Minute)
			write("end and clear the original generation", func(ctx context.Context, tx pgx.Tx) error {
				if err := records.EndFlowRun(ctx, tx, issue, now, "done"); err != nil {
					return err
				}
				return engine.ClearGeneration(ctx, tx, issue, now)
			})
			var wasCleared bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from cleared_pull_requests where repo = $1 and number = $2 and issue = $3)
				and not exists (select 1 from pull_requests where repo = $1 and number = $2)`, repo, firstPull, key).Scan(&wasCleared); err != nil || !wasCleared {
				t.Fatalf("cleared original pull = %t, want only its tombstone: %v", wasCleared, err)
			}
			issue.Generation++
			now = now.Add(time.Minute)
			write("open the next flow run", openRun(&nextRun))
			if nextRun == firstRun {
				t.Fatalf("reopen reused the ended run %d", firstRun)
			}
			wantRun(firstRun, true, firstCredit, firstCreditedPull)
			wantRun(nextRun, false, time.Time{}, 0)

			now = secondOutcome
			merged := deliveredSnapshot(key, func(s *dispatch.WorkflowSnapshot) {
				s.Revision++
				s.Plan.Generation = 2
			})
			apply(merged)
			wantNumber := firstPull
			if tc.oldWasMerged {
				wantRun(nextRun, false, time.Time{}, 0)
				var observed time.Time
				if err := pool.QueryRow(ctx, `select first_recorded_at from flow_merge_observations
					where project = $1 and repo = $2 and number = $3 and issue = $4`, project, repo, firstPull, key).Scan(&observed); err != nil || !observed.Equal(firstOutcome) {
					t.Fatalf("first observation after undated replay = %v, want %v: %v", observed, firstOutcome, err)
				}
				merged.Revision++
				merged.PullRequests[0].Number = nextPull
				merged.PullRequests[0].Head = "cccccccccccccccccccccccccccccccccccccccc"
				merged.PullRequests[0].Merge = "dddddddddddddddddddddddddddddddddddddddd"
				merged.Checks[0].Head = merged.PullRequests[0].Merge
				apply(merged)
				wantNumber = nextPull
			}
			wantRun(nextRun, false, secondOutcome, wantNumber)
			now = now.Add(time.Minute)
			apply(merged)
			wantRun(firstRun, true, firstCredit, firstCreditedPull)
			wantRun(nextRun, false, secondOutcome, wantNumber)
		})
	}
}

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	forwardDeliveryOld  = "1111111111111111111111111111111111111111"
	forwardDeliveryHead = "2222222222222222222222222222222222222222"
	forwardDeliveryApp  = "legion-reviewer[bot]"
)

type forwardDeliveryRig struct {
	*retroOutboxRig
	issue   record.Issue
	message record.MergeForwardMessage
	token   claim.Token
	machine *supervise.Machine
}

func newForwardDeliveryRig(t *testing.T, state supervise.ClaimState) *forwardDeliveryRig {
	t.Helper()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Project: "LEGION", Tree: "LEGION-208", Title: "Read a forward head", Phase: phase.Merging, Generation: 1, Status: "in_progress"}
	r := &forwardDeliveryRig{retroOutboxRig: newRetroOutboxRig(t, []record.Issue{issue}), issue: issue,
		token: mustClaimToken(t, issue.Key, claim.RoleReviewer),
		message: record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardReview, Head: forwardDeliveryOld,
			Landed: forwardDeliveryHead, Base: "main", Phase: phase.Merging, PullRequest: 86}}
	r.sup.deps.PhaseHolds = (&workflowRuntime{pool: r.pool, records: r.records}).phaseHolds
	r.runner.handlers = []intake.Handler{workflow.New(r.records, workflow.Config{Project: "legion", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: forwardDeliveryApp}, quietLogger())}
	r.runner.notices = &holderPublisher{}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 86,
			Branch: "legion/LEGION-208", Base: "main", State: record.PullRequestOpen, HeadSHA: forwardDeliveryHead,
			MergeForward: &record.MergeForward{Head: forwardDeliveryOld, Landed: forwardDeliveryHead, Base: "main", Role: claim.RoleMerger,
				Phase: phase.Merging, AskedAt: time.Now(), Read: &record.ForwardRead{State: record.ForwardNeedsReview}}}); err != nil {
			return err
		}
		// The completed ordinary review's task must not replace the independent read at recovery.
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, Claim: r.token,
			Entry: 1, EntryTask: "obsolete ordinary review task"}); err != nil {
			return err
		}
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Rounds: 3})
	}); err != nil {
		t.Fatal(err)
	}
	if state == supervise.StateReady {
		launchedClaim(t, r.sup, issue.Tree, issue.Key, claim.RoleReviewer)
		r.machine, _ = r.sup.Machine(r.token)
	} else {
		if state != "" {
			held := supervise.Claim{Token: r.token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleReviewer, State: state, Generation: 1}
			if state != supervise.StateQueued {
				held.Session, held.SessionFile = "ses-reviewer", filepath.Join(t.TempDir(), "session.jsonl")
			}
			var err error
			r.machine, _, err = r.sup.Create(r.ctx, held, "")
			if err != nil {
				t.Fatal(err)
			}
		}
		r.sup.deps.Conns.(*fake.Conns).Register(r.token, fake.NewConn())
	}
	return r
}

func (r *forwardDeliveryRig) read() *record.PullRequest {
	r.t.Helper()
	var pr *record.PullRequest
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequest(ctx, tx, r.issue.Key)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return pr
}

func (r *forwardDeliveryRig) held() {
	r.t.Helper()
	pr := r.read()
	if pr == nil || pr.HeadSHA != forwardDeliveryHead || pr.MergeForward == nil || pr.MergeForward.Read == nil ||
		pr.MergeForward.Read.State != record.ForwardNeedsReview || pr.MergeForward.Read.Session != "" {
		r.t.Fatalf("the unread head was released: %+v", pr)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.issue.Key)
		if err != nil {
			return err
		}
		if issue.Phase != phase.Merging {
			return fmt.Errorf("the read moved to %s", issue.Phase)
		}
		rows, err := r.records.Phases(ctx, tx, r.issue.Key)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Role == claim.RoleImplementer && row.Rounds != 3 {
				return fmt.Errorf("the read changed the review count to %d", row.Rounds)
			}
		}
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
	var releases int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = $2
		and payload->>'step' in ($3, $4)`, r.issue.Key, string(record.OutboxKindMergeForward),
		string(record.MergeForwardApproved), string(record.MergeForwardLanded)).Scan(&releases); err != nil || releases != 0 {
		r.t.Fatalf("merger releases before exact-head approval = %d, %v", releases, err)
	}
}

func (r *forwardDeliveryRig) restart() {
	r.t.Helper()
	r.sup.stop()
	stored, err := r.st.Claims(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	restarted := newSupervisor(r.ctx, r.st, "legion", r.t.TempDir(), quietLogger())
	restarted.deps = r.sup.deps
	restarted.deps.Conns = fake.NewConns()
	restarted.deps.Conns.(*fake.Conns).Register(r.token, fake.NewConn())
	r.t.Cleanup(restarted.stop)
	if _, err := restarted.restore(r.ctx, stored); err != nil {
		r.t.Fatal(err)
	}
	r.sup, r.runner.supervisor = restarted, restarted
	var found bool
	r.machine, found = restarted.Machine(r.token)
	if !found {
		r.t.Fatal("restart lost the reviewer claim")
	}
}

func (r *forwardDeliveryRig) recoveryState() string {
	r.t.Helper()
	var rows json.RawMessage
	err := r.pool.QueryRow(r.ctx, `select coalesce(jsonb_agg(to_jsonb(o) order by o.id), '[]'::jsonb)
		from outbox o where o.issue = $1`, r.issue.Key).Scan(&rows)
	held := r.machine.Claim()
	return fmt.Sprintf("claim=%+v pending=%+v outbox=%s (read error=%v)", held, held.Pending, rows, err)
}

func (r *forwardDeliveryRig) refusedRow() (record.OutboxRow, error) {
	r.t.Helper()
	made := time.Now().Add(-time.Minute)
	if ready := r.machine.Claim().LastReady; !ready.IsZero() {
		made = ready.Add(-time.Minute)
	}
	row := leasedOutboxRow(r.t, r.pool, r.records, mustOutboxRow(r.t, r.issue.Key, r.message, made))
	failure := r.runner.execute(r.ctx, row)
	if !errors.Is(failure, errKeptRoleMessageRoleNotComing) && !errors.Is(failure, errKeptRoleMessagePastItsHour) {
		r.t.Fatalf("executor returned %v, want a visible kept-delivery failure", failure)
	}
	if !permanentRefusal(row, failure) {
		r.t.Fatalf("the ended read has no durable refusal: %v", failure)
	}
	return row, failure
}

// Negative control: returning nil for ended delivery in mergeForwardMessage loses
// the only read. This test requires both its refusal rows and the real recovered task.
func TestAnEndedForwardReadRemainsVisibleAndRecoverable(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateFailed, supervise.StateRetired, supervise.StateReady} {
		t.Run(string(state), func(t *testing.T) {
			r := newForwardDeliveryRig(t, state)
			if state == supervise.StateReady {
				// Count the hour from the last ready, which is later than the row's making.
				bound := r.machine.Claim().LastReady.Add(keptRoleMessageHoldBound)
				r.runner.now = func() time.Time { return bound.Add(-time.Nanosecond) }
				r.runner.notices.(*holderPublisher).setAbsent(notify.RoleTopicPrefix + string(r.token))
				before := mustOutboxRow(t, r.issue.Key, r.message, r.machine.Claim().LastReady.Add(-time.Minute))
				if err := r.runner.execute(r.ctx, before); !errors.Is(err, wait.ErrWaiting) || permanentRefusal(before, err) {
					t.Fatalf("read just before its hour = %v, want a recoverable delivery wait", err)
				}
				r.runner.now = func() time.Time { return bound }
			}
			row, failure := r.refusedRow()
			r.runner.settle(r.ctx, row, failure)
			r.held()
			starts := startRequestsOf(t, r.pool, r.issue.Key)
			// The start carries the round's metadata (workflow.StartRow), so the claim's send adds
			// no second copy of the round's sentences.
			if len(starts) != 1 || starts[0].Phase != "" || starts[0].Entry != 0 || starts[0].Claim != r.token ||
				!starts[0].RoundNamed || starts[0].ForwardRead == nil ||
				*starts[0].ForwardRead != (record.ForwardMergeRead{Number: 86, OldHead: forwardDeliveryOld, Head: forwardDeliveryHead}) {
				t.Fatalf("the refused read left no exact-head independent assignment: %+v", starts)
			}
			for _, kind := range []record.OutboxKind{record.OutboxKindDispatchMessage, record.OutboxKindNotice} {
				var raw json.RawMessage
				if err := r.pool.QueryRow(r.ctx, `select payload from outbox where issue = $1 and kind = $2`, r.issue.Key, string(kind)).Scan(&raw); err != nil {
					t.Fatalf("the refusal has no %s: %v", kind, err)
				}
				for _, fact := range []string{forwardDeliveryOld, forwardDeliveryHead, string(r.token)} {
					if !strings.Contains(string(raw), fact) {
						t.Fatalf("%s omits %q: %s", kind, fact, raw)
					}
				}
			}
			if rowsOf(t, r.pool, record.OutboxKindMergeForward) != 0 {
				t.Fatal("the refused request did not finish with its follow-up")
			}
			if state == supervise.StateReady {
				if err := r.machine.Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: supervise.SuspendedByOperator}); err != nil {
					t.Fatal(err)
				}
			}
			// A daemon restart must reconstruct the read from disk, not the old
			// ordinary-review entry. Plant that obsolete delivery too, as a failed
			// review process can leave it for the normal phase fence to retire.
			if err := r.st.PutDelivery(r.ctx, r.token, supervise.Delivery{ID: "obsolete-review", Task: "obsolete ordinary review task",
				Phase: phase.Reviewing, Generation: 1, Entry: 1, QueuedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			r.restart()
			r.held()
			if pending := r.machine.Claim().Pending; pending == nil || pending.ID != "obsolete-review" ||
				pending.Task != "obsolete ordinary review task" || pending.Phase != phase.Reviewing || pending.Entry != 1 {
				t.Fatalf("restart did not restore the planted obsolete delivery: %s", r.recoveryState())
			}
			r.runner.hold = func(row record.OutboxRow) bool { return row.Kind != record.OutboxKindSupervise }
			if err := r.runner.RunOnce(r.ctx); err != nil {
				t.Fatal(err)
			}
			// RunOnce makes one attempt, not a running outbox lane. The launch
			// still holds the obsolete task, so the new assignment must wait.
			var attempts int
			var retryAt time.Time
			var why string
			if err := r.pool.QueryRow(r.ctx, `select attempts, next_at, last_error from outbox
				where issue = $1 and kind = $2`, r.issue.Key, string(record.OutboxKindSupervise)).
				Scan(&attempts, &retryAt, &why); err != nil || attempts != 1 || !strings.Contains(why, supervise.ErrDeliveryPending.Error()) {
				t.Fatalf("recovery did not wait behind the obsolete delivery: %v; %s", err, r.recoveryState())
			}
			readyUpAs(r.ctx, t, r.machine, r.token, "ses-reviewer")
			// Ready runs the production phase fence and retires the obsolete
			// ordinary review without sending it.
			before := r.promptsOf(r.token)
			if r.machine.Claim().Pending != nil || len(before) != 0 {
				t.Fatalf("the obsolete delivery survived ready or was sent: prompts=%+v; %s", before, r.recoveryState())
			}
			r.held()
			r.runner.now = func() time.Time { return retryAt }
			if err := r.runner.RunOnce(r.ctx); err != nil {
				t.Fatal(err)
			}
			r.machine.Wait()
			pending := r.machine.Claim().Pending
			if pending == nil || pending.Phase != "" || pending.Entry != 0 || pending.DeliveredAt.IsZero() {
				t.Fatalf("recovery did not send the independent read: %s", r.recoveryState())
			}
			prompts := r.promptsOf(r.token)[len(before):]
			if len(prompts) != 1 || prompts[0].DeliveryID != pending.ID || !strings.Contains(prompts[0].Message, forwardDeliveryOld) ||
				!strings.Contains(prompts[0].Message, forwardDeliveryHead) || strings.Contains(prompts[0].Message, "obsolete ordinary review task") {
				t.Fatalf("recovered reviewer received %+v, want only the independent exact-head read; %s", prompts, r.recoveryState())
			}
			if rowsOf(t, r.pool, record.OutboxKindSupervise) != 0 {
				t.Fatal("the recovered read was not recorded as assigned")
			}
			r.held()
			for n, wrong := range []struct{ session, head, state string }{
				{"another-session", forwardDeliveryHead, "approved"},
				{"ses-reviewer", forwardDeliveryOld, "approved"},
				{"ses-reviewer", forwardDeliveryHead, "commented"},
			} {
				result, err := intake.ApplyFact(r.ctx, r.pool, "github", fmt.Sprintf("wrong-read-%d", n), intake.PullRequestReview{
					Repo: r.issue.Repo, Number: 86, Author: forwardDeliveryApp, State: wrong.state, HeadSHA: wrong.head,
					Body: "independent read" + legionFooter(wrong.session, wrong.head)}, r.runner.handlers...)
				if err != nil || result.Refusal != nil {
					t.Fatalf("review = %+v, %v", result, err)
				}
				r.held()
			}
			result, err := intake.ApplyFact(r.ctx, r.pool, "github", "exact-head-read", intake.PullRequestReview{
				Repo: r.issue.Repo, Number: 86, Author: forwardDeliveryApp, State: "approved", HeadSHA: forwardDeliveryHead,
				Body: "independent read" + legionFooter("ses-reviewer", forwardDeliveryHead)}, r.runner.handlers...)
			if err != nil || result.Refusal != nil {
				t.Fatalf("exact-head approval = %+v, %v", result, err)
			}
			if pr := r.read(); pr.MergeForward.Read.State != record.ForwardApproved || pr.MergeForward.Read.Session != "ses-reviewer" {
				t.Fatalf("the registered reviewer's exact-head approval did not release its read: %+v", pr.MergeForward)
			}
		})
	}
}

func (r *forwardDeliveryRig) change(ctx context.Context, tx pgx.Tx, what string) error {
	switch what {
	case "phase":
		issue, err := r.records.Issue(ctx, tx, r.issue.Key)
		if err != nil {
			return err
		}
		issue.Phase = phase.Implementing
		return r.records.PutIssue(ctx, tx, *issue)
	case "head", "approval":
		pr, err := r.records.PullRequest(ctx, tx, r.issue.Key)
		if err != nil {
			return err
		}
		if what == "head" {
			pr.HeadSHA = strings.Repeat("3", 40)
		} else {
			pr.MergeForward.Read.State = record.ForwardApproved
		}
		return r.records.PutPullRequest(ctx, tx, *pr)
	default:
		return fmt.Errorf("unknown change %q", what)
	}
}

func TestAForwardReadRefusalAndRecoveryFenceHeadAndPhaseChanges(t *testing.T) {
	t.Parallel()
	for _, moment := range []string{"while refusal waits", "after recovery is queued"} {
		for _, change := range []string{"head", "phase", "approval"} {
			t.Run(moment+"/"+change, func(t *testing.T) {
				r := newForwardDeliveryRig(t, supervise.StateFailed)
				row, failure := r.refusedRow()
				if moment == "while refusal waits" {
					fact := holdFactLock(t, r.pool)
					finished := make(chan error, 1)
					go func() { finished <- r.runner.finishRefused(r.ctx, row, failure) }()
					// Without the refusal's fact lock the stale recovery would
					// commit before the change below: this is the negative control.
					if !factLockWaited(r.pool) {
						t.Fatal("the refusal did not serialize with the changing fact")
					}
					if err := r.change(r.ctx, fact, change); err != nil {
						t.Fatal(err)
					}
					if err := fact.Commit(r.ctx); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the forward-read refusal after the change", finished); err != nil {
						t.Fatal(err)
					}
					if len(startRequestsOf(t, r.pool, r.issue.Key)) != 0 || rowsOf(t, r.pool, record.OutboxKindDispatchMessage) != 0 ||
						rowsOf(t, r.pool, record.OutboxKindNotice) != 0 || rowsOf(t, r.pool, record.OutboxKindMergeForward) != 0 {
						t.Fatal("a stale refusal queued recovery or a misleading current-head notice")
					}
				} else {
					r.runner.settle(r.ctx, row, failure)
					if len(startRequestsOf(t, r.pool, r.issue.Key)) != 1 {
						t.Fatal("the current read has no recovery assignment to fence")
					}
					if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
						if err := intake.SerializeFacts(ctx, tx); err != nil {
							return err
						}
						return r.change(ctx, tx, change)
					}); err != nil {
						t.Fatal(err)
					}
					r.restart()
					r.runner.hold = func(row record.OutboxRow) bool { return row.Kind != record.OutboxKindSupervise }
					if err := r.runner.RunOnce(r.ctx); err != nil {
						t.Fatal(err)
					}
					if len(startRequestsOf(t, r.pool, r.issue.Key)) != 0 || r.machine.Claim().State != supervise.StateFailed ||
						r.machine.Claim().Pending != nil || len(r.rt.CallsOf("Spawn"))+len(r.rt.CallsOf("Resume")) != 0 {
						t.Fatal("a stale recovery started or assigned the reviewer")
					}
				}
			})
		}
	}
}

func TestAForwardReadRefusalWithALostLeaseQueuesNothing(t *testing.T) {
	t.Parallel()
	r := newForwardDeliveryRig(t, supervise.StateFailed)
	row, failure := r.refusedRow()
	row.LeaseToken = "not-the-held-lease"
	if err := r.runner.finishRefused(r.ctx, row, failure); !errors.Is(err, record.ErrOutboxLeaseLost) {
		t.Fatalf("stale lease finish = %v, want the lease refusal", err)
	}
	if len(startRequestsOf(t, r.pool, r.issue.Key)) != 0 || rowsOf(t, r.pool, record.OutboxKindDispatchMessage) != 0 ||
		rowsOf(t, r.pool, record.OutboxKindNotice) != 0 || rowsOf(t, r.pool, record.OutboxKindMergeForward) != 1 {
		t.Fatal("a lost lease committed a refusal or recovery assignment")
	}
	r.held()
}

// An absent, failed, retired or session-less reviewer gets the exact-head read as its start's
// task. That task is the read's one assignment: the started reviewer is handed the read once,
// and no kept copy reaches its role topic. No approval comes, so a second copy would still be
// due when the test counts.
// Negative control: queueing the kept read beside the start in workflow.forwardMergeComputed hands
// the reviewer the read on its role topic too, or ends that copy and queues a second start.
func TestAnUnavailableReviewerGetsOneForwardReadAssignment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
	}{
		{"absent", ""},
		{"failed", supervise.StateFailed},
		{"retired", supervise.StateRetired},
		{"session-less", supervise.StateQueued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newForwardDeliveryRig(t, tc.state)
			// The new head waits for the daemon's Git decision, which the fact below gives.
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := r.records.PullRequest(ctx, tx, r.issue.Key)
				if err != nil {
					return err
				}
				pr.MergeForward.Read = &record.ForwardRead{}
				return r.records.PutPullRequest(ctx, tx, *pr)
			}); err != nil {
				t.Fatal(err)
			}
			result, err := intake.ApplyFact(r.ctx, r.pool, "outbox", "forward-merge:LEGION-208:1", intake.ForwardMergeComputed{
				Issue: r.issue.Key, Number: 86, OldHead: forwardDeliveryOld, Head: forwardDeliveryHead}, r.runner.handlers...)
			if err != nil || result.Refusal != nil {
				t.Fatalf("the Git decision = %+v, %v", result, err)
			}
			starts := startRequestsOf(t, r.pool, r.issue.Key)
			if len(starts) != 1 || starts[0].Claim != r.token || starts[0].Phase != "" || starts[0].Entry != 0 || !starts[0].RoundNamed ||
				starts[0].ForwardRead == nil ||
				*starts[0].ForwardRead != (record.ForwardMergeRead{Number: 86, OldHead: forwardDeliveryOld, Head: forwardDeliveryHead}) {
				t.Fatalf("the unavailable reviewer has no exact-head start: %+v", starts)
			}
			// Board rows stay queued, so a refusal's message and notice can be counted below.
			r.runner.hold = func(row record.OutboxRow) bool { return record.LaneOf(row.Kind) == record.LaneBoard }
			// The start relaunches the reviewer, and its ready sends the start's task. The later
			// passes run each row that waited for that launch, inside the read's hour.
			if err := r.runner.RunOnce(r.ctx); err != nil {
				t.Fatal(err)
			}
			var found bool
			r.machine, found = r.sup.Machine(r.token)
			if !found {
				t.Fatalf("the initial assignment did not create the reviewer claim: %+v", startRequestsOf(t, r.pool, r.issue.Key))
			}
			readyUpAs(r.ctx, t, r.machine, r.token, "ses-reviewer")
			began := time.Now()
			for _, after := range []time.Duration{time.Minute, 2 * time.Minute, 3 * time.Minute} {
				r.runner.now = func() time.Time { return began.Add(after) }
				if err := r.runner.RunOnce(r.ctx); err != nil {
					t.Fatal(err)
				}
				r.machine.Wait()
			}
			tasks := 0
			for _, prompt := range r.promptsOf(r.token) {
				if strings.Contains(prompt.Message, forwardDeliveryOld) && strings.Contains(prompt.Message, forwardDeliveryHead) {
					tasks++
				}
			}
			publisher := r.runner.notices.(*holderPublisher)
			_, published := publisher.snapshot()
			topic := 0
			for _, sent := range append(published, publisher.keptCopies()...) {
				if sent.topic == notify.RoleTopicPrefix+string(r.token) {
					topic++
				}
			}
			var queued, refusals int
			if err := r.pool.QueryRow(r.ctx, `select
				count(*) filter (where (kind = $2 and payload->>'role' = $3) or (kind = $4 and payload->>'op' = 'start')),
				count(*) filter (where kind = $5 or (kind = $6 and payload->>'kind' = 'message-refused'))
				from outbox where issue = $1`, r.issue.Key, string(record.OutboxKindMergeForward), string(claim.RoleReviewer),
				string(record.OutboxKindSupervise), string(record.OutboxKindDispatchMessage), string(record.OutboxKindNotice)).
				Scan(&queued, &refusals); err != nil {
				t.Fatal(err)
			}
			if tasks != 1 || topic != 0 || queued != 0 || refusals != 0 {
				t.Fatalf("the reviewer was handed the read %d times as its task and %d times on its role topic, with %d more assignments of it queued and %d refusal rows, want one task and nothing else; %s",
					tasks, topic, queued, refusals, r.recoveryState())
			}
			r.held()
		})
	}
}

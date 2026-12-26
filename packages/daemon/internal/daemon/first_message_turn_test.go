package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func firstMessageRow(t *testing.T, rig *agentStartRig, token claim.Token, at time.Time) record.OutboxRow {
	t.Helper()
	return mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{
		Op: "start", Tree: rig.issue.Tree, Role: claim.RoleReviewer, Agent: "step:2:p",
		Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), FirstMessage: true,
	}, at)
}

func TestAFirstMessageStartStaysWantedUntilItsFirstTurnEnds(t *testing.T) {
	t.Parallel()
	rig := newAgentStartRig(t, false)
	putTwoStepPlan(t, rig)
	rig.runner.engine = workflow.New(rig.runner.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
	row := firstMessageRow(t, rig, token, time.Now())
	row.ID = 903
	row.CreatedAt = time.Now().UTC()
	if err := rig.runner.execute(context.Background(), row); !wait.OnlyRoutine(err) || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("start before the message's turn = %v, want a routine wait (wait.ErrWaiting)", err)
	}
	machine, found := rig.runner.supervisor.Machine(token)
	if !found {
		t.Fatal("the first-message start did not create the future role's claim")
	}
	generation := machine.Claim().Generation
	for _, event := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-first-message", SessionFile: filepath.Join(t.TempDir(), "session.jsonl")},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-first-message"},
		supervise.StreamTurnStart{Claim: token},
	} {
		if err := machine.Handle(context.Background(), event); err != nil {
			t.Fatalf("apply %T: %v", event, err)
		}
	}
	if err := rig.runner.execute(context.Background(), row); !wait.OnlyRoutine(err) || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("first-message start during its first turn = %v, want a routine wait (wait.ErrWaiting)", err)
	}
	if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end the first message's turn: %v", err)
	}
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("start after the message's turn = %v, want it to finish", err)
	}
}

func TestAFirstMessageStartHoldsTheRolesPhaseStartUntilItsSessionSaysReady(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newAgentStartRig(t, false)
	putTwoStepPlan(t, rig)
	rig.runner.engine = workflow.New(rig.runner.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	queued := time.Now().UTC().Truncate(time.Microsecond)
	at := queued
	rig.runner.now = func() time.Time { return at }
	token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
	first := firstMessageRow(t, rig, token, queued)
	review := mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: claim.RoleReviewer,
		Generation: 1, Phase: phase.Reviewing, Entry: 1, Task: "Review the change."}, queued)
	if err := store.Transact(ctx, rig.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if first.ID, err = rig.runner.records.EnqueueID(ctx, tx, first); err != nil {
			return err
		}
		review.ID, err = rig.runner.records.EnqueueID(ctx, tx, review)
		return err
	}); err != nil {
		t.Fatalf("queue the first-message start and the reviewer's phase start: %v", err)
	}
	first.CreatedAt = queued
	reviewDue := func() bool {
		t.Helper()
		var due bool
		if err := store.TransactWith(ctx, rig.runner.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := rig.runner.records.DueRows(ctx, tx, "LEGION", rig.issue.Key, nil, at.Add(time.Minute))
			for _, row := range rows {
				due = due || row.ID == review.ID
			}
			return err
		}); err != nil {
			t.Fatalf("read the due rows: %v", err)
		}
		return due
	}
	waits := func(when string) {
		t.Helper()
		if err := rig.runner.execute(ctx, first); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the first-message start %s = %v, want it to wait (wait.ErrWaiting)", when, err)
		}
	}

	at = queued.Add(2 * time.Hour)
	waits("at its first run, past the message's keep")
	machine, found := rig.runner.supervisor.Machine(token)
	if !found {
		t.Fatal("the first-message start did not create the reviewer's claim")
	}
	if reviewDue() {
		t.Fatalf("the reviewer's phase start %d is due before its session said ready, while the first-message start %d waits", review.ID, first.ID)
	}
	generation := machine.Claim().Generation
	for _, event := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-late", SessionFile: filepath.Join(t.TempDir(), "session.jsonl")},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-late"},
	} {
		if err := machine.Handle(ctx, event); err != nil {
			t.Fatalf("apply %T: %v", event, err)
		}
	}
	c := machine.Claim()
	if _, err := rig.runner.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, last_ready) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 0, 0, 0, 0, $10)`,
		string(token), c.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), c.Session, c.SessionFile, string(c.State), c.LastReady); err != nil {
		t.Fatalf("store the ready claim as the daemon's claim store does: %v", err)
	}
	at = queued.Add(3*time.Hour + time.Minute)
	waits("an hour past its run, with no message")
	if !reviewDue() {
		t.Fatalf("the reviewer's phase start %d is not due once its session said ready, while the first-message start %d waits for a turn", review.ID, first.ID)
	}
}

func TestAFirstMessageStartWhoseClaimFailedAfterItWasQueuedFinishes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newAgentStartRig(t, false)
	putTwoStepPlan(t, rig)
	rig.runner.engine = workflow.New(rig.runner.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	rig.runner.supervisor.deps.Limits.LaunchFailures = 1
	rig.rt.OnSpawn = func(context.Context) error { return errors.New("the runtime refused the launch") }
	token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
	queued := time.Now().UTC().Truncate(time.Microsecond)
	row := firstMessageRow(t, rig, token, queued)
	row.ID = 905
	row.CreatedAt = queued
	answer := rig.runner.execute(ctx, row)
	machine, found := rig.runner.supervisor.Machine(token)
	if !found {
		t.Fatalf("the first-message start made no claim for %s; it answered %v", token, answer)
	}
	failed := func(when string) {
		t.Helper()
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		if c := machine.Claim(); c.State != supervise.StateFailed || c.Budgets.LaunchFailures != 1 {
			t.Fatalf("%s the claim is %s with %d launch failures, want failed with 1", when, c.State, c.Budgets.LaunchFailures)
		}
	}
	failed("after its refused launch")
	if err := rig.runner.execute(ctx, row); err != nil {
		t.Fatalf("the first-message start run again after its claim failed = %v, want it finished", err)
	}
	failed("after the first-message start finished,")

	later := firstMessageRow(t, rig, token, time.Now().UTC())
	later.ID = 906
	later.CreatedAt = time.Now().UTC()
	if err := rig.runner.execute(ctx, later); err == nil {
		t.Fatalf("a first-message start queued after the claim failed finished at once, want it to start the claim again")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); c.State == supervise.StateFailed && c.FailedAt.Before(later.CreatedAt) {
		t.Fatalf("a first-message start queued after the claim failed left it failed from before (%s), want it started again", c.FailedAt)
	}
}

func TestAFirstMessageReviewerWaitingForItsPullRequestFailsAsOnMainOnceItsStepComes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newAgentStartRig(t, false)
	putTwoStepPlan(t, rig)
	rig.runner.engine = workflow.New(rig.runner.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	clock := reviewerWaitRig(t, rig.runner.supervisor, rig.runner.pool)
	token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
	queued := time.Now().UTC().Truncate(time.Microsecond)
	enqueue := func(row record.OutboxRow) int64 {
		t.Helper()
		var id int64
		if err := store.Transact(ctx, rig.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			id, err = rig.runner.records.EnqueueID(ctx, tx, row)
			return err
		}); err != nil {
			t.Fatalf("queue a start of the reviewer: %v", err)
		}
		return id
	}
	first := firstMessageRow(t, rig, token, queued)
	first.ID = enqueue(first)
	first.CreatedAt = queued
	if err := rig.runner.execute(ctx, first); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the first-message start = %v, want it to wait (wait.ErrWaiting)", err)
	}
	machine, found := rig.runner.supervisor.Machine(token)
	if !found {
		t.Fatal("the first-message start did not create the reviewer's claim")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); c.State != supervise.StateLaunching || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the reviewer's claim = %s with %d launch failures (%q); want it launching, uncharged, waiting for its pull request",
			c.State, c.Budgets.LaunchFailures, c.LastStartFailure)
	}
	step := enqueue(mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: claim.RoleReviewer,
		Generation: 1, Phase: phase.Reviewing, Entry: 1, Task: "Review the change."}, time.Now()))
	if n := clock.fire(30 * time.Second); n != 1 {
		t.Fatalf("fired %d launch retries after the reviewer's step came, want one", n)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	limit := rig.runner.supervisor.deps.Limits.LaunchFailures
	if c := machine.Claim(); c.State != supervise.StateFailed || c.FailureCause != supervise.CauseLaunchRefused ||
		c.Budgets.LaunchFailures != limit || !strings.Contains(c.Failure, "no pull request is recorded") {
		t.Fatalf("the reviewer's claim = %s (%s), %d launch failures, failure %q; want it failed as on main: refused and charged %d times, naming the pull request no record holds",
			c.State, c.FailureCause, c.Budgets.LaunchFailures, c.Failure, limit)
	}
	due := func() map[int64]record.OutboxRow {
		t.Helper()
		rows, err := rig.runner.listDue(ctx, rig.issue.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now().Add(time.Minute))
		if err != nil {
			t.Fatalf("list the due supervise rows: %v", err)
		}
		byID := make(map[int64]record.OutboxRow, len(rows))
		for _, row := range rows {
			byID[row.ID] = row
		}
		return byID
	}
	row, queuedRow := due()[first.ID]
	if !queuedRow {
		t.Fatalf("the first-message start %d is not due after its claim failed", first.ID)
	}
	if err := rig.runner.runRow(ctx, row); err != nil {
		t.Fatalf("run the first-message start %d: %v", first.ID, err)
	}
	rows := due()
	if _, left := rows[first.ID]; left {
		t.Fatalf("the first-message start %d is still queued after its claim failed, want it finished", first.ID)
	}
	if _, ready := rows[step]; !ready {
		t.Fatalf("the reviewer's step start %d is not due once the first-message start %d finished", step, first.ID)
	}
}

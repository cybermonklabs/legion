package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func firstMessageRow(t *testing.T, rig *agentStartRig, token claim.Token, at time.Time) record.OutboxRow {
	t.Helper()
	return mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{
		Op: "start", Tree: rig.issue.Tree, Role: claim.RoleReviewer, Agent: "step:2:p",
		Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), FirstMessage: true,
	}, at)
}

func TestARetainedFirstMessageWaitsForTheAffectedIssueRead(t *testing.T) {
	t.Parallel()
	rig := newAgentStartRig(t, false)
	putTwoStepPlan(t, rig)
	token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
	row := firstMessageRow(t, rig, token, time.Now())
	row.ID = 903

	entered := make(chan string, 1)
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rig.runner.readAffectedIssue = func(ctx context.Context, issue string) error {
		entered <- issue
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	finished := make(chan error, 1)
	go func() { finished <- rig.runner.execute(ctx, row) }()
	if issue := testwait.Receive(t, "retained message to reach its issue read", entered); issue != rig.issue.Key {
		t.Fatalf("the queued message read %q, want %q", issue, rig.issue.Key)
	}
	select {
	case err := <-finished:
		t.Fatalf("the message finished before its read: %v", err)
	default:
	}
	if _, found := rig.runner.supervisor.Machine(token); found {
		t.Fatalf("the queued message started %s before its issue read finished", token)
	}
	close(release)
	if err := testwait.Receive(t, "retained message to finish after the read", finished); err != nil {
		t.Fatalf("the read completed but the queued message returned %v", err)
	}
}

func TestARetainedFirstMessageReleasesTheNextRoleRowAfterTheIssueRead(t *testing.T) {
	t.Parallel()
	for _, age := range []time.Duration{0, firstMessageKeepBound + time.Minute} {
		t.Run(age.String(), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newAgentStartRig(t, false)
			putTwoStepPlan(t, rig)
			token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
			at := time.Now().UTC()
			queued := at.Add(-age)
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
				t.Fatalf("queue the retained message and the following role row: %v", err)
			}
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
			if reviewDue() {
				t.Fatalf("role row %d is due while the first message still owns its place in the queue", review.ID)
			}
			var read string
			rig.runner.readAffectedIssue = func(_ context.Context, issue string) error {
				read = issue
				return nil
			}
			if err := rig.runner.runRow(ctx, first); err != nil || read != rig.issue.Key {
				t.Fatalf("execute the retained message = %v, read %q, want issue %s", err, read, rig.issue.Key)
			}
			if !reviewDue() {
				t.Fatalf("role row %d is still blocked after the retained message was read and finished", review.ID)
			}
		})
	}
}

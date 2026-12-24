package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func roleMessageOrderRig(t *testing.T, publisher *outboxPublisher) (*outbox, *store.Pool, claim.Token, func(record.RoleMessage) record.OutboxRow) {
	t.Helper()
	ctx := context.Background()
	runner, sup, pool := hookRunner(t, publisher)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, State: supervise.StateWorking}, ""); err != nil {
		t.Fatalf("create the working implementer: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, first_turn_at)
		values (0, 'legion', 'LEGION-208', 'implementer', $1, 'checks', now() - interval '5 minutes', now() - interval '4 minutes')`, string(token)); err != nil {
		t.Fatalf("record the implementer's resume and its first turn: %v", err)
	}
	queue := func(message record.RoleMessage) record.OutboxRow {
		t.Helper()
		row := mustOutboxRow(t, "LEGION-208", message, time.Now().Add(-time.Minute))
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			row.ID, err = runner.records.EnqueueID(ctx, tx, row)
			return err
		}); err != nil {
			t.Fatalf("queue the role message %q: %v", message.Body, err)
		}
		return row
	}
	return runner, pool, token, queue
}

func TestOutboxHeldRoleMessagesDrainInOrderWithoutWaitingOutTheirBackoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	publisher := &outboxPublisher{err: fmt.Errorf("publish notice to %s: listener returned 409 Conflict: %w", notify.RoleTopicPrefix+string(token), notify.ErrNoHolder)}
	runner, pool, _, queue := roleMessageOrderRig(t, publisher)
	clock := time.Now().UTC()
	runner.now = func() time.Time { return clock }
	bodies := []string{"CI settled at head: the first list", "CI settled at head: the second list", "CI settled at head: the third list"}
	rows := make([]record.OutboxRow, 0, len(bodies))
	for _, body := range bodies {
		rows = append(rows, queue(record.RoleMessage{Role: string(token), Body: body}))
	}
	due := func(row record.OutboxRow) (bool, bool) {
		t.Helper()
		var nextAt time.Time
		err := pool.QueryRow(ctx, `select next_at from outbox where id = $1`, row.ID).Scan(&nextAt)
		if err == pgx.ErrNoRows {
			return false, false
		}
		if err != nil {
			t.Fatalf("read row %d: %v", row.ID, err)
		}
		return !nextAt.After(clock), true
	}

	for _, row := range rows {
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatalf("run row %d while the topic is unheld: %v", row.ID, err)
		}
		if isDue, queued := due(row); isDue || !queued {
			t.Fatalf("row %d after its held try is due %t, queued %t; want it queued on its backoff", row.ID, isDue, queued)
		}
	}

	publisher.err = nil
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := runner.records.ExpediteOutbox(ctx, tx, rows[0], clock)
		return err
	}); err != nil {
		t.Fatalf("bring the first row due: %v", err)
	}
	for i, row := range rows {
		if isDue, queued := due(row); !isDue || !queued {
			t.Fatalf("row %d (%d of %d) at %s is due %t, queued %t; want it due once the row before it finished", row.ID, i+1, len(rows), clock, isDue, queued)
		}
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatalf("run row %d once the topic is held: %v", row.ID, err)
		}
		if _, queued := due(row); !queued {
			t.Fatalf("row %d finished on storage; want it held until Envoy reports the take", row.ID)
		}
		delivered := publisher.delivered()
		if len(delivered) != i+1 || delivered[i].topic != notify.RoleTopicPrefix+string(token) || delivered[i].message != bodies[i] {
			t.Fatalf("stored publishes after row %d = %+v, want %d ending with %q on the implementer's topic", row.ID, delivered, i+1, bodies[i])
		}
		applyNoticeRuntimeReport(t, runner, intake.NoticeReportTaken, string(token), delivered[i].key)
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatalf("run row %d after Envoy took the message: %v", row.ID, err)
		}
		if _, queued := due(row); queued {
			t.Fatalf("row %d is still queued after its run once the topic is held, want it delivered", row.ID)
		}
	}
	var published []string
	for _, publish := range publisher.publishes() {
		published = append(published, publish.message)
	}
	if want := []string{bodies[0], bodies[0], bodies[1], bodies[2]}; !slices.Equal(published, want) {
		t.Fatalf("published %q, want the first row's held try and then the three in order %q", published, want)
	}
}

func TestOutboxConflictNoticesAreNotOrderedWithTheOtherRoleMessages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	notice := &record.ConflictDelivery{Generation: 1, Phase: phase.Implementing, Repo: "sjawhar/legion", Number: 42, Head: "head"}

	t.Run("an older conflict notice holds no newer CI message", func(t *testing.T) {
		t.Parallel()
		publisher := &outboxPublisher{}
		runner, _, token, queue := roleMessageOrderRig(t, publisher)
		queue(record.RoleMessage{Role: string(token), Body: "the conflict notice", Conflict: notice})
		ci := queue(record.RoleMessage{Role: string(token), Body: "CI settled at head: the list"})
		if err := runner.execute(ctx, ci); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the CI message's run behind an older conflict notice = %v, want it published and waiting for the take", err)
		}
		if published := publisher.publishes(); len(published) != 1 || published[0].message != "CI settled at head: the list" {
			t.Fatalf("published %+v, want the CI message", published)
		}
	})

	t.Run("an older CI message holds no newer conflict notice", func(t *testing.T) {
		t.Parallel()
		publisher := &outboxPublisher{}
		runner, _, token, queue := roleMessageOrderRig(t, publisher)
		queue(record.RoleMessage{Role: string(token), Body: "CI settled at head: the list"})
		conflict := queue(record.RoleMessage{Role: string(token), Body: "the conflict notice", Conflict: notice})
		if err := runner.execute(ctx, conflict); err != nil || wait.OnlyRoutine(err) {
			t.Fatalf("the conflict notice's run behind an older CI message = %v, want it to run its own rules and finish", err)
		}
	})
}

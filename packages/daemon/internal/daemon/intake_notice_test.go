package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestASettledIntakeGiveUpDoesNotQueueAnotherNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	recordOutboxWrites(t, pool)
	records := record.NewStore()
	const project, key = "LEGION", "LEGION-7"
	now := time.Now().UTC()
	var given record.IntakeFailure
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: project,
			Generation: 1, Title: "Owns the failed event", Status: "in_progress", Rank: "M",
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}, phase.Implementing); err != nil {
			return err
		}
		var ok bool
		var err error
		given, ok, err = records.RecordUndecodable(ctx, tx, record.IntakeMessage{Project: project,
			Consumer: "legion-go-LEGION-dispatch", Subject: "notifications.dispatch.issue.LEGION-7.issue.updated",
			StreamSeq: 41, StoredAt: now, Payload: []byte(`{`)}, 1, "the payload is not JSON", now)
		if err == nil && !ok {
			return errors.New("no give-up recorded")
		}
		return err
	}); err != nil {
		t.Fatalf("record the failed event: %v", err)
	}
	queue := func(ctx context.Context, tx pgx.Tx) error {
		return intake.QueueGivenUpNotice(ctx, tx, given, ghrepo.Renames{}, now)
	}
	abort := errors.New("abort the notice transaction")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := queue(ctx, tx); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatalf("abort the notice transaction: %v", err)
	}
	if err := store.Transact(ctx, pool, queue); err != nil {
		t.Fatalf("queue the notice again after rollback: %v", err)
	}
	notices := writtenNotices(t, pool, key, record.EventGivenUpNotice)
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || notices[0].Claim != "" ||
		!strings.Contains(notices[0].Reason, fmt.Sprintf("Record %d;", given.ID)) {
		t.Fatalf("notices = %+v, want one to the architect naming record %d", notices, given.ID)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `select id from outbox where issue = $1 and payload->>'kind' = 'event-given-up'`, key).Scan(&id); err != nil {
			return err
		}
		row, ok, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
		if err != nil || !ok {
			return fmt.Errorf("claim queued notice %d: %t, %v", id, ok, err)
		}
		return records.FinishOutbox(ctx, tx, id, row.LeaseToken)
	}); err != nil {
		t.Fatalf("finish the queued notice: %v", err)
	}
	if err := store.Transact(ctx, pool, queue); err != nil {
		t.Fatalf("settle the already noticed give-up: %v", err)
	}
	if got := writtenNotices(t, pool, key, record.EventGivenUpNotice); len(got) != 1 {
		t.Fatalf("notices after settling the record again = %+v, want just the original", got)
	}
}

package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func heldGoesByEnvoy(backend runtime.Backend) bool {
	return runtime.Of(backend) == runtime.BackendCodex
}

// heldMessageSource marks in processed_events each held message that went to the outbox, by claim and delivery.
const heldMessageSource = "held-message"

func taskByCommand(c supervise.Claim, heldByEnvoy, configured, ordered bool) bool {
	if heldByEnvoy {
		c.Pending = nil
	}
	return supervise.TaskByCommand(c, configured, ordered)
}

func (r *outbox) tellHeld(ctx context.Context, c supervise.Claim, d supervise.Delivery, words string) error {
	message, err := record.NewOutboxRow(c.Issue, record.AgentMessage{Role: c.Role, Claim: intake.NamedClaim(c), Start: true, Text: words}, r.now().UTC())
	if err != nil {
		return fmt.Errorf("the words of the held message %s: %w", d.ID, err)
	}
	write := func(ctx context.Context, tx pgx.Tx) error {
		if d.PhaseAssignment && c.Role != claim.RoleArchitect {
			if held, err := taskClaimHeldTx(ctx, tx, c.Token); err != nil || held {
				return err
			}
		}
		// The claim retires the delivery in a transaction of its own after this one. A daemon that ends between
		// the two stores the words again at its next pass; the mark keeps that pass from a second message.
		if fresh, err := r.records.MarkProcessed(ctx, tx, heldMessageSource, string(c.Token)+" "+d.ID); err != nil || !fresh {
			return err
		}
		if err := r.records.Enqueue(ctx, tx, message); err != nil || len(d.News) == 0 {
			return err
		}
		return store.TellDesignNews(ctx, tx, "the held message "+d.ID, d.News, r.now().UTC())
	}
	if len(d.News) == 0 {
		return store.Transact(ctx, r.pool, write)
	}
	return store.TransactScoped(ctx, r.pool, "store a held message that tells of the design", treelock.Exclusive(), write)
}

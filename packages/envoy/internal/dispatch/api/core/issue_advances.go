package core

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
)

func normalizeIssueAdvances(ids []string) ([]string, error) {
	if len(ids) > contracts.MaxIssueAdvances {
		return nil, apiform.CountExceeded(apicode.AdvancesInput, "advances", len(ids), contracts.MaxIssueAdvances)
	}
	// A write that backs off reads its input again, so the request's own slice must stay as sent.
	ids = slices.Clone(ids)
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func ownAdvances(entries []model.IssueAdvance) []string {
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.Inherited {
			ids = append(ids, entry.ID)
		}
	}
	return ids
}

// refuseAdvancesRevision is the revision rule of a PATCH carrying `advances`, decided against
func refuseAdvancesRevision(held []string, revision int64, carried *int64, ids []string) error {
	if carried != nil {
		if *carried != revision {
			return Errorf(apicode.AdvancesRevision,
				"advances revision %d is not the revision this issue holds, %d: read the issue again and write the set you mean against %d",
				*carried, revision, revision)
		}
		return nil
	}
	acts := 0
	for _, id := range ids {
		if !slices.Contains(held, id) {
			acts++
		}
	}
	for _, id := range held {
		if !slices.Contains(ids, id) {
			acts++
		}
	}
	if acts > 1 {
		return InputErrorf("advances_revision", apicode.AdvancesRevision,
			"this write changes %d of the issue's advances relations and carries no revision: a write with no revision asserts or retracts one relation at a time, and a whole-set write carries the revision the read it is answering returned, which is %d here",
			acts, revision)
	}
	return nil
}

func writeIssueAdvances(
	ctx context.Context, tx pgx.Tx, issue string, held, ids []string, actor model.Actor, at time.Time,
) error {
	if err := requireIssueForAdvances(ctx, tx, issue); err != nil {
		return err
	}
	for _, id := range ids {
		if slices.Contains(held, id) {
			continue
		}
		if err := requireLivePriority(ctx, tx, id); err != nil {
			return err
		}
		if err := prioritystore.Advance(ctx, tx, issue, id, actor, at); err != nil {
			return err
		}
	}
	for _, id := range held {
		if slices.Contains(ids, id) {
			continue
		}
		if err := prioritystore.Retract(ctx, tx, issue, id, actor, at); err != nil {
			return err
		}
	}
	return nil
}

const advancesIssueNotFoundText = "advances issue %s not found"

func requireIssueForAdvances(ctx context.Context, q Queryer, issue string) error {
	var exists bool
	err := q.QueryRow(ctx, `select true from issues where key = $1`, issue).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return Errorf(apicode.AdvancesInput, advancesIssueNotFoundText, issue)
	}
	return err
}

func requireLivePriority(ctx context.Context, q Queryer, id string) error {
	node, held, err := prioritystore.Read(ctx, q, id)
	if err != nil {
		return err
	}
	if !held {
		return Errorf(apicode.AdvancesInput, "advances priority %s not found", id)
	}
	if node.State != prioritystore.StateLive {
		return Errorf(apicode.AdvancesInput, "advances priority %s is gone", id)
	}
	return nil
}

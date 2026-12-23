// issue_advances.go is the `advances` relation seen from the issue it is stated on: the field
// POST /api/v1/issues and PATCH /api/v1/issues/{key} write, and POST /api/v2/issues and PATCH
// /api/v2/issues/{key} with them (createIssueFrom, answerIssueWrite), the refusals those answer,
// and the revision rule a whole-set write passes. The rows belong to
// internal/dispatch/prioritystore, the one place in the tree that writes `priority_tuples`;
// nothing here writes a row itself.
//
// The field has two shapes under one name. A write carries a list of priority ids, which is the
// issue's own relations and nothing else. A read answers a list of entries, each an id and
// whether the relation is the issue's own or inherited from an issue above it
// (model.IssueAdvance), because an id alone cannot tell the two apart and only an own relation
// is a write's to retract. A write states and retracts own relations alone; the inherited
// entries are the read's walk up the parent chain (issueAdvancesTerms, issue_queries.go).
package api

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
)

func normalizeIssueAdvances(ids []string) ([]string, error) {
	if len(ids) > contracts.MaxIssueAdvances {
		return nil, countExceededError(apicode.AdvancesInput, "advances", len(ids), contracts.MaxIssueAdvances)
	}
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
			return errorf(apicode.AdvancesRevision,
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
		return errorf(apicode.AdvancesRevision,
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

func requireIssueForAdvances(ctx context.Context, tx pgx.Tx, issue string) error {
	var exists bool
	err := tx.QueryRow(ctx, `select true from issues where key = $1`, issue).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.AdvancesInput, "advances issue %s not found", issue)
	}
	return err
}

func requireLivePriority(ctx context.Context, tx pgx.Tx, id string) error {
	node, held, err := prioritystore.Read(ctx, tx, id)
	if err != nil {
		return err
	}
	if !held {
		return errorf(apicode.AdvancesInput, "advances priority %s not found", id)
	}
	if node.State != prioritystore.StateLive {
		return errorf(apicode.AdvancesInput, "advances priority %s is gone", id)
	}
	return nil
}

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// LongClaimIssues is each distinct issue key, at least atLeast bytes long, of a shown claim of
// project, in byte order (sandbox.Store.LongClaimIssues): a live claim, or a retired claim of a tree
// that is open or still lingers at now, or of an open operator tree (storetext.ShownRetiredTokens,
// whose dispatchProject names the issues' project), as recordedNames reads them. A retired claim
// of a tree whose linger ended gives no key, so the read reads no claim of such a tree, and none of
// every claim of the project (dispatch://INFRA-8885 R1). The Sandbox runtime asks it only to map a
// hashed issue label to its exact key where no record of the project does; a Sandbox no shown
// claim maps is mapped by the key its own Secret carries (sandbox's secretIssueKey). It holds no
// other claim's columns.
func (s *Store) LongClaimIssues(ctx context.Context, project, dispatchProject string, now time.Time, atLeast int) ([]string, error) {
	return ReadOnly(ctx, s.pool, "read the long issue keys of the shown claims of project "+project, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		return storetext.LiveRead(ctx, tx, func() ([]string, error) {
			rows, err := tx.Query(ctx, `with retired_tokens as materialized (`+storetext.ShownRetiredTokens+`)
				select issue from (
					select c.token, c.issue from claims c where c.project = $1 and not c.retired
					union all
					select c.token, c.issue from retired_tokens r
					cross join lateral (select token, issue from claims where token = r.token offset 0) c
				) shown where octet_length(issue) >= $4 order by token collate "C"`, project, dispatchProject, now, atLeast)
			if err != nil {
				return nil, err
			}
			seen := map[string]bool{}
			var keys []string
			var issue string
			if _, err := pgx.ForEachRow(rows, []any{&issue}, func() error {
				if !seen[issue] {
					seen[issue] = true
					keys = append(keys, issue)
				}
				return nil
			}); err != nil {
				return nil, err
			}
			slices.Sort(keys)
			return keys, nil
		})
	})
}

// GatewayClass is what this project's record says of issue's gateway class, its cause and its
// fencing counter. The read is scoped to project (lower(project) = lower($1)), so another project's
// record of the same key, and an issue with no record, read as unrecorded (Recorded false, High
// false, Seq 0). The read writes nothing.
func (s *Store) GatewayClass(ctx context.Context, project, issue string) (runtime.GatewayClass, error) {
	what := fmt.Sprintf("read the gateway class of %s", issue)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (runtime.GatewayClass, error) {
		var priority, resolvedPriority *int
		var resolvedKnown bool
		var priorityFrom string
		var seq int64
		err := tx.QueryRow(ctx, `select priority, resolved_known, resolved_priority, priority_from, gateway_class_seq
			from issues
			where key = $2 and lower(project) = lower($1)`, project, issue).
			Scan(&priority, &resolvedKnown, &resolvedPriority, &priorityFrom, &seq)
		if errors.Is(err, pgx.ErrNoRows) {
			return runtime.GatewayClass{}, nil
		}
		if err != nil {
			return runtime.GatewayClass{}, fmt.Errorf("%s: %w", what, err)
		}
		return gatewayClassOf(priority, resolvedKnown, resolvedPriority, priorityFrom, seq), nil
	})
}

// GatewayClasses is the gateway class, cause and fencing counter of every issue recorded under
// project (lower(project) = lower($1)), keyed by issue key. The read writes nothing.
func (s *Store) GatewayClasses(ctx context.Context, project string) (map[string]runtime.GatewayClass, error) {
	what := fmt.Sprintf("read the gateway classes of project %s", project)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (map[string]runtime.GatewayClass, error) {
		rows, err := tx.Query(ctx, `select key, priority, resolved_known, resolved_priority, priority_from, gateway_class_seq
			from issues
			where lower(project) = lower($1)`, project)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		defer rows.Close()
		classes := map[string]runtime.GatewayClass{}
		for rows.Next() {
			var key string
			var priority, resolvedPriority *int
			var resolvedKnown bool
			var priorityFrom string
			var seq int64
			if err := rows.Scan(&key, &priority, &resolvedKnown, &resolvedPriority, &priorityFrom, &seq); err != nil {
				return nil, fmt.Errorf("%s: %w", what, err)
			}
			classes[key] = gatewayClassOf(priority, resolvedKnown, resolvedPriority, priorityFrom, seq)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return classes, nil
	})
}

// RaiseGatewayClass raises the fencing counter issues.gateway_class_seq of issue under project
// past templateSeq when no write of this record could have produced the template's mark: under the
// row's lock (`select ... for update`), it sets the counter to templateSeq + 1 when the stored
// counter is below templateSeq, or equal to templateSeq while the stored class differs from
// templateHigh; otherwise it changes nothing. It never changes the issue's priority or class, and
// for a missing record or another project's record it writes nothing and answers the unrecorded
// zero value (Recorded false, High false, Seq 0).
//
// Along with record.Postgres.PutStanding's raise when a write changes an issue's class, this is one
// of the two writers of issues.gateway_class_seq; both hold the issues row lock (`for update`) so
// concurrent writes serialize cleanly.
func (s *Store) RaiseGatewayClass(ctx context.Context, project, issue string, templateSeq int64, templateHigh bool) (runtime.GatewayClass, error) {
	var result runtime.GatewayClass
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var priority, resolvedPriority *int
		var resolvedKnown bool
		var priorityFrom string
		var seq int64
		err := tx.QueryRow(ctx, `select priority, resolved_known, resolved_priority, priority_from, gateway_class_seq
			from issues
			where key = $2 and lower(project) = lower($1)
			for update`, project, issue).
			Scan(&priority, &resolvedKnown, &resolvedPriority, &priorityFrom, &seq)
		if errors.Is(err, pgx.ErrNoRows) {
			result = runtime.GatewayClass{}
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock the gateway class of %s: %w", issue, err)
		}
		gc := gatewayClassOf(priority, resolvedKnown, resolvedPriority, priorityFrom, seq)
		if gc.Seq < templateSeq || (gc.Seq == templateSeq && gc.High != templateHigh) {
			next := templateSeq + 1
			if _, err := tx.Exec(ctx, `update issues set gateway_class_seq = $3 where key = $2 and lower(project) = lower($1)`, project, issue, next); err != nil {
				return fmt.Errorf("raise the gateway-class counter of %s: %w", issue, err)
			}
			gc.Seq = next
		}
		result = gc
		return nil
	})
	if err != nil {
		return runtime.GatewayClass{}, err
	}
	return result, nil
}

// gatewayClassOf decodes the priority columns and counter of one issues row into
// runtime.GatewayClass. Its High matches record.Issue.StartsNow: resolved_priority when
// resolved_known is true (with nil, a present null, not high), else priority, equal to 0 (P0).
// The issues table's check constraints hold both levels to 0..3 or null.
func gatewayClassOf(priority *int, resolvedKnown bool, resolvedPriority *int, priorityFrom string, seq int64) runtime.GatewayClass {
	own := priorityName(priority)
	var resolved string
	if resolvedKnown {
		resolved = priorityName(resolvedPriority)
	}
	high := own == "P0"
	if resolvedKnown {
		high = resolved == "P0"
	}
	return runtime.GatewayClass{
		Recorded:         true,
		High:             high,
		Seq:              seq,
		OwnPriority:      own,
		ResolvedKnown:    resolvedKnown,
		ResolvedPriority: resolved,
		PriorityFrom:     priorityFrom,
	}
}

// priorityName formats a Dispatch priority column level (0 for P0 to 3 for P3, nil for none) as
// record.Priority.String formats it.
func priorityName(level *int) string {
	if level == nil || *level < 0 || *level > 3 {
		return ""
	}
	return fmt.Sprintf("P%d", *level)
}

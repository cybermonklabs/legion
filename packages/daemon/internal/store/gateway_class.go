package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
)

func (s *Store) LongClaimIssues(ctx context.Context, project, dispatchProject string, now time.Time, atLeast int) ([]string, error) {
	return ReadOnly(ctx, s.pool, "read the long issue keys of the shown claims of project "+project, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		return storetext.LiveRead(ctx, tx, func() ([]string, error) {
			rows, err := tx.Query(ctx, `with over_tokens as materialized (`+storetext.ShownOverTokens+`)
				select issue from (
					select c.token, c.issue from claims c where c.project = $1 and not c.over
					union all
					select c.token, c.issue from over_tokens r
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

// GatewayClasses reads the gateway class of every issue of the project.
func (s *Store) GatewayClasses(ctx context.Context, project string) (map[string]runtime.GatewayClass, error) {
	what := fmt.Sprintf("read the gateway classes of project %s", project)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (map[string]runtime.GatewayClass, error) {
		rows, err := tx.Query(ctx, `select key, priority, resolved_known, resolved_priority, priority_from, gateway_class_seq
			from issues
			where lower(project) = lower($1)`, project)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return gatewayClassRows(rows, what)
	})
}

// GatewayClassesOf reads the gateway classes of the named issues of the project, by the primary
// key, and of no other issue. An issue with no row of the project is absent from the result.
func (s *Store) GatewayClassesOf(ctx context.Context, project string, issues []string) (map[string]runtime.GatewayClass, error) {
	if len(issues) == 0 {
		return map[string]runtime.GatewayClass{}, nil
	}
	what := fmt.Sprintf("read the gateway classes of %d issues of project %s", len(issues), project)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (map[string]runtime.GatewayClass, error) {
		rows, err := tx.Query(ctx, `select key, priority, resolved_known, resolved_priority, priority_from, gateway_class_seq
			from issues
			where key = any($2) and lower(project) = lower($1)`, project, issues)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return gatewayClassRows(rows, what)
	})
}

func gatewayClassRows(rows pgx.Rows, what string) (map[string]runtime.GatewayClass, error) {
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
}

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

func priorityName(level *int) string {
	if level == nil || *level < 0 || *level > 3 {
		return ""
	}
	return fmt.Sprintf("P%d", *level)
}

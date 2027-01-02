package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	IssueListProjectsFilter = `(cardinality($1::text[]) = 0 or i.project_key = any($1::text[]))`
)

// ParseRepeatedIssueFilter returns the distinct nonempty selectors in a repeated list parameter.
func ParseRepeatedIssueFilter(values []string) []string {
	parsed := make([]string, 0, len(values))
	for _, raw := range values {
		if value := strings.TrimSpace(raw); value != "" {
			parsed = append(parsed, value)
		}
	}
	slices.Sort(parsed)
	return slices.Compact(parsed)
}

const IssueDesignGatesStatement = `
		select step, artifact_id, holds from design_gates where issue = $1
		  and step = any($2::text[]) -- kept for one release: design-gate-rows
		order by array_position($2::text[], step)
	`

// seenIssueDesignGatesStatement leaves out a gate that rests on a document the viewer $3 does not see.
var seenIssueDesignGatesStatement = `
		select g.step, g.artifact_id, g.holds from design_gates g where g.issue = $1
		  and g.step = any($2::text[]) -- kept for one release: design-gate-rows
		  and ` + gateDocumentSeen + `
		order by array_position($2::text[], g.step)
	`

var unseenGateIssuesStatement = `
		select distinct g.issue from design_gates g where g.issue = any($1::text[])
		  and g.step = any($2::text[]) -- kept for one release: design-gate-rows
		  and not ` + gateDocumentSeen

var gateDocumentSeen = `exists (select 1 from artifacts a where a.id = ` + store.CastableUUID("g.artifact_id") + ` and ` + access.DocumentClause("a", "$3") + `)`

func issuesOfUnseenGates(ctx context.Context, q store.Queryer, issues []string) (map[string]bool, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	slices.Sort(issues)
	viewer, _ := ViewerFrom(ctx)
	rows, err := q.Query(ctx, unseenGateIssuesStatement, slices.Compact(issues), model.GatedStepsKnown, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which design gates rest on a document that the caller does not see: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which design gates rest on a document that the caller does not see: %w", err)
	}
	unseen := make(map[string]bool, len(found))
	for _, issue := range found {
		unseen[issue] = true
	}
	return unseen, nil
}

// SeenIssueDesignGates is the statement of an issue's design gates that the request's viewer sees.
func SeenIssueDesignGates(ctx context.Context, issue string) (string, []any) {
	return HeldStatement(ctx, IssueDesignGatesStatement, seenIssueDesignGatesStatement, issue, model.GatedStepsKnown)
}

func ScanIssueDesignGates(rows pgx.Rows) ([]IssueDesignGate, error) {
	gates := []IssueDesignGate{}
	for rows.Next() {
		var gate IssueDesignGate
		if err := rows.Scan(&gate.Step, &gate.ArtifactID, &gate.Holds); err != nil {
			return nil, err
		}
		gates = append(gates, gate)
	}
	return gates, rows.Err()
}

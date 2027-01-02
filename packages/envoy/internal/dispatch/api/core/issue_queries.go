package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seenIssueDesignGatesStatement leaves out a gate that rests on a document the viewer $3 does not see.
var seenIssueDesignGatesStatement = `
		select g.step, g.artifact_id, g.holds from design_gates g where g.issue = $1
		  and g.step = any($2::text[]) -- kept for one release: design-gate-rows
		  and exists (select 1 from artifacts a where a.id = ` + store.CastableUUID("g.artifact_id") + ` and ` + access.DocumentClause("a", "$3") + `)
		order by array_position($2::text[], g.step)
	`

// SeenIssueDesignGates is the statement of an issue's design gates that the request's viewer sees.
func SeenIssueDesignGates(ctx context.Context, issue string) (string, []any) {
	return HeldStatement(ctx, IssueDesignGatesStatement, seenIssueDesignGatesStatement, issue, model.GatedStepsKnown)
}

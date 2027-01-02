package issuekit

import (
	"context"

	"fmt"

	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func WriteDesignGates(ctx context.Context, tx pgx.Tx, issue string, gates []core.IssueDesignGate, sent *core.GatesOpen, by model.Actor) ([]string, error) {
	found, err := legionkit.ReadDesignGateRecord(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	left := legionkit.DesignGateRecord{Gates: gates, Open: found.Open, OpenPresent: found.OpenPresent}
	if sent != nil {
		left.Open, left.OpenPresent = sent.Open, true
	}
	steps := make([]string, len(gates))
	documents := make([]string, len(gates))
	holds := make([]*bool, len(gates))
	for index, gate := range gates {
		steps[index] = gate.Step
		documents[index] = gate.ArtifactID
		holds[index] = gate.Holds
	}
	if _, err := tx.Exec(ctx, `
		delete from design_gates where issue = $1 and not (step = any($2::text[]))
	`, issue, steps); err != nil {
		return nil, err
	}
	publishedBy, err := core.EncodeJSON(by)
	if err != nil {
		return nil, err
	}
	args := []any{issue}
	var writes []string
	if len(gates) > 0 {
		writes = append(writes, `gates as (
			insert into design_gates (issue, step, artifact_id, holds)
			select $1::text, published.step, published.artifact_id, published.holds
			from unnest($2::text[], $3::text[], $4::boolean[]) as published(step, artifact_id, holds)
			on conflict (issue, step) do update set artifact_id = excluded.artifact_id, holds = excluded.holds
		)`)
		args = append(args, steps, documents, holds)
	}
	changed := !left.Equal(found)
	if changed {
		writes = append(writes, `changed as (insert into design_gate_changes (issue) values ($1::text))`)
	}
	with := ""
	if len(writes) > 0 {
		with = "with " + strings.Join(writes, ", ") + "\n\t\t"
	}
	at := func(offset int) string { return fmt.Sprintf("$%d", len(args)+offset) }
	onConflict := `issue=design_gate_publications.issue`
	if sent != nil {
		onConflict = `published_at=excluded.published_at,open=excluded.open,open_present=excluded.open_present,published_by=excluded.published_by`
	}
	statement := with + `insert into design_gate_publications(issue,published_at,open,open_present,published_by)
		values($1,clock_timestamp(),` + at(1) + `::boolean,` + at(2) + `::boolean,` + at(3) + `)
		on conflict(issue) do update set ` + onConflict
	args = append(args, left.Open, left.OpenPresent, publishedBy)
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return nil, err
	}
	scopeChanged, err := legionkit.TaskApprovalGateScopeChanged(ctx, tx, issue, found.Gates, gates)
	if err != nil {
		return nil, err
	}
	var moved []string
	if scopeChanged {
		if moved, err = workflowstore.TaskDesignReadinessChanged(ctx, tx, issue); err != nil {
			return nil, err
		}
	}
	return moved, nil
}

// DesignGateTaskChanges are the events a design-gate write appends for the slots whose readiness it moved
// (WriteDesignGates): one task change of the issue for each, a generated merger's or retro check's included. A take or launch confirm sent at the old readiness is refused as stale, and the daemon reads an issue
// again only on an event of that issue.
func DesignGateTaskChanges(issue string, moved []string) []model.Event {
	actor := model.Actor{Kind: "system", ID: "dispatch"}
	events := make([]model.Event, 0, len(moved))
	for _, task := range moved {
		events = append(events, model.WorkflowTaskChanged.New(core.IssueOwner(issue).Event(actor), actor, report.TaskChanged{Task: task}))
	}
	return events
}

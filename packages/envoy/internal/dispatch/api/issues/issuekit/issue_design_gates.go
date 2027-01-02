package issuekit

import (
	"context"

	"fmt"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type DesignGatePublication struct {
	By          model.Actor `json:"-" dispatch:"private"`
	TellsOpen   bool        `json:"-" dispatch:"private"`
	Open        *bool       `json:"-" dispatch:"private"`
	OpenPresent bool        `json:"-" dispatch:"private"`
}

// RefuseDesignGateWriter refuses a writer who is not the Legion daemon of the project of the issue key.
func RefuseDesignGateWriter(ctx context.Context, q core.Queryer, writer core.IssueWriter, key string) error {
	defer core.AuthTimeOf(ctx).Span()()
	project, err := issues.ProjectOf(ctx, q, key)
	if err != nil {
		return core.IssueNotFoundOf(err, key)
	}
	if writer.ProvesProjectDaemon(project) {
		return nil
	}
	return core.Errorf(apicode.StepWriter,
		"only the Legion daemon of project %s writes the design gates of %s and whether they are open: session %s, on its own broker token that names the project and holds %s",
		project, key, core.LegionDaemonSessionPrefix+project, model.ScopeLegionStatus)
}

func WriteDesignGates(ctx context.Context, tx pgx.Tx, issue string, gates []core.IssueDesignGate, publication DesignGatePublication) (*time.Time, *bool, []string, error) {
	found, err := legionkit.ReadDesignGateRecord(ctx, tx, issue)
	if err != nil {
		return nil, nil, nil, err
	}
	left := legionkit.DesignGateRecord{Gates: gates, Open: found.Open, OpenPresent: found.OpenPresent}
	if publication.TellsOpen {
		left.Open, left.OpenPresent = publication.Open, publication.OpenPresent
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
		return nil, nil, nil, err
	}
	by, err := core.EncodeJSON(publication.By)
	if err != nil {
		return nil, nil, nil, err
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
	if publication.TellsOpen {
		onConflict = `published_at=excluded.published_at,open=excluded.open,open_present=excluded.open_present,published_by=excluded.published_by`
	}
	statement := with + `insert into design_gate_publications(issue,published_at,open,open_present,published_by)
		values($1,clock_timestamp(),` + at(1) + `::boolean,` + at(2) + `::boolean,` + at(3) + `)
		on conflict(issue) do update set ` + onConflict + `
		returning published_at, open`
	args = append(args, left.Open, left.OpenPresent, by)
	var publishedAt time.Time
	var open *bool
	if err := tx.QueryRow(ctx, statement, args...).Scan(&publishedAt, &open); err != nil {
		return nil, nil, nil, err
	}
	scopeChanged, err := legionkit.TaskApprovalGateScopeChanged(ctx, tx, issue, found.Gates, gates)
	if err != nil {
		return nil, nil, nil, err
	}
	var moved []string
	if scopeChanged {
		if moved, err = workflowstore.TaskDesignReadinessChanged(ctx, tx, issue); err != nil {
			return nil, nil, nil, err
		}
	}
	return &publishedAt, open, moved, nil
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

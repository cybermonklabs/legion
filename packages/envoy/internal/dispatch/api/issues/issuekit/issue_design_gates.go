package issuekit

import (
	"context"

	"fmt"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

type DesignGatePublication struct {
	By          model.Actor `json:"-" dispatch:"private"`
	Daemon      bool        `json:"-" dispatch:"private"`
	Open        *bool       `json:"-" dispatch:"private"`
	OpenPresent bool        `json:"-" dispatch:"private"`
}

func WriteDesignGates(ctx context.Context, tx pgx.Tx, issue string, gates []core.IssueDesignGate, publication DesignGatePublication) (*time.Time, *bool, error) {
	found, err := legionkit.ReadDesignGateRecord(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	left := legionkit.DesignGateRecord{Gates: gates, Open: found.Open, OpenPresent: found.OpenPresent}
	if publication.Daemon {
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
		return nil, nil, err
	}
	by, err := core.EncodeJSON(publication.By)
	if err != nil {
		return nil, nil, err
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
	var statement string
	if publication.Daemon {
		statement = with + `insert into design_gate_publications(issue,published_at,open,open_present,published_by)
		values($1,clock_timestamp(),` + at(1) + `::boolean,` + at(2) + `::boolean,` + at(3) + `)
		on conflict(issue) do update set published_at=excluded.published_at,open=excluded.open,open_present=excluded.open_present,published_by=excluded.published_by
		returning published_at, open`
		args = append(args, publication.Open, publication.OpenPresent, by)
	} else {
		statement = with + `insert into design_gate_publications(issue,published_at,open,open_present,published_by)
		values($1,clock_timestamp(),null,false,` + at(1) + `)
		on conflict(issue) do update set issue=design_gate_publications.issue
		returning published_at, open`
		args = append(args, by)
	}
	var publishedAt time.Time
	var open *bool
	if err := tx.QueryRow(ctx, statement, args...).Scan(&publishedAt, &open); err != nil {
		return nil, nil, err
	}
	scopeChanged, err := legionkit.TaskApprovalGateScopeChanged(ctx, tx, issue, found.Gates, gates)
	if err != nil {
		return nil, nil, err
	}
	if scopeChanged {
		if err := workflowstore.TaskDesignReadinessChanged(ctx, tx, issue); err != nil {
			return nil, nil, err
		}
	}
	return &publishedAt, open, nil
}

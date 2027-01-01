package core

import (
	"github.com/jackc/pgx/v5"
)

const IssueDesignGatesStatement = `
		select step, artifact_id, holds from design_gates where issue = $1
		  and step = any($2::text[]) -- kept for one release: design-gate-rows
		order by array_position($2::text[], step)
	`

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

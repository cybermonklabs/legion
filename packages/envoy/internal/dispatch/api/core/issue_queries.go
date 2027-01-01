package core

import (
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type IssueChild struct {
	Key           string               `json:"key"`
	Title         string               `json:"title"`
	Status        string               `json:"status" closedset:"issue_status"`
	SubtreeDone   int                  `json:"subtree_done"`
	SubtreeTotal  int                  `json:"subtree_total"`
	ActiveAt      time.Time            `json:"active_at"`
	ExternalLinks []model.ExternalLink `json:"external_links"`
	Needs         []string             `json:"needs,omitempty"`
	Blockers      []model.IssueBlocker `json:"blockers" nullable:"false"`
	Claim         *model.IssueClaim    `json:"claim,omitempty"`
}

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

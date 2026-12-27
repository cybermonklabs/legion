package record

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const clearedApprovalSource = "kept-cleared-approval"

// ClearedApprovalRetention is how long a clear's approvals are kept: as long as a stored notice still
// finds the key of the catch-up it ends.
const ClearedApprovalRetention = 7 * 24 * time.Hour

type clearedApproval struct {
	Step     DesignStep `json:"step"`
	Artifact string     `json:"artifact"`
	Version  int        `json:"version"`
	Mark     EventMark  `json:"mark"`
}

func keepClearedApprovals(ctx context.Context, tx pgx.Tx, cleared []DesignGate) error {
	var kept []string
	for _, gate := range cleared {
		approved := gate.ApprovedByPerson()
		if approved == nil {
			continue
		}
		approval, err := json.Marshal(clearedApproval{Step: gate.Step.OrSpec(), Artifact: gate.ArtifactID, Version: approved.Version, Mark: approved.Mark})
		if err != nil {
			return fmt.Errorf("encode the approval of %s that its clear deletes: %w", gate.Issue, err)
		}
		kept = append(kept, gate.Issue+" "+string(approval))
	}
	if len(kept) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and processed_at < now() - make_interval(secs => $2)`,
		clearedApprovalSource, ClearedApprovalRetention.Seconds()); err != nil {
		return fmt.Errorf("delete the cleared approvals past their retention: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) select $1, unnest($2::text[])
		on conflict (source, event_id) do update set processed_at = excluded.processed_at`, clearedApprovalSource, kept); err != nil {
		return fmt.Errorf("keep the approvals that the clear deletes: %w", err)
	}
	return nil
}

// ClearedApprovals is each approval by a person that a clear deleted with its gate of issue, as a
// gate that holds the approval alone.
func (s *Postgres) ClearedApprovals(ctx context.Context, tx pgx.Tx, issue string) ([]DesignGate, error) {
	rows, err := tx.Query(ctx, `select event_id from processed_events where source = $1 and starts_with(event_id, $2)`,
		clearedApprovalSource, issue+" ")
	if err != nil {
		return nil, fmt.Errorf("read the cleared approvals of %s: %w", issue, err)
	}
	kept, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the cleared approvals of %s: %w", issue, err)
	}
	gates := make([]DesignGate, 0, len(kept))
	for _, id := range kept {
		var approval clearedApproval
		if err := json.Unmarshal([]byte(strings.TrimPrefix(id, issue+" ")), &approval); err != nil {
			return nil, fmt.Errorf("decode the cleared approval %q: %w", id, err)
		}
		gates = append(gates, DesignGate{Issue: issue, Step: approval.Step, ArtifactID: approval.Artifact,
			LatestVersion: approval.Version, ApprovedVersion: &approval.Version, ApprovedMark: approval.Mark})
	}
	return gates, nil
}

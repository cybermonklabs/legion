package checkkit

import (
	"context"
	"encoding/json"

	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checknodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func LoadCheckResultRetractions(
	ctx context.Context, q core.Queryer, artifactID string,
) (map[string]model.CheckResultRetracted, error) {
	return loadCheckResultRetractions(ctx, q, artifactID, checknodes.Filter{})
}

// loadCheckResultRetractions reads the retractions of the results loadCheckResults reads, by
// result id.
func loadCheckResultRetractions(
	ctx context.Context, q core.Queryer, artifactID string, nodes checknodes.Filter,
) (map[string]model.CheckResultRetracted, error) {
	where, args := `result.check_artifact_id = nullif($1, '')::uuid`, []any{artifactID}
	if !nodes.Empty() {
		counted, values := nodes.ResultsSQL("result", 2)
		where, args = where+` or `+counted, append(args, values...)
	}
	rows, err := q.Query(ctx, `
		select retraction.result_id, retraction.reason, retraction.actor, retraction.created_at
		from check_result_retractions retraction
		join check_results result on result.id = retraction.result_id
		where `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the retractions of document %s: %w", artifactID, err)
	}
	defer rows.Close()
	retractions := map[string]model.CheckResultRetracted{}
	for rows.Next() {
		var id string
		var retraction model.CheckResultRetracted
		var actorJSON []byte
		if err := rows.Scan(&id, &retraction.Reason, &actorJSON, &retraction.CreatedAt); err != nil {
			return nil, fmt.Errorf("read the retractions of document %s: %w", artifactID, err)
		}
		if err := json.Unmarshal(actorJSON, &retraction.Actor); err != nil {
			return nil, fmt.Errorf("decode a retraction's actor: %w", err)
		}
		retractions[id] = retraction
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the retractions of document %s: %w", artifactID, err)
	}
	return retractions, nil
}

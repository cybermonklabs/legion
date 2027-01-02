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
	return loadCheckResultRetractions(ctx, q, artifactID, nil, checknodes.Filter{})
}

func loadCheckResultRetractions(
	ctx context.Context, q core.Queryer, artifactID string, blocks []string, nodes checknodes.Filter,
) (map[string]model.CheckResultRetracted, error) {
	retractions := map[string]model.CheckResultRetracted{}
	for _, lookup := range nodes.Lookups("result", artifactID, blocks) {
		if err := readCheckResultRetractions(ctx, q, lookup, retractions); err != nil {
			return nil, fmt.Errorf("read the retractions of document %s: %w", artifactID, err)
		}
	}
	return retractions, nil
}

func readCheckResultRetractions(ctx context.Context, q core.Queryer, lookup checknodes.Lookup, retractions map[string]model.CheckResultRetracted) error {
	rows, err := q.Query(ctx, `
		select retraction.result_id, retraction.reason, retraction.actor, retraction.created_at
		from check_result_retractions retraction
		join check_results result on result.id = retraction.result_id
		where `+lookup.Where, lookup.Args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var retraction model.CheckResultRetracted
		var actorJSON []byte
		if err := rows.Scan(&id, &retraction.Reason, &actorJSON, &retraction.CreatedAt); err != nil {
			return err
		}
		if err := json.Unmarshal(actorJSON, &retraction.Actor); err != nil {
			return fmt.Errorf("decode a retraction's actor: %w", err)
		}
		retractions[id] = retraction
	}
	return rows.Err()
}

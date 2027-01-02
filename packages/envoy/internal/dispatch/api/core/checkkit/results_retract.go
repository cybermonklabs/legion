package checkkit

import (
	"context"
	"encoding/json"

	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/checknodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LoadCheckResultRetractions are the retractions of the results of LoadCheckResults, by result.
func LoadCheckResultRetractions(ctx context.Context, q store.Queryer, artifactID string) (map[string]model.CheckResultRetracted, error) {
	return loadCheckResultRetractions(ctx, q, artifactID, nil, checknodes.Filter{})
}

func loadCheckResultRetractions(
	ctx context.Context, q store.Queryer, artifactID string, blocks []string, nodes checknodes.Filter,
) (retractions map[string]model.CheckResultRetracted, err error) {
	retractions = map[string]model.CheckResultRetracted{}
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error {
		for _, lookup := range nodes.Lookups("result", artifactID, blocks) {
			if err := readCheckResultRetractions(ctx, q, lookup, retractions); err != nil {
				return fmt.Errorf("read the retractions of document %s: %w", artifactID, err)
			}
		}
		return nil
	})
	return retractions, err
}

func readCheckResultRetractions(ctx context.Context, q store.Queryer, lookup checknodes.Lookup, retractions map[string]model.CheckResultRetracted) error {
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

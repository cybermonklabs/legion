package checkkit

import (
	"context"
	"encoding/json"

	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LoadCheckResultRetractions are the retractions of the results of LoadCheckResults, by result.
func LoadCheckResultRetractions(ctx context.Context, q store.Queryer, artifactID string) (retractions map[string]model.CheckResultRetracted, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) (err error) {
		retractions, err = readCheckResultRetractions(ctx, q, artifactID)
		return err
	})
	return retractions, err
}

func readCheckResultRetractions(ctx context.Context, q store.Queryer, artifactID string) (map[string]model.CheckResultRetracted, error) {
	rows, err := q.Query(ctx, `
		select retraction.result_id, retraction.reason, retraction.actor, retraction.created_at
		from check_result_retractions retraction
		join check_results result on result.id = retraction.result_id
		where result.check_artifact_id = $1::uuid
	`, artifactID)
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

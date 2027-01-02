package checkkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/checknodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LoadRetractionsOfCheck are the retractions of the results of LoadResultsOfCheck, by result.
func LoadRetractionsOfCheck(ctx context.Context, q store.Queryer, artifactID, blockID string) (retractions map[string]model.CheckResultRetracted, err error) {
	retractions = map[string]model.CheckResultRetracted{}
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error {
		return readCheckResultRetractions(ctx, q, lookupOfCheck("result", artifactID, blockID), retractions)
	})
	return retractions, err
}

func lookupOfCheck(table, artifactID, blockID string) checknodes.Lookup {
	if artifactID == "" {
		return checknodes.Lookup{Where: table + ".check_artifact_id is null and " + table + ".check_block_id = $1", Args: []any{blockID}}
	}
	return checknodes.Lookup{Where: table + ".check_artifact_id = $1::uuid and " + table + ".check_block_id = $2", Args: []any{artifactID, blockID}}
}

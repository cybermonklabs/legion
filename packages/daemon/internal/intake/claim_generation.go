package intake

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type claimGenerationFact interface {
	claimGeneration() (claim.Token, uint64)
}

func staleClaimGeneration(ctx context.Context, tx pgx.Tx, fact Fact) (*Refusal, error) {
	cf, ok := fact.(claimGenerationFact)
	if !ok {
		return nil, nil
	}
	token, authenticated := cf.claimGeneration()
	if authenticated == 0 {
		return nil, nil
	}
	current, err := record.NewStore().ClaimGeneration(ctx, tx, token)
	if err != nil {
		return nil, fmt.Errorf("check the generation of %s: %w", token, err)
	}
	if current == authenticated {
		return nil, nil
	}
	return &Refusal{
		Status:  claim.StaleGeneration.Status,
		Code:    "STALE_GENERATION",
		Message: fmt.Sprintf("the claim %s is at generation %d, not %d", token, current, authenticated),
	}, nil
}

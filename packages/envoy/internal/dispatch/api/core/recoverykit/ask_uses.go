package recoverykit

import (
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func ClaimAskBlock(tx pgx.Tx, facts asks.Facts) error {
	if facts.BlockArtifactID == nil {
		return nil
	}
	return store.ClaimDocument(tx, facts.Owner(), *facts.BlockArtifactID)
}

// AskRecovery is what the answer to the opening of an ask holds beside the ask's row, kept for a
// repeat of the request. It names the ask's issue or document, so that the key takes its project.
type AskRecovery struct {
	AskID      string                    `json:"ask_id"`
	Issue      *wirekit.PointIssue       `json:"issue,omitempty"`
	ArtifactID *string                   `json:"artifact_id,omitempty"`
	Under      string                    `json:"under,omitempty"`
	People     []string                  `json:"people,omitempty"`
	Advice     *displaymodel.WriteAdvice `json:"advice,omitempty"`
	Actor      *model.Actor              `json:"actor,omitempty"`
	Comparison *compare.Tied             `json:"comparison,omitempty"`
}

// Opened is the ask that the point keeps, with what its first answer held beside it.
func (p AskRecovery) Opened() asking.Written {
	return asking.Written{
		Ask: asks.Ask{ID: p.AskID}, People: p.People, Advice: p.Advice, Under: p.Under, Comparison: p.Comparison, Sent: p.Actor,
	}
}

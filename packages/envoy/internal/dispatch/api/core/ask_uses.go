package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// AskRecovery is what the answer to the opening of an ask holds beside the ask's row, kept for a
// repeat of the request. It names the ask's issue or document, so that the key takes its project.
type AskRecovery struct {
	AskID      string                    `json:"ask_id"`
	Issue      *PointIssue               `json:"issue,omitempty"`
	ArtifactID *string                   `json:"artifact_id,omitempty"`
	Under      string                    `json:"under,omitempty"`
	People     []string                  `json:"people,omitempty"`
	Advice     *displaymodel.WriteAdvice `json:"advice,omitempty"`
	Actor      *model.Actor              `json:"actor,omitempty"`
}

// Opened is the ask that the point keeps, with what its first answer held beside it.
func (p AskRecovery) Opened() asking.Written {
	return asking.Written{Ask: asks.Ask{ID: p.AskID}, People: p.People, Advice: p.Advice, Under: p.Under, Sent: p.Actor}
}

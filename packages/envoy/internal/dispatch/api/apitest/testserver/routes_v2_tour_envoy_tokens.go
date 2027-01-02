//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherwire"
)

func init() { addTourSteps("envoy-tokens", envoyTokenTourSteps) }

// GivesEnvoyTokens has the tour's secrets broker give an Envoy token to whoever asks for one.
func (tour *RouteTour) GivesEnvoyTokens() {
	tour.Secrets.Answer(http.MethodPost, "/v1/session-tokens", http.StatusOK, cipherwire.SessionToken{
		AccessToken: "the-tour's-envoy-token", TokenType: "DPoP", ExpiresIn: 900, Path: "native",
		Authority: json.RawMessage(`{"scope":"person","read_only":false,"approve_only":false,"projects":[],"binding_generation":0,"on_behalf_of":"person:alice"}`),
	})
}

func envoyTokenTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/envoy-tokens", Status: http.StatusCreated,
		Setup: func(_ *testing.T, tour *RouteTour) TourRequest {
			tour.GivesEnvoyTokens()
			return TourRequest{
				Path: map[string]string{"session_id": uuid.NewString()}, As: TourBearer(tour.PersonToken),
				Header: http.Header{"Dpop": {"the tour's proof, which the broker alone reads"}},
			}
		},
	}}
}

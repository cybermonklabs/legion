//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/listenerwire"
)

func init() { addTourSteps("session-moves", sessionMovesTourSteps) }

func sessionMovesTourSteps() []TourStep {
	return []TourStep{
		{
			Method: http.MethodPost, Pattern: "/session-moves", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				const proof = "a-tour-sessions-registration-proof"
				caller := NewBrokerCaller(t)
				session := uuid.NewString()
				tour.moves.register(listenerwire.LiveMoveRegistration{
					SessionID: session, KeyThumbprint: caller.Jkt, ProofHash: apitest.MoveProofHash(proof),
					RegistrationPrincipal: "person:" + apitest.BrokerTestPerson,
				})
				answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
				answer.Session, answer.Machine = session, "box@tour.iam.gserviceaccount.com"
				token := "a-tour-box-token-" + session
				tour.BrokerSays(token, answer)
				return TourRequest{
					Body: map[string]any{"sandbox_uid": uuid.NewString(), "registration_proof": proof},
					As:   TourCaller{Token: token, Broker: caller},
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/session-moves/consume", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				session, sandbox := tourSessionMoveReserved(t, tour)
				return TourRequest{
					Body: map[string]any{"sandbox_uid": sandbox, "session_id": session, "person": apitest.BrokerTestPerson},
					As:   TourBearer(tour.ServiceTokens.MintAs(t, apitest.TourSessionMoveWatch)),
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/session-moves/assign", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				session, _ := tourSessionMoveReserved(t, tour)
				return TourRequest{
					Body: map[string]any{
						"sandbox_uid": uuid.NewString(), "session_id": session, "person": apitest.BrokerTestPerson,
						"generation": "2026-12-21T14:25:00.123456789Z",
					},
					As: TourBearer(tour.ServiceTokens.MintAs(t, apitest.TourSessionMoveWatch)),
				}
			},
		},
	}
}

func tourSessionMoveReserved(t *testing.T, tour *RouteTour) (session, sandbox string) {
	t.Helper()
	session, sandbox = uuid.NewString(), uuid.NewString()
	apitest.SeedExec(t, tour.Database, "a box session's reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, $2, 'box@tour.iam.gserviceaccount.com', $3::uuid, clock_timestamp() + interval '15 minutes')`,
		session, apitest.BrokerTestPerson, sandbox)
	return session, sandbox
}

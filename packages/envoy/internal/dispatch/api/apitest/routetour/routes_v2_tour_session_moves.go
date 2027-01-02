//go:build testhooks

package routetour

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

func init() { addTourSteps("session-moves", sessionMoveTourSteps) }

func sessionMoveTourSteps() []testserver.TourStep {
	const person = "alice"
	reserved := func(t *testing.T, tour *testserver.RouteTour, body map[string]any) testserver.TourRequest {
		t.Helper()
		session, sandbox := uuid.NewString(), uuid.NewString()
		apitest.SeedExec(t, tour.Database, "a box session's reservation", `
			insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
			values ($1, $2, 'box@project.iam.gserviceaccount.com', $3::uuid, clock_timestamp() + interval '15 minutes')`,
			session, person, sandbox)
		body["session_id"], body["sandbox_uid"], body["person"] = session, sandbox, person
		return testserver.TourRequest{Body: body, As: testserver.TourBearer(tour.ServiceTokens.MintAs(t, apitest.SessionMoveWatch))}
	}
	return []testserver.TourStep{
		{
			Method: http.MethodPost, Pattern: "/session-moves", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				const proof = "the tour's registration proof"
				box, session := testserver.NewBrokerCaller(t), uuid.NewString()
				token := "a-tour-box-token-" + uuid.NewString()
				answer := apitest.PersonScopedTokenAnswer(box.Jkt)
				answer.Session, answer.Machine = session, "box@project.iam.gserviceaccount.com"
				tour.BrokerSays(token, answer)
				tour.Set(t, sidebyside.State{Move: &sidebyside.Move{Session: session, Registration: map[string]string{
					"session_id": session, "registration_principal": "person:" + apitest.BrokerTestPerson,
					"key_thumbprint": box.Jkt, "proof_hash": apitest.MoveProofHash(proof),
				}}})
				return testserver.TourRequest{
					Body: map[string]any{"sandbox_uid": uuid.NewString(), "registration_proof": proof},
					As:   testserver.TourCaller{Token: token, Broker: box},
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/session-moves/assign", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				request := reserved(t, tour, map[string]any{"generation": time.Now().UTC().Format(time.RFC3339Nano)})
				request.Body.(map[string]any)["sandbox_uid"] = uuid.NewString()
				return request
			},
		},
		{
			Method: http.MethodPost, Pattern: "/session-moves/consume", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return reserved(t, tour, map[string]any{})
			},
		},
	}
}

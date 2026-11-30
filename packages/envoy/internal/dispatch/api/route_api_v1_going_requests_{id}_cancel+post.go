package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/going/requests/{id}/cancel",
	Auth:        authAny,
	Description: fmt.Sprintf("Cancel one run its author typed past or closed: answers 200 {id, cancelled_at}, cancelled_at the first cancel's moment for a run cancelled before. With the cancel the run stores its ending, the error frame %s, so every reader of its stream, on any pod, is written the frames it stored and then that ending, and the stream ends at once; a run that had already ended keeps its own ending. From then on the run stores no frame that does not end its stream, so its answer ends at its next delta on whichever pod is writing it, and at once on the pod this call lands on. A run the record does not hold, an id that is not a uuid, and a run that is another caller's are one answer, 404 %s, as the stream answers them.", contracts.GoingErrorAnswerStopped, apicode.GoingRequestNotFound.V1Name()),
	Handler:     (*server).cancelGoingRequest,
	// Cancelling an answer run belongs to the credential that asked it, not to any project.
	WriteClass: scopeSession,
	ID:         &idRoute{Reason: "a going request's run id, which the route cancels for its own author alone and answers for itself"},
	Shape:      routeShape{Status: http.StatusOK, Response: goingCancellation{}},
})

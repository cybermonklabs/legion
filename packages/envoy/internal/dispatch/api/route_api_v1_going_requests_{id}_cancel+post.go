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
	Description: fmt.Sprintf("Cancel one run its author typed past or closed: answers 200 {id, cancelled_at}, cancelled_at the first cancel's moment for a run cancelled before. Its optional body {reason} says why: %s, the reason of a cancel with no body or no reason, is the person's stop, and %s a newer question of the person's, which a client sends where it cancels the older run as the newer question is typed; any other reason is refused 400 %s, naming the two, and cancels nothing, and a body that is not JSON is 400 %s. With the cancel the run stores its ending, the error frame %s for a stop and %s for a newer question, so every reader of its stream, on any pod, is written the frames it stored and then that ending, and the stream ends at once; a run that had already ended keeps its own ending. From then on the run stores no frame that does not end its stream, so its answer ends at its next delta on whichever pod is writing it, and at once on the pod this call lands on. A run the record does not hold, an id that is not a uuid, and a run that is another caller's are one answer, 404 %s, as the stream answers them.", goingCancelStopped, goingCancelSuperseded, apicode.InvalidBody.V1Name(), apicode.InvalidJSON.V1Name(), contracts.GoingErrorAnswerStopped, contracts.GoingErrorAnswerSuperseded, apicode.GoingRequestNotFound.V1Name()),
	Handler:     (*server).cancelGoingRequest,
	// Cancelling an answer run belongs to the credential that asked it, not to any project.
	WriteClass: scopeSession,
	ID:         &idRoute{Reason: "a going request's run id, which the route cancels for its own author alone and answers for itself"},
	Shape:      routeShape{Status: http.StatusOK, Response: goingCancellation{}, Request: goingCancelInput{}, OptionalRequest: true},
})

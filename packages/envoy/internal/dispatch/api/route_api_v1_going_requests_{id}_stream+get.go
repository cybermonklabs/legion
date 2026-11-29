package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/going/requests/{id}/stream",
	Auth:        authAny,
	Description: fmt.Sprintf("One run's answer as server-sent events: each frame is `id:` its sequence, `event:` its name (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s) and `data:` the JSON that frame carries, flushed as it is written, and the stream ends on %s or %s. With a measured decision model the first frame is %s, what it chose before the answer was written. After the answer's text frames come %s, the one typed block the words asked for, filled from the read its spec names, and %s, {age_ms, source: live or stored}, when the run read the roster. Last-Event-ID resumes after that sequence, so a reader that drops rereads nothing. Any pod serves it, since the frames are rows and not the memory of the process that took the POST: a run past its ends_at that stored no ending is ended by the reader itself, with the error %s, which is how a stream ends when the pod that took the POST is gone. Once a comment or an issue message whose text the run gave its model is deleted, every read of the stream gives none of the run's frames and only the error %s, under the id of the run's ending, and nothing to a reader that already holds that id. A run the record does not hold, an id that is not a uuid, and a run that is another caller's are one answer, 404 %s, so an id tells a caller nothing it did not already know.", contracts.GoingEventDecision, contracts.GoingEventText, contracts.GoingEventItem, contracts.GoingEventCut, contracts.GoingEventChanged, contracts.GoingEventNone, contracts.GoingEventBlock, contracts.GoingEventRoster, contracts.GoingEventEnd, contracts.GoingEventError, contracts.GoingEventEnd, contracts.GoingEventError, contracts.GoingEventDecision, contracts.GoingEventBlock, contracts.GoingEventRoster, contracts.GoingErrorAnswerDidNotArrive, contracts.GoingErrorAnswerWithdrawn, apicode.GoingRequestNotFound.V1Name()),
	Handler:     (*server).streamGoingAnswer,
	Successor:   successorIs(http.MethodGet, "/going-requests/{id}/stream"),
	ID:          &idRoute{Reason: "a going request's run id, which the route reads for its own author alone and answers for itself"},
	Read:        readEntry{Writes: readWritesState, AsOf: asOfNoHistory, WriteNote: "When the run is past its ends_at and holds no terminal frame, the read inserts the run's end frame, the error that its answer did not arrive, into going_events on the request's context (endGoingRun), doing nothing on conflict when another writer ended the run first."},
	Shape: routeShape{
		Status:             http.StatusOK,
		Opaque:             "the run's answer is a text/event-stream of hand-written id:/event:/data: frames, not one JSON body",
		OpaqueContentTypes: []string{"text/event-stream"},
	},
})

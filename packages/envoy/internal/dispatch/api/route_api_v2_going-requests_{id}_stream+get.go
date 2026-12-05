package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-requests/{id}/stream", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/going/requests/{id}/stream"),
		Description: fmt.Sprintf("One run's answer as server-sent events: each frame is "+
			"`id:` its sequence, `event:` its name (%s, %s, %s, %s, %s, %s, %s) and `data:` the JSON that frame "+
			"carries, flushed as it is written, and the stream ends on %s or %s. The frames of an answer are written "+
			"once it is final, when the run's ending is stored and just before that ending, and the code of an %s "+
			"frame can also be %s, %s, %s or %s. Its position is the Last-Event-ID "+
			"header: the stream answers the frames after that sequence, so a reader that drops rereads nothing. Any "+
			"pod serves it, since the frames are rows: a run whose server died, past its ends_at with no ending "+
			"stored, is ended by the reader itself, with the error %s. A run whose window ends while a model call "+
			"waits on its reply ends with the error %s, and one whose window ends while no model call waits on a "+
			"reply, such as one that waited all of it for one of the server's model-call slots, or whose call the "+
			"model's capacity could not fit into the time left (the quota's pacer, or a 429 the model service "+
			"answered that the run could not wait out), with the error %s, Dispatch too busy to finish it. Once a "+
			"comment or an issue message whose text the run gave its model is deleted, every read of the stream "+
			"gives none of the run's frames and only the error %s, under the id "+
			"of the run's ending, and nothing to a reader that already holds that id. One process serves at most %d "+
			"streams of one run and %d of one person's runs, and refuses the next 429 %s. A run the record does not "+
			"hold, an id that is not a uuid, and a run that is another caller's are one answer, 404 %s, so an id "+
			"tells a caller nothing it did not already know.", contracts.GoingEventText, contracts.GoingEventItem,
			contracts.GoingEventCut, contracts.GoingEventChanged, contracts.GoingEventNone, contracts.GoingEventEnd,
			contracts.GoingEventError, contracts.GoingEventEnd, contracts.GoingEventError,
			contracts.GoingEventError, contracts.GoingErrorServerRestarted, contracts.GoingErrorServerBusy,
			contracts.GoingErrorAnswerStopped, contracts.GoingErrorAnswerSuperseded,
			contracts.GoingErrorServerRestarted, contracts.GoingErrorAnswerDidNotArrive, contracts.GoingErrorServerBusy,
			contracts.GoingErrorAnswerWithdrawn,
			goingReadersPerRun, goingReadersPerPerson, apicode.GoingRunReadersFull.Name(),
			apicode.GoingRequestNotFound.Name()),
		Handler:  s.streamGoingAnswerV2,
		Resource: "stream", Kind: kindStream,
		Shape: routeShape{
			Status:             http.StatusOK,
			Opaque:             "the run's answer is a text/event-stream of hand-written id:/event:/data: frames, not one JSON body",
			OpaqueContentTypes: []string{"text/event-stream"},
		},
		IDs: &idRoute{Reason: "a going request's run id, which the route reads for its own author alone and answers for itself"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRequestMissingRefusal,
			{Condition: apicode.GoingStreamsFull, Code: apicode.GoingRunReadersFull}},
	}
})

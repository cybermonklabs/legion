package going

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-requests/{id}/stream", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Going: goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight: routing.SightOwn,
		Read: routing.Read{Writes: routing.ReadWritesState, AsOf: routing.AsOfNoHistory,
			WriteNote: "When a run is a second past its ends_at without a terminal frame, the reader attempts to insert the deadline error frame into going_events; the write does nothing if another writer ended the run first."},
		Description: fmt.Sprintf("One run's answer as server-sent events: each frame is "+
			"`id:` its sequence, `event:` its name (%s, %s, %s, %s, %s, %s, %s, %s, %s) and `data:` the JSON that "+
			"frame carries, flushed as it is written, and the stream ends on %s or %s, or with neither once the "+
			"credential that opened it no longer resolves. Its position is the "+
			"Last-Event-ID header: the stream answers the frames after that sequence, so a reader that drops rereads "+
			"nothing. The end frame carries words, how many words the answer holds; items, how many items it links; and given, how many items the run gave its model to read, left out when it gave none. "+
			"With Dispatch-Trees: 1, the frame that ends an answer that holds text also carries text_tree, the "+
			"display tree of the whole answer, also for a reader that resumes: the pieces after the last %s, joined, with "+
			"each single line break inside a paragraph as a break. The error %s carries none. "+
			"Any pod serves it, since the frames are rows: ends_at is the end of the run's lease, which the server "+
			"answering it renews while the run works, and a run that stored no ending a second past its ends_at, "+
			"its server gone, is ended by the reader itself, with the error %s. A run whose model calls run out of "+
			"time while no model call waits on a "+
			"reply, such as one whose call the model's capacity could not fit into the time left, ends with the "+
			"error %s, Dispatch too busy to finish it. A server that shuts down ends cards it runs with %s and closes its readers. "+
			"A reader can reconnect to another server. The server allows four streams per run and twenty per person. "+
			"Once a comment or an issue message whose text the run gave "+
			"its model is deleted, every read of the stream gives none of the run's frames and only the error %s, "+
			"under the id of the run's ending, and nothing to a reader that already holds that id. A run the record "+
			"does not hold, an id that is not a uuid, and a run that is another caller's are one answer, 404 %s, so "+
			"an id tells a caller nothing it did not already know. While a project is private, a run is also another caller's "+
			"for each other personal token of the person who asked, and for a caller who does not see the run's project. "+
			"A run of no project is another caller's then for a credential that lists a private project which it doesn't see, "+
			"because the answer can hold that project's words. A limited member "+
			"is held to this while every project is public too.", contracts.GoingEventText, contracts.GoingEventItem,
			contracts.GoingEventCut, contracts.GoingEventChanged, contracts.GoingEventNone, contracts.GoingEventReplace,
			contracts.GoingEventWait, contracts.GoingEventEnd, contracts.GoingEventError, contracts.GoingEventEnd,
			contracts.GoingEventError, contracts.GoingEventReplace, contracts.GoingErrorAnswerWithdrawn,
			contracts.GoingErrorAnswerDidNotArrive, contracts.GoingErrorServerBusy,
			contracts.GoingErrorServerRestarted, contracts.GoingErrorAnswerWithdrawn, apicode.GoingRequestNotFound.Name()),
		Handler:  (&Server{Server: s}).streamGoingAnswer,
		Resource: "stream", Kind: routing.KindStream,
		Shape: core.RouteShape{
			Status:             http.StatusOK,
			Opaque:             "the run's answer is a text/event-stream of hand-written id:/event:/data: frames, not one JSON body",
			OpaqueContentTypes: []string{"text/event-stream"},
		},
		IDs: &routing.IDRoute{Reason: "a going request's run id, which the route reads for its own author alone and answers for itself"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRequestMissingRefusal,
			{Condition: apicode.GoingStreamsFull, Code: apicode.GoingRunReadersFull}},
	}
})

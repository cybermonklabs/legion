package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// going_cancel.go holds the stops of a short answer that end it before its answer does: its
// author's cancel (POST /api/v1/going/requests/{id}/cancel), the server's shutdown, and how the
// answer reads a stop stored under it (stoppedUnder). The run and its stream are going_routes.go's.

// goingCancellation is what the cancel route answers: the run and when it was cancelled, the
// first cancel's moment for a run cancelled before.
type goingCancellation struct {
	ID          string    `json:"id"`
	CancelledAt time.Time `json:"cancelled_at"`
}

// goingCancelInput is the cancel route's optional body: why its author stops the run, which
// names the ending the run stores (goingCancelEndings). No body, {} and an empty reason are the
// person's stop.
type goingCancelInput struct {
	Reason string `json:"reason,omitempty" enum:"stopped,superseded"`
}

// The reasons a cancel names, and the ending each stores: the person stopped the answer
// (ANSWER_STOPPED), the default, or asked a newer question, which the bar cancels the older run
// for on the keystroke before that question's POST (ANSWER_SUPERSEDED).
const (
	goingCancelStopped    = "stopped"
	goingCancelSuperseded = "superseded"
)

// goingCancelEndings is the ending each reason a cancel may name stores, the empty reason being
// the person's stop.
var goingCancelEndings = map[string]string{
	"":                    contracts.GoingErrorAnswerStopped,
	goingCancelStopped:    contracts.GoingErrorAnswerStopped,
	goingCancelSuperseded: contracts.GoingErrorAnswerSuperseded,
}

// cancelGoingRequest cancels one run: POST /api/v1/going/requests/{id}/cancel. The
// bar sends it on the first keystroke after a run began and when it closes, so a stale answer
// stops rather than arriving later. Its optional body names why (goingCancelInput): no body, or
// the reason stopped, is the person's stop, and superseded a newer question of the person's; any
// other reason is refused 400 INVALID_BODY, naming the two, and stops nothing. Only the run's
// author may cancel it, and every other caller is answered as the stream answers a stranger. The
// record marks the run cancelled and stores the reason's ending, the error frame ANSWER_STOPPED or
// ANSWER_SUPERSEDED (cancelGoingRun), so every reader of the run, on any pod, reads the frames it
// stored and then that ending, and its stream ends at once; whichever process is answering it
// stores no further frame and its answer ends at its next delta, and a run this process is
// answering is stopped at once besides, with a cause naming that ending (going.Stop). Cancelling
// a run that has already ended keeps its ending, and one cancelled before answers the first
// cancel's moment.
func (s *server) cancelGoingRequest(w http.ResponseWriter, r *http.Request) {
	var input goingCancelInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	ending, known := goingCancelEndings[input.Reason]
	if !known {
		writeError(w, r, apicode.InvalidBody, fmt.Sprintf("reason %q is no reason of a cancel: %s (the person stopped the answer, the reason of a cancel that names none) or %s (the person asked a newer question)",
			input.Reason, goingCancelStopped, goingCancelSuperseded))
		return
	}
	request, ok := s.readCallersGoingRequest(w, r)
	if !ok {
		return
	}
	cancelled, err := s.cancelGoingRun(r.Context(), request.ID, ending)
	if errors.Is(err, pgx.ErrNoRows) {
		// The sweep deleted the run between the read and the cancel: there is nothing left to
		// stop, and nothing of it to read.
		writeGoingRequestNotFound(w, r)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if cancel, running := s.goingCancels.Load(request.ID); running {
		cancel.(context.CancelCauseFunc)(going.Stop{Code: ending})
	}
	WriteJSON(w, http.StatusOK, goingCancellation{ID: request.ID, CancelledAt: cancelled})
}

// endGoingRunsAtShutdown ends every short answer this process is answering as the server shuts
// down (waitBackground), so that none holds the shutdown for the rest of its window. The runs are
// ended at once, each on a goroutine of its own with a connection mark of its own
// (store.ForConcurrentWorker), so a slow database leaves no run to wait for the writes of the
// runs before it. Each run is ended with the error frame contracts.GoingErrorServerRestarted,
// stored by the terminal write every other ending makes (endGoingRun), and then its context is
// cancelled with a cause naming that ending (going.Stop), so its answer stops at once, logs the
// stop as a stop and stores nothing more: appendGoingEvent stores no frame past a terminal one,
// and the run's own ending loses to the one stored. A reader of such a run, on any pod, is
// written the frames the run stored before it and then that error frame, which ends the stream,
// in place of the end the answer never reached; the record is not marked cancelled, so no reader
// reads the run as its person's cancel. The writes share one goingStreamGrace; a run whose frame
// cannot be stored in it is still cancelled, and then ends as its cancel ends it. A run that
// takes its place after this call, from a POST the HTTP drain left running, ends itself the same
// way (startGoingRun).
func (s *server) endGoingRunsAtShutdown() {
	s.goingStopping.Store(true)
	ending, done := context.WithTimeout(context.Background(), goingStreamGrace)
	defer done()
	var ended sync.WaitGroup
	s.goingCancels.Range(func(id, cancel any) bool {
		ended.Go(func() {
			s.endGoingRunAtShutdown(store.ForConcurrentWorker(ending), id.(string), cancel.(context.CancelCauseFunc))
		})
		return true
	})
	ended.Wait()
}

// endGoingRunAtShutdown stores the run's SERVER_RESTARTED ending on ctx, then cancels the run with
// a cause naming it.
func (s *server) endGoingRunAtShutdown(ctx context.Context, requestID string, cancel context.CancelCauseFunc) {
	defer cancel(going.Stop{Code: contracts.GoingErrorServerRestarted})
	if _, err := endGoingRun(ctx, s.deps.Store.Pool, requestID, going.Fault(contracts.GoingErrorServerRestarted)); err != nil {
		slog.Warn("dispatch going: end a run the server's shutdown stops", "request", requestID, "error", err)
	}
}

// stoppedUnder is emit's error for a frame the record stored none of, refusal. It reads the run's
// stored ending on storing, the frame store's own connection mark (store.ForConcurrentWorker),
// since one of the run's reads may hold a connection under the run's own mark, as emit says. Where
// that ending is a stop's - its author's cancel, a newer question of its person, or the server's
// shutdown - it is refusal wrapped with that stop (going.Stop), which the answer reads on
// whichever pod writes it, the cancel's own pod or another; otherwise refusal alone. It is
// pgx.ErrNoRows either way, which goingRunStopped reads as a run whose ending was stored under it.
func (g *goingRunning) stoppedUnder(storing context.Context, refusal error) error {
	stored, err := readGoingTerminalEvent(storing, g.s.deps.Store.Pool, g.request.ID)
	if err != nil || stored.Event.Name != contracts.GoingEventError {
		return refusal
	}
	data, _ := stored.Event.Data.(json.RawMessage)
	var ending going.ErrorData
	if json.Unmarshal(data, &ending) != nil {
		return refusal
	}
	switch ending.Code {
	case contracts.GoingErrorAnswerStopped, contracts.GoingErrorAnswerSuperseded, contracts.GoingErrorServerRestarted:
		return fmt.Errorf("%w: %w", refusal, going.Stop{Code: ending.Code})
	}
	return refusal
}

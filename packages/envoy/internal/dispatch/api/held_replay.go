package api

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A request beside an earlier build. While a build of protocol 0 is in the fleet, the owner call
// of a held transaction only tries the owner's row, and where another transaction holds it the
// call answers a store.HoldRowsBusy and its transaction rolls back (store.lockOwnersAt): a wait
// for that row inside the transaction would keep it open as long as the earlier build's writer
// holds the row. Most routes answer that error as they answer every other, through
// writeHandlerError, before they have written anything else. So the route chain runs each route
// in rounds (replayHeldBusy): writeHandlerError hands such a busy back to the round instead of
// answering it (heldReplayRun.held), the round ends having written nothing, the request waits for
// the rows outside any transaction (store.HoldRowsBusy.Wait) and runs the route again from its
// start, which rebuilds every read and every hold. The client is answered once, by the round that
// does not meet a busy row.
//
// A round runs again only where nothing of it has become durable or left the process: a route
// whose busy comes after a commit of its own, or after a call to another service that must not be
// made twice (a stop request, a send), retries the attempt that met the busy itself
// (store.RetryHeld, the per-function seams), so the busy never reaches this catch. Should one
// reach it anyway, the commit guard refuses the replay: a transaction the request committed since
// the round began (store.CommittedSince) leaves the busy answered as it is today, and logged at
// ERROR with the handler's site, so the route can be given a seam of its own.

// replayHeldBusy is route's handler in rounds (replayHeld), with the request body each round
// reads put back for the next (replayBody). It is the innermost layer of the route chain
// (routeHandler): inside the keyed layer, so a keyed write claims its key once, is bounded by one
// run limit and stores one answer, and inside the drain, the transaction tracking and the access
// log, which see one request. An upload is not run in rounds: its file is spooled by the keyed
// layer, or read by the handler straight off the connection, past what a round could keep, so its
// handler retries its own held attempt (replayHeldAttempt).
func (s *server) replayHeldBusy(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if keyedUploads[route.Method+" "+route.Pattern] || (route.decoded() && route.Body.Kind == bodyUpload) {
		return handler
	}
	limit := route.BodyLimit.Bytes
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			s.replayHeld(w, r, nil, handler)
			return
		}
		body := &replayBody{source: r.Body, limit: limit}
		s.replayHeld(w, r, body, func(w http.ResponseWriter, r *http.Request) {
			round := *r
			round.Body = &replayRound{body: body}
			handler(w, &round)
		})
	}
}

// replayHeldAttempt runs attempt in rounds (replayHeld) for a handler that has already read what
// it needs of its request, an upload's file among it: each round is handed r as it is and must
// read nothing more of its body, answer through the writer the round hands it, and rebuild every
// read and hold it makes.
func (s *server) replayHeldAttempt(w http.ResponseWriter, r *http.Request, attempt http.HandlerFunc) {
	s.replayHeld(w, r, nil, attempt)
}

// replayHeld runs attempt on a writer of the round's own (heldReplayRun) until a round ends
// without a busy that writeHandlerError handed back to it: after such a round the answer's headers
// are put back as that round found them, and the request waits for the busy rows, holding nothing,
// on the context attempt was handed, whose end or deadline bounds every round and wait. A wait that
// fails is the request's answer, as the error it failed with. body, where the request has one, is
// the body every round reads (replayBody).
func (s *server) replayHeld(w http.ResponseWriter, r *http.Request, body *replayBody, attempt http.HandlerFunc) {
	ctx := r.Context()
	for {
		run := &heldReplayRun{ResponseWriter: w, ctx: ctx, mark: store.MarkCommits(ctx), body: body}
		attempt(run, r)
		if run.busy == nil {
			return
		}
		if run.header != nil {
			header := w.Header()
			clear(header)
			maps.Copy(header, run.header)
		}
		s.log().Debug("dispatch: a held attempt found a legacy owner row busy; the request runs again once the row is free",
			"route", routeName(ctx), "error", run.busy)
		if err := s.waitHeldRows(ctx, run.busy); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

// waitHeldRows waits for busy's rows outside any transaction (store.HoldRowsBusy.Wait), on ctx.
func (s *server) waitHeldRows(ctx context.Context, busy *store.HoldRowsBusy) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	return busy.Wait(ctx, pool)
}

// heldReplayRun is one round's writer (replayHeld): the request's writer, with what the round did
// to it. wrote is whether the round has written its answer's status or body, or flushed; header is
// the answer's headers as the round found them, kept at the round's first read of them before it
// wrote, for the next round to start from; busy is the busy the round's writeHandlerError handed
// back to it (held), after which nothing the round writes reaches the request.
type heldReplayRun struct {
	http.ResponseWriter
	ctx    context.Context
	mark   store.CommitMark
	body   *replayBody
	header http.Header
	wrote  bool
	busy   *store.HoldRowsBusy
}

func (run *heldReplayRun) Header() http.Header {
	header := run.ResponseWriter.Header()
	if run.header == nil && !run.wrote && run.busy == nil {
		run.header = header.Clone()
		if run.header == nil {
			run.header = http.Header{}
		}
	}
	return header
}

func (run *heldReplayRun) WriteHeader(status int) {
	if run.busy != nil {
		return
	}
	run.wrote = true
	run.ResponseWriter.WriteHeader(status)
}

func (run *heldReplayRun) Write(p []byte) (int, error) {
	if run.busy != nil {
		return len(p), nil
	}
	run.wrote = true
	return run.ResponseWriter.Write(p)
}

// FlushError flushes the request's writer, answering what its flush answers, as
// http.ResponseController.Flush reads it: a round that flushed has answered, as one that wrote has.
func (run *heldReplayRun) FlushError() error {
	if run.busy != nil {
		return nil
	}
	run.wrote = true
	return http.NewResponseController(run.ResponseWriter).Flush()
}

// writeJSON writes a JSON answer through the request's writer as WriteJSON writes it, so a layer
// outside the rounds that adds to a JSON answer, the write recipients' (writeRecipientWriter), is
// handed the answer as WriteJSON would hand it without the rounds. A round past its busy writes
// nothing, as its Write does not.
func (run *heldReplayRun) writeJSON(status int, body any) {
	if run.busy != nil {
		return
	}
	run.wrote = true
	WriteJSON(run.ResponseWriter, status, body)
}

// Unwrap is the request's writer, for http.ResponseController and accesslog.MarkClosedByClient.
func (run *heldReplayRun) Unwrap() http.ResponseWriter { return run.ResponseWriter }

// held reports whether err is a busy writeHandlerError hands back to this round, and takes it as
// the round's when it is: a store.HoldRowsBusy that an owner call of the request's own held
// transaction recorded (store.BusyOf, which a busy another operation left in err's chain is not),
// met before the round has written anything, before the request committed any transaction since
// the round began, and with every byte of the body the round read kept for the next one. A busy
// after a commit is logged at ERROR on s's log, naming the handler's call (handlerSite), and
// answered as it stands.
func (run *heldReplayRun) held(s *server, r *http.Request, err error) bool {
	if run.wrote || run.busy != nil {
		return false
	}
	busy, ok := store.BusyOf(run.ctx, err)
	if !ok {
		return false
	}
	switch {
	case store.CommittedSince(run.ctx, run.mark):
		s.logHandlerError(r, slog.LevelError,
			"dispatch: a held attempt found a legacy owner row busy after the request committed a transaction, so it is answered and not run again: give its attempt a retry of its own (store.RetryHeld)", err)
		return false
	case run.body != nil && run.body.over:
		s.logHandlerError(r, slog.LevelError,
			"dispatch: a held attempt found a legacy owner row busy after the request read more of its body than its route's limit, so it is answered and not run again", err)
		return false
	}
	run.busy = busy
	return true
}

// replayBody is a request's body as the rounds of the request read it in turn (replayHeldBusy):
// each round reads first what the rounds before it read, then on from where they stopped, and what
// any round reads off source is kept, up to the route's body limit and one byte more, the most a
// handler reads of a body it refuses (routeBody). over is a round that read past that, which no
// round after it could be handed whole.
type replayBody struct {
	source io.Reader
	read   []byte
	limit  int64
	over   bool
}

// replayRound is one round's reader of a replayBody. Its Close is the round's alone and closes
// nothing: the request's body is the server's to close once the request ends.
type replayRound struct {
	body *replayBody
	at   int
}

func (round *replayRound) Read(p []byte) (int, error) {
	body := round.body
	if round.at < len(body.read) {
		n := copy(p, body.read[round.at:])
		round.at += n
		return n, nil
	}
	n, err := body.source.Read(p)
	if n > 0 {
		if !body.over && int64(len(body.read)+n) <= body.limit+1 {
			body.read = append(body.read, p[:n]...)
		} else {
			body.over = true
		}
		round.at += n
	}
	return n, err
}

func (round *replayRound) Close() error { return nil }

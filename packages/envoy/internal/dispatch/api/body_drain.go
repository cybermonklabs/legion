package api

import (
	"cmp"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// An answer given before a request's body is read reaches some clients as a failed connection
// rather than as the answer (INFRA-258). An HTTP/1.1 client that sends its whole
// body before it reads the answer - WebKit and Firefox uploading a file - is still sending when
// net/http, finding the body unread, writes the answer and closes the connection; the close resets
// it, and the client drops the answer with it. So every layer's early answer - the keyed layer's
// KEY_INVALID, the closed-issue refusal of an upload, LOGIN_CHANGED, a refused path parameter, a
// handler's refusal made before it decodes - waits until the body is off the connection, read and
// discarded, never spooled, up to the route's own limit (routeBody) and for at most
// bodyDrainLimit. The keyed layer reads a repeat's body itself when it finds the key held by a
// first request still running, and judges the repeat once that body has arrived
// (answerDrainedRepeat).

// bodyDrainLimit is the longest a drain waits for the rest of a request's body, counted from when
// the drain begins: a minute carries a whole upload (routeBody) over a link of 450 KB/s or
// more. A body still arriving then is not waited for: its answer goes out as it stood, and the
// connection closes after it, so a client that stopped sending does not hold its request open - nor
// whatever the layer that answered it holds - for as long as it cares to.
const bodyDrainLimit = time.Minute

// readFor bounds a drain of the body of the request w answers to bodyDrainLimit past the drain's
// clock (Deps.BodyDrainClock) as the drain begins, a read deadline on its connection
// (http.ResponseController.SetReadDeadline), past which a read fails and the drain ends; it
// answers what lifts the bound, which the drain calls only once the body has reached its end.
// Lifted, the connection has no read deadline, which is what it has between requests on this
// server, whose http.Server sets no ReadTimeout (cmd/dispatch): a deadline left in place there
// would end the read net/http keeps on an idle connection once the body has ended, and cancel the
// request's context under its answer. A drain that ends short of the body's end - its read failed,
// or the body ran past the route's limit - leaves the deadline in place, since net/http reads on
// after the answer itself: it discards up to 256 KiB more of a body whose Content-Length leaves
// that little unread before it writes the answer's header, and again when it closes the body once
// the handler returns. With the deadline those reads end where the drain's did and the connection
// closes; lifted, a client that stopped sending would hold the connection open after its answer,
// and withhold the answer itself where its body ran past the limit. A writer with no connection of
// its own (a test's recorder) bounds nothing.
func (s *server) readFor(w http.ResponseWriter) (lift func()) {
	controller := http.NewResponseController(w)
	drains := cmp.Or[clock.Clock](s.deps.BodyDrainClock, clock.Real())
	if err := controller.SetReadDeadline(drains.Now().Add(bodyDrainLimit)); err != nil {
		return func() {}
	}
	return func() { _ = controller.SetReadDeadline(time.Time{}) }
}

// expectsContinue reports whether r's client asked to be told to continue before it sends its body
// (Expect: 100-continue). net/http tells it so at the body's first read, so a layer that answers
// such a request without reading the body asks the client for none of it.
func expectsContinue(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Expect")), "100-continue")
}

// errUploadTooLarge is an upload route's answer to a body past its limit, errHandoffTooLarge the
// handoff write's, errMarkdownRoundTripTooLarge and errFileRoundTripTooLarge the two round trips',
// and errJSONTooLarge every other route's (routeBody, decodeJSON). errUploadTooLarge is the
// marker of that refusal and never its words: each writer of a refusal answers it with the
// server's own (server.uploadRefusal), which says what to do with the file.
var (
	errUploadTooLarge = errorf(apicode.CapExceededTooLarge, "artifact blob exceeds 25 MB")
	errJSONTooLarge   = errorf(apicode.RequestTooLarge, "request body exceeds %d bytes", maxJSONRequestBytes)
)

// uploadTooLarge is the refusal of an upload past what Dispatch takes, saying what to do with the
// file (INFRA-9261 R6): put it in storage, the place the deployment keeps larger files in
// (Deps.LargeFileStorage, DISPATCH_LARGE_FILE_STORAGE), or, where the deployment names none,
// split it or keep it outside Dispatch. Its code is errUploadTooLarge's, which r's version names
// (CAP_EXCEEDED on /api/v1, REQUEST_TOO_LARGE on /api/v2).
func uploadTooLarge(storage string) *apiError {
	if storage == "" {
		return errorf(apicode.CapExceededTooLarge, "artifact blob exceeds 25 MB; split the file into parts of at most 25 MiB, or keep it outside Dispatch and link it from the issue")
	}
	return errorf(apicode.CapExceededTooLarge, "artifact blob exceeds 25 MB; put a larger file in %s, and link it from the issue", storage)
}

// uploadRefusal is err, where it is the refusal of an upload past what Dispatch takes
// (errUploadTooLarge), as this server words it (uploadTooLarge), and err itself otherwise.
// writeHandlerError passes every error through it, so the handlers, the keyed layer (refuseKeyed)
// and the /api/v2 decoder give the server's words. The drain writes its 413 from inside the
// answer's writer, with no handler error in reach, so bodyBoundOf words the route's limit itself,
// with uploadTooLarge. A new writer that answers a route's BodyLimit.TooLarge without
// writeHandlerError must word it the same way: errUploadTooLarge still holds the old words.
func (s *server) uploadRefusal(err error) error {
	if errors.Is(err, errUploadTooLarge) {
		return uploadTooLarge(s.deps.LargeFileStorage)
	}
	return err
}

// versionHeaders are the headers a /api/v1 answer carries whichever layer writes it, and that the
// drain keeps on the 413 it writes in place of a layer's answer: Deprecation, and Sunset while the
// end is ahead, which the router sets before any route runs (routes/router.go, endAPIV1), and the
// Link to the successor, which linkSuccessor sets again when the 413's status is written (R3.1,
// R3.4 of dispatch://INFRA-4071/spec).
// A /api/v2 answer carries neither Deprecation nor Sunset. Its Link instead keeps the service-desc
// value routes.ServiceDescLink sets before any route runs.
var versionHeaders = [...]string{"Deprecation", "Link", "Sunset"}

// drainBeforeAnswer serves a route whose requests carry a body - every route but a GET - so that
// whatever layer answers a request, and however little of its body that layer read, the answer
// is written only once the rest of the body is read and discarded: at most the route's limit and
// one byte more, in io.Discard's buffer, for at most bodyDrainLimit (readFor). A body that runs
// past the limit is answered as the limit answers it, 413 with the route's own refusal, in place
// of the answer the layer gave, since no such request is taken whoever answers it; the connection
// then closes, as net/http closes one whose body runs past what it will discard. The one answer
// the limit does not replace is a 401: a caller that resolves to nobody is refused before any
// limit is judged (TestUnauthenticatedLargeIssueBodyIsRejectedBeforeDecoding), and a page whose
// session lapsed under a write reads that 401 as the cue to sign in again. A body that stops
// arriving - its time up, its client gone - leaves the answer as the layer gave it, and the
// connection closes after it. A body a layer already read to its end, or past the limit itself
// (its handler's 413), is left as it is, and so is the body of a client that asked to be told to
// continue before sending it (Expect: 100-continue) and was never told: it sends nothing, and the
// first read would tell it to send all of it. The drain refuses from inside the answer's writer,
// where no request is in reach, so the mount builds it with the version its route serves
// (writeVersionedError) and the route's own body bound (bodyBoundOf).
func (s *server) drainBeforeAnswer(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	version := route.Version
	limit, tooLarge := s.bodyBoundOf(&route)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			handler(w, r)
			return
		}
		body := &drainedBody{ReadCloser: r.Body}
		r.Body = body
		handler(&drainingWriter{
			ResponseWriter: w,
			version:        version,
			body:           body,
			limit:          limit,
			tooLarge:       tooLarge,
			askedContinue:  expectsContinue(r),
			server:         s,
		}, r)
	}
}

// bodyBoundOf is the bound drainBeforeAnswer holds route's body to and the refusal it answers a
// body past it with: the route's own (apiRoute.BodyLimit), in this server's words
// (uploadTooLarge). The capability check's judge of the drain reads the same pair
// (judgeBodyDrain), so a step is refused where its call is.
func (s *server) bodyBoundOf(route *apiRoute) (limit int64, tooLarge *apiError) {
	tooLarge = route.BodyLimit.TooLarge
	if tooLarge == errUploadTooLarge {
		tooLarge = uploadTooLarge(s.deps.LargeFileStorage)
	}
	return route.BodyLimit.Bytes, tooLarge
}

// drainedBody is a request's body that counts what was read of it and whether it ended.
type drainedBody struct {
	io.ReadCloser
	read    int64
	touched bool
	ended   bool
}

func (b *drainedBody) Read(p []byte) (int, error) {
	b.touched = true
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	if err != nil {
		b.ended = true
	}
	return n, err
}

// drainingWriter is the answer's writer: its first header, write or flush drains the body first
// (drainBeforeAnswer).
type drainingWriter struct {
	http.ResponseWriter
	version       apiVersion
	body          *drainedBody
	limit         int64
	tooLarge      *apiError
	askedContinue bool
	server        *server
	begun         bool
	replaced      bool
}

// begin drains what is left of the body, once, before the first byte of the answer, whose status
// is status. A read that fails - the drain's time up, the client gone, a connection that broke -
// leaves the answer to be written as it was, and the connection to close after it, the rest of the
// body unread. Only a body that ended lifts the drain's deadline (readFor); one that failed or ran
// past the limit keeps it for net/http's own reads after the answer.
func (w *drainingWriter) begin(status int) {
	if w.begun {
		return
	}
	w.begun = true
	body := w.body
	if body.ended || body.read > w.limit || (w.askedContinue && !body.touched) {
		return
	}
	lift := w.server.readFor(w.ResponseWriter)
	_, err := io.CopyN(io.Discard, body, w.limit-body.read+1)
	switch {
	case errors.Is(err, io.EOF):
		// The body ended inside the limit: the answer stands.
		lift()
		return
	case err != nil:
		w.ResponseWriter.Header().Set("Connection", "close")
		return
	case status == http.StatusUnauthorized:
		return
	}
	// The body runs past the limit: the answer is the limit's, which carries none of the headers
	// the layer that answered set, but those of the version it answers in (versionHeaders).
	header := w.ResponseWriter.Header()
	var kept [len(versionHeaders)][]string
	for index, name := range versionHeaders {
		kept[index] = header[name]
	}
	clear(header)
	for index, name := range versionHeaders {
		if kept[index] != nil {
			header[name] = kept[index]
		}
	}
	writeVersionedError(w.ResponseWriter, w.version, w.tooLarge.code, 0, w.tooLarge.message)
	w.replaced = true
}

func (w *drainingWriter) WriteHeader(status int) {
	w.begin(status)
	if !w.replaced {
		w.ResponseWriter.WriteHeader(status)
	}
}

// Write is the answer's body; a first Write without WriteHeader answers 200, as net/http's does.
func (w *drainingWriter) Write(p []byte) (int, error) {
	w.begin(http.StatusOK)
	if w.replaced {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// Flush flushes the answer once the body is drained, so a handler that flushes early cannot send
// the answer ahead of it.
func (w *drainingWriter) Flush() {
	w.begin(http.StatusOK)
	if !w.replaced {
		_ = http.NewResponseController(w.ResponseWriter).Flush()
	}
}

// Unwrap is the connection's own writer, for http.ResponseController.
func (w *drainingWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

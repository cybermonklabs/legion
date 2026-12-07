// packages/envoy/internal/cipher/proxy/epoch_write.go
// A write of a grant made at a Legion epoch, one call to a bound host whose method is not GET,
// HEAD or OPTIONS: its registration, which a raise of a later epoch on any broker process waits
// for and which refuses the write where a raise came first (registerEpochWrite); its cut, at a
// deadline on the proxy's own clock, and the renewal that moves that deadline on while the request
// is still being written (epochWrite); and the transport and body under which no byte of it leaves
// past that deadline (epochWriteTransport). serveBound decides when a call is such a write and
// hands it to each in turn.
package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/epochfence"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/clock"
)

// epochRenewEvery is how often a write of a grant of a Legion epoch renews its cut while its
// request is still being written (epochWrite.renew): every 3 s, so each renewal that commits
// keeps the cut 7 s or more ahead of the next.
const epochRenewEvery = 3 * time.Second

// epochWriteMethod reports whether a call of method is a write the fence registers: every method
// but GET, HEAD and OPTIONS.
func epochWriteMethod(method string) bool {
	return method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
}

// registerEpochWrite registers the write r is (requests.Machine.RegisterEpochWrite) where info's
// grant, the one the request is handled for, was made at a Legion epoch and r's method is not
// GET, HEAD or OPTIONS, and answers it; for every other call it registers nothing and answers nil.
// The registration is one short transaction on the broker's database, which a raise on any broker
// process reads, and it reads the fence of the grant's account FOR SHARE: an epoch below it is
// refused 409 STALE_EPOCH, and a registration that did not happen is refused as a grant read
// that did not happen (grantRefusal), 503; either sends nothing upstream and answers false. The
// local start, read before the registration, is what the write's cut runs from, so the cut comes
// before the cut_by the database stamps on its row.
func (s *Server) registerEpochWrite(w http.ResponseWriter, r *http.Request, info connInfo, chosen pair) (*epochWrite, bool) {
	if info.grant.Epoch == nil || !epochWriteMethod(r.Method) {
		return nil, true
	}
	start := s.clock.Now()
	ctx, end := s.grantReads(r.Context())
	defer end()
	registration, err := s.grants.RegisterEpochWrite(ctx, info.grant)
	var refusal *epochfence.Refusal
	switch {
	case errors.As(err, &refusal) && refusal.Code == epochfence.StaleEpoch:
		s.refuse(w, r, info.callFor(chosen), http.StatusConflict, codeStaleEpoch, refusal.Error())
		return nil, false
	case err != nil:
		status, code, why := s.grantRefusal(ctx, "epoch write", err)
		s.refuse(w, r, info.callFor(chosen), status, code, why)
		return nil, false
	}
	return &epochWrite{
		s: s, grant: info.grant, id: registration.ID, deadline: start.Add(epochfence.CutAfter), stopped: make(chan struct{}),
		why: &cutCall{http.StatusGatewayTimeout, codeEpochWriteCut, "this write of Legion epoch " + info.grant.Epoch.String() +
			" was cut at its deadline, " + strconv.Itoa(int(epochfence.CutAfter/time.Second)) + " s after its registration or its last renewal, before its service answered: it may have reached the service, so whether it took effect there is unknown"},
	}, true
}

// epochRenewFailed is the message of the line a renewal of a write's cut that did not happen logs
// at ERROR (epochWrite.renew), and epochWriteUnended that of the line a write's answer the broker
// could not record logs at ERROR (epochWrite.answer): such a row stays unanswered, and a raise
// waits for it until 10 s past its cut_by.
const (
	epochRenewFailed  = "airlock proxy: a write's cut could not be renewed"
	epochWriteUnended = "airlock proxy: a write's answer could not be recorded"
)

// epochWrite is one write of a grant made at a Legion epoch, from its registration
// (registerEpochWrite) to the end of its call: the deadline the proxy cuts it at, on its own clock,
// which starts 10 s past the local start of its registration; the cut, a timer at that deadline,
// which ends the call through the watcher's own end (serveBound's end) and answers it 504
// EPOCH_WRITE_CUT, Cipher-Proxy-Forwarded: unknown; and the renewal, which every 3 s while the
// request is still being written moves the row's cut_by and, where that committed, the deadline
// to its own local time and 10 s. After a raise no renewal of an older epoch commits, so the call
// is cut within 10 s of its last renewal, by its own clock, a process that was paused too. Its
// service's status line stops the cut and the renewal (answer), so the body of an answered write
// streams on for as long as the service sends it, and records the row answered; a cut and a
// transport error leave the row unanswered, which a raise waits for until 10 s past its cut_by.
// The cut's timer, its renewal and serveBound's goroutine reach it at once, so its state is held
// under one lock.
type epochWrite struct {
	s     *Server
	grant requests.AirlockConnection
	id    string
	// why is the cut's answer: 504 EPOCH_WRITE_CUT in its own words.
	why *cutCall
	// end is how the cut ends the call (serveBound's end), set before the cut is armed (begin).
	end func(*cutCall)
	// stopped is closed once the renewal is to stop: the request was written whole
	// (httptrace's WroteRequest), its status line arrived, it was cut, or its call ended.
	stopped  chan struct{}
	stopOnce sync.Once

	mu       sync.Mutex
	deadline time.Time
	timer    clock.Timer
	// answered is whether the service's status line reached the proxy (answer), cut whether the
	// write was cut (cutNow), and done whether serveBound has returned (finish).
	answered, cut, done bool
}

// begin arms the write's cut at its deadline, on the proxy's clock, and starts its renewal on
// ctx, the call's own context, which the call's end cancels; end is how the cut ends the call.
// Both the cut and the first renewal are armed before it returns, so before anything of the write
// goes upstream.
func (w *epochWrite) begin(ctx context.Context, end func(*cutCall)) {
	w.end = end
	w.mu.Lock()
	w.timer = w.s.clock.AfterFunc(w.deadline.Sub(w.s.clock.Now()), w.atDeadline)
	w.mu.Unlock()
	renewal := w.s.clock.NewTimer(epochRenewEvery)
	go w.renew(ctx, renewal)
}

// atDeadline is the cut's timer: it cuts the write unless its service answered, it was cut
// already or its call ended, and arms itself again where a renewal moved the deadline on while it
// fired.
func (w *epochWrite) atDeadline() {
	w.mu.Lock()
	if w.answered || w.cut || w.done {
		w.mu.Unlock()
		return
	}
	if w.s.clock.Now().Before(w.deadline) {
		w.timer.ResetAt(w.deadline)
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	w.cutNow()
}

// cutNow cuts the write, unless its service answered first or it was cut already, through the
// call's end, and answers the cut, which a transport returns as its error.
func (w *epochWrite) cutNow() *cutCall {
	w.mu.Lock()
	first := !w.answered && !w.cut && !w.done
	if first {
		w.cut = true
		w.timer.Stop()
	}
	w.mu.Unlock()
	if first {
		w.stopRenewal()
		w.end(w.why)
	}
	return w.why
}

// past reports whether the write is at or past its deadline, its service not having answered, by
// the time its deadline check reads: Options.BeforeEpochWrite's answer, where a test gives one,
// and the proxy's clock's otherwise.
func (w *epochWrite) past() bool {
	now := w.s.clock.Now()
	if w.s.beforeEpochWrite != nil {
		now = w.s.beforeEpochWrite()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.answered && !now.Before(w.deadline)
}

// renew renews the write's cut every epochRenewEvery on the proxy's clock, timer the first of
// them, until the renewal is stopped or ctx ends: each takes its local time, then has the broker
// move the row's cut_by while the fence still holds the write's epoch
// (requests.Machine.RenewEpochWrite), and only a renewal that committed moves the deadline, to
// that local time and 10 s. A renewal that did not happen moves nothing and is logged; the next
// one tries again.
func (w *epochWrite) renew(ctx context.Context, timer clock.Timer) {
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.stopped:
			return
		case <-timer.C():
		}
		select {
		case <-w.stopped:
			return
		default:
		}
		at := w.s.clock.Now()
		renewing, end := w.s.grantReads(ctx)
		moved, err := w.s.grants.RenewEpochWrite(renewing, w.id, w.grant)
		end()
		switch {
		case err != nil && ctx.Err() == nil:
			w.s.log.Error(epochRenewFailed, "grant", w.grant.GrantID, "epoch_write", w.id, "epoch", w.grant.Epoch.String(), "error", err)
		case moved:
			w.moveDeadline(at.Add(epochfence.CutAfter))
		}
		timer.Reset(epochRenewEvery)
	}
}

// moveDeadline moves the write's deadline on to to, and its cut with it, while it is neither
// answered, cut nor ended.
func (w *epochWrite) moveDeadline(to time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.answered || w.cut || w.done || !to.After(w.deadline) {
		return
	}
	w.deadline = to
	w.timer.ResetAt(to)
}

// stopRenewal stops the write's renewal, once.
func (w *epochWrite) stopRenewal() {
	w.stopOnce.Do(func() { close(w.stopped) })
}

// answer marks the write answered at its service's status line, before anything of the answer
// reaches the command: it stops the cut and the renewal, so the answer's body streams for as long
// as the service sends it, and records the row answered (requests.Machine.EndEpochWrite), which
// ends a raise's wait for it, under a bound of its own that the command's leaving does not end.
// An answer the broker could not record is logged, and its row ends 10 s past its cut_by. It
// answers false where the cut came first: the call is cut, and the answer must not be carried.
func (w *epochWrite) answer(ctx context.Context) bool {
	w.mu.Lock()
	if w.cut {
		w.mu.Unlock()
		return false
	}
	w.answered = true
	w.timer.Stop()
	w.mu.Unlock()
	w.stopRenewal()
	ending, end := w.s.grantReads(context.WithoutCancel(ctx))
	defer end()
	if err := w.s.grants.EndEpochWrite(ending, w.id); err != nil {
		w.s.log.Error(epochWriteUnended, "grant", w.grant.GrantID, "epoch_write", w.id, "epoch", w.grant.Epoch.String(), "error", err)
	}
	return true
}

// finish stops the write's cut and its renewal once serveBound returns, however the call ended. It
// writes nothing: a write cut or failed in its transport keeps its row unanswered.
func (w *epochWrite) finish() {
	w.mu.Lock()
	w.done = true
	w.timer.Stop()
	w.mu.Unlock()
	w.stopRenewal()
}

// epochWriteTransport is the bottom of serveBound's chain for a write of a grant made at a Legion
// epoch, just above the meter's transport to GitHub's API hosts: the last check before a byte of
// the write leaves the proxy, on the time the write's deadline is read by (epochWrite.past). A
// write past its deadline is cut and sends nothing, a process paused past it included; every read
// of its body is checked again, before it and after it, and one past the deadline fails, the bytes
// it read dropped, so nothing of a long upload goes after the deadline; and the request's last
// byte stops the write's renewal (httptrace's WroteRequest), after which its cut stays where the
// last renewal put it, GitHub's own window to answer.
type epochWriteTransport struct {
	base  http.RoundTripper
	write *epochWrite
}

func (t *epochWriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.write.past() {
		return nil, t.write.cutNow()
	}
	out := r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { t.write.stopRenewal() },
	}))
	if r.Body != nil && r.Body != http.NoBody {
		out.Body = &epochWriteBody{ReadCloser: r.Body, write: t.write}
	}
	return t.base.RoundTrip(out)
}

// epochWriteBody is a write's request body as its transport reads it (epochWriteTransport).
type epochWriteBody struct {
	io.ReadCloser
	write *epochWrite
}

func (b *epochWriteBody) Read(p []byte) (int, error) {
	if b.write.past() {
		return 0, b.write.cutNow()
	}
	n, err := b.ReadCloser.Read(p)
	if n > 0 && b.write.past() {
		return 0, b.write.cutNow()
	}
	return n, err
}

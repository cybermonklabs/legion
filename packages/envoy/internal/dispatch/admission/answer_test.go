package admission

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// expiredRequest is a request context whose own deadline has passed.
func expiredRequest(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := WithDeadline(context.Background(), time.Nanosecond)
	t.Cleanup(cancel)
	<-ctx.Done()
	return ctx
}

func cancelledRequest() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// heartbeatFailedUnderLoad is a cause the server cancels a request's context with where work of
// its own beside the request found the pool busy: a sentinel of the server's wrapping the busy
// pool's error, as a socket's heartbeat that could not resolve its caller again would carry it.
var heartbeatFailedUnderLoad = fmt.Errorf("%w: %w", errors.New("the connection's caller did not resolve again on its heartbeat"),
	fmt.Errorf("read the caller's session: %w", store.ErrPoolBusy))

// cancelledBy is a request context the server cancelled with cause, its client still there.
func cancelledBy(cause error) context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	return ctx
}

func assertRetryable(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status || !strings.Contains(w.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("status=%d body=%s, want %d %s", w.Code, w.Body.String(), status, code)
	}
	if got := w.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

func TestWriteUnservedTellsTheCausesApartInOrder(t *testing.T) {
	busy := fmt.Errorf("read issue: %w", fmt.Errorf("requests pool: %w: %w", store.ErrPoolBusy, context.DeadlineExceeded))
	commitCutOff := fmt.Errorf("commit the write: %w: %w", store.ErrCommitTimeout, context.DeadlineExceeded)
	commitLeft := fmt.Errorf("commit the write: %w: %w", store.ErrCommitTimeout, context.Canceled)
	statementUnknown := fmt.Errorf("revoke the token: %w", fmt.Errorf("requests pool: %w: %w",
		store.ErrStatementOutcomeUnknown, errors.New("timeout: read tcp: i/o timeout")))
	for _, test := range []struct {
		name   string
		ctx    context.Context
		err    error
		wrote  bool
		status int
		code   string // empty: nothing written
		ok     bool
	}{
		{"the read's deadline passed", expiredRequest(t), context.DeadlineExceeded, false, http.StatusServiceUnavailable, CodeRequestTimeout, true},
		{"the read's deadline passed, whatever the handler failed with", expiredRequest(t), busy, false, http.StatusServiceUnavailable, CodeRequestTimeout, true},
		// A request whose client went away is answered as its failure is: its client's leaving is
		// left to the caller, which answers it as any other failure, and any other failure is
		// that failure's.
		{"the client went away", cancelledRequest(), context.Canceled, true, 0, "", false},
		{"the pool was busy for a request whose client went away", cancelledRequest(), busy, true, http.StatusServiceUnavailable, apicode.DatabaseBusy.Name(), true},
		// A context the server cancelled is no client gone: a busy pool behind the cause is the
		// pool busy, and any other cause is left to the caller as an error that ended no
		// context is.
		{"the heartbeat found the pool busy", cancelledBy(heartbeatFailedUnderLoad), context.Canceled, false, http.StatusServiceUnavailable, apicode.DatabaseBusy.Name(), true},
		{"the server cancelled the context for another reason", cancelledBy(errors.New("schema revoked")), context.Canceled, false, 0, "", false},
		{"the pool was busy", context.Background(), busy, true, http.StatusServiceUnavailable, apicode.DatabaseBusy.Name(), true},
		// A commit the database never answered may have committed where the request wrote;
		// where it wrote nothing its transaction was read-only, so the commit committed
		// nothing and the request is refused as busy, with no unknown outcome to record.
		{"a write's commit was never answered", context.Background(), commitCutOff, true, http.StatusInternalServerError, apicode.CommitOutcomeUnknown.Name(), true},
		{"a read's commit was never answered", context.Background(), commitCutOff, false, http.StatusServiceUnavailable, apicode.DatabaseBusy.Name(), true},
		// The statement a pool ran outside a transaction turns on the one fact its caller
		// holds: a write's may have written, a read's commits nothing.
		{"a write's statement outside a transaction", context.Background(), statementUnknown, true, http.StatusInternalServerError, apicode.CommitOutcomeUnknown.Name(), true},
		{"a read's statement outside a transaction", context.Background(), statementUnknown, false, http.StatusServiceUnavailable, apicode.DatabaseBusy.Name(), true},
		// The 500 is written to a client that has left as well, which reads it where it only
		// half-closed its side, and the ERROR line records it whether or not the client's
		// leaving is what ended the commit.
		{"the client went away mid-commit", cancelledRequest(), commitCutOff, true, http.StatusInternalServerError, apicode.CommitOutcomeUnknown.Name(), true},
		{"the client's leaving ended the commit", cancelledRequest(), commitLeft, true, http.StatusInternalServerError, apicode.CommitOutcomeUnknown.Name(), true},
		{"another deadline ran out on a live request", context.Background(), fmt.Errorf("call: %w", context.DeadlineExceeded), true, 0, "", false},
		{"anything else", context.Background(), errors.New("boom"), true, 0, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			if ok := WriteUnserved(w, test.ctx, test.err, test.wrote); ok != test.ok {
				t.Fatalf("WriteUnserved = %v, want %v", ok, test.ok)
			}
			if test.code == "" {
				if w.Body.Len() != 0 || len(w.Header()) != 0 {
					t.Fatalf("wrote status=%d headers=%v body=%s, want nothing", w.Code, w.Header(), w.Body.String())
				}
				return
			}
			if test.code == apicode.CommitOutcomeUnknown.Name() {
				if w.Code != test.status || !strings.Contains(w.Body.String(), `"code":"`+test.code+`"`) {
					t.Fatalf("status=%d body=%s, want %d %s", w.Code, w.Body.String(), test.status, test.code)
				}
				if retry := w.Header().Get("Retry-After"); retry != "" {
					t.Fatalf("Retry-After = %q, want none: the call may have committed", retry)
				}
				return
			}
			assertRetryable(t, w, test.status, test.code)
		})
	}
}

// The call whose outcome nobody knows is named once: unknownOutcome describes it, and the ERROR
// line the operator reads and the body the client reads both carry that description, so the two
// can never name different calls. The pair is tested there and nowhere else.
func TestTheUnknownOutcomeIsNamedOnceForTheLogAndTheAnswer(t *testing.T) {
	for _, test := range []struct {
		name, describes string
		err             error
	}{
		{"a commit", "this write's commit", fmt.Errorf("commit the write: %w: %w", store.ErrCommitTimeout, context.DeadlineExceeded)},
		{"a statement outside a transaction", "a statement of this write", fmt.Errorf("revoke the token: %w", store.ErrStatementOutcomeUnknown)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := unknownOutcome(test.err); got != test.describes {
				t.Fatalf("unknownOutcome = %q, want %q", got, test.describes)
			}
			logged := &bytes.Buffer{}
			logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
			w := httptest.NewRecorder()
			if !WriteUnserved(w, context.Background(), test.err, true) {
				t.Fatal("WriteUnserved left the unknown outcome to its caller")
			}
			if !strings.Contains(logged.String(), test.describes) {
				t.Fatalf("the ERROR line is %s, want it naming %q", logged.String(), test.describes)
			}
			if !strings.Contains(w.Body.String(), test.describes) {
				t.Fatalf("the answer is %s, want it naming %q", w.Body.String(), test.describes)
			}
		})
	}
	if got := unknownOutcome(errors.New("boom")); got != "" {
		t.Fatalf("unknownOutcome of a plain failure = %q, want it empty", got)
	}
}

// A request whose client went away is answered as its failure is, by the caller, and its
// access-log line says so: 499, nginx's client-closed code, in place of the status the caller
// answers. WriteUnserved writes nothing for it and leaves it to the caller, so a client that only
// half-closed its side still reads the answer rather than an empty 200, as
// accesslog.ClosedByClient's rule is.
func TestARequestWhoseClientWentAwayIsLogged499AndLeftToItsCaller(t *testing.T) {
	logged := &bytes.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	response := httptest.NewRecorder()
	handler := accesslog.Handler("/api/v1/issues/{key}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if WriteUnserved(w, r.Context(), fmt.Errorf("patch issue: %w", context.Canceled), !Reads(r.Method)) {
			t.Error("WriteUnserved answered a request whose client went away, which is its caller's to answer")
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/TEST-1", nil).WithContext(cancelledRequest())
	handler.ServeHTTP(response, request)

	line := logged.String()
	if !strings.Contains(line, "msg=\""+accesslog.Message+"\"") || !strings.Contains(line, "status=499") {
		t.Fatalf("the access-log line of a request whose client went away:\n%s\nwant one carrying status=499", line)
	}
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("the client was sent %d, want the 500 its caller answered", response.Code)
	}
}

// A request whose context the server cancelled under it with a cause that wraps a busy pool's
// error is no client gone: its client is still there, so it is answered 503 DATABASE_BUSY with
// Retry-After and its access-log line carries that 503, never 499. A context its client cancelled
// is left to the caller and logged 499, as above.
func TestARequestTheServerCancelledOnABusyPoolIsAnswered503AndNot499(t *testing.T) {
	for _, test := range []struct {
		name     string
		ctx      context.Context
		answered bool
		status   string
	}{
		{"cancelled by the server on a busy pool", cancelledBy(heartbeatFailedUnderLoad), true, "status=503"},
		{"cancelled by its client", cancelledRequest(), false, "status=499"},
	} {
		t.Run(test.name, func(t *testing.T) {
			logged := &bytes.Buffer{}
			logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
			w := httptest.NewRecorder()
			handler := accesslog.Handler("/ws/live", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if answered := WriteUnserved(w, r.Context(), fmt.Errorf("resolve the caller: %w", context.Canceled), !Reads(r.Method)); answered != test.answered {
					t.Errorf("WriteUnserved = %v, want %v", answered, test.answered)
				}
			}))
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ws/live", nil).WithContext(test.ctx))
			if test.answered {
				assertRetryable(t, w, http.StatusServiceUnavailable, apicode.DatabaseBusy.Name())
			}
			if line := logged.String(); !strings.Contains(line, "msg=\""+accesslog.Message+"\"") || !strings.Contains(line, test.status) {
				t.Fatalf("the access-log line:\n%s\nwant one carrying %s", line, test.status)
			}
		})
	}
}

// The two apicode codes this package writes answer by one name at one status in both versions,
// so the body WriteUnserved writes, which names no version, is the answer /api/v1 and /api/v2
// both give.
func TestTheApicodeCodesThisPackageWritesAnswerAlikeInBothVersions(t *testing.T) {
	for _, code := range []apicode.Code{apicode.DatabaseBusy, apicode.CommitOutcomeUnknown} {
		if !code.InV1() || !code.InV2() || code.Name() != code.V1Name() || code.Status() != code.V1Status() {
			t.Errorf("%s answers differently in the two versions", code)
		}
	}
}

// A refusal is 429 Too Many Requests, not 503: nothing ran, the server is up, and the client is
// told to slow down and retry after Retry-After.
func TestWriteRefusedAnswersTooManyRequestsOverloaded(t *testing.T) {
	w := httptest.NewRecorder()
	WriteRefused(w, &Refusal{Class: Write, Reason: QueueFull})
	assertRetryable(t, w, http.StatusTooManyRequests, CodeOverloaded)
}

// A download's deadline bounds the work before its answer and stops there
// (WithDeadlineUntilAnswer): until stop its passing ends the context with ErrRequestDeadline, as
// WithDeadline's does and DeadlinePassed reads it; after stop nothing but the parent, or cancel,
// ends it, so the rest of the download moves at its reader's pace.
func TestADeadlineStoppedAtTheAnswerBoundsOnlyTheWorkBeforeIt(t *testing.T) {
	const timeout = 20 * time.Millisecond

	ran, cancelRan, stop := WithDeadlineUntilAnswer(context.Background(), timeout)
	defer cancelRan()
	<-ran.Done()
	if !DeadlinePassed(ran) {
		t.Fatalf("a read that never answered ended with cause %v, want %v", context.Cause(ran), ErrRequestDeadline)
	}
	stop() // the answer began after the deadline: the context stays ended.
	if !DeadlinePassed(ran) {
		t.Fatalf("stopping an ended read's deadline left cause %v, want %v", context.Cause(ran), ErrRequestDeadline)
	}

	answered, cancelAnswered, stopAnswered := WithDeadlineUntilAnswer(context.Background(), timeout)
	defer cancelAnswered()
	stopAnswered()
	time.Sleep(4 * timeout)
	if answered.Err() != nil {
		t.Fatalf("a download whose answer began ended %v within %v of its %v deadline, want it left running",
			context.Cause(answered), 4*timeout, timeout)
	}
	cancelAnswered()
	if !errors.Is(answered.Err(), context.Canceled) || DeadlinePassed(answered) {
		t.Fatalf("the cancelled read ended with %v (cause %v), want the plain cancellation of a request that is over",
			answered.Err(), context.Cause(answered))
	}
}

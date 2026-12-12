package brokercall

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pendingStep is one status reply: hold advances the broker call's elapsed time on the same
// fake as Grant, independently of the client's Sleep. A failure is an HTTP error, not a decision.
type pendingStep struct {
	state   string
	hold    time.Duration
	failure bool
}

type pendingBroker struct {
	server  *httptest.Server
	client  *Client
	signer  *KeySigner
	clock   *clocktest.Fake
	mu      sync.Mutex
	gets    []time.Time
	answers []string
	cancels int
	badWait bool
}

func newPendingBroker(t *testing.T, steps []pendingStep) *pendingBroker {
	t.Helper()
	b := &pendingBroker{clock: clocktest.New(time.Now())}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b.signer = &KeySigner{Key: key, EnrollmentID: "enrollment-pending"}
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, status int, value any) {
		b.mu.Lock()
		// A long id guards against truncating correlation data to limit a pending request.
		id := fmt.Sprintf("answer-%d-", len(b.answers)+1) + strings.Repeat("x", 512)
		b.answers = append(b.answers, id)
		b.mu.Unlock()
		w.Header().Set(AnswerIDHeader, id)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Error(err)
		}
	}
	mux.HandleFunc("POST /v1/requests", func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusCreated, RequestResult{RequestID: "request-pending", State: "pending"})
	})
	mux.HandleFunc("GET /v1/requests/request-pending", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		i := len(b.gets)
		b.gets = append(b.gets, b.clock.Now())
		b.badWait = b.badWait || r.URL.Query().Get("wait") != strconv.Itoa(record.MaxRequestWaitSeconds)
		b.mu.Unlock()
		if i >= len(steps) {
			write(w, http.StatusInternalServerError, map[string]string{"code": "UNEXPECTED_GET", "error": "no scripted status remains"})
			return
		}
		step := steps[i]
		if step.hold > 0 {
			b.clock.Advance(step.hold)
		}
		if step.failure {
			write(w, http.StatusServiceUnavailable, map[string]string{"code": "UNAVAILABLE", "error": "status unavailable"})
			return
		}
		status := RequestStatus{State: step.state}
		if step.state == "granted" {
			id := "grant-pending"
			status.GrantID = &id
		}
		write(w, http.StatusOK, status)
	})
	mux.HandleFunc("POST /v1/requests/request-pending/cancel", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.cancels++
		b.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/grants/grant-pending/values", func(w http.ResponseWriter, r *http.Request) {
		// A real TLS certificate and a named airlock placeholder form a usable release.
		// Raw values are deliberately absent: Grant correctly refuses those.
		certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b.server.TLS.Certificates[0].Certificate[0]})
		write(w, http.StatusOK, GrantValues{Airlock: &AirlockRelease{
			ProxyURL: b.server.URL, CACertificate: string(certificate), ProxyPassword: rand.Text(),
			Names: map[string]AirlockName{"PENDING_ENTRY": {Value: "placeholder-entry"}},
		}})
	})
	b.server = httptest.NewTLSServer(mux)
	t.Cleanup(b.server.Close)
	b.client = New(cipheraddr.New(b.server.URL), b.server.Client())
	b.client.grantClock = b.clock
	return b
}

type pendingResult struct {
	answer GrantAnswer
	err    error
}

func (b *pendingBroker) grant(ctx context.Context) <-chan pendingResult {
	done := make(chan pendingResult, 1)
	go func() {
		answer, err := b.client.Grant(ctx, b.signer, GrantAsk{Entry: "PENDING_ENTRY"})
		done <- pendingResult{answer, err}
	}()
	return done
}

func (b *pendingBroker) requireAnswers(t *testing.T, answer GrantAnswer) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if answer.RequestID != "request-pending" || !slices.Equal(answer.AnswerIDs, b.answers) {
		t.Fatal("Grant lost or truncated the request id or an answer id")
	}
	if b.badWait {
		t.Fatal("a status GET changed the broker's requested hold")
	}
}

func TestGrantPacesOnlyEarlyPendingAnswers(t *testing.T) {
	t.Parallel()
	full := time.Duration(record.MaxRequestWaitSeconds) * time.Second
	for _, row := range []struct {
		name           string
		steps          []pendingStep
		waits          []time.Duration
		gets           []time.Duration
		denied, failed bool
	}{
		{
			name: "early pending doubles to the CLI cap",
			steps: []pendingStep{
				{state: "pending"}, {state: "pending"}, {state: "pending"},
				{state: "pending"}, {state: "pending"}, {state: "granted"},
			},
			waits: []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second},
			gets:  []time.Duration{0, 2 * time.Second, 6 * time.Second, 14 * time.Second, 24 * time.Second, 34 * time.Second},
		},
		{
			name:  "terminal grant is immediate",
			steps: []pendingStep{{state: "granted"}},
			gets:  []time.Duration{0},
		},
		{
			name:  "full held pending adds no sleep",
			steps: []pendingStep{{state: "pending", hold: full}, {state: "granted"}},
			gets:  []time.Duration{0, full},
		},
		{
			name:   "terminal refusal is immediate",
			steps:  []pendingStep{{state: "denied"}},
			gets:   []time.Duration{0},
			denied: true,
		},
		{
			name:   "status error is not retried",
			steps:  []pendingStep{{failure: true}},
			gets:   []time.Duration{0},
			failed: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := newPendingBroker(t, row.steps)
			start := b.clock.Now()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			done := b.grant(ctx)
			t.Cleanup(cancel)
			for _, wait := range row.waits {
				b.clock.AwaitArmedAt(t, "the next pending backoff", b.clock.Now().Add(wait))
				b.clock.Advance(wait)
			}
			result := testwait.Receive(t, "the broker's terminal answer", done)
			var denied *DeniedError
			var failed *APIError
			switch {
			case row.denied:
				if !errors.As(result.err, &denied) {
					t.Fatalf("the denial answered %v", result.err)
				}
			case row.failed:
				if !errors.As(result.err, &failed) {
					t.Fatalf("the status failure answered %v", result.err)
				}
			default:
				if result.err != nil {
					t.Fatal(result.err)
				}
				if _, err := AirlockTransport(result.answer.Release, "PENDING_ENTRY"); err != nil {
					t.Fatalf("the served release is not usable: %v", err)
				}
			}
			b.requireAnswers(t, result.answer)
			b.mu.Lock()
			gets := slices.Clone(b.gets)
			cancels := b.cancels
			b.mu.Unlock()
			var schedule []time.Duration
			for _, at := range gets {
				schedule = append(schedule, at.Sub(start))
			}
			if !slices.Equal(schedule, row.gets) {
				t.Errorf("GETs arrived at %v, want %v", schedule, row.gets)
			}
			if n := b.clock.Arms(); n != len(row.waits) {
				t.Errorf("the client armed %d sleeps, want %d only for early pending replies", n, len(row.waits))
			}
			if cancels != 0 {
				t.Errorf("a terminal answer cancelled the request %d times", cancels)
			}
		})
	}
}

func TestGrantCancellationDuringPendingBackoffCancelsOnce(t *testing.T) {
	t.Parallel()
	b := newPendingBroker(t, []pendingStep{{state: "pending"}})
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := b.grant(ctx)
	t.Cleanup(cancel)
	b.clock.AwaitArmedAt(t, "the first pending backoff", b.clock.Now().Add(2*time.Second))
	cancel()
	result := testwait.Receive(t, "cancellation without advancing the backoff clock", done)
	if !errors.Is(result.err, context.Canceled) || result.answer.State != "pending" {
		t.Fatalf("cancellation answered state %s, %v", result.answer.State, result.err)
	}
	b.requireAnswers(t, result.answer)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.gets) != 1 || b.cancels != 1 {
		t.Fatalf("cancellation made %d status GETs and %d cancel POSTs, want one each", len(b.gets), b.cancels)
	}
}

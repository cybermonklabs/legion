package githubrate

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

const (
	ReceiptSchema   = "github-native-cost-receipt/v1"
	ManifestSchema  = "github-native-cost-manifest/v1"
	ReceiptMsg      = "github_native_cost_receipt"
	RESTRequests    = "rest_requests"
	GraphQLPoints   = "graphql_primary_points"
	ReceiptInterval = time.Minute
)

// ProcessIdentity names an immutable execution, not a host that can restart.
// Revision is the deployed source revision; an unstamped, dirty build names none.
type ProcessIdentity struct {
	Program  string `json:"program"`
	Process  string `json:"process"`
	Instance string `json:"instance"`
	Revision string `json:"revision"`
}

// NativeIdentity fills the host and source revision for the supplied program.
// A stamped revision wins over Go's clean-checkout build information.
// NewReceiptStream generates a random Instance when it is empty.
func NativeIdentity(program, revision string) ProcessIdentity {
	host, _ := os.Hostname()
	if revision == "" {
		if info, ok := debug.ReadBuildInfo(); ok {
			var modified string
			for _, setting := range info.Settings {
				switch setting.Key {
				case "vcs.revision":
					revision = setting.Value
				case "vcs.modified":
					modified = setting.Value
				}
			}
			if modified != "false" {
				revision = ""
			}
		}
	}
	return ProcessIdentity{Program: program, Process: host, Revision: revision}
}

// Receipt is one record of a process's ordered native-cost stream.
// At on attempt is request start, on answer is response-header arrival, and on
// price is the later price-record time. No URL, token, query or response is kept.
// Full field and pairing rules are in native-cost.md beside this file.
type Receipt struct {
	Schema string `json:"schema"`
	ProcessIdentity
	Sequence     uint64    `json:"sequence"`
	Kind         string    `json:"kind"`
	At           time.Time `json:"at"`
	Attempt      uint64    `json:"attempt,omitempty"`
	Caller       string    `json:"caller,omitempty"`
	Installation string    `json:"installation,omitempty"`
	Credential   string    `json:"credential,omitempty"`
	API          string    `json:"api,omitempty"`
	Status       int       `json:"status,omitempty"`
	Resource     string    `json:"resource,omitempty"`
	Amount       *int64    `json:"amount,omitempty"`
	Outcome      string    `json:"outcome,omitempty"`
	Open         *int64    `json:"open,omitempty"`
}

// ReceiptStream emits synchronously, retaining only a sequence and open count,
// never a history. A lost write consumes its sequence, making the loss visible.
// Open must precede every client's first send; Close comes at shutdown, and an
// attempt through the counter after it is refused.
type ReceiptStream struct {
	mu       sync.Mutex
	identity ProcessIdentity
	log      *slog.Logger
	now      func() time.Time
	sequence uint64
	open     int64
	closed   bool
}

func NewReceiptStream(identity ProcessIdentity, log *slog.Logger, now func() time.Time) *ReceiptStream {
	if identity.Instance == "" {
		identity.Instance = rand.Text()
	}
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	s := &ReceiptStream{identity: identity, log: log, now: now}
	s.emit(Receipt{Kind: "open", Open: &s.open})
	return s
}

// emit runs under mu (or before publication in NewReceiptStream).
func (s *ReceiptStream) emit(r Receipt) {
	s.sequence++
	r.Schema, r.ProcessIdentity, r.Sequence = ReceiptSchema, s.identity, s.sequence
	if r.At.IsZero() {
		r.At = s.now()
	}
	r.At = r.At.UTC()
	record := slog.NewRecord(r.At, slog.LevelInfo, ReceiptMsg, 0)
	storage := [18]slog.Attr{
		slog.String("schema", r.Schema), slog.String("program", r.Program),
		slog.String("process", r.Process), slog.String("instance", r.Instance), slog.String("revision", r.Revision),
		slog.Uint64("sequence", r.Sequence), slog.String("kind", r.Kind), slog.Time("at", r.At),
	}
	attrs := storage[:8]
	if r.Attempt != 0 {
		attrs = append(attrs, slog.Uint64("attempt", r.Attempt))
	}
	for _, field := range []struct{ key, value string }{
		{"caller", r.Caller}, {"installation", r.Installation}, {"credential", r.Credential},
		{"api", r.API}, {"resource", r.Resource}, {"outcome", r.Outcome},
	} {
		if field.value != "" {
			attrs = append(attrs, slog.String(field.key, field.value))
		}
	}
	if r.Status != 0 {
		attrs = append(attrs, slog.Int("status", r.Status))
	}
	if r.Amount != nil {
		attrs = append(attrs, slog.Int64("amount", *r.Amount))
	}
	if r.Open != nil {
		attrs = append(attrs, slog.Int64("open", *r.Open))
	}
	record.AddAttrs(attrs...)
	// Handle bypasses level filtering: receipts are evidence, not debug output.
	// A failed write still advances sequence, so a later checkpoint cannot hide it.
	_ = s.log.Handler().Handle(context.Background(), record)
}

func (s *ReceiptStream) Checkpoint() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.emit(Receipt{Kind: "checkpoint", Open: &s.open})
	}
}

// Run supplies closing coverage even to a zero-request sender. It does not close
// on context cancellation: callers may still be draining requests at that point.
func (s *ReceiptStream) Run(ctx context.Context) {
	ticker := time.NewTicker(ReceiptInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Checkpoint()
		}
	}
}

func (s *ReceiptStream) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.emit(Receipt{Kind: "close", Open: &s.open})
		s.closed = true
	}
}

// SetReceiptStream is a boot-time operation before any clients send. The legacy
// rate-reading accumulator stays independent of the native receipt stream.
func (c *Counter) SetReceiptStream(stream *ReceiptStream) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.receipts = stream
}

func (c *Counter) ReceiptStream() *ReceiptStream {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.receipts
}

// RegisterApp marks an App JWT without retaining the credential. App calls do
// not spend an installation budget, unlike an unrecognized installation token.
func (c *Counter) RegisterApp(token string) { c.registerCredential(token, "app") }

// RegisterUser marks a person's user access token without retaining it. Its calls spend that
// person's GitHub budget, never an installation's. GitHub keeps such a token valid past
// tokenLife, so a client registers it before each call it makes with it.
func (c *Counter) RegisterUser(token string) { c.registerCredential(token, "user") }

func (c *Counter) registerCredential(token, credential string) {
	if c == nil || token == "" {
		return
	}
	hash := sha256.Sum256([]byte(token))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.register(hash, registration{at: c.now(), credential: credential})
}

type nativeAttempt struct {
	stream  *ReceiptStream
	id      uint64
	api     string
	timeout bool
}

var errReceiptStreamClosed = errors.New("GitHub native receipt stream is closed")

func (c *Counter) beginNative(req *http.Request) (*nativeAttempt, error) {
	s := c.ReceiptStream()
	if s == nil {
		return nil, nil
	}
	credential, installation := "none", ""
	if token, ok := bearer(req.Header.Get("Authorization")); ok {
		hash := sha256.Sum256([]byte(token))
		c.mu.Lock()
		held, registered := c.tokens[hash]
		live := registered && c.now().Sub(held.at) <= tokenLife
		switch {
		case live && held.credential != "":
			credential = held.credential
		case live:
			credential, installation = "installation", held.installation
		default:
			credential = "unknown"
		}
		c.mu.Unlock()
	}
	api := "rest"
	if isGraphQLRequest(req) {
		api = "graphql"
	}
	caller := CallerOf(req.Context())
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errReceiptStreamClosed
	}
	id := s.sequence + 1
	s.open++
	s.emit(Receipt{Kind: "attempt", Attempt: id, Caller: caller,
		Installation: installation, Credential: credential, API: api})
	return &nativeAttempt{stream: s, id: id, api: api}, nil
}

func (a *nativeAttempt) answered(req *http.Request, response *http.Response, err error) {
	if a == nil {
		return
	}
	arrived := a.stream.now()
	a.recordAnswer(arrived, response, err)
	if response != nil && a.api == "graphql" {
		if capture, _ := req.Context().Value(graphQLReceiptKey{}).(*graphQLReceipt); capture != nil {
			capture.accept(a)
		} else {
			a.price(nil)
		}
	}
}

func (a *nativeAttempt) recordAnswer(arrived time.Time, response *http.Response, err error) {
	s := a.stream
	s.mu.Lock()
	defer s.mu.Unlock()
	if response == nil {
		outcome := "transport"
		var timeout net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
			outcome = "timeout"
		} else if errors.Is(err, context.Canceled) {
			outcome = "canceled"
		}
		s.open--
		s.emit(Receipt{Kind: "unanswered", At: arrived, Attempt: a.id, Outcome: outcome})
		return
	}
	a.timeout = response.StatusCode == http.StatusRequestTimeout || response.StatusCode == http.StatusGatewayTimeout
	r := Receipt{Kind: "answer", At: arrived, Attempt: a.id, Status: response.StatusCode, Resource: response.Header.Get("X-RateLimit-Resource")}
	if a.api == "rest" {
		// These are REST request units, not a claim about charged REST points.
		// A response proves one request even when GitHub charges it no quota.
		amount := int64(1)
		r.Amount = &amount
		s.open--
	}
	s.emit(r)
}

func (a *nativeAttempt) price(body []byte) {
	s := a.stream
	cost, priced, timeout := graphQLCharge(body)
	r := Receipt{Kind: "price", Attempt: a.id, Outcome: "unpriced"}
	if priced {
		r.Outcome, r.Amount = "priced", &cost
	}
	if a.timeout || timeout {
		// A received cost is retained, but it does not bound GitHub's extra
		// timeout penalty or the time of its later deduction.
		r.Outcome = "timeout"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open--
	s.emit(r)
}

// GraphQLCost reads an explicitly received integer, including zero. Missing,
// null, fractional and negative prices are not a zero-cost answer.
func GraphQLCost(body []byte) (int64, bool) {
	cost, priced, _ := graphQLCharge(body)
	return cost, priced
}

func graphQLCharge(body []byte) (int64, bool, bool) {
	var answer struct {
		Data struct {
			RateLimit struct {
				Cost *int64 `json:"cost"`
			} `json:"rateLimit"`
		} `json:"data"`
		Errors []struct{ Type, Message string } `json:"errors"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return 0, false, false
	}
	timeout := false
	for _, failure := range answer.Errors {
		message := strings.ToLower(failure.Message)
		timeout = timeout || failure.Type == "TIMEOUT" || strings.Contains(message, "timed out") ||
			strings.Contains(message, "timeout") || strings.Contains(message, "couldn't respond to your request in time")
	}
	if answer.Data.RateLimit.Cost == nil || *answer.Data.RateLimit.Cost < 0 {
		return 0, false, timeout
	}
	return *answer.Data.RateLimit.Cost, true, timeout
}

type graphQLReceiptKey struct{}
type graphQLReceipt struct {
	mu            sync.Mutex
	pending       *nativeAttempt
	bufferedQuota bool
	quota         graphQLQuotaAnswer
}

func (p *graphQLReceipt) accept(a *nativeAttempt) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending != nil {
		// A redirect's answer has no price in the final body's evidence.
		p.pending.price(nil)
	}
	p.pending = a
}

func ignoreGraphQLBody([]byte) {}

// GraphQLReceipt pairs an already-read body with the native attempt and retains any HTTP
// refusal. A caller that classifies the provider's GraphQL envelope uses GraphQLReceiptWithQuota.
func (c *Counter) GraphQLReceipt(ctx context.Context) (context.Context, func([]byte)) {
	ctx, p, _ := c.captureGraphQL(ctx, false)
	if p == nil {
		return ctx, ignoreGraphQLBody
	}
	return ctx, p.finishUnclassified
}

func ignoreGraphQLAnswer([]byte, LimitKind) {}

// GraphQLReceiptWithQuota returns the completion hook and whether quota needs the provider's
// explicit refusal class. Finish even if reading the answer failed, before pacing or returning.
func (c *Counter) GraphQLReceiptWithQuota(ctx context.Context) (context.Context, func([]byte, LimitKind), bool) {
	ctx, p, observe := c.captureGraphQL(ctx, false)
	if p == nil {
		return ctx, ignoreGraphQLAnswer, false
	}
	return ctx, p.finishClassified, observe
}

func (c *Counter) captureGraphQL(ctx context.Context, bufferedQuota bool) (context.Context, *graphQLReceipt, bool) {
	if c == nil {
		return ctx, nil, false
	}
	observe := c.quota.Load() != nil
	if !observe && c.ReceiptStream() == nil {
		return ctx, nil, false
	}
	p := &graphQLReceipt{bufferedQuota: bufferedQuota}
	return context.WithValue(ctx, graphQLReceiptKey{}, p), p, observe
}

func (p *graphQLReceipt) finishUnclassified(body []byte) {
	p.finishClassified(body, NoLimit)
}

func (p *graphQLReceipt) finishClassified(body []byte, kind LimitKind) {
	p.finishPrice(body).finishClassified(kind)
}

func (p *graphQLReceipt) finishBuffered(body []byte, complete bool) {
	p.finishPrice(body).finishBuffered(body, complete)
}

func (p *graphQLReceipt) finishPrice(body []byte) graphQLQuotaAnswer {
	p.mu.Lock()
	quota := p.quota
	p.quota = graphQLQuotaAnswer{}
	if p.pending != nil {
		p.pending.price(body)
		p.pending = nil
	}
	p.mu.Unlock()
	return quota
}

func ignoreBufferedGraphQLAnswer([]byte, bool) {}

// GraphQLBufferedReceipt lets a caller that does not classify GraphQL pass along its existing
// body read. Finish even on read errors, and mark complete only after reading the full body.
func (t countingTransport) GraphQLBufferedReceipt(ctx context.Context) (context.Context, func([]byte, bool)) {
	ctx, p, _ := t.counter.captureGraphQL(ctx, true)
	if p == nil {
		return ctx, ignoreBufferedGraphQLAnswer
	}
	return ctx, p.finishBuffered
}

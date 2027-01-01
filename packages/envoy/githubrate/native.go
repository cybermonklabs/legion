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
	ReceiptMsg      = "github_native_cost_receipt"
	RESTRequests    = "rest_requests"
	GraphQLPoints   = "graphql_primary_points"
	ReceiptInterval = time.Minute
)

type ProcessIdentity struct {
	Program  string `json:"program"`
	Process  string `json:"process"`
	Instance string `json:"instance"`
	Revision string `json:"revision"`
}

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

type ReceiptStream struct {
	mu       sync.Mutex
	identity ProcessIdentity
	log      *slog.Logger
	now      func() time.Time
	sequence uint64
	open     int64
	closed   bool
}

// NewReceiptStream writes each receipt as a record of log.
// The log handler that writes a record adds its own envelope: logging.NewCloudHandler, which Dispatch writes receipts through, adds time, severity and message, and slog's JSON handler, which the daemon writes them through, adds time, level and msg.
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

func (s *ReceiptStream) emit(r Receipt) {
	if s.closed {
		return
	}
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
	_ = s.log.Handler().Handle(context.Background(), record)
}

func (s *ReceiptStream) Checkpoint() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emit(Receipt{Kind: "checkpoint", Open: &s.open})
}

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
	s.emit(Receipt{Kind: "close", Open: &s.open})
	s.closed = true
}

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

func (c *Counter) RegisterApp(token string) { c.registerCredential(token, "app") }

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

// UnansweredOutcome names how a request that got no answer ended, as its unanswered receipt names
// it: timeout where its deadline passed or the network timed out, canceled where its caller
// stopped it, and transport for any other failure. A process that counts a call another process
// sent replays this outcome (cmd/dispatch counts the listener's webhook redelivery sweep so).
func UnansweredOutcome(err error) string {
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	return "transport"
}

func (a *nativeAttempt) recordAnswer(arrived time.Time, response *http.Response, err error) {
	s := a.stream
	s.mu.Lock()
	defer s.mu.Unlock()
	if response == nil {
		s.open--
		s.emit(Receipt{Kind: "unanswered", At: arrived, Attempt: a.id, Outcome: UnansweredOutcome(err)})
		return
	}
	a.timeout = response.StatusCode == http.StatusRequestTimeout || response.StatusCode == http.StatusGatewayTimeout
	r := Receipt{Kind: "answer", At: arrived, Attempt: a.id, Status: response.StatusCode, Resource: response.Header.Get("X-RateLimit-Resource")}
	if a.api == "rest" {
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
		r.Outcome = "timeout"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open--
	s.emit(r)
}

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
		p.pending.price(nil)
	}
	p.pending = a
}

func ignoreGraphQLBody([]byte) {}

func (c *Counter) GraphQLReceipt(ctx context.Context) (context.Context, func([]byte)) {
	ctx, p := c.captureGraphQL(ctx, false)
	if p == nil {
		return ctx, ignoreGraphQLBody
	}
	return ctx, p.finishUnclassified
}

func ignoreBufferedGraphQLAnswer([]byte, bool) {}

func (c *Counter) GraphQLBufferedReceipt(ctx context.Context) (context.Context, func([]byte, bool)) {
	ctx, p := c.captureGraphQL(ctx, true)
	if p == nil {
		return ctx, ignoreBufferedGraphQLAnswer
	}
	return ctx, p.finishBuffered
}

func (c *Counter) captureGraphQL(ctx context.Context, bufferedQuota bool) (context.Context, *graphQLReceipt) {
	if c == nil {
		return ctx, nil
	}
	bufferedQuota = bufferedQuota && c.quota.Load() != nil
	if !bufferedQuota && c.ReceiptStream() == nil {
		return ctx, nil
	}
	p := &graphQLReceipt{bufferedQuota: bufferedQuota}
	return context.WithValue(ctx, graphQLReceiptKey{}, p), p
}

func (p *graphQLReceipt) finishUnclassified(body []byte) {
	p.finishBuffered(body, false)
}

func (p *graphQLReceipt) finishBuffered(body []byte, complete bool) {
	p.mu.Lock()
	quota := p.quota
	p.quota = graphQLQuotaAnswer{}
	if p.pending != nil {
		p.pending.price(body)
		p.pending = nil
	}
	p.mu.Unlock()
	quota.finishBuffered(body, complete)
}

func (t countingTransport) GraphQLBufferedReceipt(ctx context.Context) (context.Context, func([]byte, bool)) {
	return t.counter.GraphQLBufferedReceipt(ctx)
}

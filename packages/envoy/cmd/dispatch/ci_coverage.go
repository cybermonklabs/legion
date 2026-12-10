package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

// The coverage view's bounds (R11 of the hand-over): a replica under DISPATCH_CI_LOOPS=intake
// asks the intake processor which repositories it covers at least every coverageAskEvery, and
// takes a repository as covered until coverageLasts, by its own monotonic clock, after the newest
// of its asks that an answer names it covered in. An answer to an ask older than coverageLasts
// counts nothing.
const (
	coverageAskEvery = 15 * time.Second
	coverageLasts    = 2 * time.Minute
	// coverageAnswerWindow is how soon after an ask's receipt the processor's lease holder answers
	// it, which the replica's first fallback pass and verify pass wait out after the first ask.
	coverageAnswerWindow = time.Second
)

// coverageAnswer is the processor's answer to one ask: the repositories it covers at the moment
// it answers, and those whose coverage it ended in the 2 minutes before, each owner/repository.
type coverageAnswer struct {
	Covered []string `json:"covered"`
	Ended   []string `json:"ended"`
}

// coverageAsk is one ask the view sent: when, by the view's clock, and what the answers to it
// named so far.
type coverageAsk struct {
	at      time.Time
	covered map[string]bool
	ended   map[string]bool
}

// coverageView is a replica's view of the repositories the intake processor covers, which
// cireconcile's pass and verify loop take (cireconcile.Reconciler.Covered). It rests on no store
// read at all: only on answers to asks it sent itself, each timed by its own clock before it was
// published, so no clock of another process, no late answer and no NATS leader that has not
// stepped down makes coverage last more than coverageLasts past the processor's last covering
// answer.
//
// Each ask is a core NATS publish on askSubject, which no stream captures, whose reply subject is
// replyPrefix.<nonce>, a nonce of 128 random bits for each ask. The view subscribes replyPrefix.>
// once and collects every answer each ask's window brings, never nats.go's single-response
// request: two processes that each think they hold the reconcile lease both answer, and an answer
// that names a repository covered counts whatever the other says. An answer on a nonce the view
// did not send, or to an ask older than coverageLasts, counts nothing.
//
// A repository is covered while the newest ask whose answers name it covered is younger than
// coverageLasts, unless the answers to a later ask name it ended and none of that ask's answers
// names it covered. A replica that has had no covering answer covers nothing.
type coverageView struct {
	// conn is the replica's current NATS connection (bus.Client.Connection), read at each ask, so
	// an ask after a reconnect goes out on the connection the client holds then.
	conn        func() *nats.Conn
	askSubject  string
	replyPrefix string
	clock       clock.Clock
	logger      *slog.Logger

	mu   sync.Mutex
	asks map[string]*coverageAsk
	// subscribed is the connection the reply subscription is on, and sub that subscription.
	subscribed *nats.Conn
	sub        *nats.Subscription
}

// newCoverageView is the view of a replica whose asks go on askSubject and whose answers come on
// replyPrefix's subjects, through conn's connection, timed by clk (clock.Real() where nil).
func newCoverageView(conn func() *nats.Conn, askSubject, replyPrefix string, clk clock.Clock, logger *slog.Logger) *coverageView {
	if clk == nil {
		clk = clock.Real()
	}
	return &coverageView{conn: conn, askSubject: askSubject, replyPrefix: replyPrefix, clock: clk, logger: logger, asks: map[string]*coverageAsk{}}
}

// Covered reports whether the processor covers repository, owner/name in any case. A nil view,
// which a replica with no machine id to name its replies by holds, covers nothing.
func (v *coverageView) Covered(repository string) bool {
	if v == nil {
		return false
	}
	repository = strings.ToLower(repository)
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.clock.Now()
	var covering, ending time.Time
	for _, ask := range v.asks {
		if now.Sub(ask.at) >= coverageLasts {
			continue
		}
		switch {
		case ask.covered[repository]:
			if ask.at.After(covering) {
				covering = ask.at
			}
		case ask.ended[repository]:
			if ask.at.After(ending) {
				ending = ask.at
			}
		}
	}
	return !covering.IsZero() && !ending.After(covering)
}

// Run asks every coverageAskEvery until ctx ends, the first ask at once.
func (v *coverageView) Run(ctx context.Context) {
	defer v.unsubscribe()
	for {
		v.Ask()
		select {
		case <-ctx.Done():
			return
		case <-v.clock.After(coverageAskEvery):
		}
	}
}

// Ask sends one ask: it notes the view's own time, then publishes on askSubject with a reply
// subject of a fresh nonce, and forgets each ask older than coverageLasts. An ask it cannot send
// is logged at WARN, and coverage lapses as it would with no answer.
func (v *coverageView) Ask() {
	conn := v.conn()
	if conn == nil {
		return
	}
	if err := v.subscribe(conn); err != nil {
		v.logger.Warn("dispatch: the coverage view could not subscribe its reply subjects; it takes no repository as covered until it can", "subject", v.replyPrefix+".>", "error", err)
		return
	}
	nonce, err := coverageNonce()
	if err != nil {
		v.logger.Warn("dispatch: the coverage view drew no nonce for an ask", "error", err)
		return
	}
	v.mu.Lock()
	now := v.clock.Now()
	for key, ask := range v.asks {
		if now.Sub(ask.at) >= coverageLasts {
			delete(v.asks, key)
		}
	}
	v.asks[nonce] = &coverageAsk{at: now, covered: map[string]bool{}, ended: map[string]bool{}}
	v.mu.Unlock()
	if err := conn.PublishRequest(v.askSubject, v.replyPrefix+"."+nonce, nil); err != nil {
		v.logger.Warn("dispatch: the coverage view could not send an ask", "subject", v.askSubject, "error", err)
	}
}

// subscribe subscribes replyPrefix.> on conn, where the view holds no subscription on conn yet.
func (v *coverageView) subscribe(conn *nats.Conn) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.subscribed == conn && v.sub != nil && v.sub.IsValid() {
		return nil
	}
	if v.sub != nil {
		_ = v.sub.Unsubscribe()
	}
	sub, err := conn.Subscribe(v.replyPrefix+".>", v.answered)
	if err != nil {
		v.sub, v.subscribed = nil, nil
		return err
	}
	v.sub, v.subscribed = sub, conn
	return conn.Flush()
}

// unsubscribe ends the reply subscription.
func (v *coverageView) unsubscribe() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.sub != nil {
		_ = v.sub.Unsubscribe()
		v.sub, v.subscribed = nil, nil
	}
}

// answered takes one answer: it counts only an answer on the nonce of an ask the view sent that
// is younger than coverageLasts, and adds what it names to that ask.
func (v *coverageView) answered(msg *nats.Msg) {
	nonce, ok := strings.CutPrefix(msg.Subject, v.replyPrefix+".")
	if !ok {
		return
	}
	var answer coverageAnswer
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		v.logger.Warn("dispatch: the coverage view read an answer it could not decode; it counts nothing of it", "error", err)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	ask, sent := v.asks[nonce]
	if !sent || v.clock.Now().Sub(ask.at) >= coverageLasts {
		return
	}
	for _, repository := range answer.Covered {
		ask.covered[strings.ToLower(repository)] = true
	}
	for _, repository := range answer.Ended {
		ask.ended[strings.ToLower(repository)] = true
	}
}

// coverageNonce is 128 random bits, hex: one subject token.
func coverageNonce() (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(nonce[:]), nil
}

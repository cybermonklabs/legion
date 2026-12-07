// revocation_model_test.go holds R7 of INFRA-7125 (c-revocation-model): revocation.qnt, a bounded
// Quint simulation of the revocation bound, run through modelreplay's pinned Quint and replayed
// against the actual verifier. It is bounded simulation over fixed seeds and bounds, not
// exhaustive verification: it checks every state of the traces the runs export, and nothing it
// did not sample.
package ciphertoken_test

//ci:reads packages/envoy/internal/ciphertoken/revocation.qnt TestTheRevocationModelHoldsItsBound and TestAModelCountingFromTheAnswerBreaksTheBound pass it to Quint to generate ITF traces

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"testing"
	"time"

	"authelia.com/provider/oauth2/handler/rfc9449"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/modelreplay"
)

const (
	// revocationModel is the model's file, which RunOptions.Main names from the repository root.
	revocationModel = "packages/envoy/internal/ciphertoken/revocation.qnt"
	// modelBound is BOUND in revocation.qnt: the most seconds after the revocation's commit at
	// which a holder may admit the revoked token.
	modelBound = 10
	// revocationModelToken is the one token every replayed verifier is presented.
	revocationModelToken = "a-token-the-model-revokes"
	// The values of revocation.qnt's rule: count from the send (FROM_SEND) or from the answer's
	// arrival (FROM_ANSWER).
	countFromSend   = "send"
	countFromAnswer = "answer"
)

// modelVerifiers are the model's holders that are a ciphertoken.Verifier, Dispatch's and the Envoy
// listener's, by their names in revocation.qnt, in the order each second replays them. Its batch
// renewer is cmd/cipherd's test's renewer, and the airlock's request is the broker's proxy; the
// replay holds both to the bound and replays neither.
var modelVerifiers = []string{"dispatch", "listener"}

// The fixed bounds of the two runs. Samples equals Traces, and revocation.qnt's step is enabled in
// every state, so every sample runs the whole Steps and the exported traces are every execution
// the run sampled (requireEveryExecution).
var (
	// holdsBound runs the model of the holders as built.
	holdsBound = modelreplay.RunOptions{Main: revocationModel, Module: "revocation", Seed: "0x7125", Traces: 24, Samples: 24, Steps: 40}
	// breaksBound runs the mutant that counts from the answer, with twice the traces: about one
	// trace in five reaches a late admission.
	breaksBound = modelreplay.RunOptions{Main: revocationModel, Module: "countFromAnswer", Seed: "0x7125", Traces: 48, Samples: 48, Steps: 40}
)

// TestTheRevocationModelHoldsItsBound (R7): every state of every trace of the model of the holders
// as built keeps the bound, checked here on the state itself: no holder admits the revoked token
// more than 10 s after the revocation's commit, the airlock admits no request of the revoked grant
// after it, and an introspection sent after the commit is answered not live. Each state's seconds
// of Dispatch's and the listener's verifier are replayed against an actual ciphertoken.Verifier,
// whose elapsed clock is the holder's clock (SetElapsed): the stub broker answers as the model's
// broker does in that second, and the transport holds each answer until the second it arrives in
// the model. The verifier's decisions must be the model's: a request admitted at an answer's
// arrival or from the cache, refused not live or ran out, and an introspection sent exactly where
// the model sends one. The traces must keep an answer that was on its way across the commit and
// admit a request on it after the commit, and must commit a revocation after the reconciler
// stopped, so the bound is checked where it is tightest and where no sweep helps.
//
// Control: count validity from the answer's arrival in ciphertoken's known, and the verifier keeps
// an answer past the second the model sends again, so the replay fails naming the second.
func TestTheRevocationModelHoldsItsBound(t *testing.T) {
	t.Parallel()
	opts := holdsBound
	t.Logf("Quint replay module=%s seed=%s, traces=%d, samples=%d, steps=%d", opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	traces := modelreplay.Quint(t).Run(t, opts)
	requireEveryExecution(t, traces, opts)
	var seen replayCoverage
	for _, trace := range traces {
		if !t.Run(trace.Name, func(t *testing.T) {
			r := newModelReplay(t, countFromSend, modelVerifiers...)
			modelreplay.Replay(t, trace, func(state modelreplay.State) error {
				s, err := readModelState(state)
				if err != nil {
					return err
				}
				if err := s.withinBound(); err != nil {
					return err
				}
				seen.note(s)
				return r.next(s)
			})
		}) {
			return
		}
	}
	seen.require(t)
}

// TestAModelCountingFromTheAnswerBreaksTheBound (R7): the mutant whose holders count an answer's
// validity from its arrival breaks the bound in a trace of its run. The test requires a concrete
// witness, a state in which Dispatch's or the listener's verifier admits the revoked token more
// than 10 s after the commit, and fails when no trace holds one: a run that finds no late
// admission proves nothing, whatever the simulator's exit code. The witness's trace is then
// replayed for its holder against the actual verifier. The two must first disagree where the
// mutant admits from its cache an answer past its send plus its validity, at or before the
// witness, and the actual verifier must refuse the request the mutant admitted late.
//
// Control: have revocation.qnt's commit drop every answer on its way, and no answer written
// before the commit arrives after it, so no trace admits late and the test fails for want of a
// witness.
func TestAModelCountingFromTheAnswerBreaksTheBound(t *testing.T) {
	t.Parallel()
	opts := breaksBound
	t.Logf("Quint replay module=%s seed=%s, traces=%d, samples=%d, steps=%d", opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	traces := modelreplay.Quint(t).Run(t, opts)
	requireEveryExecution(t, traces, opts)
	w, found := firstLateAdmission(t, traces)
	if !found {
		t.Fatalf("none of the %d traces of %s admits the revoked token at a verifier more than %d s after the commit; the mutant that counts from the answer must break the bound, and a run that finds no late admission proves nothing", len(traces), opts.Module, modelBound)
	}
	h := w.state.holders[w.holder]
	t.Logf("witness %s, state %d: the %s verifier admits the revoked token at second %d, %d s after the commit at second %d, on the answer sent at second %d (clock %d) and kept until clock %d; the reconciler running: %t",
		w.trace.Name, w.index, w.holder, w.state.now, w.state.now-w.state.revokedAt, w.state.revokedAt, h.flight.sentAt, h.flight.sentClock, h.deadline, w.state.reconcilerRunning)
	checkWitness(t, w)
}

// requireEveryExecution holds a run to what makes its traces every execution it sampled: as many
// traces as samples, each running the whole Steps. revocation.qnt's step is enabled in every
// state, so no sample ends early and Quint's choice of traces has no shorter one to leave out.
func requireEveryExecution(t *testing.T, traces []modelreplay.Trace, opts modelreplay.RunOptions) {
	t.Helper()
	if opts.Samples != opts.Traces {
		t.Fatalf("the run samples %d executions and exports %d traces; want as many of each, so every sampled execution is replayed", opts.Samples, opts.Traces)
	}
	if len(traces) != opts.Traces {
		t.Fatalf("read %d traces, want %d", len(traces), opts.Traces)
	}
	for _, trace := range traces {
		if len(trace.States) != opts.Steps+1 {
			t.Fatalf("%s has %d states, want %d: the initial state and one for each of the %d steps", trace.Name, len(trace.States), opts.Steps+1, opts.Steps)
		}
	}
}

// modelFlight is a Flight of revocation.qnt.
type modelFlight struct {
	sentClock, sentAt   int64
	active              bool
	validFor, arrivesAt int64
}

// modelHolder is a Holder of revocation.qnt.
type modelHolder struct {
	clock                          int64
	flying                         bool
	flight                         modelFlight
	held                           bool
	deadline                       int64
	sent, arrived, accepted, swept bool
}

// modelState is one state of revocation.qnt.
type modelState struct {
	index                                         int
	initial                                       bool
	now, revokedAt                                int64
	grantLive, airlockAccepted, reconcilerRunning bool
	rule                                          string
	holders                                       map[string]modelHolder
}

// brokerLive is whether the model's broker answers an introspection sent in this second live: the
// holders send before the second's commit, so until the second after the commit.
func (s modelState) brokerLive() bool { return s.revokedAt < 0 || s.revokedAt >= s.now }

// withinBound is revocation.qnt's invariant, checked here on the state itself: no holder admits the
// revoked token more than modelBound seconds after the commit, and the airlock admits no request
// of the revoked grant after it. That airlock half holds by construction of the model's step, as
// revocation.qnt's grantLate says, so no trace can fail it; cmd/cipherd's live
// TestARevocationStopsEveryHolderWithinTenSeconds is the evidence for the airlock.
func (s modelState) withinBound() error {
	afterCommit := s.revokedAt >= 0 && s.now > s.revokedAt
	for name, h := range s.holders {
		if afterCommit && h.accepted && s.now-s.revokedAt > modelBound {
			return fmt.Errorf("the %s holder admitted the revoked token at second %d, %d s after the commit at second %d; want %d s at most", name, s.now, s.now-s.revokedAt, s.revokedAt, modelBound)
		}
	}
	if afterCommit && s.airlockAccepted {
		return fmt.Errorf("the airlock admitted a request of the revoked grant at second %d, after the commit at second %d; want its next request refused", s.now, s.revokedAt)
	}
	return nil
}

// itf reads the decoded values of one state, keeping the first that is not of the shape
// revocation.qnt writes.
type itf struct{ err error }

func (r *itf) fail(name string, value modelreplay.Value) {
	if r.err == nil {
		r.err = fmt.Errorf("%s is %v (%T), which is not the shape revocation.qnt writes", name, value, value)
	}
}

func (r *itf) integer(name string, value modelreplay.Value) int64 {
	n, ok := value.(*big.Int)
	if !ok || !n.IsInt64() {
		r.fail(name, value)
		return 0
	}
	return n.Int64()
}

func (r *itf) flag(name string, value modelreplay.Value) bool {
	b, ok := value.(bool)
	if !ok {
		r.fail(name, value)
	}
	return b
}

func (r *itf) text(name string, value modelreplay.Value) string {
	s, ok := value.(string)
	if !ok {
		r.fail(name, value)
	}
	return s
}

func (r *itf) record(name string, value modelreplay.Value) modelreplay.Record {
	record, ok := value.(modelreplay.Record)
	if !ok {
		r.fail(name, value)
	}
	return record
}

// readModelState decodes state.
func readModelState(state modelreplay.State) (modelState, error) {
	var r itf
	s := modelState{
		index:             state.Index,
		initial:           state.Action == "init",
		now:               r.integer("now", state.Vars["now"]),
		revokedAt:         r.integer("revokedAt", state.Vars["revokedAt"]),
		grantLive:         r.flag("grantLive", state.Vars["grantLive"]),
		airlockAccepted:   r.flag("airlockAccepted", state.Vars["airlockAccepted"]),
		reconcilerRunning: r.flag("reconcilerRunning", state.Vars["reconcilerRunning"]),
		rule:              r.text("rule", state.Vars["rule"]),
		holders:           map[string]modelHolder{},
	}
	if s.initial != (state.Index == 0) {
		return modelState{}, fmt.Errorf("state %d was taken by %q; want init at the first state alone", state.Index, state.Action)
	}
	entries, ok := state.Vars["holders"].(modelreplay.Map)
	if !ok {
		r.fail("holders", state.Vars["holders"])
	}
	for _, entry := range entries {
		name := r.text("a holder's name", entry.Key)
		h := r.record("the "+name+" holder", entry.Value)
		f := r.record("the "+name+" holder's flight", h["flight"])
		s.holders[name] = modelHolder{
			clock:  r.integer(name+".clock", h["clock"]),
			flying: r.flag(name+".flying", h["flying"]),
			flight: modelFlight{
				sentClock: r.integer(name+".flight.sentClock", f["sentClock"]),
				sentAt:    r.integer(name+".flight.sentAt", f["sentAt"]),
				active:    r.flag(name+".flight.active", f["active"]),
				validFor:  r.integer(name+".flight.validFor", f["validFor"]),
				arrivesAt: r.integer(name+".flight.arrivesAt", f["arrivesAt"]),
			},
			held:     r.flag(name+".held", h["held"]),
			deadline: r.integer(name+".deadline", h["deadline"]),
			sent:     r.flag(name+".sent", h["sent"]),
			arrived:  r.flag(name+".arrived", h["arrived"]),
			accepted: r.flag(name+".accepted", h["accepted"]),
			swept:    r.flag(name+".swept", h["swept"]),
		}
	}
	if r.err != nil {
		return modelState{}, r.err
	}
	for _, name := range append([]string{"batch"}, modelVerifiers...) {
		if _, ok := s.holders[name]; !ok {
			return modelState{}, fmt.Errorf("the state names no %s holder: %v", name, state.Vars["holders"])
		}
	}
	return s, nil
}

// replayCoverage is what the traces of the model as built reached. The test requires the cases
// the bound is about: an answer on its way across the commit, kept and admitting a request after
// it, and a commit after the reconciler stopped.
type replayCoverage struct {
	retained, stoppedFirst bool
	// latest is the most seconds after its commit at which a holder admitted the revoked token.
	latest int64
	// sweeps is how many kept answers the reconciler evicted.
	sweeps int
}

func (c *replayCoverage) note(s modelState) {
	afterCommit := s.revokedAt >= 0 && s.now > s.revokedAt
	for _, h := range s.holders {
		if afterCommit && h.arrived && h.flight.active && h.flight.sentAt <= s.revokedAt && h.held {
			c.retained = true
		}
		if afterCommit && h.accepted {
			c.latest = max(c.latest, s.now-s.revokedAt)
		}
		if h.swept {
			c.sweeps++
		}
	}
	if s.revokedAt == s.now && !s.reconcilerRunning {
		c.stoppedFirst = true
	}
}

func (c replayCoverage) require(t *testing.T) {
	t.Helper()
	t.Logf("the latest admission of the revoked token came %d s after its commit; the reconciler evicted %d kept answers", c.latest, c.sweeps)
	if !c.retained {
		t.Error("no trace kept a live answer that was on its way across the commit; want the bound checked where an answer written before the commit arrives after it")
	}
	if !c.stoppedFirst {
		t.Error("no trace committed the revocation after the reconciler stopped; want the bound checked with no sweep")
	}
}

// modelReplay is one trace's replay: an actual verifier for each replayed model holder, on one stub
// broker, and the state before the one being replayed.
type modelReplay struct {
	rule      string
	verifiers map[string]*verifierReplay
	names     []string
	prev      modelState
}

func newModelReplay(t *testing.T, rule string, names ...string) *modelReplay {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	broker := ciphertokentest.NewStubBroker(t)
	jkt := newSigner(t).jkt
	r := &modelReplay{rule: rule, verifiers: map[string]*verifierReplay{}, names: names}
	for _, name := range names {
		r.verifiers[name] = newVerifierReplay(t, ctx, name, broker, jkt)
	}
	return r
}

// next replays state s: the initial state, which revokes nothing, or one second, which each
// replayed holder's verifier must decide as the model does. It answers a *modelDisagreement where
// a verifier decided otherwise.
func (r *modelReplay) next(s modelState) error {
	if s.rule != r.rule {
		return fmt.Errorf("the state's holders count from the %s; want the %s", s.rule, r.rule)
	}
	if s.initial {
		if s.now != 0 || s.revokedAt != -1 || !s.grantLive || !s.reconcilerRunning {
			return fmt.Errorf("the initial state is now=%d revokedAt=%d grantLive=%t reconcilerRunning=%t; want the first second, nothing revoked, the grant live and the reconciler running", s.now, s.revokedAt, s.grantLive, s.reconcilerRunning)
		}
		r.prev = s
		return nil
	}
	if s.now != r.prev.now+1 {
		return fmt.Errorf("the state is second %d after second %d; want one second a step", s.now, r.prev.now)
	}
	for name, h := range s.holders {
		if h.sent && h.flight.active != s.brokerLive() {
			return fmt.Errorf("the %s holder's introspection sent at second %d was answered live %t; want live %t, the primary as it stood before the second's commit", name, s.now, h.flight.active, s.brokerLive())
		}
	}
	for _, name := range r.names {
		if err := r.verifiers[name].second(r.prev.holders[name], s.holders[name], s); err != nil {
			return err
		}
	}
	r.prev = s
	return nil
}

// verifierReplay drives one actual ciphertoken.Verifier through the seconds of one model verifier:
// its elapsed clock is the holder's clock (ciphertoken.SetElapsed), the stub broker answers as the
// model's broker does in each second, and its transport holds each answer until the second the
// model's answer arrives.
type verifierReplay struct {
	t         *testing.T
	ctx       context.Context
	name      string
	broker    *ciphertokentest.StubBroker
	jkt       string
	account   string
	clock     *monotonic
	transport *modelFlights
	verifier  *ciphertoken.Verifier
	// waiting is the result of the request waiting on its introspection's answer, nil while none
	// waits.
	waiting <-chan error
}

func newVerifierReplay(t *testing.T, ctx context.Context, name string, broker *ciphertokentest.StubBroker, jkt string) *verifierReplay {
	t.Helper()
	inner := &http.Transport{}
	t.Cleanup(inner.CloseIdleConnections)
	v := &verifierReplay{
		t: t, ctx: ctx, name: name, broker: broker, jkt: jkt, account: accountTokenFile(t, accountToken), clock: &monotonic{},
		transport: &modelFlights{inner: inner, answered: make(chan struct{}, 1), release: make(chan struct{}, 1)},
	}
	v.verifier = v.newVerifier()
	return v
}

// newVerifier builds the holder's verifier on its clock and its transport. A reconciler's sweep
// has no production counterpart, so the replay stands in for one by building the verifier again,
// which drops the one answer it keeps: the holder presents one token, and the model sweeps only
// while no request of the holder waits on an answer.
func (v *verifierReplay) newVerifier() *ciphertoken.Verifier {
	v.t.Helper()
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: v.broker.Server.URL,
		Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", v.account),
		Origins:   []string{dispatchOrigin},
		Replay:    noProofs{},
		Address:   sourceAddress,
		HTTP:      &http.Client{Transport: v.transport},
	})
	if err != nil {
		v.t.Fatalf("ciphertoken.New: %v", err)
	}
	ciphertoken.SetElapsed(verifier, v.clock.elapsed)
	return verifier
}

// noProofs is the replay store of a verifier that checks no proof: LiveUntil, which the replay
// calls, records none.
type noProofs struct{ rfc9449.DPoPReplayStorage }

// modelFlights is a replayed verifier's transport to the stub broker. It holds each answer the
// broker wrote, telling the replay through answered, until the replay lets it go on through
// release, at the second the model's answer arrives.
type modelFlights struct {
	inner    *http.Transport
	answered chan struct{}
	release  chan struct{}
}

func (m *modelFlights) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := m.inner.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	select {
	case m.answered <- struct{}{}:
	case <-r.Context().Done():
		_ = response.Body.Close()
		return nil, r.Context().Err()
	}
	select {
	case <-m.release:
		return response, nil
	case <-r.Context().Done():
		_ = response.Body.Close()
		return nil, r.Context().Err()
	}
}

// answerIn is the broker's answer to an introspection sent in second s: live for validFor seconds
// until the second after the commit, and not live after it.
func (v *verifierReplay) answerIn(s modelState, validFor int64) ciphertoken.Introspection {
	if !s.brokerLive() {
		return ciphertoken.Introspection{}
	}
	return answerFor(v.jkt, validFor)
}

// ask has the verifier decide one request presenting the token, on a goroutine of its own, with the
// broker answering answer, and answers the channel its error comes back on.
func (v *verifierReplay) ask(answer ciphertoken.Introspection) <-chan error {
	v.broker.Says(revocationModelToken, answer)
	result := make(chan error, 1)
	verifier := v.verifier
	go func() {
		_, _, err := verifier.LiveUntil(v.ctx, presented(revocationModelToken))
		result <- err
	}()
	return result
}

// await waits for the request on result to come back or for an introspection of the verifier to
// reach the broker, whichever comes first, and gives up where every testwait wait does.
func (v *verifierReplay) await(result <-chan error) (introspected bool, err error) {
	v.t.Helper()
	var expired <-chan time.Time
	if end, bounded := testwait.GiveUpAt(v.t); bounded {
		timer := time.NewTimer(time.Until(end))
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case err := <-result:
		return false, err
	case <-v.transport.answered:
		return true, nil
	case <-expired:
		v.t.Fatalf("the %s verifier: gave up waiting for its request to come back or its introspection to reach the broker, 30s before the test binary's deadline", v.name)
		return false, nil
	}
}

// modelDisagreement is a second in which the actual verifier decided otherwise than the model.
// pastSend says the model admitted from its cache an answer whose send plus validity had passed,
// where the actual verifier sent an introspection.
type modelDisagreement struct {
	second   int64
	pastSend bool
	text     string
}

func (d *modelDisagreement) Error() string { return d.text }

func (v *verifierReplay) disagree(s modelState, pastSend bool, format string, args ...any) error {
	return &modelDisagreement{second: s.now, pastSend: pastSend, text: fmt.Sprintf("the %s verifier at second %d: ", v.name, s.now) + fmt.Sprintf(format, args...)}
}

// second replays one second of the holder, whose state was prev before it and is want after it,
// in model state s. In order: the holder's clock moves, its answer on its way may arrive and decide
// the request waiting on it, the reconciler may sweep its kept answer, and it makes this second's
// request unless one waits.
func (v *verifierReplay) second(prev, want modelHolder, s modelState) error {
	v.t.Helper()
	if want.clock < prev.clock {
		return fmt.Errorf("the %s holder's clock went back from %d to %d at second %d", v.name, prev.clock, want.clock, s.now)
	}
	v.clock.advance(time.Duration(want.clock-prev.clock) * time.Second)
	if prev.flying && !want.flying && !want.arrived {
		return fmt.Errorf("the %s holder's answer sent at second %d left its way at second %d without arriving; the model must keep every answer on its way until it arrives", v.name, prev.flight.sentAt, s.now)
	}
	if want.arrived {
		if v.waiting == nil {
			return v.disagree(s, false, "the model's answer arrived, but no request of the actual verifier waits on one")
		}
		v.transport.release <- struct{}{}
		introspected, err := v.await(v.waiting)
		v.waiting = nil
		switch {
		case introspected:
			return v.disagree(s, false, "the actual verifier sent another introspection where its request waited on one")
		case want.accepted && err != nil:
			return v.disagree(s, false, "the model admitted the waiting request on the answer sent at clock %d, before its deadline %d at clock %d, but the actual verifier refused it: %v", prev.flight.sentClock, want.deadline, want.clock, err)
		case !want.accepted && err == nil:
			return v.disagree(s, false, "the model refused the waiting request at clock %d, but the actual verifier admitted it", want.clock)
		case !want.accepted && prev.flight.active && !unavailable(err):
			return v.disagree(s, false, "the model's live answer ran out on its way, but the actual verifier answered %v, want the broker unavailable", err)
		case !want.accepted && !prev.flight.active && !errors.Is(err, ciphertoken.ErrNotActive):
			return v.disagree(s, false, "the model's answer was not live, but the actual verifier answered %v, want ErrNotActive", err)
		}
	}
	if want.swept {
		if v.waiting != nil {
			return fmt.Errorf("the %s holder's kept answer was swept while a request waited on an introspection", v.name)
		}
		v.verifier = v.newVerifier()
	}
	switch {
	case want.sent:
		v.waiting = v.ask(v.answerIn(s, want.flight.validFor))
		if introspected, err := v.await(v.waiting); !introspected {
			v.waiting = nil
			return v.disagree(s, false, "the model's request found no answer before its deadline at clock %d and sent an introspection, but the actual verifier answered %v without one", want.clock, err)
		}
	case want.accepted && !want.arrived:
		result := v.ask(v.answerIn(s, prev.flight.validFor))
		introspected, err := v.await(result)
		if introspected {
			v.waiting = result
			return v.disagree(s, want.clock >= prev.flight.sentClock+prev.flight.validFor,
				"the model admitted the request from its cache at clock %d, before its kept deadline %d, but the actual verifier kept no answer and sent an introspection; the answer was sent at clock %d and holds %d s",
				want.clock, want.deadline, prev.flight.sentClock, prev.flight.validFor)
		}
		if err != nil {
			return v.disagree(s, false, "the model admitted the request from its cache at clock %d, before its deadline %d, but the actual verifier refused it: %v", want.clock, want.deadline, err)
		}
	}
	return nil
}

// lateAdmission is a witness of the mutant: a state in which a model verifier admits the revoked
// token more than modelBound seconds after the commit.
type lateAdmission struct {
	trace  modelreplay.Trace
	index  int
	holder string
	state  modelState
}

// firstLateAdmission is the first witness in traces' order, if any.
func firstLateAdmission(t *testing.T, traces []modelreplay.Trace) (lateAdmission, bool) {
	t.Helper()
	for _, trace := range traces {
		for i, state := range trace.States {
			s, err := readModelState(state)
			if err != nil {
				t.Fatalf("%s, state %d: %v", trace.Name, state.Index, err)
			}
			if s.rule != countFromAnswer {
				t.Fatalf("%s, state %d: the holders count from the %s; want the answer, the mutant's rule", trace.Name, state.Index, s.rule)
			}
			if s.revokedAt < 0 || s.now-s.revokedAt <= modelBound {
				continue
			}
			for _, name := range modelVerifiers {
				if s.holders[name].accepted {
					return lateAdmission{trace: trace, index: i, holder: name, state: s}, true
				}
			}
		}
	}
	return lateAdmission{}, false
}

// checkWitness replays the witness's trace for its holder against the actual verifier, up to the
// late admission. They must first disagree where the mutant admits from its cache an answer past
// its send plus its validity, and the actual verifier must refuse the request the mutant admitted
// late, the broker answering the revoked token not live.
func checkWitness(t *testing.T, w lateAdmission) {
	t.Helper()
	r := newModelReplay(t, countFromAnswer, w.holder)
	v := r.verifiers[w.holder]
	for _, state := range w.trace.States[:w.index+1] {
		s, err := readModelState(state)
		if err != nil {
			t.Fatalf("%s, state %d: %v", w.trace.Name, state.Index, err)
		}
		err = r.next(s)
		if err == nil {
			continue
		}
		var d *modelDisagreement
		if !errors.As(err, &d) || !d.pastSend {
			t.Fatalf("the actual verifier first disagreed with the mutant otherwise than by refusing an answer past its send plus its validity: %v", err)
		}
		t.Logf("the actual verifier stops where the mutant goes on: %v", err)
		v.transport.release <- struct{}{}
		_, refused := v.await(v.waiting)
		v.waiting = nil
		if d.second < w.state.now {
			late := w.state.holders[w.holder].clock - s.holders[w.holder].clock
			v.clock.advance(time.Duration(late) * time.Second)
			result := v.ask(v.answerIn(w.state, 0))
			var introspected bool
			if introspected, refused = v.await(result); introspected {
				v.transport.release <- struct{}{}
				_, refused = v.await(result)
			}
		}
		if refused == nil {
			t.Fatalf("the actual verifier admitted the request the mutant admitted late, at second %d", w.state.now)
		}
		if !errors.Is(refused, ciphertoken.ErrNotActive) {
			t.Fatalf("the actual verifier answered the request the mutant admitted late, at second %d, with %v; want ErrNotActive, the broker's answer after the commit", w.state.now, refused)
		}
		t.Logf("at second %d the mutant admits the revoked token, and the actual verifier refuses it: %v", w.state.now, refused)
		return
	}
	t.Fatalf("the actual verifier agreed with the mutant up to its late admission at second %d", w.state.now)
}

// Package githubrateevents publishes a program's GitHub API use on Envoy's notification stream:
// every minute, one github_rate message for each scope in the program's set (an installation, an
// App's own key, and the program's none scope), or parts of at most MaxStoredBytes each where one
// would take more (Envelopes), quiet minutes included, carrying the scope's live rate windows, the
// calls since its last message by caller kind, rate resource and status class,
// and the holds the program set since then. It makes no call to GitHub: the windows and the calls
// are the program's githubrate.Counter's, from GitHub's own answers.
//
// Dispatch and each Legion daemon build one Pass each; the daemon is a Go module of its own, so the
// package sits outside internal/.
package githubrateevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// The programs that publish github_rate messages, each its envelopes' source.
const (
	ProgramDispatch = "dispatch"
	ProgramDaemon   = "legion-daemon"
)

// Stream is the stream every github_rate message is stored on: Envoy's notification stream
// (bus.Stream, which this package does not import, so the Legion daemon does not link the bus
// client for its name), which carries notifications.envoy.github_rate.>
// (contracts.GithubRateTopicPrefix).
const Stream = "ENVOY_NOTIFICATIONS"

// Interval is how often a Pass publishes: each scope's message at each whole minute.
const Interval = time.Minute

// Identity is the process a Pass publishes for: its program, its deployment (the Kubernetes
// Deployment it runs in, or a daemon's box), the Legion project it serves (empty for Dispatch), the
// process (the pod or host name with its pid) and when the process started. With
// a scope and a seq it makes each message's id (MessageID), so a process restarted under the same
// name and pid never repeats one.
type Identity struct {
	Program, Deployment, Project, Process string
	StartedAt                             time.Time
}

// NewIdentity is program's identity for project (empty for Dispatch), started at started, on this
// host: its process githubrate.ProcessName, <host>/<pid>, the name a rate-limit hold's set_by
// gives it too, and its deployment from the host's name (PodDeployment).
func NewIdentity(program, project string, started time.Time) Identity {
	process := githubrate.ProcessName()
	host, _, _ := strings.Cut(process, "/")
	return Identity{Program: program, Deployment: PodDeployment(host), Project: project, Process: process, StartedAt: started}
}

// PodDeployment is the Kubernetes Deployment a pod named pod belongs to: the name less the
// ReplicaSet's and the pod's generated suffixes, <deployment>-<template hash>-<5 characters>; a
// name of no such form is its own deployment, as a host outside Kubernetes is.
func PodDeployment(pod string) string {
	parts := strings.Split(pod, "-")
	if len(parts) < 3 {
		return pod
	}
	hash, suffix := parts[len(parts)-2], parts[len(parts)-1]
	if len(suffix) != 5 || len(hash) < 5 || len(hash) > 10 || !lowerAlnum(hash) || !lowerAlnum(suffix) {
		return pod
	}
	return strings.Join(parts[:len(parts)-2], "-")
}

func lowerAlnum(s string) bool {
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// Scope is one scope of a process's set: an installation of an App (its id, its App's and the
// account it is installed on), an App's own key, or the process's none scope, named by the program.
type Scope struct {
	Kind           githubrate.ScopeKind
	ID             string
	AppID          int64
	InstallationID int64
	Account        string
}

// InstallationScope is the scope of installation, of App app, installed on account.
func InstallationScope(app, installation int64, account string) Scope {
	return Scope{Kind: githubrate.ScopeInstallation, ID: strconv.FormatInt(installation, 10), AppID: app, InstallationID: installation, Account: account}
}

// AppScope is the scope of App app's own key.
func AppScope(app int64) Scope {
	return Scope{Kind: githubrate.ScopeApp, ID: strconv.FormatInt(app, 10), AppID: app}
}

// NoneScope is program's none scope: its calls under no installation and no App, the calls with a
// person's token among them, and its holds on users.
func NoneScope(program string) Scope {
	return Scope{Kind: githubrate.ScopeNone, ID: program}
}

// key is the scope's key in a githubrate.Accumulator, the key its Counter counts its calls under.
func (s Scope) key() string {
	switch s.Kind {
	case githubrate.ScopeInstallation:
		return s.ID
	case githubrate.ScopeApp:
		return githubrate.AppKey(s.ID)
	}
	return githubrate.None
}

// Payload is one github_rate message. Every time is UTC, so encoding/json writes each as RFC 3339
// with Z; previous_read_at is null on a scope's first message and leaving is always written; part
// and parts are written on each part of a minute sent in parts alone.
type Payload struct {
	ScopeKind        githubrate.ScopeKind     `json:"scope_kind"`
	ScopeID          string                   `json:"scope_id"`
	AppID            *int64                   `json:"app_id"`
	InstallationID   *int64                   `json:"installation_id"`
	Account          string                   `json:"account"`
	Deployment       string                   `json:"deployment"`
	Project          string                   `json:"project"`
	Program          string                   `json:"program"`
	Process          string                   `json:"process"`
	ProcessStartedAt time.Time                `json:"process_started_at"`
	Seq              int64                    `json:"seq"`
	ReadAt           time.Time                `json:"read_at"`
	PreviousReadAt   *time.Time               `json:"previous_read_at"`
	Leaving          bool                     `json:"leaving"`
	Part             int                      `json:"part,omitempty"`
	Parts            int                      `json:"parts,omitempty"`
	Windows          []githubrate.Window      `json:"windows"`
	Callers          []githubrate.CallerCalls `json:"callers"`
	HoldsSet         []githubrate.Hold        `json:"holds_set"`
}

// MessageID is the id of scope's message seq from identity's process:
// github-rate.<program>.<deployment>.<process>.<started, Unix ns>.<scope kind>.<scope id>.<seq>.
// It is the message's Nats-Msg-Id, source_event_id and dedupe key.
func MessageID(identity Identity, scope Scope, seq int64) string {
	return "github-rate." + identity.Program + "." + identity.Deployment + "." + identity.Process + "." +
		strconv.FormatInt(identity.StartedAt.UnixNano(), 10) + "." + string(scope.Kind) + "." + scope.ID + "." + strconv.FormatInt(seq, 10)
}

// Publish sends one github_rate envelope on its topic under its message id (SourceEventID) to the
// notification stream (Stream) and returns once the stream has stored it, or with why it has not.
// A Pass sends an envelope it answered an error for again, unchanged, at its next pass, so the
// stream's duplicate window keeps one copy of an envelope it stored before the error.
type Publish func(ctx context.Context, envelope listenerwire.Envelope) error

// JetStreamPublish is a Publish over js: each envelope published on its topic with its message id
// as Nats-Msg-Id, expecting Stream, for a process that publishes on a NATS connection of its own
// (the Legion daemon), whose grant needs only the publish of notifications.envoy.github_rate.> and
// the acknowledgement on _INBOX.>.
func JetStreamPublish(js jetstream.JetStream) Publish {
	return func(ctx context.Context, envelope listenerwire.Envelope) error {
		data, err := json.Marshal(envelope)
		if err != nil {
			return err
		}
		_, err = js.Publish(ctx, envelope.Topic, data, jetstream.WithMsgID(envelope.SourceEventID), jetstream.WithExpectStream(Stream))
		return err
	}
}

// ClickHouseDurable is ClickHouse's durable of the notification stream (bus.ClickHouseDurable,
// which this package does not import, so the Legion daemon does not link the bus client for its
// name): the one reader of the github_rate lane.
const ClickHouseDurable = "clickhouse-notifications"

// Ready answers nil when a github_rate message published now would reach its reader, and why not
// otherwise. A Pass publishes nothing while it answers an error (Config.Ready).
type Ready func(ctx context.Context) error

// ErrNotRead is the answer of DurableReads while ClickHouse's durable does not read the github_rate
// lane: no consumer of its name, or one none of whose filters covers
// notifications.envoy.github_rate.>.
var ErrNotRead = errors.New("ClickHouse's durable does not read " + contracts.GithubRateTopicPrefix + ">")

// DurableReads is a Ready over js: nil while ClickHouse's durable (ClickHouseDurable) on Stream
// has a filter that covers every github_rate subject (contracts.FilterCovers), ErrNotRead where it
// has none or does not exist, and the read's error where its info cannot be read. The notification
// stream is moving to interest retention (INFRA-3663), under which it keeps a message only while a
// durable whose filter covers it has not acknowledged it: a message published before ClickHouse's
// durable reads the lane would be dropped at once, with nothing to show it was. One consumer-info
// request a pass; the daemon's grant holds it (natsgrant.Daemon), and Dispatch reads the same
// through its bus client (bus.Client.ClickHouseDurableReads).
func DurableReads(js jetstream.JetStream) Ready {
	return func(ctx context.Context) error {
		consumer, err := js.Consumer(ctx, Stream, ClickHouseDurable)
		if errors.Is(err, jetstream.ErrConsumerNotFound) {
			return ErrNotRead
		}
		if err != nil {
			return err
		}
		if config := consumer.CachedInfo().Config; !contracts.ReadsGithubRateLane(config.FilterSubject, config.FilterSubjects) {
			return ErrNotRead
		}
		return nil
	}
}

// Config is what a Pass publishes and through what.
type Config struct {
	Identity Identity
	// Counter holds the installations' live windows; Accumulator the calls and holds since each
	// scope's last message (githubrate.Counter.SetAccumulator).
	Counter     *githubrate.Counter
	Accumulator *githubrate.Accumulator
	// Scopes is the process's set at each pass; a scope it no longer holds gets one last message
	// with leaving true.
	Scopes  func() []Scope
	Publish Publish
	// Ready gates each pass where it is set (DurableReads). While it answers an error, each
	// minute's messages are buffered separately. A bounded buffer drops its oldest messages when
	// full, leaving their sequence numbers as gaps.
	Ready Ready
	Log   *slog.Logger
	// Clock is clock.Real() where nil.
	Clock clock.Clock
	// StopBy, where set, is read once Run's context ends: the latest the stop's readiness wait and
	// sends may run until on the wall clock, a program's exit deadline. A zero time, or one later
	// than ShutdownGrace from then, leaves ShutdownGrace as the bound. The stop's read of the set
	// (Scopes) takes no context, so its own bound is the caller's.
	StopBy func() time.Time
}

// The buffer of messages the stream has not acknowledged is bounded by both message count and
// accounted bytes. An oversized message is dropped, and overflow drops the oldest buffered
// messages; their sequence numbers remain gaps.
const pendingMessageLimit = 1024
const pendingByteLimit = 16 << 20

// Pass publishes a process's github_rate messages. Only Run's goroutine touches its state.
type Pass struct {
	cfg   Config
	state map[string]*scopeState
	// pending is every message made and not yet acknowledged by the stream, oldest first.
	pending            []pendingMessage
	pendingBytes       int
	pendingMaxMessages int
	// failing is whether the last pass had a failed publish, waiting whether the reader was not
	// ready, and dropped how many messages a full buffer dropped since the buffer was last empty.
	// named and noAccount suppress repeated warnings for scopes outside the set and missing accounts.
	failing, waiting bool
	dropped          int
	named, noAccount map[string]bool
}

// pendingMessage carries its scope's state and its seq, so a full buffer that drops the scope's
// newest message marks the scope lost (drop).
type pendingMessage struct {
	envelope listenerwire.Envelope
	state    *scopeState
	seq      int64
}

// scopeState is what a Pass keeps of one scope it has published: the scope, its last seq, the
// read_at of that message, and whether the scope has left the set. A scope that left is kept, so
// one that comes back goes on from its seq and its next message repeats no earlier id.
type scopeState struct {
	scope Scope
	seq   int64
	last  time.Time
	left  bool
	// lost is set when the scope's newest message is dropped or cannot be made, until the scope's
	// next message, whose seq shows the gap, is made.
	lost bool
}

// NewPass is a Pass of cfg that has published nothing yet.
func NewPass(cfg Config) *Pass {
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Pass{cfg: cfg, state: map[string]*scopeState{}, named: map[string]bool{}, noAccount: map[string]bool{},
		pendingMaxMessages: pendingMessageLimit}
}

// ShutdownGrace bounds how long a stopping publisher waits for the durable and sends its buffered
// readings and final leaving messages, and Config.StopBy bounds it further where set. The process
// keeps its NATS connection open during this time. What the stop cannot send is logged with its
// count.
const ShutdownGrace = 5 * time.Second

// shutdownRetry is how often a stop tries again while its reader is not ready or the stream does
// not take its messages: once a second, so a process whose grant cannot read the durable's info,
// each refusal of which its NATS connection logs once, logs about five refusals at a stop rather
// than fifty.
const shutdownRetry = time.Second

// stop publishes buffered messages and a final leaving message for every live scope. It
// takes the scopes first, so calls since the last tick get a final leaving message, including a
// scope first met during that partial minute; earlier leaving messages need no second one unless
// one was lost. It waits for the reader only within ctx; after that it logs how many buffered and
// leaving messages it did not send, and sends nothing to a stream that may discard them. Once the
// reader is ready, it sends the buffer again each shutdownRetry while the stream does not take a
// message, and logs how many messages the stream had not taken when ctx ended.
func (p *Pass) stop(ctx context.Context) {
	for _, scope := range p.cfg.Scopes() {
		if scope.Kind == githubrate.ScopeInstallation && scope.Account == "" {
			continue
		}
		key := string(scope.Kind) + "/" + scope.ID
		state := p.state[key]
		if state == nil {
			state = &scopeState{}
			p.state[key] = state
		}
		state.scope, state.left = scope, false
	}
	owed := func(state *scopeState) bool { return !state.left || state.lost }
	for p.cfg.Ready != nil {
		if err := p.cfg.Ready(ctx); err == nil && ctx.Err() == nil {
			break
		}
		timer := time.NewTimer(shutdownRetry)
		select {
		case <-ctx.Done():
			timer.Stop()
			leaving := 0
			for _, state := range p.state {
				if owed(state) {
					leaving++
				}
			}
			p.cfg.Log.Warn("github rate shutdown ended before the reader was ready; buffered messages were not delivered",
				"messages", len(p.pending), "leaving", leaving, "error", ctx.Err())
			p.reportDropped()
			return
		case <-timer.C:
		}
	}
	err := p.flushUntil(ctx)

	failed := 0
	at := p.cfg.Clock.Now()
	for _, key := range slices.Sorted(maps.Keys(p.state)) {
		state := p.state[key]
		if !owed(state) {
			continue
		}
		readAt := at
		if readAt.Before(state.last) {
			readAt = state.last
		}
		if made := p.queue(state, readAt, true); made != nil {
			failed++
		}
		state.left = true
		if err == nil {
			err = p.flushUntil(ctx)
		}
	}
	if failed += len(p.pending); failed > 0 {
		p.cfg.Log.Warn("github rate shutdown could not deliver all messages", "failed", failed, "error", err)
	}
	p.reportDropped()
}

// Run publishes at each whole minute of the Pass's clock (Once) until ctx ends, then stops
// (stop) within ShutdownGrace, or by Config.StopBy where that comes first.
func (p *Pass) Run(ctx context.Context) {
	p.RunEvery(ctx, Interval)
}

// RunEvery publishes on each boundary of a positive period, then flushes on shutdown.
func (p *Pass) RunEvery(ctx context.Context, period time.Duration) {
	for {
		next := p.cfg.Clock.Now().Truncate(period).Add(period)
		timer := p.cfg.Clock.NewTimerAt(next)
		select {
		case <-ctx.Done():
			timer.Stop()
			by := time.Now().Add(ShutdownGrace)
			if p.cfg.StopBy != nil {
				if stopBy := p.cfg.StopBy(); !stopBy.IsZero() && stopBy.Before(by) {
					by = stopBy
				}
			}
			shutdown, cancel := context.WithDeadline(context.WithoutCancel(ctx), by)
			defer cancel()
			p.stop(shutdown)
			return
		case <-timer.C():
		}
		p.Once(ctx, next)
	}
}

// Once makes, read at at, the minute's messages (Envelopes) for each scope of the set, quiet or
// not, and the last ones, leaving true, for each scope it made one for before that the set no
// longer holds. A scope that left gets no message until it is in the set again, and then goes on
// from its seq. Then it lets go of what the accumulator holds of every scope outside the set, which
// no message would ever take, and names each such scope once at WARN with what it let go. An
// installation with no account has no subject: it is skipped, and named once at WARN. Each message
// stays buffered until the stream acknowledges it: while Ready answers nil, or is not set, the pass
// sends the buffer (flush) before it makes the minute's messages and again as it makes each, so the
// buffer's bound drops a message only once the stream has refused one. A message the stream does
// not take stays buffered with every message after it, to be sent again at the next pass. The pass
// writes one WARN when its messages start failing and one INFO when they are taken again. While
// Ready answers an error, it sends nothing. Overflow drops the oldest messages and logs once,
// leaving their sequence numbers as gaps.
func (p *Pass) Once(ctx context.Context, at time.Time) {
	ready := true
	if p.cfg.Ready != nil {
		if err := p.cfg.Ready(ctx); err != nil {
			ready = false
			if !p.waiting {
				p.waiting = true
				p.cfg.Log.Warn("github rate messages buffered until their reader reads them", "error", err)
			}
		} else if p.waiting {
			p.waiting = false
			p.cfg.Log.Info("github rate messages published: their reader reads them")
		}
	}
	held, keys := map[string]bool{}, map[string]bool{}
	failures := 0
	var firstErr error
	count := func(err error) {
		if err != nil {
			failures++
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	sending := ready
	send := func() {
		if sending {
			if err := p.flush(ctx); err != nil {
				count(err)
				sending = false
			}
		}
	}
	send()
	for _, scope := range p.cfg.Scopes() {
		key := string(scope.Kind) + "/" + scope.ID
		if held[key] {
			continue
		}
		if scope.Kind == githubrate.ScopeInstallation && scope.Account == "" {
			if !p.noAccount[scope.ID] {
				p.noAccount[scope.ID] = true
				p.cfg.Log.Warn("github rate message skipped: the installation names no account to publish on", "installation", scope.ID)
			}
			continue
		}
		held[key], keys[scope.key()] = true, true
		state := p.state[key]
		if state == nil {
			state = &scopeState{}
			p.state[key] = state
		}
		state.scope, state.left = scope, false
		count(p.queue(state, at, false))
		send()
	}
	for key, state := range p.state {
		if !held[key] && !state.left {
			count(p.queue(state, at, true))
			send()
			state.left = true
		}
	}
	// A dropped leaving message might otherwise be the scope's last message forever. Make a new
	// leaving message on recovery so its missing sequence is visible, unless a later message for
	// that scope was made since.
	if ready {
		for _, key := range slices.Sorted(maps.Keys(p.state)) {
			if state := p.state[key]; state.lost && state.left && !held[key] {
				count(p.queue(state, at, true))
				send()
			}
		}
	}
	dropped := p.cfg.Accumulator.Retain(func(scope string) bool { return keys[scope] })
	for _, scope := range slices.Sorted(maps.Keys(dropped)) {
		if !p.named[scope] {
			p.named[scope] = true
			p.cfg.Log.Warn("github rate calls of a scope outside the process's set are not published",
				"scope", scope, "calls", dropped[scope].Calls, "holds", dropped[scope].Holds)
		}
	}
	switch {
	case failures > 0 && !p.failing:
		p.failing = true
		p.cfg.Log.Warn("github rate messages not published; they stay buffered and are sent again",
			"buffered", len(p.pending), "error", firstErr)
	case ready && failures == 0 && p.failing:
		p.failing = false
		p.cfg.Log.Info("github rate messages published again")
	}
}

// queue makes the minute's next messages for state (Envelopes) and buffers each until the stream
// acknowledges it (flush).
// A message that cannot be made, or that a full buffer drops, leaves its seq as a gap.
func (p *Pass) queue(state *scopeState, at time.Time, leaving bool) error {
	callers, holds := p.cfg.Accumulator.Take(state.scope.key())
	windows := []githubrate.Window{}
	if state.scope.Kind == githubrate.ScopeInstallation && p.cfg.Counter != nil {
		windows = p.cfg.Counter.Windows(state.scope.ID)
	}
	var previous *time.Time
	if !state.last.IsZero() {
		previous = new(state.last)
	}
	state.last = at
	envelopes, err := Envelopes(p.cfg.Identity, state.scope, state.seq+1, at, previous, leaving, windows, callers, holds)
	if err != nil {
		state.seq++
		state.lost = true
		p.cfg.Log.Debug("github rate message not made; its seq is a gap",
			"scope_kind", state.scope.Kind, "scope_id", state.scope.ID, "seq", state.seq, "error", err)
		return err
	}
	for _, envelope := range envelopes {
		state.seq++
		state.lost = false
		p.hold(state, envelope)
	}
	return nil
}

// flush sends the buffered messages, oldest first, and lets go of each once the stream has
// acknowledged it. It stops at the first message the stream does not take, which stays buffered
// with every message after it: the next flush sends it again under its own message id, which the
// stream keeps once where it stored the first send, and a stream that takes nothing costs one send
// a flush. Once the buffer is empty, it logs what a full buffer dropped (reportDropped).
func (p *Pass) flush(ctx context.Context) error {
	for len(p.pending) > 0 {
		message := p.pending[0]
		if err := p.cfg.Publish(ctx, message.envelope); err != nil {
			p.cfg.Log.Debug("github rate message not published; it stays buffered", "subject", message.envelope.Topic,
				"scope_kind", message.state.scope.Kind, "scope_id", message.state.scope.ID, "seq", message.seq, "error", err)
			return err
		}
		p.pendingBytes -= pendingSize(message.envelope)
		p.pending[0] = pendingMessage{}
		p.pending = p.pending[1:]
	}
	p.pending, p.pendingBytes = nil, 0
	p.reportDropped()
	return nil
}

// flushUntil flushes the buffer, and again each shutdownRetry while the stream does not take a
// message, until the buffer is empty or ctx ends.
func (p *Pass) flushUntil(ctx context.Context) error {
	for {
		err := p.flush(ctx)
		if err == nil {
			return nil
		}
		timer := time.NewTimer(shutdownRetry)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
}

// pendingSize accounts for the payload and the strings Envelope generates, plus the envelope
// and slice entry. The message count is bounded independently, including for small messages.
func pendingSize(e listenerwire.Envelope) int {
	return len(e.EventID) + len(e.Source) + len(e.SourceEventID) + len(e.Topic) +
		len(e.DedupeKey) + len(e.PayloadSummary) + len(e.Payload) + len(e.TraceID) + 512
}

// hold buffers envelope, state's newest message, until the stream acknowledges it. A message the
// buffer could never hold (over pendingByteLimit on its own, or a buffer of no messages) is dropped
// alone, and the messages already held stay; otherwise the oldest messages make room for it.
func (p *Pass) hold(state *scopeState, envelope listenerwire.Envelope) {
	message := pendingMessage{envelope: envelope, state: state, seq: state.seq}
	size := pendingSize(envelope)
	if size > pendingByteLimit || p.pendingMaxMessages <= 0 {
		p.drop(message)
		return
	}
	for len(p.pending) > 0 && (len(p.pending) >= p.pendingMaxMessages || p.pendingBytes+size > pendingByteLimit) {
		oldest := p.pending[0]
		p.pendingBytes -= pendingSize(oldest.envelope)
		p.pending[0] = pendingMessage{}
		p.pending = p.pending[1:]
		p.drop(oldest)
	}
	p.pending = append(p.pending, message)
	p.pendingBytes += size
}

// drop lets go of message, which a full buffer cannot keep: its seq stays a gap. Where it is its
// scope's newest message, the scope is lost, so a later message shows the gap. The first drop since
// the buffer was last empty logs one WARN.
func (p *Pass) drop(message pendingMessage) {
	if message.seq == message.state.seq {
		message.state.lost = true
	}
	if p.dropped == 0 {
		p.cfg.Log.Warn("github rate message buffer full; dropped messages leave gaps in their seq")
	}
	p.dropped++
}

// reportDropped logs in one WARN how many messages a full buffer dropped since the buffer was last
// empty, and starts that count again.
func (p *Pass) reportDropped() {
	if p.dropped > 0 {
		p.cfg.Log.Warn("github rate messages dropped from a full buffer; each is a gap in its seq", "dropped", p.dropped)
		p.dropped = 0
	}
}

// Envelope is the envelope of scope's message seq from identity's process, read at at: the payload
// (Payload) with every time in UTC, on the scope's subject (contracts.GithubRateSubject) under its
// MessageID.
func Envelope(identity Identity, scope Scope, seq int64, at time.Time, previous *time.Time, leaving bool,
	windows []githubrate.Window, callers []githubrate.CallerCalls, holds []githubrate.Hold) (listenerwire.Envelope, error) {
	return envelopeOf(identity, scope, Payload{Seq: seq, ReadAt: at, Leaving: leaving}, previous, windows, callers, holds)
}

func envelopeOf(identity Identity, scope Scope, payload Payload, previous *time.Time,
	windows []githubrate.Window, callers []githubrate.CallerCalls, holds []githubrate.Hold) (listenerwire.Envelope, error) {
	payload.ScopeKind, payload.ScopeID, payload.Account = scope.Kind, scope.ID, scope.Account
	payload.Deployment, payload.Project, payload.Program, payload.Process = identity.Deployment, identity.Project, identity.Program, identity.Process
	payload.ProcessStartedAt, payload.ReadAt = identity.StartedAt.UTC(), payload.ReadAt.UTC()
	payload.Windows, payload.Callers, payload.HoldsSet = utcWindows(windows), callers, utcHolds(holds)
	if scope.AppID != 0 {
		payload.AppID = new(scope.AppID)
	}
	if scope.InstallationID != 0 {
		payload.InstallationID = new(scope.InstallationID)
	}
	if previous != nil {
		payload.PreviousReadAt = new(previous.UTC())
	}
	if payload.Callers == nil {
		payload.Callers = []githubrate.CallerCalls{}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return listenerwire.Envelope{}, fmt.Errorf("encode the github_rate message: %w", err)
	}
	calls := 0
	for _, caller := range callers {
		for _, call := range caller.Calls {
			calls += call.Count
		}
	}
	messageID := MessageID(identity, scope, payload.Seq)
	return contracts.GithubRateEnvelope(identity.Program, messageID, contracts.GithubRateSubject(string(scope.Kind), scope.ID, scope.Account),
		contracts.GithubRateSummary(identity.Program, string(scope.Kind), scope.ID, payload.Seq, calls, len(holds)), encoded), nil
}

func utcWindows(windows []githubrate.Window) []githubrate.Window {
	out := make([]githubrate.Window, len(windows))
	for i, window := range windows {
		window.Reset = window.Reset.UTC()
		out[i] = window
	}
	return out
}

func utcHolds(holds []githubrate.Hold) []githubrate.Hold {
	out := make([]githubrate.Hold, len(holds))
	for i, hold := range holds {
		hold.StartedAt, hold.Until = hold.StartedAt.UTC(), hold.Until.UTC()
		out[i] = hold
	}
	return out
}

const MaxStoredBytes = 64 << 10

const storedHeaderBytes = len("NATS/1.0\r\n") + len(jetstream.MsgIDHeader+": \r\n") +
	len(jetstream.ExpectedStreamHeader+": "+Stream+"\r\n") + len("\r\n")

func StoredBytes(envelope listenerwire.Envelope) (int, error) {
	data, err := json.Marshal(envelope)
	if err != nil {
		return 0, err
	}
	return 22 + len(envelope.Topic) + 4 + storedHeaderBytes + len(envelope.SourceEventID) + len(data) + 8, nil
}

func Envelopes(identity Identity, scope Scope, seq int64, at time.Time, previous *time.Time, leaving bool,
	windows []githubrate.Window, callers []githubrate.CallerCalls, holds []githubrate.Hold) ([]listenerwire.Envelope, error) {
	callers, holds = clipCallers(callers), clipHolds(holds)
	whole, err := Envelope(identity, scope, seq, at, previous, leaving, windows, callers, holds)
	if err != nil {
		return nil, err
	}
	size, err := StoredBytes(whole)
	if err != nil {
		return nil, err
	}
	if size <= MaxStoredBytes {
		return []listenerwire.Envelope{whole}, nil
	}
	bound := 1 + len(holds)
	for _, caller := range callers {
		bound += max(len(caller.Calls), 1)
	}
	m := &minute{identity: identity, scope: scope, seq: seq, at: at, previous: previous, leaving: leaving, bound: bound}
	if err := m.open(windows); err != nil {
		return nil, err
	}
	for _, caller := range callers {
		if err := m.addCaller(caller); err != nil {
			return nil, err
		}
	}
	for _, hold := range holds {
		if err := m.addHold(hold); err != nil {
			return nil, err
		}
	}
	return m.envelopes()
}

type minute struct {
	identity Identity
	scope    Scope
	seq      int64
	at       time.Time
	previous *time.Time
	leaving  bool
	bound    int
	parts    []part
}

type part struct {
	windows []githubrate.Window
	callers []githubrate.CallerCalls
	holds   []githubrate.Hold
	room    int
}

func (p *part) empty() bool {
	return len(p.windows)+len(p.callers)+len(p.holds) == 0
}

func callersOf(p *part) int { return len(p.callers) }

func holdsOf(p *part) int { return len(p.holds) }

func (m *minute) previousOf(i int) *time.Time {
	if i == 0 {
		return m.previous
	}
	return &m.at
}

func (m *minute) open(windows []githubrate.Window) error {
	i := len(m.parts)
	seq := m.seq + int64(i)
	empty, err := envelopeOf(m.identity, m.scope, Payload{Seq: seq, ReadAt: m.at, Leaving: m.leaving, Part: m.bound, Parts: m.bound},
		m.previousOf(i), windows, nil, nil)
	if err != nil {
		return err
	}
	size, err := StoredBytes(empty)
	if err != nil {
		return err
	}
	longest, err := json.Marshal(contracts.OneLineSummary(
		contracts.GithubRateSummary(m.identity.Program, string(m.scope.Kind), m.scope.ID, seq, math.MinInt, math.MaxInt)))
	if err != nil {
		return err
	}
	shown, err := json.Marshal(empty.PayloadSummary)
	if err != nil {
		return err
	}
	m.parts = append(m.parts, part{windows: windows, room: MaxStoredBytes - size - len(longest) + len(shown)})
	return nil
}

func (m *minute) place(size int, items func(*part) int) (*part, error) {
	last := &m.parts[len(m.parts)-1]
	if cost := size + min(items(last), 1); cost <= last.room {
		last.room -= cost
		return last, nil
	}
	if last.empty() {
		return nil, nil
	}
	if err := m.open(nil); err != nil {
		return nil, err
	}
	last = &m.parts[len(m.parts)-1]
	if size > last.room {
		return nil, nil
	}
	last.room -= size
	return last, nil
}

func (m *minute) addCaller(caller githubrate.CallerCalls) error {
	size, err := inEnvelope(caller)
	if err != nil {
		return err
	}
	into, err := m.place(size, callersOf)
	switch {
	case err != nil:
		return err
	case into != nil:
		into.callers = append(into.callers, caller)
		return nil
	case len(caller.Calls) == 0:
		return fmt.Errorf("caller %.64q takes %d bytes, more than a github_rate message of %d bytes holds", caller.Caller, size, MaxStoredBytes)
	}
	return m.splitCaller(caller)
}

func (m *minute) splitCaller(caller githubrate.CallerCalls) error {
	named, err := inEnvelope(githubrate.CallerCalls{Caller: caller.Caller, Calls: []githubrate.CallCount{}})
	if err != nil {
		return err
	}
	sizes := make([]int, len(caller.Calls))
	for i, call := range caller.Calls {
		if sizes[i], err = inEnvelope(call); err != nil {
			return err
		}
	}
	calls := caller.Calls
	for len(calls) > 0 {
		last := &m.parts[len(m.parts)-1]
		room := last.room - named - min(len(last.callers), 1)
		taken := 0
		for taken < len(calls) && sizes[taken]+min(taken, 1) <= room {
			room -= sizes[taken] + min(taken, 1)
			taken++
		}
		if taken > 0 {
			last.callers = append(last.callers, githubrate.CallerCalls{Caller: caller.Caller, Calls: calls[:taken:taken]})
			last.room = room
			calls, sizes = calls[taken:], sizes[taken:]
			continue
		}
		if last.empty() {
			return fmt.Errorf("a call of caller %.64q takes %d bytes, more than a github_rate message of %d bytes holds", caller.Caller, named+sizes[0], MaxStoredBytes)
		}
		if err := m.open(nil); err != nil {
			return err
		}
	}
	return nil
}

func (m *minute) addHold(hold githubrate.Hold) error {
	size, err := inEnvelope(hold)
	if err != nil {
		return err
	}
	into, err := m.place(size, holdsOf)
	if err != nil {
		return err
	}
	if into == nil {
		return fmt.Errorf("hold %.64q takes %d bytes, more than a github_rate message of %d bytes holds", hold.HoldID, size, MaxStoredBytes)
	}
	into.holds = append(into.holds, hold)
	return nil
}

func (m *minute) envelopes() ([]listenerwire.Envelope, error) {
	envelopes := make([]listenerwire.Envelope, len(m.parts))
	for i, part := range m.parts {
		envelope, err := envelopeOf(m.identity, m.scope, Payload{Seq: m.seq + int64(i), ReadAt: m.at, Leaving: m.leaving, Part: i + 1, Parts: len(m.parts)},
			m.previousOf(i), part.windows, part.callers, part.holds)
		if err != nil {
			return nil, err
		}
		size, err := StoredBytes(envelope)
		if err != nil {
			return nil, err
		}
		if size > MaxStoredBytes {
			return nil, fmt.Errorf("part %d of the github_rate minute takes %d bytes, more than %d", i+1, size, MaxStoredBytes)
		}
		envelopes[i] = envelope
	}
	return envelopes, nil
}

func inEnvelope(value any) (int, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	quoted, err := json.Marshal(string(encoded))
	if err != nil {
		return 0, err
	}
	return len(quoted) - 2, nil
}

func clip(value string) string {
	if len(value) > githubrate.ErrorLimit {
		return githubrate.Clip(value)
	}
	return value
}

func clipCallers(callers []githubrate.CallerCalls) []githubrate.CallerCalls {
	if !slices.ContainsFunc(callers, overLimit) {
		return callers
	}
	out := make([]githubrate.CallerCalls, len(callers))
	for i, caller := range callers {
		calls := make([]githubrate.CallCount, len(caller.Calls))
		for j, call := range caller.Calls {
			call.Resource, call.StatusClass = clip(call.Resource), clip(call.StatusClass)
			calls[j] = call
		}
		out[i] = githubrate.CallerCalls{Caller: clip(caller.Caller), Calls: calls}
	}
	return out
}

func overLimit(caller githubrate.CallerCalls) bool {
	return len(caller.Caller) > githubrate.ErrorLimit || slices.ContainsFunc(caller.Calls, func(call githubrate.CallCount) bool {
		return len(call.Resource) > githubrate.ErrorLimit || len(call.StatusClass) > githubrate.ErrorLimit
	})
}

func clipHolds(holds []githubrate.Hold) []githubrate.Hold {
	out := utcHolds(holds)
	for i := range out {
		hold := &out[i]
		hold.HoldID, hold.ScopeID, hold.StopsName, hold.Detail = clip(hold.HoldID), clip(hold.ScopeID), clip(hold.StopsName), clip(hold.Detail)
		hold.ScopeKind = githubrate.ScopeKind(clip(string(hold.ScopeKind)))
		hold.Stops, hold.Cause = githubrate.Stops(clip(string(hold.Stops))), githubrate.Cause(clip(string(hold.Cause)))
	}
	return out
}

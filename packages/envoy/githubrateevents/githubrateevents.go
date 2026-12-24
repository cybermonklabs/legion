package githubrateevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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

const (
	ProgramDispatch = "dispatch"
	ProgramDaemon   = "legion-daemon"
)

const Stream = "ENVOY_NOTIFICATIONS"

const Interval = time.Minute

type Identity struct {
	Program, Deployment, Project, Process string
	StartedAt                             time.Time
}

func NewIdentity(program, project string, started time.Time) Identity {
	process := githubrate.ProcessName()
	host, _, _ := strings.Cut(process, "/")
	return Identity{Program: program, Deployment: PodDeployment(host), Project: project, Process: process, StartedAt: started}
}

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

type Scope struct {
	Kind           githubrate.ScopeKind
	ID             string
	AppID          int64
	InstallationID int64
	Account        string
}

func InstallationScope(app, installation int64, account string) Scope {
	return Scope{Kind: githubrate.ScopeInstallation, ID: strconv.FormatInt(installation, 10), AppID: app, InstallationID: installation, Account: account}
}

func AppScope(app int64) Scope {
	return Scope{Kind: githubrate.ScopeApp, ID: strconv.FormatInt(app, 10), AppID: app}
}

func NoneScope(program string) Scope {
	return Scope{Kind: githubrate.ScopeNone, ID: program}
}

func (s Scope) key() string {
	switch s.Kind {
	case githubrate.ScopeInstallation:
		return s.ID
	case githubrate.ScopeApp:
		return githubrate.AppKey(s.ID)
	}
	return githubrate.None
}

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
	Windows          []githubrate.Window      `json:"windows"`
	Callers          []githubrate.CallerCalls `json:"callers"`
	HoldsSet         []githubrate.Hold        `json:"holds_set"`
}

func MessageID(identity Identity, scope Scope, seq int64) string {
	return "github-rate." + identity.Program + "." + identity.Deployment + "." + identity.Process + "." +
		strconv.FormatInt(identity.StartedAt.UnixNano(), 10) + "." + string(scope.Kind) + "." + scope.ID + "." + strconv.FormatInt(seq, 10)
}

type Publish func(ctx context.Context, envelope listenerwire.Envelope) error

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

const ClickHouseDurable = "clickhouse-notifications"

type Ready func(ctx context.Context) error

var ErrNotRead = errors.New("ClickHouse's durable does not read " + contracts.GithubRateTopicPrefix + ">")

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

type Config struct {
	Identity    Identity
	Counter     *githubrate.Counter
	Accumulator *githubrate.Accumulator
	Scopes      func() []Scope
	Publish     Publish
	Ready       Ready
	Log         *slog.Logger
	Clock       clock.Clock
	StopBy      func() time.Time
}

const pendingMessageLimit = 1024
const pendingByteLimit = 16 << 20

type Pass struct {
	cfg                Config
	state              map[string]*scopeState
	pending            []pendingMessage
	pendingBytes       int
	pendingMaxMessages int
	failing, waiting   bool
	dropped            int
	named, noAccount   map[string]bool
}

type pendingMessage struct {
	envelope listenerwire.Envelope
	state    *scopeState
	seq      int64
}

type scopeState struct {
	scope Scope
	seq   int64
	last  time.Time
	left  bool
	lost  bool
}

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

const ShutdownGrace = 5 * time.Second

const shutdownRetry = time.Second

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

func (p *Pass) Run(ctx context.Context) {
	p.RunEvery(ctx, Interval)
}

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

func (p *Pass) queue(state *scopeState, at time.Time, leaving bool) error {
	state.seq++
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
	envelope, err := Envelope(p.cfg.Identity, state.scope, state.seq, at, previous, leaving, windows, callers, holds)
	if err != nil {
		state.lost = true
		p.cfg.Log.Debug("github rate message not made; its seq is a gap",
			"scope_kind", state.scope.Kind, "scope_id", state.scope.ID, "seq", state.seq, "error", err)
		return err
	}
	state.lost = false
	p.hold(state, envelope)
	return nil
}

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

func pendingSize(e listenerwire.Envelope) int {
	return len(e.EventID) + len(e.Source) + len(e.SourceEventID) + len(e.Topic) +
		len(e.DedupeKey) + len(e.PayloadSummary) + len(e.Payload) + len(e.TraceID) + 512
}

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

func (p *Pass) drop(message pendingMessage) {
	if message.seq == message.state.seq {
		message.state.lost = true
	}
	if p.dropped == 0 {
		p.cfg.Log.Warn("github rate message buffer full; dropped messages leave gaps in their seq")
	}
	p.dropped++
}

func (p *Pass) reportDropped() {
	if p.dropped > 0 {
		p.cfg.Log.Warn("github rate messages dropped from a full buffer; each is a gap in its seq", "dropped", p.dropped)
		p.dropped = 0
	}
}

func Envelope(identity Identity, scope Scope, seq int64, at time.Time, previous *time.Time, leaving bool,
	windows []githubrate.Window, callers []githubrate.CallerCalls, holds []githubrate.Hold) (listenerwire.Envelope, error) {
	payload := Payload{
		ScopeKind: scope.Kind, ScopeID: scope.ID, Account: scope.Account,
		Deployment: identity.Deployment, Project: identity.Project, Program: identity.Program, Process: identity.Process,
		ProcessStartedAt: identity.StartedAt.UTC(), Seq: seq, ReadAt: at.UTC(), Leaving: leaving,
		Windows: utcWindows(windows), Callers: callers, HoldsSet: utcHolds(holds),
	}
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
	messageID := MessageID(identity, scope, seq)
	return contracts.GithubRateEnvelope(identity.Program, messageID, contracts.GithubRateSubject(string(scope.Kind), scope.ID, scope.Account),
		contracts.GithubRateSummary(identity.Program, string(scope.Kind), scope.ID, seq, calls, len(holds)), encoded), nil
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

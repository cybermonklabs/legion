package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

const backlinkRelayApplicationPrefix = "dispatch-backlink-relay "

const backlinkGenerationsSQL = `
	select issue_key, definition_id, pg_catalog.max(generation)
	from public.issue_backlink_counts
	where issue_key = any($1::text[])
	group by issue_key, definition_id`

type backlinkGenerations map[string]int64

type backlinkCountNotice struct {
	Issue      string `json:"i"`
	Definition string `json:"d"`
	Generation int64  `json:"g"`
}

type backlinkCountRelay struct {
	server   *server
	lifetime context.Context

	dial                    func(ctx context.Context) (*pgx.Conn, error)
	listenIdle, pingTimeout time.Duration
	backoff                 func(attempt int) time.Duration
	retry                   func(attempt int) time.Duration
	aroundScan              func(attempt int) (after func(), err error)

	running sync.WaitGroup

	mu             sync.Mutex
	closed         bool
	generation     *backlinkRelayGeneration
	listenerDone   <-chan struct{}
	hold           *backlinkScanHold
	subscribeHolds map[string]*backlinkSubscribeHold
}

type backlinkRelayGeneration struct {
	stop      context.CancelFunc
	connected chan struct{}
	owed      chan struct{}
	subs      map[string]map[*backlinkCountSub]struct{}
	dirty     map[string]struct{}
}

type backlinkCountSub struct {
	sub     string
	issue   string
	caller  model.Actor
	send    chan queuedBacklinkCount
	written chan bool

	generation *backlinkRelayGeneration
	placed     bool
	position   backlinkGenerations
	owed       backlinkGenerations
}

type queuedBacklinkCount struct {
	wire    LiveBacklinkCount
	epoch   <-chan struct{}
	written chan<- bool
}

type backlinkScanHold struct {
	standing chan struct{}
	stood    sync.Once
	release  chan struct{}
}

type backlinkSubscribeHold struct {
	release         chan struct{}
	taken, standing bool
}

func newBacklinkCountRelay(s *server, lifetime context.Context) *backlinkCountRelay {
	return &backlinkCountRelay{server: s, lifetime: lifetime}
}

func (s *server) startBacklinkCountView(ctx context.Context, stream liveStreamer, sub string, view live.LiveView, _ *live.EventsLiveResume) (liveSubscription, *live.LiveError) {
	if view.Window != nil || view.Query != nil || view.At != nil || view.Project != nil || view.SessionID != nil {
		refusal := liveRefusal(sub, "INVALID_FRAME", "a backlink_count view names its kind and its issue and nothing else")
		return nil, &refusal
	}
	var issue string
	if len(view.Issue) == 0 || json.Unmarshal(view.Issue, &issue) != nil || issue == "" {
		refusal := liveRefusal(sub, "INVALID_FRAME", "a backlink_count view names its issue, a non-empty string")
		return nil, &refusal
	}
	subscription := &backlinkCountSub{
		sub: sub, issue: issue, caller: stream.Caller(),
		send: make(chan queuedBacklinkCount, 1), written: make(chan bool, 1),
	}
	return runSubscription(ctx, func(ctx context.Context) { s.backlinkRelay.follow(ctx, stream, subscription) }), nil
}

func (r *backlinkCountRelay) follow(ctx context.Context, stream liveStreamer, subscription *backlinkCountSub) {
	if !r.admit(ctx, stream, subscription) {
		return
	}
	leave, joined := r.join(subscription)
	if !joined {
		return
	}
	defer leave()
	if !r.waitSubscribeHold(ctx, subscription) {
		return
	}
	position, ok := retried(ctx, r, "read the backlink count generations of a subscribed issue", func() (backlinkGenerations, error) {
		stored, err := readBacklinkGenerations(ctx, r.server.deps.Store.Pool, []string{subscription.issue})
		return stored[subscription.issue], err
	})
	if !ok {
		return
	}
	definition, count, ok := r.subscribedCount(ctx, subscription)
	if !ok {
		return
	}
	generation := position[definition]
	r.place(subscription, position)
	first := liveBacklinkCount(subscription.sub, subscription.issue, &count)
	if !r.sendFrame(ctx, stream, subscription, queuedBacklinkCount{wire: first}) {
		return
	}
	slog.Info("dispatch: backlink count subscribed", "process", r.process(), "issue", subscription.issue,
		"count", first.Count, "generation", generation)
	for {
		select {
		case <-ctx.Done():
			return
		case notice := <-subscription.send:
			if !r.sendFrame(ctx, stream, subscription, notice) {
				return
			}
		}
	}
}

func (r *backlinkCountRelay) admit(ctx context.Context, stream liveStreamer, subscription *backlinkCountSub) bool {
	may, ok := retried(ctx, r, "check a backlink_count subscriber's right to its issue", func() (bool, error) {
		return r.server.mayReadBacklinkCount(ctx, subscription.caller, subscription.issue)
	})
	if ok && !may {
		_ = stream.SendWait(ctx, liveRefusal(subscription.sub, apicode.NotFound.V1Name(), "not found"))
	}
	return ok && may
}

func (r *backlinkCountRelay) sendFrame(ctx context.Context, stream liveStreamer, subscription *backlinkCountSub, frame queuedBacklinkCount) bool {
	frame.written = subscription.written
	for {
		if frame.epoch == nil {
			frame.epoch = r.server.socketAccess.Epoch()
			if !r.admit(ctx, stream, subscription) {
				return false
			}
		}
		if stream.SendWait(ctx, frame) != nil {
			return false
		}
		select {
		case sent := <-subscription.written:
			if sent {
				return true
			}
			frame.epoch = nil
		case <-ctx.Done():
			return false
		}
	}
}

type backlinkSubscribedCount struct {
	definition string
	count      refs.StoredBacklinkCount
}

func (r *backlinkCountRelay) subscribedCount(ctx context.Context, subscription *backlinkCountSub) (definition string, count refs.StoredBacklinkCount, ok bool) {
	read, ok := retried(ctx, r, "read a backlink_count subscriber's stored count of its issue", func() (backlinkSubscribedCount, error) {
		held, holds := r.server.backlinkDefinition()
		if !holds {
			return backlinkSubscribedCount{}, nil
		}
		count, err := refs.ReadStoredBacklinkCount(ctx, r.server.deps.Store.Pool, subscription.issue, held, subscription.caller)
		return backlinkSubscribedCount{definition: held.ID, count: count}, err
	})
	return read.definition, read.count, ok
}

func retried[T any](ctx context.Context, r *backlinkCountRelay, what string, read func() (T, error)) (answer T, ok bool) {
	for attempt := 1; ; attempt++ {
		answer, err := read()
		if err == nil {
			return answer, true
		}
		if ctx.Err() != nil {
			return answer, false
		}
		wait := r.retryFor(attempt)
		slog.Warn("dispatch: the backlink count relay could not "+what+"; trying again", "error", err, "attempt", attempt, "wait_ms", wait.Milliseconds())
		if clock.Real().Sleep(ctx, wait) != nil {
			return answer, false
		}
	}
}

func (r *backlinkCountRelay) retryFor(attempt int) time.Duration {
	if r.retry == nil {
		return pglisten.RedialBackoff(attempt)
	}
	return r.retry(attempt)
}

func (r *backlinkCountRelay) process() string {
	return r.server.deps.Docs.ProcessID()
}

func (s *server) mayReadBacklinkCount(ctx context.Context, caller model.Actor, issue string) (bool, error) {
	viewer, err := access.Resolve(ctx, s.deps.Store.Pool, caller)
	if errors.Is(err, access.ErrUnresolvedActor) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var may bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `select `+access.IssueProjectClause("$1::text", "$2"), issue, access.VisibilityArgument(viewer)).Scan(&may); err != nil {
		return false, fmt.Errorf("read whether the subscriber may read %s: %w", issue, err)
	}
	return may, nil
}

func readBacklinkGenerations(ctx context.Context, q queryer, issues []string) (map[string]backlinkGenerations, error) {
	rows, err := q.Query(ctx, backlinkGenerationsSQL, issues)
	if err != nil {
		return nil, fmt.Errorf("read the backlink count generations: %w", err)
	}
	stored := map[string]backlinkGenerations{}
	var issue, definition string
	var generation int64
	if _, err := pgx.ForEachRow(rows, []any{&issue, &definition, &generation}, func() error {
		if stored[issue] == nil {
			stored[issue] = backlinkGenerations{}
		}
		stored[issue][definition] = generation
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the backlink count generations: %w", err)
	}
	return stored, nil
}

func (r *backlinkCountRelay) join(subscription *backlinkCountSub) (leave func(), joined bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.lifetime.Err() != nil {
		return nil, false
	}
	g := r.generation
	if g == nil {
		g = r.startLocked()
	}
	subscription.generation = g
	following := g.subs[subscription.issue]
	if following == nil {
		following = map[*backlinkCountSub]struct{}{}
		g.subs[subscription.issue] = following
	}
	following[subscription] = struct{}{}
	return sync.OnceFunc(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(following, subscription)
		if len(following) == 0 {
			delete(g.subs, subscription.issue)
			delete(g.dirty, subscription.issue)
		}
		if len(g.subs) == 0 && r.generation == g {
			r.generation = nil
			g.stop()
		}
	}), true
}

func (r *backlinkCountRelay) place(subscription *backlinkCountSub, position backlinkGenerations) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if position == nil {
		position = backlinkGenerations{}
	}
	subscription.position, subscription.placed = position, true
	for definition, generation := range subscription.owed {
		if generation <= position[definition] {
			delete(subscription.owed, definition)
		}
	}
	if len(subscription.owed) > 0 {
		g := subscription.generation
		g.dirty[subscription.issue] = struct{}{}
		signal(g.owed)
	}
}

func (r *backlinkCountRelay) startLocked() *backlinkRelayGeneration {
	ctx, stop := context.WithCancel(r.lifetime)
	g := &backlinkRelayGeneration{
		stop:      stop,
		connected: make(chan struct{}, 1),
		owed:      make(chan struct{}, 1),
		subs:      map[string]map[*backlinkCountSub]struct{}{},
		dirty:     map[string]struct{}{},
	}
	dial := r.dial
	if dial == nil {
		dial = func(ctx context.Context) (*pgx.Conn, error) {
			return r.server.deps.Store.Pool.Dedicated(ctx, backlinkRelayApplicationPrefix+r.process())
		}
	}
	listener := &pglisten.Listener{
		Owner:       "dispatch",
		Dial:        dial,
		Channels:    []string{refs.BacklinkCountsChannel},
		ListenIdle:  r.listenIdle,
		PingTimeout: r.pingTimeout,
		Backoff:     r.backoff,
		OnConnected: func() { signal(g.connected) },
		OnNotify:    func(_, payload string) { r.notice(g, payload) },
	}
	previous := r.listenerDone
	done := make(chan struct{})
	r.listenerDone = done
	r.running.Add(2)
	go func() {
		defer r.running.Done()
		defer close(done)
		if previous != nil {
			<-previous
		}
		if ctx.Err() == nil {
			listener.Run(ctx)
		}
	}()
	go func() { defer r.running.Done(); r.work(poolguard.WithTransactionTracking(ctx), g) }()
	r.generation = g
	return g
}

func (r *backlinkCountRelay) wait() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.running.Wait()
}

func (r *backlinkCountRelay) notice(g *backlinkRelayGeneration, payload string) {
	var notice backlinkCountNotice
	if err := json.Unmarshal([]byte(payload), &notice); err != nil || notice.Issue == "" || notice.Definition == "" {
		slog.Warn("dispatch: the backlink count relay could not read a notification", "payload", payload, "error", err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.oweLocked(g, notice.Issue, notice.Definition, notice.Generation) {
		signal(g.owed)
	}
}

func (r *backlinkCountRelay) oweLocked(g *backlinkRelayGeneration, issue, definition string, generation int64) bool {
	owedAny := false
	for subscription := range g.subs[issue] {
		if generation <= subscription.position[definition] || generation <= subscription.owed[definition] {
			continue
		}
		if subscription.owed == nil {
			subscription.owed = backlinkGenerations{}
		}
		subscription.owed[definition] = generation
		g.dirty[issue] = struct{}{}
		owedAny = true
	}
	return owedAny
}

func (r *backlinkCountRelay) work(ctx context.Context, g *backlinkRelayGeneration) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.connected:
			if !r.scan(ctx, g) {
				return
			}
		case <-g.owed:
		}
		if !r.deliver(ctx, g) {
			return
		}
	}
}

func (r *backlinkCountRelay) scan(ctx context.Context, g *backlinkRelayGeneration) bool {
	if !r.waitHold(ctx) {
		return false
	}
	for attempt := 1; ; attempt++ {
		r.mu.Lock()
		issues := slices.Collect(maps.Keys(g.subs))
		r.mu.Unlock()
		if len(issues) == 0 {
			return true
		}
		var after func()
		var err error
		if r.aroundScan != nil {
			after, err = r.aroundScan(attempt)
		}
		var stored map[string]backlinkGenerations
		if err == nil {
			stored, err = readBacklinkGenerations(ctx, r.server.deps.Store.Pool, issues)
		}
		if after != nil {
			after()
		}
		if err == nil {
			r.mu.Lock()
			for issue, generations := range stored {
				for definition, generation := range generations {
					r.oweLocked(g, issue, definition, generation)
				}
			}
			r.mu.Unlock()
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		wait := r.retryFor(attempt)
		slog.Warn("dispatch: the backlink count relay could not read which counts moved since its LISTEN; reading again",
			"error", err, "attempt", attempt, "wait_ms", wait.Milliseconds())
		if clock.Real().Sleep(ctx, wait) != nil {
			return false
		}
	}
}

type backlinkOwedFrame struct {
	subscription *backlinkCountSub
	carries      backlinkGenerations
}

func (r *backlinkCountRelay) deliver(ctx context.Context, g *backlinkRelayGeneration) bool {
	for failures := 0; ; {
		issue, frames := r.takeOwed(g)
		if issue == "" {
			return true
		}
		sent, err := r.send(ctx, issue, frames)
		if ctx.Err() != nil {
			return false
		}
		if sent > 0 {
			slog.Info("dispatch: backlink count notice", "process", r.process(), "issue", issue, "sockets", sent, "at", time.Now())
		}
		if err == nil {
			failures = 0
			continue
		}
		failures++
		wait := r.retryFor(failures)
		slog.Warn("dispatch: the backlink count relay could not check a subscriber's right to its issue; checking again",
			"issue", issue, "error", err, "attempt", failures, "wait_ms", wait.Milliseconds())
		if clock.Real().Sleep(ctx, wait) != nil {
			return false
		}
	}
}

func (r *backlinkCountRelay) takeOwed(g *backlinkRelayGeneration) (string, []backlinkOwedFrame) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for issue := range g.dirty {
		delete(g.dirty, issue)
		var frames []backlinkOwedFrame
		for subscription := range g.subs[issue] {
			if !subscription.placed || len(subscription.owed) == 0 {
				continue
			}
			frames = append(frames, backlinkOwedFrame{subscription: subscription, carries: subscription.owed})
			subscription.owed = nil
		}
		if len(frames) > 0 {
			return issue, frames
		}
	}
	return "", nil
}

func (r *backlinkCountRelay) send(ctx context.Context, issue string, frames []backlinkOwedFrame) (int, error) {
	sent := 0
	for i, frame := range frames {
		epoch := r.server.socketAccess.Epoch()
		may, err := r.server.mayReadBacklinkCount(ctx, frame.subscription.caller, issue)
		if err != nil {
			r.oweAgain(issue, frames[i:])
			return sent, err
		}
		if !may {
			continue
		}
		r.mu.Lock()
		for definition, generation := range frame.carries {
			frame.subscription.position[definition] = max(frame.subscription.position[definition], generation)
		}
		r.mu.Unlock()
		select {
		case frame.subscription.send <- queuedBacklinkCount{
			wire: liveBacklinkCount(frame.subscription.sub, issue, nil), epoch: epoch,
		}:
		default:
		}
		sent++
	}
	return sent, nil
}

func (r *backlinkCountRelay) oweAgain(issue string, frames []backlinkOwedFrame) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, frame := range frames {
		g := frame.subscription.generation
		for definition, generation := range frame.carries {
			if _, still := g.subs[issue][frame.subscription]; still {
				r.oweLocked(g, issue, definition, generation)
			}
		}
	}
}

func (r *backlinkCountRelay) holdScans() (hold *backlinkScanHold, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hold != nil {
		return nil, false
	}
	r.hold = &backlinkScanHold{standing: make(chan struct{}), release: make(chan struct{})}
	return r.hold, true
}

func (r *backlinkCountRelay) releaseScans() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releaseLocked(r.hold)
}

func (r *backlinkCountRelay) letGo(hold *backlinkScanHold) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releaseLocked(hold)
}

func (r *backlinkCountRelay) releaseLocked(hold *backlinkScanHold) {
	if hold == nil || r.hold != hold {
		return
	}
	close(hold.release)
	r.hold = nil
}

func (r *backlinkCountRelay) waitHold(ctx context.Context) bool {
	r.mu.Lock()
	hold := r.hold
	r.mu.Unlock()
	if hold == nil {
		return true
	}
	hold.stood.Do(func() { close(hold.standing) })
	select {
	case <-hold.release:
		return true
	case <-ctx.Done():
		return false
	}
}

func (r *backlinkCountRelay) holdSubscribe(issue string) (ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.subscribeHolds[issue] != nil {
		return false
	}
	if r.subscribeHolds == nil {
		r.subscribeHolds = map[string]*backlinkSubscribeHold{}
	}
	r.subscribeHolds[issue] = &backlinkSubscribeHold{release: make(chan struct{})}
	return true
}

func (r *backlinkCountRelay) subscribeHeld(issue string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	hold := r.subscribeHolds[issue]
	return hold != nil && hold.standing
}

func (r *backlinkCountRelay) releaseSubscribe(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if hold := r.subscribeHolds[issue]; hold != nil {
		close(hold.release)
		delete(r.subscribeHolds, issue)
	}
}

func (r *backlinkCountRelay) waitSubscribeHold(ctx context.Context, subscription *backlinkCountSub) bool {
	r.mu.Lock()
	hold := r.subscribeHolds[subscription.issue]
	if hold == nil || hold.taken {
		r.mu.Unlock()
		return true
	}
	hold.taken, hold.standing = true, true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		hold.standing = false
		r.mu.Unlock()
	}()
	select {
	case <-hold.release:
		return true
	case <-ctx.Done():
		return false
	}
}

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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

// The backlink_count view is one issue's stored count of what references it, as the worker keeps
// it in the background (refs, backlink_worker.go): each count the worker stores of an issue, under
// whichever definition counted it, notifies refs.BacklinkCountsChannel at its commit with the issue,
// the definition and the generation it stored, and the relay here sends every subscription of that
// issue on every socket of this process one frame (LiveBacklinkCount), which carries no count. The
// page reads the issue again for the number. A subscription's first frame is the one that carries
// a count: it is sent once the subscription has joined the relay, so no count stored after it is
// missed, and carries the subscribing reader's stored count of the issue as the issue read answers
// it for that reader, or none, so a page whose number is that count reads nothing more. The frame
// is no event of the issue, and moves no cursor of the event feed: the count is no write anyone
// made, and the issue's history gains nothing.
//
// Only a reader who may read the issue is sent a frame. A subscribe checks the socket's caller
// (access.Resolve over the credential the upgrade kept) sees the issue's project
// (access.IssueProjectClause), and refuses an issue that does not exist and one the caller does not
// see alike, NOT_FOUND, as the issue's own read answers both; each frame after the first checks the
// right again, and a reader who lost it is sent nothing.
//
// A notification sent while the relay has no listening connection reaches nobody, so each
// subscription keeps its own delivery position: the generation, by definition, of the last frame it
// was sent, or of its subscribe's read. After each LISTEN, once it has committed (the listener's
// OnConnected), the relay reads the generation each definition stores of every issue its
// subscriptions follow, and sends a frame to each subscription one of whose definitions moved or
// appeared past its position. A count stored while the listener was down is in that read, whichever
// definition stored it, another build's among them; a count that commits between the LISTEN and the
// read is in both; and one after the read reaches the listener. A subscription made during a break
// reads its own position and moves no other's, so it hides nothing an earlier one missed.

// backlinkRelayApplicationPrefix begins the application_name of the relay's listening connection,
// followed by the process's id (docs.Service.ProcessID), so a reader of pg_stat_activity tells which
// process's relay a backend is, and a check that ends one process's listener to prove the recovery
// finds it by name. Postgres truncates an application_name past 63 bytes; this one, its 36-byte
// uuid included, is 60.
const backlinkRelayApplicationPrefix = "dispatch-backlink-relay "

// backlinkGenerationsSQL is the generation each definition stores of each issue of $1: the highest
// of the issue's parts', which a count writes all of under one generation, so one that moved only
// an author's or a credential's part moves it too.
const backlinkGenerationsSQL = `
	select issue_key, definition_id, pg_catalog.max(generation)
	from public.issue_backlink_counts
	where issue_key = any($1::text[])
	group by issue_key, definition_id`

// backlinkGenerations is one issue's generation under each definition that stores a count of it.
type backlinkGenerations map[string]int64

// backlinkCountNotice is the payload of one notification on refs.BacklinkCountsChannel: the issue
// counted, the definition that counted it, and the generation the count stored.
type backlinkCountNotice struct {
	Issue      string `json:"i"`
	Definition string `json:"d"`
	Generation int64  `json:"g"`
}

// backlinkCountRelay is the live source of every backlink_count subscription on this process: while
// any subscribes, it holds a `listen dispatch_issue_backlink_counts` connection of its own and a
// worker that sends each subscription its frames. While nobody subscribes it holds no connection
// and reads nothing. Each run is a generation: the first subscription starts one, and the end of
// its last stops it, at once.
type backlinkCountRelay struct {
	server   *server
	lifetime context.Context

	// dial, listenIdle, pingTimeout and backoff are the listener's (pglisten.Listener). Nil dial is
	// the shared pool's Dedicated connection named for this process (backlinkRelayApplicationPrefix),
	// taken when a generation starts.
	dial                    func(ctx context.Context) (*pgx.Conn, error)
	listenIdle, pingTimeout time.Duration
	backoff                 func(attempt int) time.Duration
	// retry is the wait before the attempt-th read in a row the relay makes again after one failed:
	// a scan's, a subscribe's, or the check of a reader's right before a frame. Nil is
	// pglisten.RedialBackoff.
	retry func(attempt int) time.Duration
	// aroundScan runs before each read of a scan, numbered from 1 within the scan, and an error it
	// answers fails that read as a failed read does; the function it answers, where it answers one,
	// runs once the read has returned and before the scan owes anything of it. Nil in production: a
	// test holds a scan before or after its read through it, or fails a read.
	aroundScan func(attempt int) (after func(), err error)

	// running counts every generation's goroutines. Add runs under mu and only while closed is
	// false, so no Add can follow the Wait in wait.
	running sync.WaitGroup

	// mu guards closed, generation, hold, subscribeHolds, and every generation's, subscription's
	// and subscribe hold's state the comments below name as guarded.
	mu sync.Mutex
	// closed is set by wait: the lifetime has ended and no generation starts again.
	closed bool
	// generation is the running generation, nil while nobody subscribes.
	generation *backlinkRelayGeneration
	// hold is the armed hold of the scans, nil while none is armed (holdScans).
	hold *backlinkScanHold
	// subscribeHolds is each armed hold of an issue's next subscription, by the issue
	// (holdSubscribe); nil until the first is armed.
	subscribeHolds map[string]*backlinkSubscribeHold
}

// backlinkRelayGeneration is one run of the relay. Its listener and its worker run on a context of
// their own, which stop cancels.
type backlinkRelayGeneration struct {
	stop context.CancelFunc
	// connected holds at most one signal: a LISTEN has succeeded since the worker last scanned.
	connected chan struct{}
	// owed holds at most one signal: some subscription is owed a frame.
	owed chan struct{}
	// subs is every subscription of the generation by the issue it follows, and dirty each issue a
	// subscription of which is owed a frame; both guarded by the relay's mu.
	subs  map[string]map[*backlinkCountSub]struct{}
	dirty map[string]struct{}
}

// backlinkCountSub is one backlink_count subscription: its sub, the issue it follows, and the caller
// whose right to the issue each frame checks.
type backlinkCountSub struct {
	sub    string
	issue  string
	caller model.Actor
	// send holds at most one signal: the relay owes the socket the subscription's frame.
	send chan struct{}

	// The rest is guarded by the relay's mu. generation is the one the subscription joined. placed
	// is set once the subscription has read its position; position is the generation, by
	// definition, of the last frame it was sent or of that read, and owed each generation past it
	// that a notification or a scan named and no frame has carried yet.
	generation *backlinkRelayGeneration
	placed     bool
	position   backlinkGenerations
	owed       backlinkGenerations
}

// backlinkScanHold is the test hooks' hold of the relay's scans (holdScans): a scan that reaches it
// closes standing and waits for release.
type backlinkScanHold struct {
	standing chan struct{}
	stood    sync.Once
	release  chan struct{}
}

// backlinkSubscribeHold is the test hooks' hold of one issue's next subscription (holdSubscribe):
// the first subscription of the issue to join after it is armed takes it, and waits there, joined
// and before its reads, until release closes or the subscription ends.
type backlinkSubscribeHold struct {
	release chan struct{}
	// taken is set, with the relay's mu, once a subscription took the hold, and standing while that
	// subscription waits there.
	taken, standing bool
}

// newBacklinkCountRelay is s's relay. Nothing runs and no connection is held until the first
// subscription starts a generation on lifetime.
func newBacklinkCountRelay(s *server, lifetime context.Context) *backlinkCountRelay {
	return &backlinkCountRelay{server: s, lifetime: lifetime}
}

// startBacklinkCountView checks a backlink_count view, which names its kind and its issue and
// nothing else, then starts the view's subscription (backlinkCountRelay.follow).
func (s *server) startBacklinkCountView(ctx context.Context, stream liveStreamer, sub string, view LiveView, _ *EventsLiveResume) (liveSubscription, *LiveError) {
	if view.Window != nil || view.Query != nil || view.At != nil || view.Project != nil || view.SessionID != nil {
		refusal := liveRefusal(sub, "INVALID_FRAME", "a backlink_count view names its kind and its issue and nothing else")
		return nil, &refusal
	}
	// A null member decodes as no string, and so as the empty key, which is refused with the rest.
	var issue string
	if len(view.Issue) == 0 || json.Unmarshal(view.Issue, &issue) != nil || issue == "" {
		refusal := liveRefusal(sub, "INVALID_FRAME", "a backlink_count view names its issue, a non-empty string")
		return nil, &refusal
	}
	subscription := &backlinkCountSub{sub: sub, issue: issue, caller: stream.Caller(), send: make(chan struct{}, 1)}
	return runSubscription(ctx, func(ctx context.Context) { s.backlinkRelay.follow(ctx, stream, subscription) }), nil
}

// follow is one backlink_count subscription's whole life: it returns once the subscription has
// ended, on its own or because ctx did. It checks the caller's right to the issue, and refuses an
// issue it may not read with NOT_FOUND; otherwise it joins the relay, reads its position and the
// reader's stored count, sends its first frame, which carries that count, and then one notice each
// time the relay owes it one. A read that fails is read again after the relay's retry wait, so a
// database that does not answer delays the first frame rather than ending the subscription.
func (r *backlinkCountRelay) follow(ctx context.Context, stream liveStreamer, subscription *backlinkCountSub) {
	may, ok := retried(ctx, r, "check a backlink_count subscriber's right to its issue", func() (bool, error) {
		return r.server.mayReadBacklinkCount(ctx, subscription.caller, subscription.issue)
	})
	if !ok {
		return
	}
	if !may {
		_ = stream.SendWait(ctx, liveRefusal(subscription.sub, apicode.NotFound.V1Name(), "not found"))
		return
	}
	leave, joined := r.join(subscription)
	if !joined {
		return
	}
	defer leave()
	// The test hooks' hold of the issue's next subscription stands here, joined and before its
	// reads (holdSubscribe).
	if !r.waitSubscribeHold(ctx, subscription) {
		return
	}
	// Both reads come after the join, the generations first: a count that commits after the
	// generations' read is owed to the subscription by its notification or by the next scan, and
	// one that commits before it is in both reads, so the count the first frame carries is never
	// older than the position the subscription is placed at.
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
	// Read the initial generation before place hands ownership of position to the relay under mu.
	generation := position[definition]
	r.place(subscription, position)
	first := liveBacklinkCount(subscription.sub, subscription.issue, &count)
	if stream.SendWait(ctx, first) != nil {
		return
	}
	slog.Info("dispatch: backlink count subscribed", "process", r.process(), "issue", subscription.issue,
		"count", first.Count, "generation", generation)
	notice := liveBacklinkCount(subscription.sub, subscription.issue, nil)
	for {
		select {
		case <-ctx.Done():
			return
		case <-subscription.send:
		}
		if stream.SendWait(ctx, notice) != nil {
			return
		}
	}
}

// subscribedCount reads the first frame's count: the subscriber's stored count of its issue, read
// as the issue read reads it for that reader (readIssueParts), the issue's empty part plus the
// reader's author part and credential part under the process's definition, which it answers
// beside the count. A process that holds no definition reads nothing, and answers none under no
// definition. ok is false once ctx has ended.
func (r *backlinkCountRelay) subscribedCount(ctx context.Context, subscription *backlinkCountSub) (definition string, count refs.StoredBacklinkCount, ok bool) {
	held, holds := r.server.backlinkDefinition()
	if !holds {
		return "", refs.StoredBacklinkCount{}, true
	}
	count, ok = retried(ctx, r, "read a backlink_count subscriber's stored count of its issue", func() (refs.StoredBacklinkCount, error) {
		return refs.ReadStoredBacklinkCount(ctx, r.server.deps.Store.Pool, subscription.issue, held.ID, subscription.caller.Recorded())
	})
	return held.ID, count, ok
}

// retried answers read's answer, reading again after the relay's retry wait for each failure in a
// row, each logged as what; ok is false once ctx has ended.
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

// process is the id of this relay's process (docs.Service.ProcessID), which its listening
// connection and its line for each frame name.
func (r *backlinkCountRelay) process() string {
	return r.server.deps.Docs.ProcessID()
}

// mayReadBacklinkCount answers whether caller may read issue now: the issue exists and the viewer
// caller resolves to sees its project (access.IssueProjectClause, which passes nobody for a key no
// issue holds). A caller that carries no credential to resolve may read nothing.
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

// readBacklinkGenerations is each issue's generation under each definition that stores a count of
// it (backlinkGenerationsSQL), by issue; an issue no definition stores a count of has no entry.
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

// join adds subscription to the running generation, starting one where none runs, and answers the
// function that takes it out again, which stops the generation once it held the last subscription;
// joined is false once the lifetime has ended.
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

// place records the position subscription read after it joined, with mu, and drops whatever it
// was owed at or below it: a notification or a scan that came between the join and the read named
// a generation the read may already hold. One past it is still owed, and its issue is marked so the
// worker sends it.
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

// startLocked runs a new generation's listener and worker, with mu held.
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
	r.running.Add(2)
	go func() { defer r.running.Done(); listener.Run(ctx) }()
	go func() { defer r.running.Done(); r.work(poolguard.WithTransactionTracking(ctx), g) }()
	r.generation = g
	return g
}

// wait marks the relay closed, so no generation starts again, then returns once every
// generation's goroutines have. It is called after the lifetime ended, which ends them all.
func (r *backlinkCountRelay) wait() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.running.Wait()
}

// notice owes each subscription of the issue one notification names its frame, on the listener's
// goroutine, whatever definition counted it.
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

// oweLocked owes each subscription of issue on g a frame for generation of definition, unless it
// was sent one at or past it or is owed one already, with mu held, and answers whether it owed any.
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

// work is g's worker, until ctx ends: after each LISTEN it scans, and after the scan and each
// notification it sends every frame owed.
func (r *backlinkCountRelay) work(ctx context.Context, g *backlinkRelayGeneration) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.connected:
			if false && !r.scan(ctx, g) {
				return
			}
		case <-g.owed:
		}
		if !r.deliver(ctx, g) {
			return
		}
	}
}

// scan reads, once a LISTEN has committed, the generation each definition stores of each issue g's
// subscriptions follow (backlinkGenerationsSQL), and owes each subscription one of whose
// definitions moved or appeared past its position a frame. A read that fails is read again after
// the relay's retry wait, and nothing of it is owed before one succeeds. The test hooks' hold
// (holdScans) stops it before its first read. It answers false once ctx has ended.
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

// backlinkOwedFrame is one subscription's frame owed, and the generations it carries.
type backlinkOwedFrame struct {
	subscription *backlinkCountSub
	carries      backlinkGenerations
}

// deliver sends every frame owed on g, issue by issue: each subscription owed one is sent it once
// its reader's right to the issue is read again, and its position moves to what the frame carries;
// a reader who may no longer read the issue is sent nothing, and its position stays. A check that
// fails owes the frames it did not send again, after the relay's retry wait. It returns once
// nothing is owed, and answers false once ctx has ended.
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

// takeOwed takes the frames owed to the subscriptions of one issue marked owed on g, and answers
// that issue, or "" when none is. A subscription that has not yet read its position keeps what it
// is owed: its read places it (place), which marks the issue again where a frame is still owed.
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

// send sends each of frames, owed to the subscriptions of issue, to each whose reader may read the
// issue now, and answers how many it sent. A check that fails owes that frame and every one after it
// again, and answers the failure.
func (r *backlinkCountRelay) send(ctx context.Context, issue string, frames []backlinkOwedFrame) (int, error) {
	sent := 0
	for i, frame := range frames {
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
		signal(frame.subscription.send)
		sent++
	}
	return sent, nil
}

// oweAgain owes frames, which a failed check did not send, again, keeping whatever each
// subscription came to be owed meanwhile, and marks their issue owed.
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

// holdScans arms the hold of the relay's scans: the scan after each LISTEN from now on stops before
// its first read and closes the hold's standing, until releaseScans. ok is false while a hold is
// armed already.
func (r *backlinkCountRelay) holdScans() (hold *backlinkScanHold, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hold != nil {
		return nil, false
	}
	r.hold = &backlinkScanHold{standing: make(chan struct{}), release: make(chan struct{})}
	return r.hold, true
}

// releaseScans lets every scan the armed hold stopped go on, and disarms it; with none armed it does
// nothing.
func (r *backlinkCountRelay) releaseScans() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releaseLocked(r.hold)
}

// letGo is releaseScans of hold alone: a hold armed since it in its place stays.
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

// waitHold stops a scan at the armed hold, if any, until it is released, and answers false once ctx
// has ended first.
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

// holdSubscribe arms the hold of issue's next backlink_count subscription on this process: the
// first to join the relay from now on waits there, registered and before it reads the issue's
// generations and its reader's count, until releaseSubscribe of issue. ok is false while a hold of
// issue is armed already.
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

// subscribeHeld reports whether a subscription of issue waits at its armed hold now.
func (r *backlinkCountRelay) subscribeHeld(issue string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	hold := r.subscribeHolds[issue]
	return hold != nil && hold.standing
}

// releaseSubscribe lets the subscription the hold of issue stopped go on, and disarms the hold;
// with none armed it does nothing.
func (r *backlinkCountRelay) releaseSubscribe(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if hold := r.subscribeHolds[issue]; hold != nil {
		close(hold.release)
		delete(r.subscribeHolds, issue)
	}
}

// waitSubscribeHold stops subscription at the armed hold of its issue, where one is armed that no
// subscription took yet, until it is released, and answers false once ctx has ended first, which
// leaves the hold taken and no longer standing.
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

package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

var publishRefusal = regexp.MustCompile(`Publish to ("(?:[^"\\]|\\.)*")`)

func unloggedPublishRefusals(record func(*nats.Conn, error)) nats.Option {
	return func(o *nats.Options) error {
		logged := o.AsyncErrorCB
		o.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
			if sub == nil && errors.Is(err, nats.ErrPermissionViolation) && publishRefusal.MatchString(err.Error()) {
				record(nc, err)
				return
			}
			if logged != nil {
				logged(nc, sub, err)
			}
		}
		return nil
	}
}

func refusedSubscriptions() nats.Option {
	return func(o *nats.Options) error {
		o.PermissionErrOnSubscribe = true
		logged := o.AsyncErrorCB
		o.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
			if refusal, ok := readSubscriptionRefusal(err); ok {
				if refusal.taken {
					_ = nc.ForceReconnect()
				}
				return
			}
			if logged != nil {
				logged(nc, sub, err)
			}
		}
		return nil
	}
}

func RefusedPublishSubject(err error) (string, bool) {
	if errors.Is(err, ErrPublishUncertain) {
		return "", false
	}
	match := publishRefusal.FindStringSubmatch(err.Error())
	if match == nil {
		return "", false
	}
	subject, unquoteErr := strconv.Unquote(match[1])
	if unquoteErr != nil {
		return "", false
	}
	return subject, true
}

// ErrPublishUncertain is the outcome of a send when NATS refused a publish to its subject that another send on the
// same connection could have drawn as well. The server's refusal names only the subject, so the client cannot tell
// which of those sends it refused, and each of them gets this error. It matches ErrPublishUnconfirmed, since the send
// may have been taken, and never ErrPublishDenied: it starts no grant backoff and no other refusal episode. A caller
// that needs a definite answer sends again. RefusedPublishSubject reports no subject for it.
var ErrPublishUncertain = errors.New("NATS refused a publish to this subject that more than one send could have drawn")

type publishUncertain struct {
	subject   string
	violation error
}

func (e *publishUncertain) Error() string {
	return fmt.Sprintf("bus: %v to %q: %s", ErrPublishUncertain, e.subject, e.violation.Error())
}

func outcomeOver(outcome, unanswered error) error {
	if unanswered == nil || !errors.Is(outcome, ErrPublishUncertain) {
		return outcome
	}
	return fmt.Errorf("%w: %w", outcome, unanswered)
}

func (e *publishUncertain) denied() error {
	return deniedPublishError(e.subject, e.violation)
}

func (e *publishUncertain) Unwrap() []error {
	return []error{ErrPublishUncertain, ErrPublishUnconfirmed}
}

type pendingSend struct {
	owner     *Client
	conn      *nats.Conn
	subjects  []string
	matches   func(string) bool
	single    bool
	pipelined bool
	blind     bool
	v0        error
	v0Ran     bool
	opened    uint64
	told      chan struct{}
	outcome   error
	definite  bool
	ended     bool
	settled   bool
}

type connRefusals struct {
	lastRan   error
	pendingV0 map[error][]*pendingSend
	drains    map[error][]chan struct{}
	ghosts    []*pendingSend
	groups    []*refusalGroup
	fencing   bool
	wake      chan struct{}
}

type refusalGroup struct {
	members []*pendingSend
	refusal *publishUncertain
}

const (
	confirmDrainWait   = 5 * time.Second
	ghostFenceWait     = 5 * time.Second
	ghostDrainWait     = time.Minute
	ghostFencePause    = 100 * time.Millisecond
	ghostFencePauseMax = 30 * time.Second
)

func countedViolation(err error) bool {
	return err != nil && errors.Is(err, nats.ErrPermissionViolation) && publishRefusal.MatchString(err.Error()) &&
		reflect.ValueOf(err).Comparable()
}

func (c *Client) refusalsOnLocked(conn *nats.Conn) *connRefusals {
	if c.sendsOn == nil {
		c.sendsOn = make(map[*nats.Conn]*connRefusals)
	}
	on := c.sendsOn[conn]
	if on == nil {
		on = &connRefusals{pendingV0: make(map[error][]*pendingSend), drains: make(map[error][]chan struct{}), wake: make(chan struct{}, 1)}
		c.sendsOn[conn] = on
	}
	return on
}

func (c *Client) openSend(conn *nats.Conn, single bool, subjects []string, matches func(string) bool) *pendingSend {
	return c.openSendAs(conn, single, false, subjects, matches)
}

func (c *Client) openPipelined(conn *nats.Conn, subjects []string) *pendingSend {
	return c.openSendAs(conn, false, true, subjects, nil)
}

func (c *Client) openLazy(conn *nats.Conn, subjects func() []string) *pendingSend {
	return c.openSendAs(conn, false, false, nil, func(subject string) bool { return slices.Contains(subjects(), subject) })
}

const unreadReconnects = ^uint64(0)

func sendState(conn *nats.Conn) (connState, bool) {
	return readHeldWithin(context.Background(), true, conn, func() connState {
		return connState{lastError: conn.LastError(), reconnects: conn.Stats().Reconnects}
	})
}

func (c *Client) openSendAs(conn *nats.Conn, single, pipelined bool, subjects []string, matches func(string) bool) *pendingSend {
	if c == nil || conn == nil {
		return nil
	}
	s := &pendingSend{owner: c, conn: conn, subjects: subjects, matches: matches, single: single, pipelined: pipelined, told: make(chan struct{})}
	state, read := sendState(conn)
	s.opened, s.v0 = state.reconnects, state.lastError
	if !read {
		s.opened, s.blind = unreadReconnects, true
	}
	c.sendsMu.Lock()
	on := c.refusalsOnLocked(conn)
	s.v0Ran = !read || !countedViolation(s.v0) || SameError(s.v0, on.lastRan)
	waiting := !s.v0Ran
	if waiting {
		on.pendingV0[s.v0] = append(on.pendingV0[s.v0], s)
	}
	if matches != nil {
		if c.sendMatches == nil {
			c.sendMatches = make(map[*pendingSend]struct{})
		}
		c.sendMatches[s] = struct{}{}
	}
	if c.sends == nil {
		c.sends = make(map[string]map[*pendingSend]struct{})
	}
	for _, subject := range subjects {
		if c.sends[subject] == nil {
			c.sends[subject] = make(map[*pendingSend]struct{})
		}
		c.sends[subject][s] = struct{}{}
	}
	c.sendsMu.Unlock()
	if !waiting {
		return s
	}
	if now, read := sendState(conn); !read || !SameError(now.lastError, s.v0) {
		c.sendsMu.Lock()
		if !s.v0Ran {
			s.v0Ran, s.blind = true, true
			on.pendingV0[s.v0] = slices.DeleteFunc(on.pendingV0[s.v0], func(other *pendingSend) bool { return other == s })
		}
		c.sendsMu.Unlock()
	}
	return s
}

func (s *pendingSend) refused() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.told
}

func (s *pendingSend) refusal() error {
	if s == nil {
		return nil
	}
	select {
	case <-s.told:
		return s.result()
	default:
		return nil
	}
}

func refusalEnds(ctx context.Context, sent *pendingSend) (context.Context, context.CancelFunc) {
	told := sent.refused()
	if told == nil {
		return ctx, func() {}
	}
	waiting, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-told:
			cancel()
		case <-waiting.Done():
		}
	}()
	return waiting, cancel
}

func (s *pendingSend) result() error {
	if s == nil {
		return nil
	}
	s.owner.sendsMu.Lock()
	defer s.owner.sendsMu.Unlock()
	return s.outcome
}

func (s *pendingSend) end(answered bool) {
	if s == nil {
		return
	}
	if answered && !s.single {
		now := observe(s.conn)
		answered = now.connected && now.reconnects == s.opened && SameError(now.lastError, s.v0)
	}
	c := s.owner
	c.sendsMu.Lock()
	defer c.sendsMu.Unlock()
	switch {
	case s.settled:
	case answered:
		c.acceptedLocked(s)
	case s.definite && !s.pipelined:
		c.settleLocked(s)
	case !s.ended:
		s.ended = true
		on := c.refusalsOnLocked(s.conn)
		on.ghosts = append(on.ghosts, s)
		if !on.fencing {
			on.fencing = true
			go c.fenceGhosts(s.conn)
		}
	}
}

func (s *pendingSend) tellLocked(outcome error, definite bool) {
	if s.definite || !definite && s.outcome != nil {
		return
	}
	s.outcome, s.definite = outcome, definite
	if !definite {
		return
	}
	close(s.told)
	if !s.pipelined && s.ended {
		s.owner.settleLocked(s)
	}
}

func (c *Client) acceptedLocked(s *pendingSend) {
	if on := c.sendsOn[s.conn]; on != nil && s.single {
		on.withdrawLocked(s)
	}
	c.settleLocked(s)
}

func (on *connRefusals) refuseLocked(s *pendingSend, denied error) {
	s.tellLocked(denied, true)
	if s.single {
		on.withdrawLocked(s)
	}
}

func (on *connRefusals) withdrawLocked(gone ...*pendingSend) {
	for len(gone) != 0 {
		s := gone[0]
		gone = gone[1:]
		kept := on.groups[:0]
		for _, group := range on.groups {
			if i := slices.Index(group.members, s); i >= 0 {
				group.members = slices.Delete(group.members, i, i+1)
			}
			switch {
			case len(group.members) >= 2:
				kept = append(kept, group)
			case len(group.members) == 1 && !group.members[0].definite:
				last := group.members[0]
				last.tellLocked(group.refusal.denied(), true)
				gone = append(gone, last)
			}
		}
		clear(on.groups[len(kept):])
		on.groups = kept
	}
}

func (on *connRefusals) dropGroupsOfLocked(s *pendingSend) {
	on.groups = slices.DeleteFunc(on.groups, func(group *refusalGroup) bool { return slices.Contains(group.members, s) })
}

func (c *Client) settleLocked(s *pendingSend) {
	s.settled = true
	for _, subject := range s.subjects {
		delete(c.sends[subject], s)
		if len(c.sends[subject]) == 0 {
			delete(c.sends, subject)
		}
	}
	delete(c.sendMatches, s)
	if on := c.sendsOn[s.conn]; on != nil && s.ended {
		on.ghosts = slices.DeleteFunc(on.ghosts, func(ghost *pendingSend) bool { return ghost == s })
	}
}

func (c *Client) answerRefusal(nc *nats.Conn, violation error) bool {
	subject, ok := RefusedPublishSubject(violation)
	if !ok {
		return false
	}
	c.sendsMu.Lock()
	on := c.refusalsOnLocked(nc)
	candidates := c.candidatesLocked(nc, subject, violation)
	switch len(candidates) {
	case 0:
	case 1:
		if !candidates[0].blind {
			on.refuseLocked(candidates[0], deniedPublishError(subject, violation))
			break
		}
		fallthrough
	default:
		on.placeLocked(candidates, &publishUncertain{subject: subject, violation: violation})
	}
	if countedViolation(violation) {
		on.lastRan = violation
		for _, s := range on.pendingV0[violation] {
			s.v0Ran = true
		}
		delete(on.pendingV0, violation)
		for _, drained := range on.drains[violation] {
			close(drained)
		}
		delete(on.drains, violation)
		if len(on.ghosts) != 0 {
			select {
			case on.wake <- struct{}{}:
			default:
			}
		}
	}
	c.sendsMu.Unlock()
	return true
}

func (on *connRefusals) placeLocked(candidates []*pendingSend, uncertain *publishUncertain) {
	for _, s := range candidates {
		s.tellLocked(uncertain, false)
	}
	if slices.ContainsFunc(candidates, func(s *pendingSend) bool { return !s.single || s.blind }) {
		return
	}
	within := func(group *refusalGroup) bool {
		return !slices.ContainsFunc(group.members, func(member *pendingSend) bool { return !slices.Contains(candidates, member) })
	}
	if 1+len(slices.DeleteFunc(slices.Clone(on.groups), func(group *refusalGroup) bool { return !within(group) })) != len(candidates) {
		on.groups = append(on.groups, &refusalGroup{members: slices.Clone(candidates), refusal: uncertain})
		return
	}
	on.groups = slices.DeleteFunc(on.groups, within)
	for _, s := range candidates {
		s.tellLocked(uncertain.denied(), true)
	}
	on.withdrawLocked(candidates...)
}

func (c *Client) candidatesLocked(nc *nats.Conn, subject string, violation error) []*pendingSend {
	var found []*pendingSend
	consider := func(s *pendingSend) {
		if s.settled || s.conn != nc || (s.definite && !s.pipelined) || SameError(s.v0, violation) || !s.v0Ran || slices.Contains(found, s) {
			return
		}
		found = append(found, s)
	}
	for s := range c.sends[subject] {
		consider(s)
	}
	for s := range c.sendMatches {
		if s.matches(subject) {
			consider(s)
		}
	}
	return found
}

var alreadyDrained = func() chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}()

func (c *Client) drainOf(conn *nats.Conn) (<-chan struct{}, bool) {
	last := conn.LastError()
	for countedViolation(last) {
		c.sendsMu.Lock()
		on := c.refusalsOnLocked(conn)
		if SameError(last, on.lastRan) {
			c.sendsMu.Unlock()
			return alreadyDrained, true
		}
		done := make(chan struct{})
		on.drains[last] = append(on.drains[last], done)
		c.sendsMu.Unlock()
		now := conn.LastError()
		if SameError(now, last) {
			return done, true
		}
		c.sendsMu.Lock()
		on.drains[last] = slices.DeleteFunc(on.drains[last], func(other chan struct{}) bool { return other == done })
		if len(on.drains[last]) == 0 {
			delete(on.drains, last)
		}
		c.sendsMu.Unlock()
		select {
		case <-done:
			return done, true
		default:
		}
		last = now
	}
	return nil, false
}

func (s *pendingSend) drainedWithin(ctx context.Context, deadline time.Time) bool {
	done, counted := s.owner.drainOf(s.conn)
	if !counted {
		return false
	}
	select {
	case <-done:
		return true
	default:
	}
	wait := time.NewTimer(min(confirmDrainWait, time.Until(deadline)))
	defer wait.Stop()
	select {
	case <-done:
		return true
	case <-ctx.Done():
	case <-wait.C:
	case <-s.owner.confirmDrainEndsForTest():
	}
	return false
}

func (c *Client) fenceGhosts(conn *nats.Conn) {
	pause := ghostFencePause
	for {
		c.sendsMu.Lock()
		on := c.sendsOn[conn]
		if on == nil || len(on.ghosts) == 0 || c.stopped() {
			if on != nil {
				on.fencing = false
			}
			c.sendsMu.Unlock()
			return
		}
		ghosts, wake := slices.Clone(on.ghosts), on.wake
		c.sendsMu.Unlock()
		if conn.IsClosed() {
			c.forgetConnSends(conn)
			return
		}
		if c.fenceOnce(conn, ghosts) {
			pause = ghostFencePause
			continue
		}
		timer := time.NewTimer(pause)
		select {
		case <-c.stopCh:
		case <-wake:
			pause = ghostFencePause
		case <-timer.C:
			pause = min(2*pause, ghostFencePauseMax)
		}
		timer.Stop()
	}
}

func (c *Client) fenceOnce(conn *nats.Conn, ghosts []*pendingSend) bool {
	reconnects := conn.Stats().Reconnects
	if !conn.IsConnected() {
		return false
	}
	if err := conn.FlushTimeout(ghostFenceWait); err != nil {
		return false
	}
	after := observe(conn)
	if !after.connected || after.reconnects != reconnects {
		return false
	}
	done, counted := c.drainOf(conn)
	if !counted {
		c.sendsMu.Lock()
		defer c.sendsMu.Unlock()
		retired := false
		for _, s := range ghosts {
			if !s.settled && s.opened == reconnects && SameError(s.v0, after.lastError) {
				c.unprovenLocked(s)
				retired = true
			}
		}
		return retired
	}
	timer := time.NewTimer(ghostDrainWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-c.stopCh:
		return false
	case <-timer.C:
		return false
	}
	c.sendsMu.Lock()
	defer c.sendsMu.Unlock()
	c.retireLocked(ghosts)
	return true
}

func (c *Client) retireLocked(ghosts []*pendingSend) {
	for _, s := range ghosts {
		if !s.settled {
			c.unprovenLocked(s)
		}
	}
}

func (c *Client) unprovenLocked(s *pendingSend) {
	if on := c.sendsOn[s.conn]; on != nil {
		on.dropGroupsOfLocked(s)
	}
	c.settleLocked(s)
}

func (c *Client) forgetConnSends(conn *nats.Conn) {
	c.sendsMu.Lock()
	defer c.sendsMu.Unlock()
	for _, sends := range c.sends {
		for s := range sends {
			if s.conn == conn {
				c.settleLocked(s)
			}
		}
	}
	for s := range c.sendMatches {
		if s.conn == conn {
			c.settleLocked(s)
		}
	}
	delete(c.sendsOn, conn)
}

func sendAnswered(err error) bool {
	return err == nil || serverAnswered(err) || errors.Is(err, nats.ErrNoResponders)
}

func backOffDenied(owner *Client, outcome error) {
	if errors.Is(outcome, ErrPublishDenied) {
		owner.backOffBucketRefusal(outcome)
	}
}

type publishDenied struct {
	subject   string
	violation error
}

func (e *publishDenied) Error() string {
	return fmt.Sprintf("bus: %v to %q: %v", ErrPublishDenied, e.subject, e.violation)
}

func (e *publishDenied) Unwrap() []error { return []error{ErrPublishDenied, e.violation} }

func deniedPublishError(subject string, violation error) error {
	return &publishDenied{subject: subject, violation: violation}
}

var (
	liveClientsMu sync.Mutex
	liveClients   = map[*Client]struct{}{}
)

func registerClient(c *Client) {
	liveClientsMu.Lock()
	defer liveClientsMu.Unlock()
	liveClients[c] = struct{}{}
}

func forgetClient(c *Client) {
	liveClientsMu.Lock()
	defer liveClientsMu.Unlock()
	delete(liveClients, c)
}

func clientOwning(conn *nats.Conn) *Client {
	if conn == nil {
		return nil
	}
	liveClientsMu.Lock()
	defer liveClientsMu.Unlock()
	for client := range liveClients {
		if owned := client.severable.Load(); owned != nil && owned.conn == conn {
			return client
		}
	}
	return nil
}

type unownedKey struct {
	conn    *nats.Conn
	subject string
}

type unownedSend struct {
	key    unownedKey
	shared bool
}

var (
	unownedSendsMu sync.Mutex
	unownedSends   = map[unownedKey][]*unownedSend{}
)

func openUnowned(owner *Client, conn *nats.Conn, subject string) *unownedSend {
	if owner != nil || conn == nil {
		return nil
	}
	s := &unownedSend{key: unownedKey{conn: conn, subject: subject}}
	unownedSendsMu.Lock()
	defer unownedSendsMu.Unlock()
	others := unownedSends[s.key]
	for _, other := range others {
		other.shared = true
	}
	s.shared = len(others) != 0
	unownedSends[s.key] = append(others, s)
	return s
}

func (s *unownedSend) close() {
	if s == nil {
		return
	}
	unownedSendsMu.Lock()
	defer unownedSendsMu.Unlock()
	if kept := slices.DeleteFunc(unownedSends[s.key], func(other *unownedSend) bool { return other == s }); len(kept) != 0 {
		unownedSends[s.key] = kept
	} else {
		delete(unownedSends, s.key)
	}
}

func (s *unownedSend) judged(err error) error {
	var denied *publishDenied
	if s == nil || !errors.As(err, &denied) {
		return err
	}
	unownedSendsMu.Lock()
	shared := s.shared
	unownedSendsMu.Unlock()
	if !shared {
		return err
	}
	return &publishUncertain{subject: denied.subject, violation: denied.violation}
}

func loggerOwning(conn *nats.Conn) *slog.Logger {
	return clientOwning(conn).log()
}

func clockOwning(conn *nats.Conn) clock.Clock {
	return clientOwning(conn).ownClock()
}

func refusedBy[T any](owner *Client, subjects []string, send func() (T, error)) (T, error) {
	if owner == nil {
		return send()
	}
	return refusedByOn(owner, owner.Connection(), subjects, send)
}

func refusedByOn[T any](owner *Client, conn *nats.Conn, subjects []string, send func() (T, error)) (T, error) {
	if owner == nil {
		return send()
	}
	return refusedWhileSent(owner, owner.openSend(conn, false, subjects, nil), send, nil, subjects...)
}

func refusedWhileSent[T any](owner *Client, sent *pendingSend, send func() (T, error), release func(T), subjects ...string) (T, error) {
	type answer struct {
		value T
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		value, err := send()
		answered <- answer{value: value, err: err}
	}()
	select {
	case got := <-answered:
		if unanswered(got.err) {
			if outcome := sent.result(); outcome != nil {
				sent.end(false)
				backOffDenied(owner, outcome)
				return got.value, outcomeOver(outcome, got.err)
			}
		} else if len(subjects) != 0 && (got.err == nil || serverAnswered(got.err) || errors.Is(got.err, nats.ErrBucketNotFound)) {
			owner.clearBucketRefusals(subjects)
		}
		sent.end(sendAnswered(got.err))
		return got.value, got.err
	case <-sent.refused():
		outcome := sent.result()
		owner.signalledRecordReadForTest(outcome)
		backOffDenied(owner, outcome)
		go func() {
			got := <-answered
			sent.end(sendAnswered(got.err))
			if release != nil && got.err == nil {
				release(got.value)
			}
		}()
		var none T
		return none, outcome
	}
}

func refusedAfter[T any](owner *Client, subjects func() []string, send func() (T, error)) (T, error) {
	if owner == nil {
		return send()
	}
	return refusedAfterConn(owner, owner.Connection(), subjects, send)
}

func refusedAfterConn[T any](owner *Client, conn *nats.Conn, subjects func() []string, send func() (T, error)) (T, error) {
	if owner == nil {
		return send()
	}
	sent := owner.openLazy(conn, subjects)
	value, err := send()
	return value, owner.sentAnswer(sent, subjects, err)
}

func refusedByContext[T any](owner *Client, ctx context.Context, subjects func() []string, send func(ctx context.Context) (T, error)) (T, error) {
	if owner == nil {
		return send(ctx)
	}
	return refusedByContextOn(owner, owner.Connection(), ctx, subjects, send)
}

func refusedByContextOn[T any](owner *Client, conn *nats.Conn, ctx context.Context, subjects func() []string, send func(ctx context.Context) (T, error)) (T, error) {
	if owner == nil {
		return send(ctx)
	}
	sent := owner.openLazy(conn, subjects)
	sendCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if told := sent.refused(); told != nil {
		finished := make(chan struct{})
		defer close(finished)
		go func() {
			select {
			case <-told:
				cancel()
			case <-finished:
			}
		}()
	}
	value, err := send(sendCtx)
	if outcome := sent.result(); outcome != nil && err != nil && !serverAnswered(err) {
		sent.end(false)
		backOffDenied(owner, outcome)
		return value, outcomeOver(outcome, err)
	}
	return value, owner.sentAnswer(sent, subjects, err)
}

func (c *Client) sentAnswer(sent *pendingSend, subjects func() []string, err error) error {
	if unanswered(err) {
		if outcome := sent.result(); outcome != nil {
			sent.end(false)
			return outcomeOver(outcome, err)
		}
	} else if c.hasBucketRefusalLog.Load() && (err == nil || serverAnswered(err) || errors.Is(err, nats.ErrKeyNotFound)) {
		c.clearBucketRefusals(subjects())
	}
	sent.end(err == nil || serverAnswered(err) || errors.Is(err, nats.ErrKeyNotFound))
	return err
}

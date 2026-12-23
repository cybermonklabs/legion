package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const legionIssueDeltaDue = 5 * time.Second

// MeasureLegionLive measures each change from its store to the moment each hub sends its delta.
// The PostgreSQL URL must allow creation of a scratch database shared by both API processes.
func MeasureLegionLive(ctx context.Context, out io.Writer, databaseURL string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	return withLegionMeasurementDatabase(ctx, databaseURL, func(first *store.Store, scratchURL string) error {
		second, err := store.Open(ctx, scratchURL)
		if err != nil {
			return fmt.Errorf("open the second Dispatch process's pool: %w", err)
		}
		defer second.Pool.Close()
		return withLegionMeasurementServer(ctx, first, func(handlerA http.Handler, serverA *server) error {
			return withLegionMeasurementServer(ctx, second, func(handlerB http.Handler, serverB *server) error {
				now := time.Now()
				noon := nextUTCMidnight(now).Add(-12 * time.Hour)
				clock := legionLiveWallClock{offset: noon.Sub(now)}
				serverA.deliveryHub.clock = clock
				serverB.deliveryHub.clock = clock
				a := newLegionLiveSite("A", handlerA, serverA, nil)
				b := newLegionLiveSite("B", handlerB, serverB, nil)
				return runLegionLive(ctx, out, a, b)
			})
		})
	})
}

// legionLiveWallClock starts both hubs at noon to keep their day boundaries out of the reading.
// Its timers and elapsed time run on the wall clock.
type legionLiveWallClock struct{ offset time.Duration }

func (c legionLiveWallClock) Now() time.Time { return time.Now().Add(c.offset).UTC() }

func (c legionLiveWallClock) At(at time.Time, f func()) hubTimer {
	return time.AfterFunc(at.Sub(c.Now()), f)
}

// legionLiveSite waits on the real hub's delivery positions and observes what it sends. advance
// is set only for a controlled clock; the measurement uses real timers.
type legionLiveSite struct {
	name     string
	handler  http.Handler
	database *store.Store
	hub      *deliveryHub
	advance  func(time.Duration)
	mu       sync.Mutex
	notes    []deliveryHubNote
	noted    chan struct{}
}

func newLegionLiveSite(name string, handler http.Handler, served *server, advance func(time.Duration)) *legionLiveSite {
	site := &legionLiveSite{name: name, handler: handler, database: served.deps.Store, hub: served.deliveryHub, advance: advance}
	site.hub.observe = func(note deliveryHubNote) {
		site.mu.Lock()
		defer site.mu.Unlock()
		site.notes = append(site.notes, note)
		if site.noted != nil {
			close(site.noted)
			site.noted = nil
		}
	}
	return site
}

func (s *legionLiveSite) mark() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.notes)
}

func (s *legionLiveSite) waitNote(ctx context.Context, start int, what string, matches func(deliveryHubNote) bool) error {
	for {
		s.mu.Lock()
		for _, note := range s.notes[start:] {
			if matches(note) {
				s.mu.Unlock()
				return nil
			}
		}
		start = len(s.notes)
		if s.noted == nil {
			s.noted = make(chan struct{})
		}
		next := s.noted
		s.mu.Unlock()
		select {
		case <-next:
		case <-ctx.Done():
			return fmt.Errorf("hub %s waiting for %s: %w", s.name, what, ctx.Err())
		}
	}
}

func (s *legionLiveSite) connected(ctx context.Context, start int) error {
	return s.waitNote(ctx, start, "the listener to connect", func(note deliveryHubNote) bool { return note.what == "connected" })
}

func (s *legionLiveSite) notified(ctx context.Context, start int, channel, payload string) error {
	return s.waitNote(ctx, start, channel+" to route "+payload, func(note deliveryHubNote) bool {
		return note.what == "notified" && note.channel == channel && note.payload == payload
	})
}

// settle waits for both feeds to catch up, then for every owed recompute to finish. On a
// controlled clock, only the next dirty view's due time is advanced, never a clean view's expiry.
func (s *legionLiveSite) settle(ctx context.Context) error {
	head, err := delivery.ChangesHead(ctx, s.database.Pool)
	if err != nil {
		return fmt.Errorf("read the newest delivery change at hub %s: %w", s.name, err)
	}
	var eventID int64
	if err := s.database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&eventID); err != nil {
		return fmt.Errorf("read the latest event at hub %s: %w", s.name, err)
	}
	if err := s.waitNote(ctx, 0, "the event feed to be applied", func(note deliveryHubNote) bool { return note.what == "events seeded" }); err != nil {
		return err
	}
	if eventID > 0 {
		if err := s.waitNote(ctx, 0, fmt.Sprintf("event position %d", eventID), func(note deliveryHubNote) bool {
			return (note.what == "events seeded" || note.what == "event") && note.eventID >= eventID
		}); err != nil {
			return err
		}
	}
	return waitLegionMeasure(ctx, fmt.Sprintf("hub %s to settle through change %d", s.name, head.Seq), func() (bool, error) {
		s.hub.catchUpNow()
		now := s.hub.clock.Now()
		s.hub.mu.Lock()
		g := s.hub.generation
		idle := g.change.Seq >= head.Seq && len(g.connected) == 0 && len(g.wakeChanges) == 0
		var nextDue time.Time
		for _, view := range g.views {
			due, _, scheduled := view.dueAt()
			if view.computing || view.dirty || (scheduled && !due.After(now)) {
				idle = false
			}
			if view.dirty && scheduled && (nextDue.IsZero() || due.Before(nextDue)) {
				nextDue = due
			}
		}
		s.hub.mu.Unlock()
		if s.advance != nil && nextDue.After(now) {
			s.advance(nextDue.Sub(now))
		}
		return idle, nil
	})
}

// waitLegionMeasure polls only conditions that do not have a hub note, such as a backend exit.
func waitLegionMeasure(ctx context.Context, what string, ready func() (bool, error)) error {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if done, err := ready(); err != nil || done {
			return err
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", what, ctx.Err())
		}
	}
}

type legionLiveDialGate struct {
	mu     sync.Mutex
	blind  bool
	active int
	pids   []uint32
}

func (g *legionLiveDialGate) wrap(dial func(context.Context) (*pgx.Conn, error)) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		g.mu.Lock()
		if g.blind {
			g.mu.Unlock()
			return nil, context.DeadlineExceeded
		}
		g.active++
		g.mu.Unlock()
		conn, err := dial(ctx)
		g.mu.Lock()
		defer g.mu.Unlock()
		g.active--
		if err == nil {
			g.pids = append(g.pids, conn.PgConn().PID())
		}
		return conn, err
	}
}

// disconnect refuses new dials and terminates only the listener's own recorded PostgreSQL PIDs.
// The absence check waits for server-side exit, not the earlier successful signal.
func (g *legionLiveDialGate) disconnect(ctx context.Context, database *store.Store) error {
	g.mu.Lock()
	g.blind = true
	g.mu.Unlock()
	if err := waitLegionMeasure(ctx, "in-flight listener dials to return", func() (bool, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.active == 0, nil
	}); err != nil {
		return err
	}
	g.mu.Lock()
	pids := make([]int32, len(g.pids))
	for i, pid := range g.pids {
		pids[i] = int32(pid)
	}
	g.mu.Unlock()
	var ended int
	if err := database.Pool.QueryRow(ctx, `
		with listener as materialized (
			select pid from pg_stat_activity where datname = current_database() and pid = any($1)
		)
		select count(*) from listener where pg_terminate_backend(pid)`, pids).Scan(&ended); err != nil {
		return fmt.Errorf("terminate hub A's listener: %w", err)
	}
	if ended == 0 {
		return fmt.Errorf("none of hub A's listener backends %v was connected", pids)
	}
	return waitLegionMeasure(ctx, "hub A's listener backends to exit", func() (bool, error) {
		var left int
		err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and pid = any($1)`, pids).Scan(&left)
		return left == 0, err
	})
}

func (g *legionLiveDialGate) reconnect() {
	g.mu.Lock()
	g.blind = false
	g.mu.Unlock()
}

type legionLiveFrame struct {
	frame any
	at    time.Time
}

type legionLiveSocket chan legionLiveFrame

func (c legionLiveSocket) Send(frame any) bool {
	select {
	case c <- legionLiveFrame{frame: frame, at: time.Now()}:
		return true
	default:
		return false
	}
}

func (c legionLiveSocket) receive(ctx context.Context, what string) (legionLiveFrame, error) {
	select {
	case sent := <-c:
		return sent, nil
	case <-ctx.Done():
		return legionLiveFrame{}, fmt.Errorf("waiting for %s: %w", what, ctx.Err())
	}
}

type measuredLegionPage struct {
	site   *legionLiveSite
	key    string
	view   string
	socket legionLiveSocket
	held   map[string]json.RawMessage
	answer wireLegionIssue
}

func (p *measuredLegionPage) name() string { return p.key + " at hub " + p.site.name }

func openMeasuredLegionPage(ctx context.Context, site *legionLiveSite, key string, want legionIssueBody) (*measuredLegionPage, error) {
	encoded, _ := json.Marshal(key) // A Go string always encodes.
	view := DeliveryLiveView{Kind: issueLegionKind, Issue: encoded}
	spec, refusal := parseDeliveryLiveView(view)
	if refusal != nil {
		return nil, fmt.Errorf("hub %s refused the view of %s: %+v", site.name, key, refusal)
	}
	page := &measuredLegionPage{site: site, key: key, view: spec.key, socket: make(legionLiveSocket, 256)}
	site.hub.Subscribe(page.socket, deliverySubscription{Sub: "i", View: view})
	sent, err := page.socket.receive(ctx, "the snapshot of "+page.name())
	if err != nil {
		return nil, err
	}
	snapshot, ok := sent.frame.(DeliveryLiveSnapshot)
	if !ok || snapshot.Sub != "i" {
		return nil, fmt.Errorf("%s: got %+v, want snapshot of subscription i", page.name(), sent.frame)
	}
	if err := json.Unmarshal(snapshot.Body, &page.held); err != nil {
		return nil, fmt.Errorf("decode %s's snapshot: %w", page.name(), err)
	}
	return page, page.check(ctx, snapshot.Body, want)
}

func (p *measuredLegionPage) check(ctx context.Context, raw []byte, want legionIssueBody) error {
	answer, err := readLegionWire(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", p.name(), err)
	}
	if err := checkLegionNames(p.key, answer); err != nil {
		return err
	}
	get, err := legionMeasurementRequest(ctx, p.site.handler, http.MethodGet, "/api/v1/issues/"+p.key+"/legion", nil, http.StatusOK)
	if err != nil {
		return err
	}
	var liveBody, getBody any
	if err := json.Unmarshal(raw, &liveBody); err != nil {
		return err
	}
	if err := json.Unmarshal(get, &getBody); err != nil {
		return err
	}
	if !reflect.DeepEqual(liveBody, getBody) {
		return fmt.Errorf("%s after applying the live frame: %s, want GET body %s", p.name(), raw, get)
	}
	if err := checkMeasuredLegionBody(p.name(), answer, want); err != nil {
		return err
	}
	p.answer = answer
	return nil
}

func checkMeasuredLegionBody(what string, answer wireLegionIssue, want legionIssueBody) error {
	if answer.Configured != want.configured {
		return fmt.Errorf("%s's configured = %t, want %t", what, answer.Configured, want.configured)
	}
	if (answer.State == nil) != (want.state == nil) {
		return fmt.Errorf("%s's state = %s, want %+v", what, showLegionValue(answer.State), want.state)
	}
	if got := answer.State; got != nil {
		state := want.state
		var waiting any
		if err := json.Unmarshal(got.WaitingOn, &waiting); err != nil {
			return fmt.Errorf("decode %s's waiting_on: %w", what, err)
		}
		var wantWaiting any
		if state.waitingOn != nil {
			wantWaiting = state.waitingOn
		}
		if got.Phase != state.phase || !got.PhaseSince.Equal(state.since) || got.PhaseStartSeen != state.seen ||
			!slices.Equal(got.Roles, state.roles) || !sameLegionValue(got.Slot, state.slot) ||
			!sameLegionValue(got.WaitingLine, state.line) || !slices.Equal(got.BlockedBy, state.blockedBy) || !reflect.DeepEqual(waiting, wantWaiting) {
			return fmt.Errorf("%s's state (waiting_on=%v) = %+v, want %+v", what, waiting, *got, *state)
		}
	}
	if (answer.Read == nil) != (want.read == nil) ||
		(answer.Read != nil && (!answer.Read.At.Equal(want.read.At) || answer.Read.OK != want.read.OK || !sameLegionValue(answer.Read.Error, want.read.Error))) {
		return fmt.Errorf("%s's read = %s, want %s", what, showLegionValue(answer.Read), showLegionValue(want.read))
	}
	return nil
}

func (p *measuredLegionPage) delta(ctx context.Context, out io.Writer, stored time.Time, want legionIssueBody, fields ...string) error {
	sent, err := p.socket.receive(ctx, "a delta of "+p.name())
	if err != nil {
		return err
	}
	delta, ok := sent.frame.(DeliveryLiveDelta)
	if !ok || delta.Sub != "i" {
		return fmt.Errorf("%s: got %+v, want a delta of subscription i", p.name(), sent.frame)
	}
	took := sent.at.Sub(stored)
	if _, err := fmt.Fprintf(out, "hub %s sent %s's delta %v after its store\n", p.site.name, p.key, took.Round(time.Millisecond)); err != nil {
		return err
	}
	if late := took - legionIssueDeltaDue; p.site.advance == nil && late > 0 {
		return fmt.Errorf("hub %s sent %s's delta %v past the %v after its store that the live view promises", p.site.name, p.key, late.Round(time.Millisecond), legionIssueDeltaDue)
	}
	if len(delta.Items)+len(delta.Maps)+len(delta.Counts)+len(delta.Revs.Items)+len(delta.Revs.Maps)+len(delta.Revs.Counts) != 0 {
		return fmt.Errorf("L-14: %s's delta carries a list, map, or count: %+v", p.name(), delta)
	}
	for field := range delta.Revs.Fields {
		if !slices.Contains(wireLegionIssueMembers, field) {
			return fmt.Errorf("L-14: %s's delta has a revision for unknown member %q", p.name(), field)
		}
	}
	if set := slices.Sorted(maps.Keys(delta.Set)); !slices.Equal(set, fields) {
		return fmt.Errorf("%s's delta sets %v, want %v", p.name(), set, fields)
	}
	maps.Copy(p.held, delta.Set)
	raw, err := json.Marshal(p.held)
	if err != nil {
		return err
	}
	return p.check(ctx, raw, want)
}

func (p *measuredLegionPage) unread(start int) error {
	now := p.site.hub.clock.Now()
	p.site.hub.mu.Lock()
	view := p.site.hub.generation.views[p.view]
	owed := view == nil
	if view != nil {
		due, _, scheduled := view.dueAt()
		owed = view.dirty || view.computing || (scheduled && !due.After(now))
	}
	p.site.hub.mu.Unlock()
	if owed {
		return fmt.Errorf("%s is missing or owes a recompute", p.name())
	}
	select {
	case sent := <-p.socket:
		return fmt.Errorf("%s was sent an unexpected frame: %+v", p.name(), sent.frame)
	default:
	}
	// Read notes last: a recompute that finished without sending a frame still fails.
	p.site.mu.Lock()
	defer p.site.mu.Unlock()
	for _, note := range p.site.notes[start:] {
		if note.what == "recompute begin" && note.view == p.view {
			return fmt.Errorf("%s began a recompute, want none", p.name())
		}
	}
	return nil
}

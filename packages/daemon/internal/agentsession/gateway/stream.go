package gateway

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

const pageSize = 256

type stream struct {
	c   *conn
	sid uuid.UUID

	kick         chan struct{}
	stateChanged chan struct{}
	failed       chan struct{}
	failure      error
	unreadableAt int64
	lived        chan struct{}
	halt         chan struct{}
	stopped      chan struct{}
	haltOnce     sync.Once
	waitRefs     int // protected by c.mu
	held         []live

	mu           sync.Mutex
	queued       []live
	livePackets  int
	liveBytes    int
	liveCharge   int64
	liveBoundary bool
	next         int64
	advanced     chan struct{}
	waiters      map[int64][]*waiter
	quarantine   string
	streamed     map[step]bool
	dropped      map[step]bool
	ended        bool
}

type step struct{ turn, step int }

func newStream(c *conn, sid uuid.UUID, next int64) *stream {
	s := &stream{
		c:            c,
		sid:          sid,
		kick:         make(chan struct{}, 1),
		stateChanged: make(chan struct{}, 1),
		failed:       make(chan struct{}),
		halt:         make(chan struct{}),
		stopped:      make(chan struct{}),
		lived:        make(chan struct{}, 1),
		next:         next,
		waiters:      map[int64][]*waiter{},
		streamed:     map[step]bool{},
		dropped:      map[step]bool{},
	}
	s.kickNow()
	s.kickState()
	return s
}

func (s *stream) kickNow() {
	s.mu.Lock()
	s.liveBoundary = true
	s.mu.Unlock()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *stream) kickState() {
	select {
	case s.stateChanged <- struct{}{}:
	default:
	}
}

func (s *stream) pump() {
	defer close(s.stopped)
	defer func() {
		s.mu.Lock()
		s.queued, s.held = nil, nil
		s.c.releaseLive(s.liveCharge)
		s.livePackets, s.liveBytes, s.liveCharge = 0, 0, 0
		s.mu.Unlock()
	}()
	defer func() {
		if recover() != nil {
			s.c.g.opts.Logger.Error("gateway: recovered a session stream panic", "session", s.sid, "stack", string(debug.Stack()))
			const why = "this gateway failed while showing the session; reconnect to read it again"
			s.failure = internal(errors.New(why))
			s.notify(s.c.ctx, acp.UpdateAgentMessageText("\n[Transcript stopped: "+why+"]\n"), updateMeta{})
			close(s.failed)
			s.detach(false)
		}
	}()
	ctx := s.c.ctx
	var timer *time.Timer
	var flush <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.halt:
			return
		case <-s.lived:
			if flush != nil {
				continue
			}
		case <-flush:
			flush = nil
		case <-s.stateChanged:
			s.refreshQuarantine(ctx)
		case <-s.kick:
			if !s.drainForPump(ctx) {
				return
			}
			if timer != nil {
				timer.Stop()
			}
			flush = nil
		}
		select {
		case <-s.kick:
			if !s.drainForPump(ctx) {
				return
			}
		default:
		}
		queued := s.takeLive()
		if len(queued) == 0 {
			continue
		}
		for i := range queued {
			s.sendLive(ctx, queued[i])
			queued[i] = live{}
		}
		if timer == nil {
			timer = time.NewTimer(liveBatchWait)
		} else {
			timer.Reset(liveBatchWait)
		}
		flush = timer.C
	}
}

func (s *stream) refreshQuarantine(ctx context.Context) {
	head, err := s.c.g.log.Head(ctx, s.sid)
	reason := head.QuarantineReason
	if err != nil && reason == "" {
		if ctx.Err() == nil {
			s.c.g.opts.Logger.Warn("gateway: read session scheduling state", "session", s.sid, "error", err)
		}
		return
	}
	s.unreadableAt = head.UnreadableAt
	if reason != "" {
		if err := s.drain(ctx, s.unreadableAt); err != nil && ctx.Err() == nil {
			s.c.g.opts.Logger.Warn("gateway: read events before quarantine", "session", s.sid, "error", err)
		}
	}
	s.mu.Lock()
	changed := s.quarantine != reason
	s.quarantine = reason
	var pending map[int64][]*waiter
	if reason != "" {
		pending = s.waiters
		s.waiters = make(map[int64][]*waiter)
	}
	s.mu.Unlock()
	if changed && reason != "" {
		text := "\n[Session set aside: " + reason + "]\n"
		if s.unreadableAt > 0 {
			text += fmt.Sprintf("[Transcript stopped before event %d.]\n", s.unreadableAt)
		}
		s.notify(ctx, acp.UpdateAgentMessageText(text), updateMeta{})
	} else if changed {
		s.notify(ctx, acp.UpdateAgentMessageText("\n[Session released.]\n"), updateMeta{})
	}
	if reason != "" {
		for _, ws := range pending {
			for _, w := range ws {
				w.resolve(turnEnd{quarantine: reason})
			}
		}
	}
}

func (s *stream) drainForPump(ctx context.Context) bool {
	if err := s.drain(ctx, s.unreadableAt); err != nil && ctx.Err() == nil {
		if errors.Is(err, event.ErrUnsupportedLayout) {
			s.failure = actorRefusal(s.sid.String(), legionacp.ErrUnsupportedEvent, err.Error())
			s.notify(ctx, acp.UpdateAgentMessageText("\n[Transcript stopped: "+err.Error()+"]\n"), updateMeta{})
			close(s.failed)
			return false
		}
		s.c.g.opts.Logger.Error("gateway: stream a session", "session", s.sid, "error", err)
	}
	s.mu.Lock()
	ended := s.ended
	s.mu.Unlock()
	if ended {
		s.retire()
	}
	return !ended
}

func (s *stream) retire() {
	s.mu.Lock()
	s.queued, s.held = nil, nil
	s.c.releaseLive(s.liveCharge)
	s.livePackets, s.liveBytes, s.liveCharge = 0, 0, 0
	s.mu.Unlock()
	s.detach(true)
}

func (s *stream) detach(ended bool) {
	s.haltOnce.Do(func() { close(s.halt) })
	s.c.mu.Lock()
	if s.c.streams[s.sid] == s {
		delete(s.c.streams, s.sid)
		if ended {
			s.c.ended[s.sid] = true
		}
	}
	s.c.mu.Unlock()
	s.c.g.detach(s)
}

func (s *stream) drain(ctx context.Context, before int64) error {
	defer func() {
		select {
		case <-s.halt:
		default:
			s.flushHeld(ctx)
		}
	}()
	s.mu.Lock()
	next := s.next
	s.mu.Unlock()
	for {
		if before > 0 && next >= before {
			return nil
		}
		last := next + pageSize - 1
		if before > 0 {
			last = min(last, before-1)
		}
		evs, err := s.c.g.log.Range(ctx, s.sid, next, last)
		if err != nil {
			return fmt.Errorf("read from seq %d: %w", next, err)
		}
		for _, ev := range evs {
			select {
			case <-s.halt:
				return nil
			default:
			}
			if err := ev.CheckLayout(); err != nil {
				return err
			}
			if ev.Kind == event.KindModelReply {
				if reply, err := event.Decode[event.ModelReply](ev.Body); err == nil {
					s.drainLive(ctx, step{reply.Turn, reply.Step})
				}
			}
			s.send(ctx, ev)
			next = ev.Seq + 1
		}
		if len(evs) < pageSize {
			return nil
		}
	}
}

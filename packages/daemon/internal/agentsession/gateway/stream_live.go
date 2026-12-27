package gateway

import (
	"context"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

const liveBuffer = 1024
const liveBufferBytes = 1 << 20

const (
	liveBatchPieces = 32
	liveBatchBytes  = 32 << 10
	liveBatchWait   = 8 * time.Millisecond
)

type live struct {
	turn, step int
	thought    bool
	text       string
	failed     bool
	waitUntil  *time.Time
	more       []string
	moreBytes  int
	charge     int64
}

func (s *stream) offerLive(l live) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	if s.livePackets != 0 && s.liveBytes+len(l.text) > liveBufferBytes {
		s.dropped[step{l.turn, l.step}] = true
		s.mu.Unlock()
		return
	}
	n := len(s.queued)
	merge := !s.liveBoundary && n != 0 && s.queued[n-1].canExtend(l)
	if !merge && s.livePackets == liveBuffer {
		s.dropped[step{l.turn, l.step}] = true
		s.mu.Unlock()
		return
	}
	l.charge = int64(len(l.text)) + 128
	if !s.c.reserveLive(l.charge) {
		s.mu.Unlock()
		return
	}
	s.liveCharge += l.charge
	if merge {
		last := &s.queued[n-1]
		last.more = append(last.more, l.text)
		last.moreBytes += len(l.text)
		last.charge += l.charge
		s.liveBytes += len(l.text)
		s.mu.Unlock()
		return
	}
	s.queued = append(s.queued, l)
	s.livePackets++
	s.liveBytes += len(l.text)
	s.liveBoundary = false
	s.mu.Unlock()
	select {
	case s.lived <- struct{}{}:
	default:
	}
}

func (l *live) canExtend(next live) bool {
	return !l.failed && !next.failed && l.waitUntil == nil && next.waitUntil == nil &&
		l.turn == next.turn && l.step == next.step && l.thought == next.thought &&
		len(l.more)+1 < liveBatchPieces && len(l.text)+l.moreBytes+len(next.text) <= liveBatchBytes
}

func (s *stream) takeLive() []live {
	s.mu.Lock()
	queued := s.queued
	s.queued = nil
	s.mu.Unlock()
	for i := range queued {
		l := &queued[i]
		if len(l.more) == 0 {
			continue
		}
		var b strings.Builder
		b.Grow(len(l.text) + l.moreBytes)
		b.WriteString(l.text)
		for _, text := range l.more {
			b.WriteString(text)
		}
		l.text, l.more, l.moreBytes = b.String(), nil, 0
	}
	return queued
}
func (s *stream) drainLive(ctx context.Context, reply step) {
	later := func(l live) bool { return l.turn > reply.turn || l.turn == reply.turn && l.step > reply.step }
	keep := s.held[:0]
	for _, l := range s.held {
		if later(l) {
			keep = append(keep, l)
		} else {
			s.sendLive(ctx, l)
		}
	}
	clear(s.held[len(keep):])
	s.held = keep
	for _, l := range s.takeLive() {
		if later(l) {
			s.held = append(s.held, l)
		} else {
			s.sendLive(ctx, l)
		}
	}
}

func (s *stream) flushHeld(ctx context.Context) {
	for _, l := range s.held {
		s.sendLive(ctx, l)
	}
	s.held = nil
}

func (s *stream) sendLive(ctx context.Context, l live) {
	key := step{l.turn, l.step}
	s.mu.Lock()
	switch {
	case l.failed:
		delete(s.streamed, key)
	case l.waitUntil == nil:
		s.streamed[key] = true
	}
	meta := updateMeta{delta: &legionacp.Delta{After: s.next - 1, Turn: l.turn, Step: l.step, Failed: l.failed, WaitUntil: l.waitUntil}}
	s.mu.Unlock()
	update := acp.UpdateAgentMessageText(l.text)
	switch {
	case l.failed:
		update = acp.UpdateAgentMessageText(attemptFailedText(l.text))
	case l.waitUntil != nil:
		update = acp.UpdateAgentMessageText(waitText(*l.waitUntil, l.text))
	case l.thought:
		update = acp.UpdateAgentThoughtText(l.text)
	}
	s.notify(ctx, update, meta)
	s.mu.Lock()
	s.livePackets--
	s.liveBytes -= len(l.text)
	s.liveCharge -= l.charge
	s.c.releaseLive(l.charge)
	s.mu.Unlock()
}

func attemptFailedText(why string) string {
	if why == "" {
		return "\n[This model's reply stopped part way; the next model answers.]\n"
	}
	return "\n[This model's reply stopped part way (" + why + "); the next model answers.]\n"
}

func waitText(until time.Time, why string) string {
	text := "\n[Waiting until " + until.UTC().Format(time.RFC3339)
	if why != "" {
		text += ": " + why
	}
	return text + ".]\n"
}

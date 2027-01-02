package acpview

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	longRead   = 4 << 20
	linesAfter = 300
)

type span struct {
	session string
	to      int64
	before  int64
	rest    int
	at      int64
	live    bool
}

type piece struct {
	from, to int64
	lines    []json.RawMessage
}

type reading struct {
	source *Source
	client *client
	want   span
	first  int64
	onward bool
	keep   bool
	from   int64
	start  int64
	at     int64
	later  int64
	whole  bool
	bytes  int
	pieces []piece
}

// singleflight does not fit: a session has one read at a time whatever its place, and the next caller
// reads again after a failure.
type agentReads struct {
	slot   chan struct{}
	users  int
	before place
	answer agentstream.Frame
}

func (s *Source) oneRead(ctx context.Context, sessionID string, before place, read func() (agentstream.Frame, error)) (agentstream.Frame, error) {
	s.mu.Lock()
	reads := s.reads[sessionID]
	if reads == nil {
		reads = &agentReads{slot: make(chan struct{}, 1)}
		s.reads[sessionID] = reads
	}
	reads.users++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if reads.users--; reads.users == 0 {
			delete(s.reads, sessionID)
		}
	}()
	select {
	case reads.slot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-reads.slot }()
	if reads.answer != nil && reads.before == before {
		return reads.answer, nil
	}
	answer, err := read()
	if err == nil {
		reads.before, reads.answer = before, answer
	}
	return answer, err
}

func (s *Source) read(ctx context.Context, c *client, want span, size int) (*fold, cut, error) {
	r := &reading{source: s, client: c, want: want, first: c.first, from: want.to + 1, later: want.at}
	var f *fold
	var read cut
	for {
		more, err := r.back(ctx, len(read.frames) > 0)
		if err != nil || !more {
			return f, read, err
		}
		f = newFold(c.log, want.session, r.start, r.whole)
		f.before, f.rest = want.before, want.rest
		for _, l := range c.state {
			if l.number < r.start {
				f.setState(l)
			} else if l.update.Kind == "subagent_update" {
				f.names[l.update.SessionID] = capText(l.update.Title, contracts.AgentStreamWorkTextChars)
			}
		}
		if err := r.forward(ctx, f); err != nil {
			return nil, cut{}, err
		}
		for _, l := range c.state {
			if l.number >= r.start {
				f.setState(l)
			}
		}
		if err := r.statesAfter(ctx, f); err != nil {
			return nil, cut{}, err
		}
		if read = f.page(s.rows, size); read.full || r.whole {
			return f, read, nil
		}
	}
}

func (s *Source) catchUp(ctx context.Context, c *client, f *fold, keep bool) error {
	newest := c.newest()
	r := &reading{source: s, client: c, want: span{session: f.session, to: newest, live: true}, first: f.last + 1, onward: true, keep: keep, from: newest + 1}
	if _, err := r.back(ctx, false); err != nil {
		return err
	}
	return r.forward(ctx, f)
}

func (r *reading) back(ctx context.Context, enough bool) (more bool, err error) {
	if enough && r.bytes > r.source.longRead {
		return false, nil
	}
	for r.from > r.first {
		from, lines, err := r.client.lines(ctx, r.want.session, r.first, r.from-1)
		if goneUntil(err) >= r.from && !r.onward {
			break
		}
		if err != nil {
			return false, err
		}
		r.pieces, r.from = append(r.pieces, piece{from: from, to: r.from - 1, lines: lines}), from
		r.start = r.partStart(lines)
		for _, raw := range lines {
			r.bytes += len(raw)
		}
		r.at, r.later = firstTime(lines, r.start, r.later), firstTime(lines, 0, r.later)
		if r.bytes > r.source.longRead {
			if enough {
				return false, nil
			}
			if r.keep {
				return false, errors.New("more lines came than an open view can take at once")
			}
			for i := range r.pieces {
				r.pieces[i].lines = nil
			}
		}
		if r.start != 0 && !r.onward {
			return true, nil
		}
	}
	r.start, r.at, r.whole = r.from, r.later, true
	return true, nil
}

func (r *reading) partStart(lines []json.RawMessage) (start int64) {
	for i, raw := range slices.Backward(lines) {
		if end := turnEnd(raw, r.want.session); end != 0 && end < r.want.to {
			start = end + 1
		}
		if i == 0 || !bytes.Contains(raw, []byte("user_message_chunk")) {
			continue
		}
		l, _ := readLine(raw)
		if before, _ := readLine(lines[i-1]); l.session == r.want.session && l.savedAfter(before.came) && l.beginsMessage(before.update) {
			start = l.number
		}
	}
	return start
}

func (l line) savedAfter(before int64) bool { return l.came == 0 || before == 0 }

func (l line) beginsMessage(before update) bool {
	u := l.update
	return u.Kind == "user_message_chunk" && (before.Kind != u.Kind || before.MessageID != u.MessageID || u.MessageID == "")
}

func turnEnd(raw json.RawMessage, session string) int64 {
	if !bytes.Contains(raw, []byte(legionacp.UpdateTurnComplete)) && !bytes.Contains(raw, []byte(legionacp.UpdateSessionEnded)) {
		return 0
	}
	if l, ok := readLine(raw); ok && l.session == session && l.update.endsTurn() {
		return l.number
	}
	return 0
}

func (r *reading) forward(ctx context.Context, f *fold) error {
	f.at = cmp.Or(f.at, r.at)
	for _, p := range slices.Backward(r.pieces) {
		if p.to < r.start {
			continue
		}
		lines := p.lines
		if lines == nil {
			var err error
			_, lines, err = r.client.lines(ctx, r.want.session, p.from, p.to)
			if goneUntil(err) > p.to && !r.onward {
				f.from, f.began, f.whole, r.whole = p.to+1, p.to+1, true, true
				continue
			}
			if err != nil {
				return err
			}
		}
		for _, raw := range lines {
			if l, ok := readLine(raw); ok && l.number >= r.start {
				f.add(l)
			}
		}
		if !r.keep {
			f.forget(r.source.rows)
		}
	}
	f.last = r.want.to
	turn := r.client.turn
	if r.onward {
		turn = f.turnID
	}
	if f.open != nil {
		f.open.streaming = r.want.live && turn != ""
	}
	return nil
}

func (r *reading) statesAfter(ctx context.Context, f *fold) error {
	if r.want.live || len(f.sent) == 0 {
		return nil
	}
	var found []line
	for to := min(r.client.newest(), r.want.to+linesAfter); to > r.want.to; {
		from, lines, err := r.client.lines(ctx, r.want.session, r.want.to+1, to)
		if goneUntil(err) != 0 {
			break
		}
		if err != nil {
			return err
		}
		var here []line
		for _, raw := range lines {
			l, ok := readLine(raw)
			if ok && l.session == r.want.session && f.sent[l.sentID()] != nil {
				here = append(here, l)
			}
		}
		found, to = append(here, found...), from-1
	}
	for _, l := range found {
		switch {
		case l.update.Kind == "user_message_chunk":
			delete(f.sent, l.sentID())
		case l.update.Kind == "_message_state" && f.sent[l.sentID()] != nil:
			f.messageState(l)
		case l.update.Kind == legionacp.UpdateShellEnded:
			f.dropSent(l.sentID())
		}
	}
	return nil
}

func (l line) sentID() string { return cmp.Or(l.update.Meta.DeliveryID, l.update.MessageID) }

func firstTime(lines []json.RawMessage, start, otherwise int64) int64 {
	for _, raw := range lines {
		if !bytes.Contains(raw, []byte(legionacp.KeyAt)) {
			continue
		}
		if l, ok := readLine(raw); ok && l.number >= start && l.at != 0 {
			return l.at
		}
	}
	return otherwise
}

func (c *client) lines(ctx context.Context, session string, from, to int64) (int64, []json.RawMessage, error) {
	ctx, cancel := c.clock.WithTimeout(ctx, readTimeout)
	defer cancel()
	raw, err := c.conn.Call(ctx, legionacp.MethodSessionHistory, legionacp.SessionHistoryParams{SessionID: session, From: from, To: to})
	if err != nil {
		return 0, nil, fmt.Errorf("read the agent's earlier lines: %w", err)
	}
	var answer legionacp.SessionHistoryResult[json.RawMessage]
	if err := json.Unmarshal(raw, &answer); err != nil {
		return 0, nil, fmt.Errorf("the agent's earlier lines do not decode: %w", err)
	}
	return min(answer.From, to), slices.DeleteFunc(answer.Updates, c.wasTakenBack), nil
}

func (c *client) wasTakenBack(raw json.RawMessage) bool {
	if len(c.takenBack) == 0 {
		return false
	}
	l, _ := readLine(raw)
	return slices.ContainsFunc(c.takenBack, func(back line) bool {
		return l.session == back.session && l.number >= back.update.Meta.From && l.number < back.number
	})
}

func goneUntil(err error) (first int64) {
	var refusal *acp.RequestError
	if errors.As(err, &refusal) {
		var data map[string]json.RawMessage
		_ = json.Unmarshal(refusal.Data, &data)
		_ = json.Unmarshal(data[legionacp.KeyFirst], &first)
	}
	return first
}

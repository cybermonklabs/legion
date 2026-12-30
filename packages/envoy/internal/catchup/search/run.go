package search

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const (
	pageFor    = 15 * time.Second
	workFor    = 13 * time.Second
	searchFor  = 10 * time.Second
	silentFor  = 5 * time.Second
	readWithin = 3 * time.Second
	missAgain  = time.Second
	pullAgain  = 20 * time.Millisecond

	asksMost     = 100
	entriesAtOne = 1000
)

type found struct {
	Message
	read bool
}

type run struct {
	*Searcher
	question         Question
	filters          []string
	began, searchEnd time.Time

	at                  stores.Identity
	from, last, reached uint64
	early, stopped      bool

	found    []found
	withheld []uint64
	missing  []uint64
	size     int

	asks    int
	lacking []uint64
	lacked  time.Time
	texts   []time.Duration
	made    []int
}

func (r *run) api() bus.JetStreamAPI { return bus.JetStreamAPI{Requests: r.log} }

func (r *run) page(ctx context.Context) (Page, error) {
	at, err := r.log.ReadLogIdentity(ctx)
	if err != nil {
		return Page{}, fmt.Errorf("search: read the log's identity: %w", err)
	}
	r.at, r.last = at, at.Info.State.LastSeq
	if after := r.question.After; after != nil && after.LogID != at.Name {
		return Page{LogID: at.Name, OtherLog: true}, nil
	}
	work, cancel := r.clock.WithDeadline(ctx, r.began.Add(workFor))
	defer cancel()
	if err := r.search(work); err != nil {
		return Page{}, err
	}
	now, err := r.log.ReadLogIdentity(ctx)
	if err != nil {
		return Page{}, fmt.Errorf("search: read the log's identity again: %w", err)
	}
	if now.Name != at.Name {
		return Page{}, bus.ErrStreamIdentityChanged
	}
	if now.Info.State.LastSeq < max(r.last, r.reached) {
		return Page{}, bus.ErrStreamWentBack
	}
	return r.result(now.Info.State.FirstSeq)
}

func (r *run) search(ctx context.Context) error {
	whole, err := r.begin(ctx)
	if whole || err != nil {
		return err
	}
	if r.reached < r.last {
		if err := r.plain(ctx); err != nil {
			return err
		}
		r.tail(ctx)
	}
	r.again(ctx, r.lacking)
	r.fetch(ctx)
	return nil
}

func (r *run) begin(ctx context.Context) (whole bool, err error) {
	first := max(r.at.Info.State.FirstSeq, 1)
	switch {
	case r.question.After != nil:
		if r.question.After.Seq > r.last {
			return false, bus.ErrStreamWentBack
		}
		r.beginAt(max(r.question.After.Seq+1, first))
		return false, nil
	case !r.question.Since.IsZero():
		return false, r.since(ctx, first)
	default:
		return r.first(ctx)
	}
}

func (r *run) beginAt(seq uint64) { r.from, r.reached = seq, seq-1 }

func (r *run) since(ctx context.Context, first uint64) error {
	begins := r.last + 1
	value, err := bus.FirstValueSince(ctx, r.api(), bus.Stream, r.question.Since)
	if err == nil {
		begins = min(begins, value.Seq)
	} else if !errors.Is(err, bus.ErrNoMessage) {
		return err
	}
	for back := 0; begins > first && back < asksMost; back++ {
		before, err := r.read(ctx, begins-1)
		if err != nil && !nothingThere(err) {
			return err
		}
		if err == nil && before.StoredAt.Before(r.question.Since) {
			break
		}
		begins--
	}
	r.beginAt(begins)
	return nil
}

func (r *run) plain(ctx context.Context) error {
	from, err := r.open(ctx, r.reached+1, nil)
	if err != nil {
		return err
	}
	moved, count := r.clock.Now(), uint64(0)
	for waits := from.waits(); waits; {
		now := r.clock.Now()
		wait := min(moved.Add(silentFor).Sub(now), r.searchEnd.Sub(now))
		if wait <= 0 {
			return nil
		}
		entries, err := from.pull(ctx, entriesAtOne, wait)
		came := r.clock.Now()
		for _, one := range entries {
			moved = one.at
			if count++; one.count != count || one.Seq <= r.reached {
				return nil
			}
			if r.gap(ctx, min(one.Seq-1, r.last)); r.ended() {
				return nil
			}
			if r.meet(ctx, one.Message, false); r.ended() {
				return nil
			}
		}
		switch {
		case errors.Is(err, nats.ErrNoResponders) && count == 0:
			if err := r.clock.Sleep(ctx, pullAgain); err != nil {
				return err
			}
		case err != nil || len(entries) == 0:
			return nil
		default:
			waits = entries[len(entries)-1].pending > 0
			moved = moved.Add(r.clock.Now().Sub(came))
		}
	}
	return nil
}

func (r *run) ended() bool { return r.stopped || r.reached >= r.last }

func (r *run) judge(ctx context.Context, m Message, read bool) bool {
	if !r.question.asksFor(m.Subject) {
		return true
	}
	switch r.question.Judge(ctx, m.Subject) {
	case Open:
		r.found = append(r.found, found{Message: m, read: read})
		if read {
			r.size += sizeOf(m)
		}
		return true
	case Closed:
		r.withheld = append(r.withheld, m.Seq)
		return true
	default:
		return false
	}
}

func (r *run) meet(ctx context.Context, m Message, read bool) {
	if !r.judge(ctx, m, read) {
		r.reached, r.stopped = m.Seq-1, true
		return
	}
	r.reached = m.Seq
	r.stopped = len(r.found) >= r.question.Limit || r.size >= r.question.Bytes
}

func (r *run) gap(ctx context.Context, to uint64) {
	for seq := r.reached + 1; seq <= to && !r.stopped; seq++ {
		if r.asks == 0 {
			r.stopped = true
			return
		}
		r.asks--
		m, err := r.read(ctx, seq)
		switch {
		case err == nil:
			r.meet(ctx, m, true)
		case nothingThere(err):
			r.lacks(seq)
			r.reached = seq
		default:
			r.stopped = true
		}
	}
}

func (r *run) lacks(numbers ...uint64) {
	r.lacking, r.lacked = append(r.lacking, numbers...), r.clock.Now()
}

func (r *run) tail(ctx context.Context) {
	if r.ended() {
		return
	}
	if r.reached < r.from {
		r.gap(ctx, r.last)
		return
	}
	if r.last-r.reached > uint64(r.asks) {
		return
	}
	var numbers []uint64
	for seq := r.reached + 1; seq <= r.last; seq++ {
		if _, err := r.read(ctx, seq); !nothingThere(err) {
			return
		}
		numbers = append(numbers, seq)
	}
	r.lacks(numbers...)
	r.reached = r.last
}

func (r *run) endBefore(seq uint64) { r.reached = min(r.reached, seq-1) }

func (r *run) again(ctx context.Context, numbers []uint64) {
	if len(numbers) == 0 {
		return
	}
	if r.clock.Sleep(ctx, r.lacked.Add(missAgain).Sub(r.clock.Now())) != nil {
		r.endBefore(numbers[0])
		return
	}
	for _, seq := range numbers {
		if seq > r.reached {
			return
		}
		m, err := r.read(ctx, seq)
		switch {
		case nothingThere(err):
			r.missing = append(r.missing, seq)
		case err != nil || !r.judge(ctx, m, true):
			r.endBefore(seq)
			return
		}
	}
}

func (r *run) fetch(ctx context.Context) {
	r.inOrder()
	var numbers []uint64
	all := r.found
	r.found = nil
	for _, one := range all {
		if one.Seq > r.reached {
			break
		}
		if one.read {
			r.found = append(r.found, one)
			continue
		}
		if r.size >= r.question.Bytes {
			r.endBefore(one.Seq)
			break
		}
		m, err := r.read(ctx, one.Seq)
		switch {
		case err == nil && m.Subject == one.Subject:
			r.found = append(r.found, found{Message: m, read: true})
			r.size += sizeOf(m)
		case nothingThere(err):
			numbers, r.lacked = append(numbers, one.Seq), r.clock.Now()
		default:
			r.endBefore(one.Seq)
		}
	}
	r.again(ctx, numbers)
}

func (r *run) inOrder() {
	slices.SortFunc(r.found, func(a, b found) int { return cmp.Compare(a.Seq, b.Seq) })
}

func (r *run) read(ctx context.Context, seq uint64) (Message, error) {
	select {
	case r.turn <- struct{}{}:
		defer func() { <-r.turn }()
	case <-ctx.Done():
		return Message{}, ctx.Err()
	}
	ctx, cancel := r.clock.WithTimeout(ctx, readWithin)
	defer cancel()
	began := r.clock.Now()
	got, err := bus.ReadExactValue(ctx, r.api(), bus.Stream, seq)
	r.texts = append(r.texts, r.clock.Now().Sub(began))
	if err != nil {
		return Message{}, err
	}
	m := Message{Seq: seq, Subject: got.Value.Subject, Data: got.Value.Data, StoredAt: got.Value.StoredAt}
	if len(got.Value.Header) > 0 {
		if m.Header, err = nats.DecodeHeadersMsg(got.Value.Header); err != nil {
			return Message{}, fmt.Errorf("search: decode the headers of number %d: %w", seq, err)
		}
	}
	return m, nil
}

func nothingThere(err error) bool {
	const generalError = jetstream.ErrorCode(10051)
	var refused *jetstream.APIError
	return errors.Is(err, bus.ErrNoMessage) ||
		errors.As(err, &refused) && refused.ErrorCode == generalError && strings.HasPrefix(refused.Description, "malformed or corrupt message")
}

func sizeOf(m Message) int {
	size := len(m.Subject) + len(m.Data)
	for name, values := range m.Header {
		for _, value := range values {
			size += len(name) + len(value)
		}
	}
	return size
}

func (r *run) result(first uint64) (Page, error) {
	r.inOrder()
	if len(r.found) > r.question.Limit {
		r.endBefore(r.found[r.question.Limit].Seq)
	}
	slices.Sort(r.missing)
	slices.Sort(r.withheld)
	begins, asked := r.from, r.from
	missing := r.missing
	for len(missing) > 0 && missing[0] == begins && begins < first {
		begins, missing = begins+1, missing[1:]
	}
	page := Page{LogID: r.at.Name, Unreadable: ranges(missing), Withheld: r.withheld, Texts: r.texts}
	if r.question.After != nil {
		if asked = r.question.After.Seq + 1; begins > asked {
			page.Expired = &Range{asked, begins - 1}
		}
	}
	for _, one := range r.found {
		page.Messages = append(page.Messages, one.Message)
	}
	page.Reached = math.MaxUint64
	page = page.Before(r.reached + 1)
	page.More = r.early || r.reached < r.last
	if page.More && page.Reached < asked {
		return Page{}, ErrNotMoved
	}
	return page, nil
}

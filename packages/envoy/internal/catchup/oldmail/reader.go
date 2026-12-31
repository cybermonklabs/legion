// Package oldmail reads old mail: copies more than 100,000 numbers behind the end of the mailboxes, and any that their
// leader lacks. One replica at a time reads it for all sessions, through one declared consumer that each of the three
// servers can lead. Package backlog decides what is read next and which session gets what. This package holds the
// connection and the clock.
//
// The consumer is reset only while no pull is open. The first copy after a reset has the delivery number 1, and each
// delivery number is one above the last.
//
// That a server lacks a copy counts only where that server led the consumer from before the reset until after the
// answer. A copy is nowhere only where all three have shown that in one question. A server that is away, or that has
// shown nothing, counts as not asked.
//
// A server ends a pull at once behind the last copy that it has, and one for which it has none only when the time of the
// pull is over. So a question asks each server from the lowest number up, and the first of these ends that server's turn:
// it counts as not asked for that number and all above. A stretch that brings none moves the lead to the next server.
package oldmail

import (
	"context"
	"log/slog"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/topology"
)

// ReaderSilent is the case of a declared consumer that gives no answer or is not there.
const ReaderSilent lists.Case = "reader_silent"

// CopyBytes is what one held copy takes of the memory on average.
const CopyBytes = 7567

type Settings struct {
	Clock  clock.Clock
	Logger *slog.Logger
	Places *stores.Places
	// Bytes is the memory for the copies that the reader holds at once.
	Bytes int
	// Silent hears each time that the declared consumer gives no answer or is not there.
	Silent func(err error)
}

// Reader is the reader of old mail as one replica has it. It answers only while Read runs.
type Reader struct {
	settings Settings

	mu    sync.Mutex
	stand *hold
}

func New(s Settings) *Reader { return &Reader{settings: s} }

// Read reads old mail on conn until ctx ends. Only the replica that holds the right to read may call it, since two
// replicas would move the one consumer under each other.
func (r *Reader) Read(ctx context.Context, conn *nats.Conn) error {
	store, err := stores.New(conn, r.settings.Places, stores.Backlog)
	if err != nil {
		return err
	}
	return r.reads(ctx, store, &consumer{
		conn: conn, places: r.settings.Places, clock: r.settings.Clock,
		own: natsconn.NewOwnDeliveries(native.MailboxStream, topology.CatchupOldMailDurable, r.settings.Logger, r.settings.Clock),
	})
}

func (r *Reader) reads(ctx context.Context, store mailboxes, w wire) error {
	h := newHold(r.settings, store, w, ctx.Done())
	r.stands(h)
	defer r.stands(nil)
	var kept sync.WaitGroup
	kept.Go(func() { h.ticks(ctx) })
	kept.Go(func() { h.looks(ctx) })
	kept.Go(func() { h.watches(ctx) })
	h.reads(ctx)
	kept.Wait()
	return ctx.Err()
}

func (r *Reader) stands(h *hold) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stand = h
}

func (r *Reader) standing() (*hold, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stand == nil {
		return nil, chains.ErrElsewhere
	}
	return r.stand, nil
}

// Run answers what a session lacks of one mailbox.
func (r *Reader) Run(ctx context.Context, q chains.Question) (chains.OldRun, error) {
	h, err := r.standing()
	if err != nil {
		return chains.OldRun{}, err
	}
	return h.run(ctx, q)
}

// Entry is Entries for one number.
func (r *Reader) Entry(ctx context.Context, mailbox stores.Identity, session string, seq uint64) (copies.Entry, chains.Found, error) {
	read, err := r.Entries(ctx, mailbox, []chains.Wanted{{Session: session, Seq: seq}})
	if err != nil {
		return copies.Entry{}, chains.NoAnswer, err
	}
	return read[0].Entry, read[0].Found, nil
}

// Entries asks all three servers for each number of wanted, in one question between two stretches.
func (r *Reader) Entries(ctx context.Context, mailbox stores.Identity, wanted []chains.Wanted) ([]chains.Reading, error) {
	h, err := r.standing()
	if err != nil {
		return nil, err
	}
	numbers := make([]uint64, len(wanted))
	for i, each := range wanted {
		numbers[i] = each.Seq
	}
	found, err := h.asksAll(ctx, mailbox.Name, numbers)
	if err != nil {
		return nil, err
	}
	out := make([]chains.Reading, len(wanted))
	for i, each := range found {
		switch {
		case each.copied != nil:
			out[i].Entry, out[i].Found = entryOf(wanted[i].Session, *each.copied)
		case each.without != servers:
			out[i].Found = chains.NoAnswer
		case each.damaged != nil:
			out[i].Found = chains.Unread
		default:
			out[i].Found = chains.Nowhere
		}
	}
	return out, nil
}

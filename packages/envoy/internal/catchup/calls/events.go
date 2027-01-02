package calls

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/internal/cicopy"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyform"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const eventWait = 5 * time.Second

type ciEvent struct {
	reference cicopy.Reference
	stored    bus.StreamValue
	missing   string
}

type eventReader struct {
	*readCall
	read   func(context.Context, uint64) (bus.StreamValue, error)
	page   search.Page
	size   int
	silent bool
}

func (r *readCall) readEvents(ctx context.Context, read func(context.Context, uint64) (bus.StreamValue, error), ends time.Time, page search.Page) search.Page {
	ctx, cancel := r.settings.Clock.WithDeadline(ctx, ends)
	defer cancel()
	r.events = map[uint64]*ciEvent{}
	var named []int
	for i, message := range page.Messages {
		reference, found := cicopy.ReferenceIn(r.settings.Renames, message.Subject, message.Data)
		if found == cicopy.None {
			continue
		}
		r.events[message.Seq] = &ciEvent{reference: reference, missing: native.SessionReadCIEventUnavailable}
		if found == cicopy.Good {
			named = append(named, i)
		}
	}
	reader := &eventReader{readCall: r, read: read, page: page}
	gone := reader.readEach(ctx, named)
	if len(gone) == 0 || reader.silent || ctx.Err() != nil {
		return reader.page
	}
	if r.settings.Clock.Sleep(ctx, goneAgain) != nil {
		return reader.page
	}
	for _, i := range reader.readEach(ctx, gone) {
		r.events[page.Messages[i].Seq].missing = native.SessionReadCIEventEnded
	}
	return reader.page
}

func (e *eventReader) readEach(ctx context.Context, places []int) (gone []int) {
	isFull := false
	for _, i := range places {
		seq := e.page.Messages[i].Seq
		event := e.events[seq]
		if isFull {
			e.page = e.page.Before(seq)
			return gone
		}
		if !e.silent {
			stored, err := e.ask(ctx, event.reference.RawSequence)
			switch {
			case bus.NothingStored(err):
				gone = append(gone, i)
			case err != nil && !errors.Is(err, bus.ErrBrokenHeader):
				e.silent = true
			default:
				event.stored, event.missing = stored, ""
				e.size += len(stored.Data)
				isFull = e.size >= mailrules.AnswerMaxBytes
			}
		}
		if i > 0 && event.missing != "" && ctx.Err() != nil {
			e.page = e.page.Before(seq)
			return gone
		}
	}
	return gone
}

func (e *eventReader) ask(ctx context.Context, seq uint64) (bus.StreamValue, error) {
	ctx, cancel := e.settings.Clock.WithTimeout(ctx, eventWait)
	defer cancel()
	return e.inTurn(ctx, e.pageTurn, &e.page.Texts, func() (bus.StreamValue, error) { return e.read(ctx, seq) })
}

func (c *Calls) inTurn(ctx context.Context, turn chan struct{}, texts *[]time.Duration, read func() (bus.StreamValue, error)) (bus.StreamValue, error) {
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	case <-ctx.Done():
		return bus.StreamValue{}, ctx.Err()
	}
	began := c.settings.Clock.Now()
	defer func() { *texts = append(*texts, c.settings.Clock.Now().Sub(began)) }()
	return read()
}

func (r *readCall) withEvent(viewer copies.Viewer, logID string, message search.Message, got storedMessage) (storedMessage, bool) {
	event := r.events[message.Seq]
	if event == nil || got.left != "" {
		return got, true
	}
	if present := event.reference.Present; present != "" {
		shown, err := r.sees(viewer, present, message.Data)
		switch {
		case err != nil:
			return got, false
		case shown == nil:
			return storedMessage{seq: got.seq, left: LeftWithheld}, true
		}
	}
	if event.missing != "" {
		got.copied.CIEvent = event.missing
		return got, true
	}
	copied, status, err := r.eventFor(viewer, logID, message, event.reference, event.stored)
	switch {
	case err != nil:
		return got, false
	case status == native.SessionReadOneStatusNotForYou:
		return storedMessage{seq: got.seq, left: LeftWithheld}, true
	case status == native.SessionReadOneStatusTooLarge:
		got.copied.CIEvent = native.SessionReadCIEventTooLarge
	case status == native.SessionReadOneStatusEnded:
		got.copied.CIEvent = native.SessionReadCIEventEnded
	default:
		got.copied = *copied
	}
	return got, true
}

func (c *Calls) eventFor(viewer copies.Viewer, logID string, message search.Message, found cicopy.Reference, stored bus.StreamValue) (*native.SessionMailCopy, string, error) {
	event, is := found.Event(message.StoredAt, stored)
	if !is {
		return nil, native.SessionReadOneStatusEnded, nil
	}
	event.Topic = message.Subject
	text, err := json.Marshal(event)
	if err != nil {
		return nil, "", err
	}
	if text, err = c.sees(viewer, found.Present, text); err != nil || text == nil {
		return nil, native.SessionReadOneStatusNotForYou, err
	}
	frame, _ := copyrules.ReadStoredFrame(message.Subject, message.Data)
	copied, err := copyFrom(viewer, copyform.Message{
		LogID: logID, Seq: message.Seq, StoredAt: message.StoredAt.UnixNano(), Header: message.Header, Frame: frame,
	}, message.Subject, text)
	switch {
	case err != nil:
		return nil, native.SessionReadOneStatusEnded, nil
	case copied.Kind == native.SessionMailCopyKindTooLarge:
		return nil, native.SessionReadOneStatusTooLarge, nil
	}
	return &copied, native.SessionReadOneStatusMessage, nil
}

func (c *Calls) contradictsItsTopic(message search.Message) bool {
	if contracts.GitHubCICopyReferenceStreamSubject(c.settings.Renames.CanonicalTopic(message.Subject)) == "" {
		return false
	}
	_, found := cicopy.ReferenceIn(c.settings.Renames, message.Subject, message.Data)
	return found == cicopy.None || found == cicopy.Broken
}

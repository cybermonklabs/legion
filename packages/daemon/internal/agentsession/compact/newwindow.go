package compact

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
)

type newWindow struct{}

func NewNewWindow() Method { return newWindow{} }

func (newWindow) Name() Name { return Name(event.MethodNewWindow) }

func (newWindow) Available(in Input) (bool, string) {
	var notes, history bool
	for _, tool := range in.Window.Tools {
		switch tool.Name {
		case tools.Notes:
			notes = true
		case tools.History:
			history = true
		}
	}
	if !notes || !history {
		return false, "new window requires the notes and history tools"
	}
	return true, ""
}

func (m newWindow) Run(ctx context.Context, in Input) (Result, error) {
	in.Source = in.Source.Through(in.CoversTo)
	const opening = "A new context window starts here. "
	const history = "Earlier history is readable with the history tool by event range."
	text := opening + "Your working-memory document is empty. " + history
	if in.Notes != nil && in.Notes.Text != "" {
		text = opening + "Your working-memory document, revision " + strconv.FormatInt(in.NotesSeq, 10) +
			", follows. " + history + "\n\n" + in.Notes.Text
	}
	var floor int64
	if in.Source.Checkpoint != nil {
		floor = in.Source.Checkpoint.CoversToSeq
	}
	read, err := latestAnsweredRequest(ctx, &in, floor)
	if err != nil {
		return Result{}, err
	}
	items := make([]event.Item, 1, 1+len(in.TurnInputs))
	items[0] = event.Text(event.RoleUser, text)
	for _, seq := range in.TurnInputs {
		if seq > min(read, in.CoversTo) {
			break
		}
		input, err := newWindowInput(ctx, &in, seq)
		if err != nil {
			return Result{}, fmt.Errorf("read turn input at seq %d: %w", seq, err)
		}
		items = append(items, input.Items...)
	}
	// Unread inputs can be quiet, or waiting to join the turn. None are safe to replace with notes.
	// Scan them after the already-read turn inputs, so an unread turn input only appears once.
	if end := min(floor, in.CoversTo); read < end {
		events, err := in.Log.Range(ctx, in.Session, read+1, end)
		if err != nil {
			return Result{}, fmt.Errorf("read unread inputs through seq %d: %w", end, err)
		}
		items, err = appendUnreadInputs(items, reqctx.Window{Events: events}, read, end)
		if err != nil {
			return Result{}, err
		}
	}
	items, err = appendUnreadInputs(items, in.Source, read, in.CoversTo)
	if err != nil {
		return Result{}, err
	}
	res := Result{WindowItems: items}
	res.TokensAfter, err = in.Estimate(m.Name(), res)
	return res, err
}

func appendUnreadInputs(items []event.Item, w reqctx.Window, read, coversTo int64) ([]event.Item, error) {
	events := w.Events
	if read >= coversTo {
		return items, nil
	}
	start, _ := slices.BinarySearchFunc(events, read+1, compareEventSeq)
	for _, ev := range events[start:] {
		if ev.Seq > coversTo {
			break
		}
		if ev.Kind != event.KindInput {
			continue
		}
		input, err := w.Input(ev)
		if err != nil {
			return nil, fmt.Errorf("decode unread input at seq %d: %w", ev.Seq, err)
		}
		items = append(items, input.Items...)
	}
	return items, nil
}

func latestAnsweredRequest(ctx context.Context, in *Input, floor int64) (int64, error) {
	answered := func(ev event.Event) (int64, bool, error) {
		reply, err := in.Source.Reply(ev)
		if err != nil {
			return 0, false, fmt.Errorf("decode model reply at seq %d: %w", ev.Seq, err)
		}
		return reply.RequestSeq, reply.Fault == nil, nil
	}
	for i := len(in.Source.Events) - 1; i >= 0; i-- {
		ev := in.Source.Events[i]
		if ev.Kind != event.KindModelReply {
			continue
		}
		if seq, ok, err := answered(ev); ok || err != nil {
			return seq, err
		}
	}
	for at := floor; at > 0; {
		ev, found, err := in.Log.Newest(ctx, in.Session, event.KindModelReply, at)
		if err != nil {
			return 0, fmt.Errorf("read latest model reply through seq %d: %w", at, err)
		}
		if !found {
			break
		}
		if seq, ok, err := answered(ev); ok || err != nil {
			return seq, err
		}
		at = ev.Seq - 1
	}
	return 0, nil
}

func newWindowInput(ctx context.Context, in *Input, seq int64) (event.Input, error) {
	events := in.Source.Events
	i, found := slices.BinarySearchFunc(events, seq, compareEventSeq)
	if !found {
		// A previous checkpoint may already cover this turn's input.
		var err error
		events, err = in.Log.Range(ctx, in.Session, seq, seq)
		if err != nil {
			return event.Input{}, err
		}
		if len(events) != 1 {
			return event.Input{}, fmt.Errorf("expected one event, got %d", len(events))
		}
		i = 0
	}
	if events[i].Kind != event.KindInput {
		return event.Input{}, fmt.Errorf("expected %s, got %s", event.KindInput, events[i].Kind)
	}
	return in.Source.Input(events[i])
}

func compareEventSeq(ev event.Event, seq int64) int { return cmp.Compare(ev.Seq, seq) }

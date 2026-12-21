package compact

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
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
	text := "Your working-memory document is empty."
	if in.Notes != nil {
		text = "A new context window starts here. Your working-memory document, revision " +
			strconv.FormatInt(in.NotesSeq, 10) + ", follows. Earlier history is readable with the history tool by event range.\n\n" + in.Notes.Text
	}
	items := make([]event.Item, 1, 1+len(in.TurnInputs))
	items[0] = event.Text(event.RoleUser, text)
	for _, seq := range in.TurnInputs {
		if seq > in.CoversTo {
			break
		}
		input, err := newWindowInput(ctx, &in, seq)
		if err != nil {
			return Result{}, fmt.Errorf("read turn input at seq %d: %w", seq, err)
		}
		items = append(items, input.Items...)
	}
	res := Result{WindowItems: items}
	var err error
	res.TokensAfter, err = in.Estimate(m.Name(), res)
	return res, err
}

func newWindowInput(ctx context.Context, in *Input, seq int64) (event.Input, error) {
	events := in.Source.Events
	i, found := slices.BinarySearchFunc(events, seq, func(ev event.Event, seq int64) int { return cmp.Compare(ev.Seq, seq) })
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
	return event.Decode[event.Input](events[i].Body)
}

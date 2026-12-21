package compact

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestNewWindowCarriesNotes(t *testing.T) {
	t.Parallel()
	sid := uuid.New()
	notes := &event.DocRevision{Doc: event.DocNotes, Text: "Goal: recover the red file.\nNext: read event 2."}
	first := event.Text(event.RoleUser, "Start recovery.")
	steering := event.Item{Type: event.ItemMessage, Role: event.RoleUser, Content: event.Parts{
		{Type: "input_text", Text: "Use this image."},
		{Type: "input_image", ImageURL: "data:image/png;base64,AA=="},
	}}
	tail := newWindowTestInput(t, 9, event.Text(event.RoleUser, "Leave this in the tail."))
	log := &newWindowTestLog{rangeEvents: func(got uuid.UUID, from, to int64) ([]event.Event, error) {
		if got != sid || from != 4 || to != 4 {
			return nil, fmt.Errorf("unexpected range %s [%d, %d]", got, from, to)
		}
		return []event.Event{newWindowTestInput(t, 4, first)}, nil
	}}

	method := NewNewWindow()
	res, err := method.Run(t.Context(), Input{
		Session: sid, CoversTo: 8, Notes: notes, NotesSeq: 3,
		TurnInputs: []int64{4, 8, 9}, Log: log,
		Source: reqctx.Window{
			Checkpoint: &event.Checkpoint{CoversToSeq: 5},
			Events:     []event.Event{newWindowTestInput(t, 6, event.Text(event.RoleUser, "Unrelated input.")), newWindowTestInput(t, 8, steering)},
		},
		Estimate: func(name Name, candidate Result) (int, error) {
			if name != "new_window" {
				t.Fatalf("estimated method = %q, want new_window", name)
			}
			cp := event.Checkpoint{Method: event.Method(name), CoversToSeq: 8, WindowItems: candidate.WindowItems}
			target := reqctx.Target{API: agentloop.OpenAIResponses, Vision: true}
			req, err := reqctx.Build(event.WindowHead{}, reqctx.Window{Checkpoint: &cp, Events: []event.Event{tail}}, target)
			if err != nil {
				return 0, err
			}
			if len(req.Input) != 4 || req.Input[3].Blocks[0].Text != "Leave this in the tail." {
				t.Fatalf("rendered input did not end with the once-only tail: %+v", req.Input)
			}
			return reqctx.EstimateTokens(req, target.API), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.WindowItems) != 3 {
		t.Fatalf("got %d window items, want the notes and the two covered turn inputs", len(res.WindowItems))
	}
	opening := res.WindowItems[0]
	if opening.Type != event.ItemMessage || opening.Role != event.RoleUser || len(opening.Content) != 1 ||
		!strings.Contains(opening.Content[0].Text, "revision 3") ||
		!strings.Contains(opening.Content[0].Text, "history tool by event range") ||
		!strings.HasSuffix(opening.Content[0].Text, notes.Text) {
		t.Fatalf("opening does not present revision 3 of the notes: %+v", opening)
	}
	if !reflect.DeepEqual(res.WindowItems[1:], []event.Item{first, steering}) {
		t.Fatalf("window did not preserve the covered turn inputs in order: %+v", res.WindowItems[1:])
	}
	if res.TokensAfter <= 0 || res.Usage != nil {
		t.Fatalf("tokens after = %d, usage = %+v; want a request estimate without model spend", res.TokensAfter, res.Usage)
	}
}

func TestNewWindowEmptyNotes(t *testing.T) {
	t.Parallel()
	res, err := NewNewWindow().Run(t.Context(), Input{Estimate: func(Name, Result) (int, error) { return 9, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.WindowItems) != 1 || !reflect.DeepEqual(res.WindowItems[0], event.Text(event.RoleUser, "Your working-memory document is empty.")) {
		t.Fatalf("window does not show an empty working-memory document: %+v", res.WindowItems)
	}
}

func TestNewWindowNeedsTools(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tools []agentloop.ToolSpec
		want  bool
	}{
		{name: "both", tools: []agentloop.ToolSpec{{Name: "history"}, {Name: "notes"}}, want: true},
		{name: "no_notes", tools: []agentloop.ToolSpec{{Name: "history"}}},
		{name: "no_history", tools: []agentloop.ToolSpec{{Name: "notes"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			available, why := NewNewWindow().Available(Input{Window: modelcall.Request{Tools: tc.tools}})
			if available != tc.want || (!available && why == "") {
				t.Fatalf("available = %t (%q), want %t with a reason if unavailable", available, why, tc.want)
			}
		})
	}
}

func newWindowTestInput(t *testing.T, seq int64, item event.Item) event.Event {
	t.Helper()
	ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: fmt.Sprintf("input-%d", seq), Source: event.SourceACP, Wake: true, Items: []event.Item{item},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev.Seq = seq
	return ev
}

type newWindowTestLog struct {
	sessionlog.Log
	rangeEvents func(uuid.UUID, int64, int64) ([]event.Event, error)
}

func (l *newWindowTestLog) Range(_ context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	return l.rangeEvents(sid, from, to)
}

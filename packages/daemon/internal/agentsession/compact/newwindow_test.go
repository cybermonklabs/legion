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
	read := event.Text(event.RoleUser, "A quiet input the model read.")
	unread := event.Text(event.RoleUser, "A quiet input no model read.")
	steering := event.Item{Type: event.ItemMessage, Role: event.RoleUser, Content: event.Parts{
		{Type: "input_text", Text: "Use this image."},
		{Type: "input_image", ImageURL: "data:image/png;base64,AA=="},
	}}
	tail := newWindowTestInput(t, 11, event.Text(event.RoleUser, "Leave this in the tail."))
	log := &newWindowTestLog{rangeEvents: func(got uuid.UUID, from, to int64) ([]event.Event, error) {
		if got != sid || from != 4 || to != 4 {
			return nil, fmt.Errorf("unexpected range %s [%d, %d]", got, from, to)
		}
		return []event.Event{newWindowTestInput(t, 4, first)}, nil
	}}

	source := reqctx.Window{Checkpoint: &event.Checkpoint{CoversToSeq: 5}}
	for _, ev := range []event.Event{
		newWindowTestInput(t, 6, read),
		newWindowTestReply(t, 7, 6, nil),
		newWindowTestInput(t, 8, unread),
		newWindowTestReply(t, 9, 8, &event.Fault{Detail: "overloaded"}),
		newWindowTestInput(t, 10, steering),
		tail,
		newWindowTestReply(t, 12, 11, nil),
	} {
		source.Append(ev)
	}
	method := NewNewWindow()
	res, err := method.Run(t.Context(), Input{
		Session: sid, CoversTo: 10, Notes: notes, NotesSeq: 3,
		TurnInputs: []int64{4, 10, 11}, Log: log,
		Source: source,
		Estimate: func(name Name, candidate Result) (int, error) {
			if name != "new_window" {
				t.Fatalf("estimated method = %q, want new_window", name)
			}
			cp := event.Checkpoint{Method: event.Method(name), CoversToSeq: 10, WindowItems: candidate.WindowItems}
			target := reqctx.Target{API: agentloop.OpenAIResponses, Vision: true}
			req, err := reqctx.Build(event.WindowHead{}, reqctx.Window{Checkpoint: &cp, Events: []event.Event{tail}}, target)
			if err != nil {
				return 0, err
			}
			if len(req.Input) != 5 || req.Input[4].Blocks[0].Text != "Leave this in the tail." {
				t.Fatalf("rendered input did not contain the opening, three covered inputs, and once-only tail: %+v", req.Input)
			}
			return reqctx.EstimateTokens(req, target.API), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.WindowItems) != 4 {
		t.Fatalf("got %d window items, want the notes, the two covered turn inputs, and the unread input", len(res.WindowItems))
	}
	opening := res.WindowItems[0]
	if opening.Type != event.ItemMessage || opening.Role != event.RoleUser || len(opening.Content) != 1 ||
		!strings.Contains(opening.Content[0].Text, fmt.Sprint(3)) ||
		!strings.HasSuffix(opening.Content[0].Text, notes.Text) {
		t.Fatalf("opening does not present revision 3 of the notes: %+v", opening)
	}
	if !reflect.DeepEqual(res.WindowItems[1:], []event.Item{first, unread, steering}) {
		t.Fatalf("window did not preserve the turn's inputs and the unread input in order: %+v", res.WindowItems[1:])
	}
	if res.TokensAfter <= 0 || res.Usage != nil {
		t.Fatalf("tokens after = %d, usage = %+v; want a request estimate without model spend", res.TokensAfter, res.Usage)
	}
}

func TestNewWindowEmptyNotes(t *testing.T) {
	t.Parallel()
	var opening event.Item
	for _, notes := range []*event.DocRevision{nil, {Doc: event.DocNotes}} {
		res, err := NewNewWindow().Run(t.Context(), Input{Notes: notes, NotesSeq: 31, Estimate: func(Name, Result) (int, error) { return 9, nil }})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.WindowItems) != 1 || res.WindowItems[0].Type != event.ItemMessage || res.WindowItems[0].Role != event.RoleUser ||
			len(res.WindowItems[0].Content) != 1 || res.WindowItems[0].Content[0].Text == "" ||
			strings.Contains(res.WindowItems[0].Content[0].Text, "31") {
			t.Fatalf("notes %+v: want one opening without a revision, got %+v", notes, res.WindowItems)
		}
		if notes == nil {
			opening = res.WindowItems[0]
		} else if !reflect.DeepEqual(opening, res.WindowItems[0]) {
			t.Fatalf("a cleared document opens differently from no document: %+v", res.WindowItems)
		}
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

func newWindowTestReply(t *testing.T, seq, requestSeq int64, fault *event.Fault) event.Event {
	t.Helper()
	ev, err := event.New(event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, RequestSeq: requestSeq, Fault: fault})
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

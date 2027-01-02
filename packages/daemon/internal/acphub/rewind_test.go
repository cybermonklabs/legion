package acphub_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
)

func (r *rig) turn(turn, message, writer string) {
	r.hub.TurnStarted(turn, message)
	r.hub.Message(acphub.Message{ID: message, Actor: writer, Blocks: []acp.ContentBlock{acp.TextBlock(message)}})
}

func (r *rig) offers(cursor string) {
	r.update(session, fmt.Sprintf(`{"sessionUpdate":"cursor_update","cursorId":%q,"capabilities":{"fork":{},"rewind":{}},"anchor":{"type":"agent_message","messageId":"a-1","position":"after"}}`, cursor))
}

func (r *rig) rewound(back acphub.Rewind) []string {
	point, _ := r.hub.Before(back)
	return r.hub.Rewound(back, point)
}

func (r *rig) wantBefore(back acphub.Rewind, want string) {
	r.t.Helper()
	got := "none"
	if point, found := r.hub.Before(back); found {
		got = fmt.Sprint(point.Message, " ", point.Newer)
	}
	if got != want {
		r.t.Errorf("for %+v the hub has %q, want %q", back, got, want)
	}
}

func TestACursorNamesTheMessageThatItTakesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c, _ := r.join("write")
		r.turn("t-1", "m-1", ana)
		r.hub.TurnEnded("t-1", "m-1", acp.StopReasonEndTurn)
		r.hub.TurnStarted("t-2", "m-2")
		r.hub.Message(acphub.Message{ID: "job-1", Actor: legionacp.ActorLegion, Blocks: []acp.ContentBlock{acp.TextBlock("The stop ended a job.")}})
		r.hub.Message(acphub.Message{ID: "m-2", Actor: ana, Blocks: []acp.ContentBlock{acp.TextBlock("Do it."), acp.TextBlock("Now.")}})
		r.offers("before:2")
		r.update(session, `{"sessionUpdate":"cursor_update","cursorId":"after:2","capabilities":{"fork":{}}}`)
		var cursors []string
		for range 9 {
			if l := c.line(); l.Update.Kind == legionacp.UpdateCursor {
				cursors = append(cursors, fmt.Sprint(l.Update.Cursor, " of ", l.Update.Meta.Delivery))
			}
		}
		if want := []string{"before:2 of m-2", "after:2 of "}; !slices.Equal(cursors, want) {
			t.Fatalf("the client got the cursors %q, want %q", cursors, want)
		}
		r.wantBefore(acphub.Rewind{Cursor: "before:2", Head: 9, Actor: ana}, "m-2 false")
		r.wantBefore(acphub.Rewind{Cursor: "after:2", Head: 9, Actor: ana}, "none")
		r.wantBefore(acphub.Rewind{Cursor: "before:9", Head: 9, Actor: ana}, "none")
		if got := r.rewound(acphub.Rewind{Cursor: "before:2", Actor: ana}); !slices.Equal(got, []string{"job-1", "m-2"}) {
			t.Fatalf("the messages %q went, want the one that the prompt began with too", got)
		}
		if l := c.line(); l.Update.Kind != legionacp.UpdateSessionRewound || l.Update.Cursor != "before:2" || l.Update.Meta.From != 5 || l.Update.Meta.Actor != ana {
			t.Fatalf("the client got %+v, want that the lines from 5 on are not in the conversation", l)
		}
	})
}

func TestAMessageThatWaitedForATurnGoesWithIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c, _ := r.join("write")
		r.turn("t-1", "m-1", ana)
		r.turn("t-2", "m-2", ana)
		r.hub.Message(acphub.Message{ID: "m-3", Actor: ben, Blocks: []acp.ContentBlock{acp.TextBlock("Use main.")}})
		r.turn("t-3", "m-4", ana)
		r.offers("before:4")
		for range 8 {
			c.line()
		}
		back := acphub.Rewind{Cursor: "before:4", Head: 9, Actor: ana}
		point, _ := r.hub.Before(back)
		if got := r.hub.Rewound(back, point, "m-3"); !slices.Equal(got, []string{"m-3", "m-4"}) {
			t.Fatalf("the messages %q went, want m-3, which the program put behind m-4, and m-4", got)
		}
		if l := c.line(); string(l.Update.Meta.Deliveries) != `["m-3","m-4"]` || l.Update.Meta.From != 7 {
			t.Fatalf("the client got %+v, want m-3 and m-4, and the lines from 7 on", l)
		}
		if got := r.hub.After(acphub.Point{}); !slices.Equal(got, []string{"m-1", "m-2"}) {
			t.Errorf("the messages %q are left, want m-1 and m-2", got)
		}
	})
}

func TestACursorOfTheSavedConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		message := func(id string, block int) json.RawMessage {
			return json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":{"sessionUpdate":"user_message_chunk","messageId":%q,"content":{"type":"text","text":"block %d"}}}`, session, id, block))
		}
		before := func(session, id string) {
			r.update(session, fmt.Sprintf(`{"sessionUpdate":"cursor_update","cursorId":"before:%s","capabilities":{"rewind":{}},"anchor":{"type":"user_message","messageId":%q,"position":"before"}}`, id, id))
		}
		r.hub.Update(message("p-1", 0))
		before(session, "p-1")
		for block := range 2 {
			r.hub.Again(message("p-2", block), acphub.Message{ID: "m-2", Actor: ben}, time.Time{})
		}
		before(session, "p-2")
		r.update("child", `{"sessionUpdate":"user_message_chunk","messageId":"p-3","content":{"type":"text","text":"for the subagent"}}`)
		r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
		c, _ := r.join("write")
		_, lines := c.history(1, 5)
		if first, second := lines[1].Update, lines[4].Update; first.Meta.Delivery != "" || second.Meta.Delivery != "m-2" {
			t.Fatalf("the cursors name %q and %q, want only m-2", first.Meta.Delivery, second.Meta.Delivery)
		}
		r.wantBefore(acphub.Rewind{Cursor: "before:p-1", Head: 6, Actor: ana}, " false")
		r.wantBefore(acphub.Rewind{Cursor: "before:p-2", Head: 5, Actor: ana}, "m-2 false")
		if got := r.rewound(acphub.Rewind{Cursor: "before:p-1", Actor: ana}); !slices.Equal(got, []string{"m-2"}) {
			t.Fatalf("the messages %q went, want m-2", got)
		}
		if l := c.line(); l.Update.Meta.From != 1 {
			t.Fatalf("the client got %+v, want the lines from 1 on", l)
		}
		r.wantBefore(acphub.Rewind{Cursor: "before:p-2", Head: 7, Actor: ana}, "none")
	})
}

func TestTwoMessagesInOneRowOfTheSavedConversationGoTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		for block, message := range []string{"m-1", "m-2", "m-2"} {
			r.hub.Again(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":{"sessionUpdate":"user_message_chunk","messageId":"p-1","content":{"type":"text","text":"block %d"}}}`, session, block)), acphub.Message{ID: message, Actor: ana}, time.Time{})
		}
		r.update(session, `{"sessionUpdate":"cursor_update","cursorId":"before:p-1","capabilities":{"rewind":{}},"anchor":{"type":"user_message","messageId":"p-1","position":"before"}}`)
		r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
		c, _ := r.join("write")
		if got := r.rewound(acphub.Rewind{Cursor: "before:p-1", Actor: ana}); !slices.Equal(got, []string{"m-1", "m-2"}) {
			t.Fatalf("the messages %q went, want both of the row", got)
		}
		if l := c.line(); l.Update.Meta.From != 1 {
			t.Fatalf("the client got %+v, want the lines from 1 on", l)
		}
	})
}

func TestACursorNamesTheMessageAfterANoteInItsRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		block := func(text string) json.RawMessage {
			return json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":{"sessionUpdate":"user_message_chunk","messageId":"p-1","content":{"type":"text","text":%q}}}`, session, text))
		}
		r.hub.Update(block("what a command printed"))
		r.hub.Again(block("a note"), acphub.Message{ID: "note-1", Actor: legionacp.ActorLegion}, time.Time{})
		r.hub.Again(block("the message"), acphub.Message{ID: "m-1", Actor: ana}, time.Time{})
		r.update(session, `{"sessionUpdate":"cursor_update","cursorId":"before:p-1","capabilities":{"rewind":{}},"anchor":{"type":"user_message","messageId":"p-1","position":"before"}}`)
		r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
		c, _ := r.join("write")
		if _, lines := c.history(1, 4); lines[3].Update.Meta.Delivery != "m-1" {
			t.Fatalf("the cursor names %q, want m-1", lines[3].Update.Meta.Delivery)
		}
		if got := r.rewound(acphub.Rewind{Cursor: "before:p-1", Actor: ana}); !slices.Equal(got, []string{"note-1", "m-1"}) {
			t.Fatalf("the messages %q went, want the note and m-1", got)
		}
		if l := c.line(); l.Update.Meta.From != 1 {
			t.Fatalf("the client got %+v, want the lines from the first of the row on", l)
		}
	})
}

func TestAMessageThatWentInAfterALaterOneIsTakenBackAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.turn("t-1", "m-1", ana)
		r.turn("t-2", "m-2", ana)
		r.turn("t-3", "m-1", ana)
		c, _ := r.join("write")
		r.offers("before:3")
		c.line()
		if got := r.rewound(acphub.Rewind{Cursor: "before:3", Actor: ana}); !slices.Equal(got, []string{"m-1"}) {
			t.Fatalf("the messages %q went, want m-1 alone", got)
		}
		if l := c.line(); l.Update.Meta.From != 5 {
			t.Fatalf("the client got %+v, want the lines from the start of the last turn on", l)
		}
	})
}

func TestAMessageThatSomebodyElseSentMeanwhile(t *testing.T) {
	for writer, want := range map[string]bool{ana: false, ben: true, legionacp.ActorLegion: true, "": true} {
		t.Run(writer, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := opened(t)
				r.turn("t-1", "m-1", ana)
				r.offers("before:1")
				r.hub.Message(acphub.Message{ID: "m-2", Actor: writer, Blocks: []acp.ContentBlock{acp.TextBlock("Wait.")}})
				r.wantBefore(acphub.Rewind{Cursor: "before:1", Head: 3, Actor: ana}, fmt.Sprint("m-1 ", want))
				r.wantBefore(acphub.Rewind{Cursor: "before:1", Head: 4, Actor: ana}, "m-1 false")
				r.wantBefore(acphub.Rewind{Cursor: "before:1", Head: 3}, "m-1 true")
			})
		})
	}
}

func TestWhatWasTakenBackDoesNotComeAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		for _, n := range []string{"1", "2", "3"} {
			r.turn("t-"+n, "m-"+n, ana)
			r.offers("before:" + n)
		}
		r.hub.MessageState("m-3", legionacp.MessageDropped)
		r.wantBefore(acphub.Rewind{Cursor: "before:3", Head: 10, Actor: ana}, "none")
		if got := r.rewound(acphub.Rewind{Cursor: "before:2", Actor: ana}); !slices.Equal(got, []string{"m-2"}) {
			t.Fatalf("the messages %q went, want m-2 and not the one that a stop dropped", got)
		}
		r.wantBefore(acphub.Rewind{Cursor: "before:2", Head: 11, Actor: ana}, "none")
		r.wantBefore(acphub.Rewind{Cursor: "before:1", Head: 0, Actor: ben}, "m-1 true")
		r.wantBefore(acphub.Rewind{Cursor: "before:1", Head: 2, Actor: ben}, "m-1 false")
		r.offers("before:late")
		r.wantBefore(acphub.Rewind{Cursor: "before:late", Head: 12, Actor: ana}, "none")
		r.rewound(acphub.Rewind{Cursor: "before:1", Actor: ben})
		_, state := r.join("watch")
		var rewound []string
		for _, held := range state.Meta.State {
			if l := parsed(t, held); l.Update.Kind == legionacp.UpdateSessionRewound {
				rewound = append(rewound, fmt.Sprint(l.Update.Cursor, " from ", l.Update.Meta.From, " by ", l.Update.Meta.Actor, " in ", l.Meta.Line))
			}
		}
		if want := []string{"before:2 from 5 by " + ana + " in 11", "before:1 from 2 by " + ben + " in 13"}; !slices.Equal(rewound, want) {
			t.Fatalf("a client that joins reads %q, want %q", rewound, want)
		}
	})
}

func TestTheLineOfATakeBackNamesTheMessagesThatWent(t *testing.T) {
	for name, tc := range map[string]struct {
		known []string
		want  string
	}{
		"with their IDs":            {[]string{"m-1", "m-2"}, `["m-1","m-2"]`},
		"when the hub knows no IDs": {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.update(session, `{"sessionUpdate":"user_message_chunk","messageId":"p-1","content":{"type":"text","text":"old"}}`)
				r.update(session, `{"sessionUpdate":"cursor_update","cursorId":"before:p-1","capabilities":{"rewind":{}},"anchor":{"type":"user_message","messageId":"p-1","position":"before"}}`)
				r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
				for _, message := range tc.known {
					r.turn("of "+message, message, ana)
				}
				c, _ := r.join("write")
				r.rewound(acphub.Rewind{Cursor: "before:p-1", Actor: ana})
				_, state := r.join("watch")
				if len(state.Meta.State) != 1 {
					t.Fatalf("a client that joins reads %s, want that the messages went", state.Meta.State)
				}
				for where, got := range map[string]line{"the line": c.line(), "the state of a join": parsed(t, state.Meta.State[0])} {
					if got.Update.Kind != legionacp.UpdateSessionRewound || string(got.Update.Meta.Deliveries) != tc.want {
						t.Errorf("%s is %+v with the messages %s, want %s", where, got, got.Update.Meta.Deliveries, tc.want)
					}
				}
			})
		})
	}
}

func TestWhoMayTakeAMessageBack(t *testing.T) {
	for name, tc := range map[string]struct {
		access string
		params map[string]any
		code   int
	}{
		"a person who writes":    {"write", map[string]any{legionacp.KeyHeadSeq: 7}, 0},
		"without the last line":  {"write", map[string]any{}, -32602},
		"a last line in words":   {"write", map[string]any{legionacp.KeyHeadSeq: "seven"}, -32602},
		"in the name of another": {"write", map[string]any{legionacp.KeyHeadSeq: 7, legionacp.KeyActingFor: ben}, -32602},
		"a person who watches":   {"watch", map[string]any{legionacp.KeyHeadSeq: 7}, legionacp.CodeNotAuthorized},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := opened(t)
				r.agent.rewind = func(acphub.Rewind) (legionacp.RewindResult, *acp.RequestError) {
					return legionacp.RewindResult{Reason: legionacp.ReasonNewerMessage}, nil
				}
				c := r.joinAs(ana, tc.access)
				params := map[string]any{"sessionId": session, "cursorId": "before:1", "_meta": tc.params}
				if tc.code != 0 {
					if refusal := c.refused(legionacp.MethodRewind, params); refusal.Code != tc.code || len(r.agent.changes) != 0 {
						t.Fatalf("got the error %v, and the agent got %q, want %d", refusal, r.agent.changes, tc.code)
					}
					return
				}
				if m := c.answer(c.ask(legionacp.MethodRewind, params)); string(m.Result) != `{"rewound":false,"reason":"newer_message"}` {
					t.Fatalf("got %s (%v)", m.Result, m.Error)
				}
				if want := []string{"rewind to before:1 after line 7 by " + ana}; !slices.Equal(r.agent.changes, want) {
					t.Fatalf("the agent got %q, want %q", r.agent.changes, want)
				}
			})
		})
	}
}

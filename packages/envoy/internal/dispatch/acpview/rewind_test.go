//go:build testhooks

package acpview

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (l *launcher) takesBack(from int) {
	l.t.Helper()
	update := fmt.Sprintf(`{"sessionUpdate":"session_rewound","cursorId":"before:x","_meta":{"dev.theorem.legion/from":%d,"dev.theorem.legion/actingFor":%q}}`, from, ana)
	l.mu.Lock()
	line := fmt.Sprintf(`{"sessionId":"root","update":%s,"_meta":{"dev.theorem.legion/line":%d}}`, update, len(l.lines)+1)
	l.state = append(l.state, json.RawMessage(line))
	l.mu.Unlock()
	l.say(programSession, update)
}

func canBeTakenBack(message, cursor string) string {
	return fmt.Sprintf(`{"sessionUpdate":"cursor_update","cursorId":%q,"capabilities":{"rewind":{}},"_meta":{"dev.theorem.legion/deliveryId":%q}}`, cursor, message)
}

func firstTurn(l *launcher) {
	l.say(programSession, turnStarted("t1"), person("m-1", "First"), canBeTakenBack("m-1", "before:1"), said("a-1", "One."), turnEnded("t1", "end_turn"))
}

func secondTurn(l *launcher) {
	l.say(programSession, turnStarted("t2"), person("m-2", "Second"), canBeTakenBack("m-2", "before:2"), said("a-2", "Two."), asked("c-2"), turnEnded("t2", "cancelled"))
}

func thirdTurn(l *launcher) {
	l.say(programSession, turnStarted("t3"), person("m-3", "Third"), said("a-3", "Three."), asked("c-3"), turnEnded("t3", "cancelled"))
}

func (l *launcher) changes() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sets)
}

func TestWhatWasTakenBackIsAsIfItWasNeverSaid(t *testing.T) {
	t.Parallel()
	for _, rows := range []int{1, 2, 3, 200} {
		for _, partBytes := range []int{1, 400, 1 << 20} {
			t.Run(fmt.Sprintf("pages of %d, parts of %d", rows, partBytes), func(t *testing.T) {
				shown := func(turns ...func(*launcher)) string {
					l := startLauncher(t)
					l.partBytes = partBytes
					for _, turn := range turns {
						turn(l)
					}
					source := newSource(t, l, agentstream.NewMemory())
					source.rows = rows
					replay := watch(t, source).replay()
					got := newScreen(t).apply(replay.Frames)
					if replay.Earlier != nil {
						for cursor := *replay.Earlier; cursor != ""; {
							var frames []json.RawMessage
							frames, cursor = page(t, source, cursor)
							got.apply(frames)
						}
					}
					if turn := got.state["turn"]; turn["running"] != false {
						t.Errorf("the page shows a turn that runs: %v", turn)
					}
					return got.text()
				}
				want := shown(firstTurn, thirdTurn)
				got := shown(firstTurn, secondTurn, func(l *launcher) { l.takesBack(6) }, thirdTurn)
				if got != want {
					t.Errorf("with a turn that was taken back the page shows\n%s\nwant\n%s", got, want)
				}
				again := shown(firstTurn, secondTurn, func(l *launcher) { l.takesBack(6) }, secondTurn, func(l *launcher) { l.takesBack(1) }, firstTurn, thirdTurn)
				if again != want {
					t.Errorf("with two turns that were taken back the page shows\n%s\nwant\n%s", again, want)
				}
			})
		}
	}
}

func TestAnOpenPageStartsAgainWhenAMessageIsTakenBack(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	firstTurn(l)
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 2
	v := watch(t, source)
	before := v.replay()
	got := newScreen(t).apply(before.Frames)
	secondTurn(l)
	v.waitFor("the second turn", got, func() bool { return got.results["c-2"].Kind != "" })
	old := place{log: "log-1", line: 4, picture: noPicture}.cursor()
	if _, err := source.History(t.Context(), dispatchSession, old); err != nil {
		t.Errorf("a place before the message is taken back = %v, want its rows", err)
	}
	l.takesBack(6)
	v.waitForTheEnd()
	if _, dials := l.counted(); dials != 1 {
		t.Errorf("the page starts again after %d dials, want 1", dials)
	}
	v.stop()
	after := watch(t, source).replay()
	if after.Conversation.ID == before.Conversation.ID {
		t.Errorf("the conversation is still %q, so the page would keep what was taken back", after.Conversation.ID)
	}
	got.startsAgain(after).want(onlyTheFirstTurn)
	if before.Earlier != nil {
		t.Fatal("the first page was not all of the conversation")
	}
	if _, err := source.History(t.Context(), dispatchSession, old); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("a place from before = %v, want %v", err, agentstream.ErrNoResponder)
	}
}

const onlyTheFirstTurn = `
user (message m-1) (user ana@example.com)
  text: First
assistant
  text: One.`

func TestAPageThatWasAwayWhileAMessageWasTakenBack(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	firstTurn(l)
	l.say(programSession, turnStarted("t2"), person("m-2", "Second"), canBeTakenBack("m-2", "before:2"), said("a-2", "Two."))
	source := newSource(t, l, agentstream.NewMemory())
	v := watch(t, source)
	got := newScreen(t).apply(v.replay().Frames)
	if got.state["turn"]["running"] != true {
		t.Fatalf("before the page went away its turn is %v, want one that runs", got.state["turn"])
	}
	v.stop()
	l.say(programSession, turnEnded("t2", "cancelled"))
	l.takesBack(6)
	got.startsAgain(watch(t, source).replay()).want(onlyTheFirstTurn)
	if got.state["turn"]["running"] != false {
		t.Errorf("after the page came back its turn is %v, want none that runs", got.state["turn"])
	}
}

func kidRuns(l *launcher) {
	l.say(programSession, `{"sessionUpdate":"subagent_update","sessionId":"kid","title":"Count","state":{"state":"running"}}`)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state = append(l.state, l.lines[len(l.lines)-1])
}

func (s *screen) kid() map[string]any {
	kids, _ := s.state["subagents"]["subagents"].([]any)
	if len(kids) == 0 {
		return nil
	}
	return kids[0].(map[string]any)
}

func TestASubagentThatRunsStaysOnThePageAfterATakingBack(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	firstTurn(l)
	kidRuns(l)
	source := newSource(t, l, agentstream.NewMemory())
	open, away := watch(t, source), watch(t, source)
	opens, aways := newScreen(t).apply(open.replay().Frames), newScreen(t).apply(away.replay().Frames)
	for _, from := range []int{7, 14, 6} {
		secondTurn(l)
		open.waitFor("the second turn", opens, func() bool { return opens.results["c-2"].Kind != "" })
		away.stop()
		l.takesBack(from)
		open.waitForTheEnd()
		open.stop()
		open, away = watch(t, source), watch(t, source)
		opens.startsAgain(open.replay())
		aways.startsAgain(away.replay())
		for name, page := range map[string]*screen{"the open page": opens, "the page that was away": aways} {
			if kid := page.kid(); kid["state"] != "running" || kid["id"] != "kid" {
				t.Errorf("after the taking back from line %d %s has the subagent as %v, want one that runs", from, name, kid)
			}
		}
	}
}

func TestATakingBackLeavesTheConversationOfASubagentAsItIs(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	firstTurn(l)
	kidRuns(l)
	l.say("kid", person("k-1", "Count."), said("k-2", "One."))
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 1
	listed := func() string {
		v := watch(t, source)
		defer v.stop()
		place, _ := newScreen(t).apply(v.replay().Frames).kid()["transcriptCursor"].(string)
		return place
	}
	newest := listed()
	_, earlier := page(t, source, newest)
	l.say(programSession, turnStarted("t2"), person("m-2", "Second"))
	l.say("kid", person("k-3", "Go on."), said("k-4", "Two."))
	l.say(programSession, turnEnded("t2", "cancelled"))
	transcript := func(place string) string {
		got := newScreen(t)
		for place != "" {
			var frames []json.RawMessage
			frames, place = page(t, source, place)
			got.apply(frames)
		}
		return got.text()
	}
	all, first := transcript(newest), transcript(earlier)
	if !strings.Contains(all, "Two.") || !strings.Contains(first, "Count.") {
		t.Fatalf("before the taking back the conversation is\n%s\nand its earlier part\n%s", all, first)
	}
	for _, from := range []int{10, 6} {
		l.takesBack(from)
		if got := listed(); got != newest {
			t.Errorf("after the taking back from line %d the list has the place %q, want %q as before", from, got, newest)
		}
		if got := transcript(newest); got != all {
			t.Errorf("after the taking back from line %d the conversation is\n%s\nwant\n%s", from, got, all)
		}
		if got := transcript(earlier); got != first {
			t.Errorf("after the taking back from line %d the earlier part is\n%s\nwant\n%s", from, got, first)
		}
	}
}

func (v *viewer) waitForTheEnd() {
	v.t.Helper()
	testwait.Eventually(v.t, "the page starts again", func() bool {
		v.source.clock.(*clocktest.Fake).Advance(250 * time.Millisecond)
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.ended == 1
	})
}

func TestAMessageThatIsTakenBackWhileAPageOpens(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]int{"with its lines held": 4 << 20, "with too many lines to hold": 1} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			firstTurn(l)
			l.reading = func() {
				secondTurn(l)
				l.takesBack(6)
			}
			source := newSource(t, l, agentstream.NewMemory())
			source.longRead = held
			v := watch(t, source)
			v.replay()
			v.waitForTheEnd()
		})
	}
}

func TestAPersonTakesAMessageBack(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ answer, refusal, want string }{
		"and it is out of the conversation":      {answer: `{"rewound":true}`},
		"after somebody else wrote":              {answer: `{"rewound":false,"reason":"newer_message"}`, want: "Somebody else wrote to the agent after that. Read it, and then try again."},
		"while a job of the agent runs":          {answer: `{"rewound":false,"reason":"background_work"}`, want: "A background job of the agent still runs. Try again when it has ended."},
		"while the turn does not end":            {answer: `{"rewound":false,"reason":"busy"}`, want: "The agent did not end its turn in time. Try again."},
		"from before the conversation was short": {answer: `{"rewound":false,"reason":"before_compaction"}`, want: "This message cannot be taken back."},
		"a second time":                          {refusal: `{"code":-32602,"message":"Invalid params"}`, want: "This message cannot be taken back."},
		"where the login may not write":          {refusal: `{"code":-32002,"message":"This client only watches"}`, want: "This client only watches"},
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			firstTurn(l)
			l.rewound, l.refusal = row.answer, row.refusal
			_, err := newSource(t, l, agentstream.NewMemory()).TakeBack(t.Context(), dispatchSession, "before:1", 1_798_605_000_000_004, ana)
			var refused *agentstream.Refused
			if row.want == "" && err != nil || row.want != "" && (!errors.As(err, &refused) || refused.Reason != row.want) {
				t.Errorf("TakeBack = %v, want the refusal %q", err, row.want)
			}
			if got := l.changes(); len(got) != 1 || got[0] != "write "+ana+" takes back before:1 of root, having line 4" {
				t.Errorf("the launcher got %q", got)
			}
		})
	}
}

func TestTakingBackNamesTheMessagesThatWent(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.rewound = `{"rewound":true}`
	l.rewinds = `{"sessionId":"root","update":{"sessionUpdate":"session_rewound","cursorId":"before:1","_meta":{"dev.theorem.legion/from":1,"dev.theorem.legion/deliveryIds":["m-1","m-2@2026-12-30T05:01:12.123456Z"]}},"_meta":{"dev.theorem.legion/line":1}}`
	gone, err := newSource(t, l, agentstream.NewMemory()).TakeBack(t.Context(), dispatchSession, "before:1", 1_798_605_000_000_004, ana)
	if want := []string{"m-1", "m-2"}; err != nil || !slices.Equal(gone, want) {
		t.Errorf("TakeBack = %q, %v, want %q", gone, err, want)
	}
}

func TestAMessageThatNobodyConfirmsAsTakenBack(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{"because the connection ended": "", "because the answer cannot be read": `[]`} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.hangsUp, l.rewound = answer == "", answer
			_, err := newSource(t, l, agentstream.NewMemory()).TakeBack(t.Context(), dispatchSession, "before:1", 1_798_605_000_000_004, ana)
			if !errors.Is(err, agentstream.ErrNoAnswer) {
				t.Errorf("TakeBack = %v, want %v", err, agentstream.ErrNoAnswer)
			}
		})
	}
	l := startLauncher(t)
	l.gone = true
	if _, err := newSource(t, l, agentstream.NewMemory()).TakeBack(t.Context(), dispatchSession, "before:1", 1, ana); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("of a session that nobody serves, TakeBack = %v, want %v", err, agentstream.ErrNoResponder)
	}
}

func TestAMessageThatIsTakenBackDuringItsTurnEndsWhatRan(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), person("m-1", "First"), said("a-1", "Reading."), asked("c-1"), person("m-2", "Second"), said("a-2", "Two."), turnEnded("t1", "cancelled"))
	l.takesBack(5)
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
user (message m-1) (user ana@example.com)
  text: First
assistant
  text: Reading.
  bash { "command": "c-1" }
result c-1 failed: Stopped before it ended.`)
}

func TestAnOpenPageLearnsThatAMessageCanBeTakenBack(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	got := newScreen(t).apply(v.replay().Frames)
	cursor := func() string {
		for _, row := range got.rows {
			return row.Message.TakeBack
		}
		return "no row"
	}
	l.say(programSession, turnStarted("t1"), person("m-1", "First"))
	v.waitFor("the message", got, func() bool { return cursor() == "" })
	l.say(programSession, canBeTakenBack("m-1", "before:1"))
	v.waitFor("the message's cursor", got, func() bool { return cursor() == "before:1" })
}

func TestTheRowOfAMessageSaysThatItCanBeTakenBack(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	long := fmt.Sprintf("before:%0250d", 1)
	l.say(programSession, turnStarted("t1"), person("m-1", "First"), canBeTakenBack("m-1", "before:1"),
		person("m-2", "Second"), `{"sessionUpdate":"cursor_update","cursorId":"after:2","capabilities":{"fork":{}},"_meta":{"dev.theorem.legion/deliveryId":"m-2"}}`,
		person("m-3", "Third"), canBeTakenBack("m-3", long), canBeTakenBack("nobody", "before:4"),
		`{"sessionUpdate":"user_message_chunk","messageId":"m-5","content":{"type":"text","text":"A turn of yours was interrupted."},"_meta":{"dev.theorem.legion/actingFor":"legion"}}`, canBeTakenBack("m-5", "before:5"),
		`{"sessionUpdate":"user_message_chunk","messageId":"m-6","content":{"type":"text","text":"Are you done?"},"_meta":{"dev.theorem.legion/actingFor":"agent:7d1c"}}`, canBeTakenBack("m-6", "before:6"))
	got := newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames)
	cursors := map[string]string{}
	for _, row := range got.rows {
		cursors[row.Message.Delivery] = row.Message.TakeBack
	}
	for message, want := range map[string]string{"m-1": "before:1", "m-2": "", "m-3": "", "m-5": "", "m-6": ""} {
		if cursor, shown := cursors[message]; !shown || cursor != want {
			t.Errorf("the row of %s has the cursor %q, want %q", message, cursor, want)
		}
	}
}

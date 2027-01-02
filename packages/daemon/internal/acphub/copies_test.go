package acphub_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

func copying(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	program := acp.InitializeResponse{}
	program.AgentCapabilities.SessionCapabilities.Fork = &acp.SessionForkCapabilities{}
	r.hub.Open(session, program, nil, legionacp.Sources{Kind: legionacp.SourcesNone})
	return r
}

func (r *rig) words(session, text string) {
	r.update(session, fmt.Sprintf(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}`, text))
}

func (r *rig) names(session, child string) {
	r.update(session, fmt.Sprintf(`{"sessionUpdate":"subagent_update","sessionId":%q}`, child))
}

func TestTheLinesOfACopyGoOnlyToItsOwnClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := copying(t)
		r.agent.fork = func() string {
			r.words("copy", "first words")
			return "copy"
		}
		watcher, _ := r.join("watch")
		asker := r.joinAs("", "write")
		if answer := asker.answer(asker.ask(acp.AgentMethodSessionFork, map[string]any{"sessionId": session, "cwd": "/"})); string(answer.Result) != `{"sessionId":"copy"}` {
			t.Fatalf("session/fork answered %s (%v)", answer.Result, answer.Error)
		}
		r.names("copy", "child")
		r.words("child", "a word of the copy's subagent")
		prompt := asker.ask(acp.AgentMethodSessionPrompt, map[string]any{"sessionId": "copy", "prompt": []acp.ContentBlock{acp.TextBlock("Why?")}})
		for _, want := range []string{"first words", "", "a word of the copy's subagent"} {
			if l := parsed(t, asker.next().Params); l.Update.Content.Text != want || l.Meta.Line != 0 {
				t.Fatalf("the client of the copy got %+v, want %q without a number", l, want)
			}
		}
		if answer := asker.answer(prompt); string(answer.Result) != `{"stopReason":"end_turn"}` {
			t.Fatalf("the prompt to the copy answered %s (%v)", answer.Result, answer.Error)
		}
		r.words(session, "a word for all")
		for name, c := range map[string]*client{"the client of the copy": asker, "another client": watcher} {
			if l := c.line(); l.Update.Content.Text != "a word for all" || l.Meta.Line != 1 {
				t.Errorf("%s got %+v, want the word for all as line 1", name, l)
			}
		}
		for _, hidden := range []string{"copy", "child"} {
			result := call[legionacp.SessionHistoryResult[any]](watcher, legionacp.MethodSessionHistory, map[string]any{"sessionId": hidden, "from": 1, "to": 1})
			if len(result.Updates) != 0 {
				t.Errorf("the history of %s has %v", hidden, result.Updates)
			}
		}
		asker.send(map[string]any{"method": acp.AgentMethodSessionCancel, "params": map[string]any{"sessionId": "copy"}})
		synctest.Wait()
		_ = asker.conn.Close()
		synctest.Wait()
		if want := []string{"copy is asked Why?", "stop copy", "end copy"}; !slices.Equal(r.agent.changes, want) || len(r.agent.turns) != 0 {
			t.Fatalf("the agent got %q and the stops %q, want %q", r.agent.changes, r.agent.turns, want)
		}
		r.words("copy", "late words")
		r.words("child", "late words")
		r.names("copy", "another child")
		r.words("another child", "late words")
		watcher.silent()
	})
}

func TestALineOfAnUnknownSessionWaitsUntilItsPlaceIsKnown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.words("old child", "from before")
		r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{Kind: legionacp.SourcesNone})
		watcher, _ := r.join("watch")
		r.words("child", "too early")
		watcher.silent()
		r.names(session, "child")
		r.words("child", "more")
		r.words("old child", "still")
		for _, want := range []string{"", "too early", "more", "still"} {
			if l := watcher.line(); l.Update.Content.Text != want {
				t.Fatalf("the client got %+v, want %q", l, want)
			}
		}
	})
}

func TestTheLinesOfASessionThatNobodyNamesDoNotFillTheMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := copying(t)
		watcher, _ := r.join("watch")
		for i := range 20 {
			r.words("nobody's", fmt.Sprintf("%d %s", i, strings.Repeat("x", 100<<10)))
		}
		r.words("child", "too early")
		r.names(session, "child")
		r.names(session, "nobody's")
		var got []string
		for range 13 {
			text, _, _ := strings.Cut(watcher.line().Update.Content.Text, " x")
			got = append(got, text)
		}
		if want := []string{"", "too early", "", "10", "11", "12", "13", "14", "15", "16", "17", "18", "19"}; !slices.Equal(got, want) {
			t.Fatalf("the client got %q, want the last MiB of the lines that waited, %q", got, want)
		}
		watcher.silent()
		for i := range 20 {
			r.words("another", fmt.Sprintf("%d %s", i, strings.Repeat("x", 100<<10)))
		}
		r.names(session, "another")
		if l := watcher.line(); l.Update.Content.Text != "" {
			t.Fatalf("the client got %.20q before the session was named", l.Update.Content.Text)
		}
		if text := watcher.line().Update.Content.Text; !strings.HasPrefix(text, "10 ") {
			t.Fatalf("the oldest line of the second session is %.20q, want 10: the lines of the first one have left", text)
		}
	})
}

func TestWhoMayUseACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := copying(t)
		r.agent.fork = func() string { return "copy" }
		asker, other, watcher := r.joinAs("", "write"), r.joinAs(ana, "write"), r.joinAs(ben, "watch")
		fork := map[string]any{"sessionId": session, "cwd": "/"}
		if refusal := watcher.refused(acp.AgentMethodSessionFork, fork); refusal.Code != legionacp.CodeNotAuthorized {
			t.Errorf("a client that watches got %v for session/fork", refusal)
		}
		if refusal := asker.refused(acp.AgentMethodSessionFork, map[string]any{"sessionId": session, "cwd": "/", "cursorId": "before:2"}); refusal.Code != -32602 {
			t.Errorf("session/fork at a cursor got %v, want -32602", refusal)
		}
		asker.answer(asker.ask(acp.AgentMethodSessionFork, fork))
		prompt := map[string]any{"sessionId": "copy", "prompt": []acp.ContentBlock{acp.TextBlock("Why?")}, "_meta": map[string]any{legionacp.KeyDeliveryID: "m-1"}}
		if refusal := other.refused(acp.AgentMethodSessionPrompt, prompt); refusal.Code != legionacp.CodeSessionNotFound {
			t.Errorf("another client got %v for a prompt to the copy", refusal)
		}
		other.send(map[string]any{"method": acp.AgentMethodSessionCancel, "params": map[string]any{"sessionId": "copy"}})
		for method, params := range map[string]map[string]any{
			acp.AgentMethodSessionSetConfigOption: {"configId": "mode", "value": "bypassPermissions"},
			acp.AgentMethodSessionSetMode:         {"modeId": "bypassPermissions"},
			acp.AgentMethodSessionFork:            {"cwd": "/"},
			legionacp.MethodShell:                 {"command": "touch x", "_meta": map[string]any{legionacp.KeyDeliveryID: "m-2"}},
			legionacp.MethodSteering:              prompt,
		} {
			params["sessionId"] = "copy"
			if refusal := asker.refused(method, params); refusal.Code != legionacp.CodeSessionNotFound {
				t.Errorf("%s on the copy got %v, want that only a prompt and a stop go to it", method, refusal)
			}
		}
		synctest.Wait()
		if len(r.agent.changes)+len(r.agent.commands)+len(r.agent.messages) != 0 {
			t.Fatalf("the agent got %q, %+v and %+v", r.agent.changes, r.agent.commands, r.agent.messages)
		}
	})
}

func TestACopyOfAClientThatIsGoneEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := copying(t)
		answered := make(chan struct{})
		r.agent.fork = func() string {
			<-answered
			return "copy"
		}
		asker := r.joinAs("", "write")
		asker.ask(acp.AgentMethodSessionFork, map[string]any{"sessionId": session, "cwd": "/"})
		_ = asker.conn.Close()
		synctest.Wait()
		close(answered)
		synctest.Wait()
		if want := []string{"end copy"}; !slices.Equal(r.agent.changes, want) {
			t.Fatalf("the agent got %q, want %q", r.agent.changes, want)
		}
	})
}

func TestAProgramThatCannotLimitACopyOffersNone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for offers, r := range map[bool]*rig{true: copying(t), false: opened(t)} {
			c := r.joinAs("", "write")
			hello := call[acp.InitializeResponse](c, acp.AgentMethodInitialize, map[string]any{"protocolVersion": 1})
			if got := hello.AgentCapabilities.SessionCapabilities.Fork != nil; got != offers {
				t.Errorf("initialize offers session/fork: %v, want %v", got, offers)
			}
			if !offers {
				if refusal := c.refused(acp.AgentMethodSessionFork, map[string]any{"sessionId": session, "cwd": "/"}); refusal.Code != -32601 {
					t.Errorf("session/fork got %v, want -32601", refusal)
				}
			}
		}
	})
}

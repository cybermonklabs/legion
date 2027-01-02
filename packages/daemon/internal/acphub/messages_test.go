package acphub_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
)

const ana, ben = "person:ana@example.com", "person:ben@example.com"

func (r *rig) joinAs(person, access string) *client {
	r.t.Helper()
	meta := map[string]any{legionacp.KeyAccess: access}
	if person != "" {
		meta[legionacp.KeyActingFor] = person
	}
	c := r.connect()
	call[joined](c, legionacp.MethodAttach, map[string]any{"_meta": meta})
	return c
}

func written(message, writer string) map[string]any {
	meta := map[string]any{}
	if message != "" {
		meta[legionacp.KeyDeliveryID], meta[legionacp.KeyMessageKey] = message, "key-of-"+message
	}
	if writer != "" {
		meta[legionacp.KeyActingFor] = writer
	}
	return map[string]any{"sessionId": session, "prompt": []acp.ContentBlock{acp.TextBlock("Use main.")}, "_meta": meta}
}

func TestWhoMayWriteAMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		person, access  string
		message, writer string
		code            int
		by              string
	}{
		"a person":                                         {ana, "write", "m-81", "", 0, ana},
		"a person who names himself":                       {ana, "write", "m-81", ana, 0, ana},
		"a person in the name of another":                  {ana, "write", "m-81", ben, -32602, ""},
		"a person in the name of Legion":                   {ana, "write", "m-81", legionacp.ActorLegion, -32602, ""},
		"a person who only watches":                        {ana, "watch", "m-81", "", legionacp.CodeNotAuthorized, ""},
		"without a delivery ID":                            {ana, "write", "", "", -32602, ""},
		"a connection for many, by one of them":            {"", "write", "m-81", ben, 0, ben},
		"a connection for many, by Legion":                 {"", "write", "m-81", legionacp.ActorLegion, 0, legionacp.ActorLegion},
		"a connection for many, by nobody that it can say": {"", "write", "m-81", "", 0, ""},
		"a connection for many, by an agent":               {"", "write", "m-81", "agent:x", 0, "agent:x"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, method := range []string{legionacp.MethodSteering, acp.AgentMethodSessionPrompt, legionacp.MethodShell} {
				synctest.Test(t, func(t *testing.T) {
					r := opened(t)
					r.agent.end = make(chan struct{})
					close(r.agent.end)
					c := r.joinAs(tc.person, tc.access)
					params := written(tc.message, tc.writer)
					code := tc.code
					if method == legionacp.MethodShell {
						delete(params, "prompt")
						params["command"] = "git status"
						if code == 0 && !strings.HasPrefix(tc.by, "person:") {
							code = -32602
						}
					}
					answer := c.answer(c.ask(method, params))
					if code != 0 {
						if answer.Error == nil || answer.Error.Code != code || len(r.agent.messages)+len(r.agent.commands) != 0 ||
							code == legionacp.CodeNotAuthorized && !strings.Contains(string(answer.Error.Data), `"reason":"watch_only"`) {
							t.Fatalf("%s answered %s and the error %v, with %d messages and %d commands at the agent; want the error %d", method, answer.Result, answer.Error, len(r.agent.messages), len(r.agent.commands), code)
						}
						return
					}
					want := map[string]string{legionacp.MethodSteering: `{"outcome":"injected"}`, acp.AgentMethodSessionPrompt: `{"stopReason":"cancelled"}`,
						legionacp.MethodShell: `{"output":"On branch main","exitCode":0,"ended":"exit"}`}[method]
					if string(answer.Result) != want {
						t.Fatalf("%s answered %s and the error %v, want %s", method, answer.Result, answer.Error, want)
					}
					if method == legionacp.MethodShell {
						if got := r.agent.commands; !slices.Equal(got, []acphub.Command{{ID: "m-81", Actor: tc.by, Line: "git status"}}) {
							t.Fatalf("the agent got %+v, want m-81 by %q", got, tc.by)
						}
						return
					}
					if got := r.agent.messages; len(got) != 1 || got[0].ID != "m-81" || got[0].Key != "key-of-m-81" || got[0].Actor != tc.by || len(got[0].Blocks) != 1 || got[0].Blocks[0].Text.Text != "Use main." {
						t.Fatalf("the agent got %+v, want m-81 with its key, by %q", got, tc.by)
					}
				})
			}
		})
	}
}

func TestNobodyJoinsAsLegion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		refusal := opened(t).connect().refused(legionacp.MethodAttach, joiningAs(legionacp.ActorLegion))
		if refusal.Code != -32602 {
			t.Fatalf("a join in Legion's name got the error %v, want -32602", refusal)
		}
	})
}

func TestARequestWithoutACommandRunsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		refusal := r.joinAs(ana, "write").refused(legionacp.MethodShell, written("m-81", ""))
		if refusal.Code != -32602 || len(r.agent.commands) != 0 {
			t.Fatalf("a request without a command got the error %v and ran %+v, want -32602 and nothing", refusal, r.agent.commands)
		}
	})
}

func joiningAs(person string) map[string]any {
	return map[string]any{"_meta": map[string]any{legionacp.KeyActingFor: person, legionacp.KeyAccess: "write"}}
}

func TestAPromptThatRunsLeavesTheConnectionFree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.agent.end = make(chan struct{})
		c := r.joinAs(ana, "write")
		r.hub.TurnStarted("t-1", "m-81")
		c.line()
		prompt := c.ask(acp.AgentMethodSessionPrompt, written("m-81", ""))
		synctest.Wait()
		c.answer(c.ask(legionacp.MethodSteering, written("m-82", "")))
		c.send(map[string]any{"method": acp.AgentMethodSessionCancel, "params": map[string]any{"sessionId": session, "_meta": map[string]any{legionacp.KeyTurn: "t-1"}}})
		synctest.Wait()
		if got := r.agent.stopped(); len(got) != 1 || got[0] != "t-1" {
			t.Fatalf("the stops %q came during the prompt, want t-1", got)
		}
		close(r.agent.end)
		c.answer(prompt)
	})
}

func updateOf(t *testing.T, params json.RawMessage) string {
	t.Helper()
	var sent struct {
		Update map[string]any `json:"update"`
	}
	if err := json.Unmarshal(params, &sent); err != nil {
		t.Fatal(err)
	}
	update, err := json.Marshal(sent.Update)
	if err != nil {
		t.Fatal(err)
	}
	return string(update)
}

func TestASavedMessageComesAgainWithWhatIsKnownOfIt(t *testing.T) {
	for name, tc := range map[string]struct {
		writer string
		want   string
	}{
		"with its writer": {ana, `{"_meta":{"dev.theorem.legion/at":1798609014204,"dev.theorem.legion/line":1,"n":1},"sessionId":"ses-1","update":{"_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com","dev.theorem.legion/deliveryId":"m-81","own":2},"content":{"type":"text","text":"Use main."},"messageId":"its-7","sessionUpdate":"user_message_chunk"}}`},
		"without one":     {"", `{"_meta":{"dev.theorem.legion/at":1798609014204,"dev.theorem.legion/line":1,"n":1},"sessionId":"ses-1","update":{"_meta":{"dev.theorem.legion/deliveryId":"m-81","own":2},"content":{"type":"text","text":"Use main."},"messageId":"its-7","sessionUpdate":"user_message_chunk"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				again := json.RawMessage(`{"sessionId":"ses-1","_meta":{"n":1},"update":{"sessionUpdate":"user_message_chunk","messageId":"its-7","content":{"type":"text","text":"Use main."},"_meta":{"own":2}}}`)
				r.hub.Again(again, acphub.Message{ID: "m-81", Actor: tc.writer}, time.UnixMilli(1798609014204))
				r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
				r.hub.Message(acphub.Message{ID: "m-81", Actor: tc.writer, Blocks: []acp.ContentBlock{acp.TextBlock("Use main.")}})
				c, state := r.join("watch")
				part := call[legionacp.SessionHistoryResult[json.RawMessage]](c, legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": 1, "to": 1})
				if state.Meta.Last != 1 || len(part.Updates) != 1 || string(part.Updates[0]) != tc.want {
					t.Fatalf("there are %d lines, the first %s\nwant only %s", state.Meta.Last, part.Updates, tc.want)
				}
			})
		})
	}
}

func TestALineOfTheSavedConversationKeepsTheTimeThatTheProgramGivesIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const saved = 1798609014204
		r := newRig(t)
		sent := func(kind string) json.RawMessage {
			return fmt.Appendf(nil, `{"sessionId":%q,"_meta":{%q:%d},"update":{"sessionUpdate":%q,"messageId":"its-7","content":{"type":"text","text":"Use main."}}}`,
				session, legionacp.KeyAt, saved, kind)
		}
		r.hub.Update(sent("agent_message_chunk"))
		r.hub.Again(sent("user_message_chunk"), acphub.Message{ID: "m-81", Actor: ana}, time.UnixMilli(saved).Add(-time.Minute))
		r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
		r.hub.Update(sent("agent_message_chunk"))
		c, _ := r.join("watch")
		var got []int64
		for _, each := range call[legionacp.SessionHistoryResult[line]](c, legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": 1, "to": 3}).Updates {
			got = append(got, each.Meta.At)
		}
		if want := []int64{saved, saved, time.Now().UnixMilli()}; !slices.Equal(got, want) {
			t.Fatalf("the lines have the times %d, want %d: the program's own for each line from before the session was open", got, want)
		}
	})
}

func TestTheLineOfAMessageNamesItsWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c, _ := r.join("watch")
		r.hub.Message(acphub.Message{ID: "m-81", Actor: ana, Blocks: []acp.ContentBlock{acp.TextBlock("Use main.")}})
		r.hub.Message(acphub.Message{ID: "m-80", Blocks: []acp.ContentBlock{acp.TextBlock("Use main.")}})
		r.hub.MessageState("m-81", legionacp.MessageSaved)
		r.hub.Refused(acphub.Message{ID: "m-82", Actor: ana, Blocks: []acp.ContentBlock{acp.TextBlock("/plan do this")}}, legionacp.ReasonPlanMode)
		for _, want := range []string{
			`{"_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com"},"content":{"text":"Use main.","type":"text"},"messageId":"m-81","sessionUpdate":"user_message_chunk"}`,
			`{"content":{"text":"Use main.","type":"text"},"messageId":"m-80","sessionUpdate":"user_message_chunk"}`,
			`{"messageId":"m-81","sessionUpdate":"_message_state","state":"saved"}`,
			`{"_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com"},"messageId":"m-82","prompt":[{"text":"/plan do this","type":"text"}],"reason":"plan_mode","sessionUpdate":"_message_state","state":"refused"}`,
		} {
			if got := updateOf(t, c.next().Params); got != want {
				t.Fatalf("got the update %s, want %s", got, want)
			}
		}
	})
}

func TestAStopComesDuringTheTurnOfALargeMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.agent.end = make(chan struct{})
		c := r.joinAs(ana, "write")
		large := written("m-1", "")
		large["prompt"] = []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 200_000))}
		id := c.ask(acp.AgentMethodSessionPrompt, large)
		c.send(map[string]any{"method": acp.AgentMethodSessionCancel, "params": map[string]any{"sessionId": session, "_meta": map[string]any{legionacp.KeyTurn: "t-1"}}})
		synctest.Wait()
		if got := r.agent.stopped(); !slices.Equal(got, []string{"t-1"}) {
			t.Fatalf("while a large message waits for the end of its turn, the stopped turns are %q, want t-1", got)
		}
		close(r.agent.end)
		if answer := c.answer(id); answer.Error != nil {
			t.Fatalf("the message got the error %v", answer.Error)
		}
	})
}

// TestTheRefusalWhileAdmissionIsClosedHasItsWordsOnTheWire sends a message while the agent refuses it with
// AdmissionClosed, by steering and by a prompt: the client gets the code -32003, the message and the reason
// admission_closed, by which Envoy's clients know the refusal.
func TestTheRefusalWhileAdmissionIsClosedHasItsWordsOnTheWire(t *testing.T) {
	const want = `{"error":{"code":-32003,"data":{"reason":"admission_closed"},"message":"Admission closed"},"id":2,"jsonrpc":"2.0"}`
	for _, method := range []string{legionacp.MethodSteering, acp.AgentMethodSessionPrompt} {
		t.Run(method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := opened(t)
				r.agent.refusal = acphub.AdmissionClosed()
				c := r.dial()
				lines := bufio.NewReader(c.conn)
				answerTo := func(id int) string {
					t.Helper()
					for {
						got, err := lines.ReadBytes('\n')
						if err != nil {
							t.Fatal(err)
						}
						var line map[string]any
						if err := json.Unmarshal(got, &line); err != nil {
							t.Fatalf("%s: %v", got, err)
						}
						if line["id"] == float64(id) {
							sorted, err := json.Marshal(line)
							if err != nil {
								t.Fatal(err)
							}
							return string(sorted)
						}
					}
				}
				answerTo(c.ask(legionacp.MethodAttach, joiningAs(ana)))
				if got := answerTo(c.ask(method, written("m-81", ""))); got != want {
					t.Fatalf("the hub sent\n%s\nwant\n%s", got, want)
				}
				if len(r.agent.messages) != 0 {
					t.Fatalf("the agent took %+v", r.agent.messages)
				}
			})
		})
	}
}

func TestTheLinesOfAShellCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		watcher, joined := r.join("watch")
		command := acphub.Command{ID: "m-82", Actor: ana, Line: "false"}
		r.hub.ShellStarted(command)
		r.hub.ShellEnded(command, legionacp.ShellResult{ExitCode: new(1), Ended: legionacp.ShellExit})
		r.hub.ShellEnded(acphub.Command{ID: "m-83", Line: "make"}, legionacp.ShellResult{Ended: legionacp.ShellUnknown})
		for _, want := range []string{
			`{"_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com"},"command":"false","messageId":"m-82","sessionUpdate":"_shell_started"}`,
			`{"_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com"},"command":"false","ended":"exit","exitCode":1,"messageId":"m-82","output":"","sessionUpdate":"_shell_ended"}`,
			`{"command":"make","ended":"unknown","messageId":"m-83","output":"","sessionUpdate":"_shell_ended"}`,
		} {
			if got := updateOf(t, watcher.next().Params); got != want {
				t.Errorf("the line is %s, want %s", got, want)
			}
		}
		if _, now := r.join("watch"); len(now.Meta.State) != len(joined.Meta.State) {
			t.Errorf("a join says that a command still holds: %s", now.Meta.State)
		}
	})
}

func TestWhoMayChangeASetting(t *testing.T) {
	for name, tc := range map[string]struct {
		person, access, writer string
		code                   int
	}{
		"a person":                        {ana, "write", "", 0},
		"a person in the name of another": {ana, "write", ben, -32602},
		"a person who only watches":       {ana, "watch", "", legionacp.CodeNotAuthorized},
		"a connection for many":           {"", "write", ben, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := opened(t)
				c := r.joinAs(tc.person, tc.access)
				meta := map[string]any{}
				if tc.writer != "" {
					meta[legionacp.KeyActingFor] = tc.writer
				}
				option := c.answer(c.ask(acp.AgentMethodSessionSetConfigOption, map[string]any{"sessionId": session, "configId": "model", "value": "opus", "_meta": meta}))
				mode := c.answer(c.ask(acp.AgentMethodSessionSetMode, map[string]any{"sessionId": session, "modeId": "default", "_meta": meta}))
				if tc.code != 0 {
					if option.Error == nil || option.Error.Code != tc.code || mode.Error == nil || mode.Error.Code != tc.code || len(r.agent.changes) != 0 {
						t.Fatalf("the errors are %v and %v and the changes %q, want the error %d", option.Error, mode.Error, r.agent.changes, tc.code)
					}
					return
				}
				if want := `{"configOptions":[{"currentValue":"opus","id":"model","name":"Model","options":[],"type":"select"}]}`; string(option.Result) != want || string(mode.Result) != "{}" {
					t.Fatalf("the answers are %s (%v) and %s (%v), want %s and {}", option.Result, option.Error, mode.Result, mode.Error, want)
				}
				if want := []string{"model=opus", "mode default"}; !slices.Equal(r.agent.changes, want) {
					t.Fatalf("the agent got the changes %q, want %q", r.agent.changes, want)
				}
			})
		})
	}
}

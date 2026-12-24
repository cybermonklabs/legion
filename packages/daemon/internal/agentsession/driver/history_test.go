package driver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/agentloop/requestcheck"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestRefusedHistoryIsNotSentByTheNextDriver(t *testing.T) {
	for _, tc := range []struct {
		name                                          string
		summaryRefuses, newWindowRefuses, noAlternate bool
		// repairFails leaves every method short: no route may write the summary, no shake frees enough.
		repairFails bool
		method      event.Method
		end         event.TurnCode
	}{
		{"different provider summarizes", false, false, false, false, event.MethodSoft, event.CodeDone},
		{"summary refuses, configured shake recovers", true, false, false, false, event.MethodShake, event.CodeDone},
		{"repaired window refuses and ends", true, true, false, false, event.MethodShake, event.CodeHistoryRefused},
		{"no other provider, configured shake", false, false, true, false, event.MethodShake, event.CodeDone},
		// The failed repair ends its turn history_refused: the provider refused the window, which did
		// not overflow, so ACP must not answer max_tokens.
		{"no method repairs, the refused window is not sent again", false, false, true, true, "", event.CodeHistoryRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, rigOptions{})
			models := "fake/m1, alternate/m2"
			if tc.noAlternate {
				models = "fake/m1"
			}
			r.agents["coder"] = fmt.Appendf(nil, "---\nname: coder\nmodel: [%s]\ncompaction: [soft, shake]\n---\nYou code.\n", models)
			var mu sync.Mutex
			type post struct{ provider, body string }
			var posts []post
			listen := func(provider string) string {
				s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					data, err := io.ReadAll(req.Body)
					if err != nil {
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					if err := requestcheck.AnthropicMessages(data); err != nil {
						t.Errorf("invalid serialized request to %s: %v; %s", provider, err, data)
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					body := string(data)
					mu.Lock()
					posts = append(posts, post{provider, body})
					step := len(posts)
					mu.Unlock()
					switch {
					case strings.Contains(body, "You write the summary"):
						if tc.summaryRefuses || provider != "alternate" {
							mockHistoryRefused(w)
						} else {
							mockHistoryReply(w, "saved summary", false, false)
						}
					case strings.Contains(body, "third question"):
						if tc.newWindowRefuses {
							mockHistoryRefused(w)
						} else {
							mockHistoryReply(w, "fresh answer", false, false)
						}
					case strings.Contains(body, "second question"):
						mockHistoryRefused(w)
					case step == 1:
						mockHistoryReply(w, "", false, true)
					default:
						mockHistoryReply(w, "first answer", true, false)
					}
				}))
				t.Cleanup(s.Close)
				return s.URL
			}
			token := filepath.Join(t.TempDir(), "mock-token")
			if err := os.WriteFile(token, []byte("test-key"), 0o600); err != nil {
				t.Fatal(err)
			}
			providers := map[string]agentdef.Provider{
				"fake":      {API: agentloop.AnthropicMessages, BaseURL: listen("fake"), TokenFile: token},
				"alternate": {API: agentloop.AnthropicMessages, BaseURL: listen("alternate"), TokenFile: token},
			}
			config := func(c *Config) {
				c.Deployment.Providers, c.Model = providers, nil
				if tc.repairFails {
					c.ShakeMinSavings = 1 << 30
				}
			}
			_, stop := r.start("first-driver", config)
			sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash", "history"}, Workspace: r.ws})
			r.send(sid, "first", "first question")
			r.await(sid, "first turn to end", turnEnded(1))
			r.send(sid, "second", "second question")
			end := decode[event.TurnEnded](t, r.await(sid, "history refusal to end the turn", turnEnded(2)))
			if end.Code != event.CodeHistoryRefused {
				t.Fatalf("turn 2 ended %q, want history_refused", end.Code)
			}
			stop()
			before := r.events(sid)
			var refusedSeq int64
			for _, ev := range before {
				if ev.Kind == event.KindModelReply {
					reply := decode[event.ModelReply](t, ev)
					if reply.Turn == 2 && reply.Fault != nil && reply.Fault.HistoryRefusal == event.HistoryRefusedPlain {
						refusedSeq = ev.Seq
					}
				}
			}
			if refusedSeq == 0 {
				t.Fatal("no durable plain refusal before driver restart")
			}
			_, stopNext := r.start("second-driver", config)
			r.send(sid, "third", "third question")
			end = decode[event.TurnEnded](t, r.await(sid, "turn after recovery to end", turnEnded(3)))
			if end.Code != tc.end {
				t.Fatalf("turn 3 ended %q, want %q", end.Code, tc.end)
			}
			var fourth event.TurnEnded
			if tc.repairFails {
				// The repair failed once: the next turn neither repairs again nor sends the refused window.
				r.send(sid, "fourth", "fourth question")
				fourth = decode[event.TurnEnded](t, r.await(sid, "turn after the failed repair to end", turnEnded(4)))
			}
			stopNext()
			var checkpoint *event.Checkpoint
			failures := 0
			var stops []event.TurnCode
			for _, ev := range r.events(sid) {
				switch ev.Kind {
				case event.KindCheckpoint:
					cp := decode[event.Checkpoint](t, ev)
					if cp.HistoryRefusalSeq == refusedSeq {
						if checkpoint != nil {
							t.Fatal("wrote more than one recovery checkpoint")
						}
						checkpoint = &cp
					}
				case event.KindCompactionFailed:
					if decode[event.CompactionFailed](t, ev).HistoryRefusalSeq == refusedSeq {
						failures++
					}
				case event.KindCancelApplied:
					stops = append(stops, decode[event.CancelApplied](t, ev).Code)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(posts) < 4 {
				t.Fatalf("made %d HTTP calls, want at least 4 (two initial, two for the refusal)", len(posts))
			}
			if !strings.Contains(posts[2].body, "bad-signature") || strings.Contains(posts[3].body, "bad-signature") ||
				!strings.Contains(posts[3].body, "first answer") {
				t.Fatal("the same-turn retry did not remove only opaque history")
			}
			for i, p := range posts[4:] {
				if p.provider == "fake" && !strings.Contains(p.body, event.HistoryRecoveryNotice) {
					t.Fatalf("HTTP call %d sent the refused window to the provider that refused it again", i+5)
				}
			}
			if tc.repairFails {
				if checkpoint != nil || failures != 1 {
					t.Fatalf("checkpoint = %+v, %d failed repairs; want no recovery checkpoint and one failed repair", checkpoint, failures)
				}
				if len(stops) != 1 || stops[0] != event.CodeHistoryRefused {
					t.Fatalf("the failed repair stopped its turn with cancel_applied codes %q; want one, history_refused", stops)
				}
				if fourth.Code != event.CodeHistoryRefused {
					t.Fatalf("turn 4 ended %q, want history_refused", fourth.Code)
				}
				if len(posts) != 4 {
					t.Fatalf("made %d HTTP calls, want 4 (two initial, two for the refusal, none after the failed repair)", len(posts))
				}
				return
			}
			if failures != 0 || checkpoint == nil || checkpoint.Method != tc.method || len(checkpoint.WindowItems) == 0 ||
				len(checkpoint.WindowItems[0].Content) == 0 || checkpoint.WindowItems[0].Content[0].Text != event.HistoryRecoveryNotice {
				t.Fatalf("checkpoint = %+v, %d failed repairs; want one marked %q recovery checkpoint", checkpoint, failures, tc.method)
			}
			want := 6
			if tc.noAlternate {
				want = 5
			}
			if len(posts) != want {
				t.Fatalf("made %d HTTP calls, want %d (two initial, two for the refusal, and a bounded recovery)", len(posts), want)
			}
			if !tc.noAlternate && (posts[4].provider != "alternate" || !strings.Contains(posts[4].body, "You write the summary")) {
				t.Fatal("the summary went to the provider that refused the history")
			}
			if got := posts[len(posts)-1].body; !strings.Contains(got, event.HistoryRecoveryNotice) || strings.Contains(got, "bad-signature") {
				t.Fatal("the first call after restart did not use the marked repaired window")
			}
		})
	}
}

func mockHistoryRefused(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"messages[0]: provider refused the input"}}`)
}

func mockHistoryReply(w http.ResponseWriter, answer string, signed, tool bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(kind, body string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, body) }
	emit("message_start", `{"type":"message_start","message":{"id":"msg_mock","type":"message","role":"assistant","model":"mock","content":[],"usage":{"input_tokens":12,"output_tokens":1}}}`)
	index := 0
	if signed {
		emit("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`)
		emit("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"old thought"}}`)
		emit("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"bad-signature"}}`)
		emit("content_block_stop", `{"type":"content_block_stop","index":0}`)
		index++
	}
	stop := "end_turn"
	if tool {
		emit("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_one","name":"bash","input":{}}}`)
		emit("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"printf '%08000d' 0\"}"}}`)
		stop = "tool_use"
	} else {
		b, _ := json.Marshal(answer)
		emit("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"text","text":""}}`, index))
		emit("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"text_delta","text":%s}}`, index, b))
	}
	emit("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, index))
	emit("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":2}}`, stop))
	emit("message_stop", `{"type":"message_stop"}`)
}

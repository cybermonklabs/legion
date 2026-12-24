package reqctx

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/agentloop/requestcheck"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

func FuzzWindowBuildsValidRequests(f *testing.F) {
	f.Add([]byte{0, 0})
	f.Add([]byte{1, 2, 3, 5, 1, 4, 6, 7, 2, 0, 8, 9, 12})
	f.Add([]byte{2, 1, 11, 7, 1, 4, 1, 3, 6, 16, 21, 5, 2, 4})
	f.Add([]byte{0, 1, 43, 65, 2, 1, 3, 6})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			err = requestcheck.AnthropicMessages(body)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			err = requestcheck.OpenAIResponses(body)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			err = requestcheck.OpenAIChatCompletions(body)
		default:
			http.Error(w, r.URL.Path, 404)
			return
		}
		if err != nil {
			http.Error(w, fmt.Sprintf("%v; POST %s: %s", err, r.URL.Path, body), 400)
			return
		}
		// 422 is the success signal for this request test: the wire request was inspected,
		// without requiring an unrelated provider response or the SDK's streaming parser.
		w.WriteHeader(422)
	}))
	f.Cleanup(provider.Close)
	kinds := [...]agentloop.Kind{agentloop.AnthropicMessages, agentloop.OpenAIResponses, agentloop.OpenAIChat}
	f.Fuzz(func(t *testing.T, seed []byte) {
		if len(seed) == 0 {
			return
		}
		s := &script{t: t}
		s.input("start")
		var w Window
		w.Append(s.events[0])
		kind := kinds[int(seed[0])%len(kinds)]
		h := WindowHead(head(), tools)
		dest := Target{API: kind, Model: model, ReplayScope: "a"}
		appendEvent := func() { w.Append(s.events[len(s.events)-1]) }
		for i, b := range seed[1:min(len(seed), 32)] {
			if b&64 != 0 {
				kind = kinds[i%len(kinds)]
				dest.API, dest.Model = kind, fmt.Sprintf("model-%d", i%3)
			}
			id := fmt.Sprintf("shared-%d", b%3)
			if b&1 == 1 {
				id += strings.Repeat("#ä", int(b)+1)
			}
			switch b % 9 {
			case 0:
				s.input("interrupt")
			case 1, 2, 3:
				items := []event.Item{event.Text(event.RoleAssistant, " \t")}
				finish := "stop"
				if b%9 == 3 {
					finish = string(event.CodeOutputLimit)
				} else {
					if kind == agentloop.AnthropicMessages {
						items = append(items, event.Item{Type: modelcall.ItemAnthropicThinking, EncryptedContent: "signature"})
					} else if kind == agentloop.OpenAIResponses {
						items = append(items, event.Item{Type: event.ItemReasoning, ID: fmt.Sprintf("rs_%d", i), EncryptedContent: "ciphertext"})
					}
					c := call(id, "functions."+strings.Repeat("b", int(b)), nil)
					items = append(items, c)
					if b&4 != 0 {
						items = append(items, modelcall.ResultItem(id, event.StatusError, event.TextResult("inline refusal", true)))
					}
				}
				scope := dest.ReplayScope
				if b&8 != 0 {
					scope = "other-account"
				}
				s.add(event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: i + 1, Step: 1, API: string(kind), Model: dest.Model,
					ReplayScope: scope, ReplayHead: h.Digest, RequestSeq: s.built, Items: items, Finish: finish})
			case 4, 5:
				s.result(id, "result")
			case 6:
				s.add(event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: i + 1})
			case 7:
				// A new context can carry portable pairs but no provider authority. Shaking
				// and forking both open their window from checkpoint items.
				cover := s.events[len(s.events)-1].Seq
				items, err := Shake(w, cover, ShakeOptions{})
				if err != nil {
					t.Fatal(err)
				}
				h = WindowHead(Head{Role: fmt.Sprint(i)}, tools)
				method := event.MethodShake
				if b&32 != 0 {
					// A fork opens a different log, including a fresh event sequence,
					// with the parent window's already paired portable items.
					s.events, s.built, cover = nil, 0, 0
					method = event.MethodOpen
					w = Window{}
				}
				s.add(event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: method, CoversToSeq: cover,
					WindowItems: items, WindowHead: &h})
				if err := w.Rebase(s.events[len(s.events)-1]); err != nil {
					t.Fatal(err)
				}
				continue
			case 8:
				s.failedReply(model)
			}
			appendEvent()
			if b&16 != 0 {
				if _, err := w.Build(h, dest); err != nil {
					t.Fatal(err)
				}
				s.built = s.events[len(s.events)-1].Seq
			}
		}
		s.input("next")
		appendEvent()
		for _, kind := range kinds {
			dest.API = kind
			req, err := w.Build(h, dest)
			if err != nil {
				t.Fatal(err)
			}
			res, err := agentloop.Call(t.Context(), agentloop.CallRequest{
				Model: agentloop.Model{ID: dest.Model, Endpoint: agentloop.Endpoint{Kind: kind, BaseURL: provider.URL,
					Token: func(context.Context) (string, error) { return "test", nil }}},
				System: req.System, Prefix: req.Prefix, History: req.History, Input: req.Input, Tools: req.Tools, OutputTokens: 128, Time: 5 * time.Second,
			})
			if err != nil || res.Status != 422 {
				t.Fatalf("%s: SDK/validator refused built request: status %d, %v, %s\n%s", kind, res.Status, err, res.Detail,
					render(append(append([]agentloop.Message{}, req.History...), req.Input...)))
			}
		}
	})
}

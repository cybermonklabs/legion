package reqctx

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/agentloop/requestcheck"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Bazel runs the test binary directly, without the cache path that go test supplies.
func TestMain(m *testing.M) {
	flag.Parse()
	if dir := os.Getenv("TEST_TMPDIR"); dir != "" && flag.Lookup("test.fuzz").Value.String() != "" &&
		flag.Lookup("test.fuzzcachedir").Value.String() == "" {
		if err := flag.Set("test.fuzzcachedir", filepath.Join(dir, "wire-fuzzcache")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(testwait.Run(m))
}

func FuzzWindowBuildsValidRequests(f *testing.F) {
	f.Add([]byte{0, 0})
	f.Add([]byte{1, 2, 3, 5, 1, 4, 6, 7, 2, 0, 8, 9, 12})
	f.Add([]byte{2, 1, 11, 7, 1, 4, 1, 3, 6, 16, 21, 5, 2, 4})
	f.Add([]byte{0, 1, 43, 65, 2, 1, 3, 6})
	f.Add([]byte{1, 10})                                 // A Responses reasoning item from a different account.
	f.Add([]byte{1, 2, 128, 10, 129, 130, 4, 132})       // Opaque refusal, an image result, notes, plain refusal.
	f.Add([]byte{0, 1, 4})                               // A successful tool with no output.
	f.Add([]byte{1, 38, 129, 6, 130, 128, 1, 132, 7, 2}) // Parallel calls, an image result, and recovery.
	provider := httptest.NewServer(http.HandlerFunc(checkFuzzRequest))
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
		h := WindowHead(head(), tools)
		dest := Target{API: kinds[int(seed[0])%len(kinds)], Model: model, ReplayScope: "a"}
		appendEvent := func() { w.Append(s.events[len(s.events)-1]) }
		var pending []string
		// This oracle is derived from the generated events, not from the builder's replay decisions.
		opaqueThrough := map[Target]int64{}
		plainFault := map[Target]int64{}
		for i, b := range seed[1:min(len(seed), 32)] {
			if b&64 != 0 {
				dest.API, dest.Model = kinds[i%len(kinds)], fmt.Sprintf("model-%d", i%3)
			}
			id := fmt.Sprintf("shared-%d", b%3)
			if b&1 == 1 {
				id += strings.Repeat("#ä", int(b)+1)
			}
			switch {
			case b >= 128 && b%4 == 0:
				seq := s.events[len(s.events)-1].Seq
				kind := event.HistoryRefusedOpaque
				if b&4 != 0 {
					kind = event.HistoryRefusedPlain
					plainFault[dest] = seq + 1
				} else {
					opaqueThrough[dest] = seq
				}
				s.add(event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: i + 1, Step: 1, API: string(dest.API), Model: dest.Model,
					ReplayScope: dest.ReplayScope, RequestSeq: seq, Fault: &event.Fault{Status: 400, HistoryRefusal: kind}})
			case b >= 128 && b%4 == 1:
				id, pending = fuzzResultID(id, pending, b)
				s.add(event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: id, Status: event.StatusOK,
					Result: event.CallToolResult{Content: []event.Content{{Type: "image", MimeType: "image/png", Data: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+X2ioAAAAASUVORK5CYII="}}}})
			case b >= 128 && b%4 == 2:
				s.notes("some notes")
			default:
				switch b % 9 {
				case 0:
					s.input("interrupt")
				case 1, 2, 3:
					source := dest
					if b&8 != 0 {
						source.ReplayScope = "other-account"
					}
					seq := int64(len(s.events) + 1)
					token := fuzzAuthority(source, h.Digest) + strconv.FormatInt(seq, 10)
					items := []event.Item{event.Text(event.RoleAssistant, " \t")}
					finish := "stop"
					pending = pending[:0]
					if b%9 == 3 {
						finish = string(event.CodeOutputLimit)
					} else {
						switch dest.API {
						case agentloop.AnthropicMessages:
							items = append(items, event.Item{Type: modelcall.ItemAnthropicThinking, EncryptedContent: token,
								Content: event.Parts{{Type: "reasoning_text", Text: "thinking"}}})
						case agentloop.OpenAIResponses:
							items = append(items, event.Item{Type: event.ItemReasoning, ID: fmt.Sprintf("rs_%d", i), EncryptedContent: token})
						}
						for j := range 1 + int(b>>4)%3 {
							callID := id
							if j > 0 {
								callID += fmt.Sprint(j)
							}
							items = append(items, call(callID, "functions."+strings.Repeat("b", int(b)), nil))
							pending = append(pending, callID)
						}
						if b&4 != 0 {
							items = append(items, modelcall.ResultItem(id, event.StatusError, event.TextResult("inline refusal", true)))
							pending = pending[1:]
						}
					}
					s.add(event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: i + 1, Step: 1, API: string(source.API), Model: source.Model,
						ReplayScope: source.ReplayScope, ReplayHead: h.Digest, RequestSeq: s.built, Items: items, Finish: finish})
				case 4, 5:
					id, pending = fuzzResultID(id, pending, b)
					output := "result"
					if b&1 == 0 {
						output = ""
					}
					s.result(id, output)
				case 6:
					s.add(event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: i + 1})
				case 7:
					cover := s.events[len(s.events)-1].Seq
					items, err := Shake(w, cover, ShakeOptions{})
					if err != nil {
						t.Fatal(err)
					}
					h = WindowHead(Head{Role: fmt.Sprint(i)}, tools)
					method := event.MethodShake
					clear(plainFault)
					pending = pending[:0]
					if b&32 != 0 {
						// A fork has a fresh log and carries only the portable checkpoint items.
						s.events, s.built, cover = nil, 0, 0
						method = event.MethodOpen
						w = Window{}
						clear(opaqueThrough)
					}
					s.add(event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: method, CoversToSeq: cover,
						WindowItems: items, WindowHead: &h})
					if err := w.Rebase(s.events[len(s.events)-1]); err != nil {
						t.Fatal(err)
					}
					continue
				case 8:
					s.failedReply(dest.Model)
				}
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
			if got := w.RefusedHistory(dest); got.Seq != plainFault[dest] {
				t.Fatalf("%s: plain refusal = %d, want %d", kind, got.Seq, plainFault[dest])
			}
			req, err := w.Build(h, dest)
			if err != nil {
				t.Fatal(err)
			}
			res, err := agentloop.Call(t.Context(), agentloop.CallRequest{
				Model: agentloop.Model{ID: dest.Model, Endpoint: agentloop.Endpoint{Kind: kind, BaseURL: provider.URL,
					Query: url.Values{"scope": {fuzzAuthority(dest, h.Digest)}, "opaque_through": {strconv.FormatInt(opaqueThrough[dest], 10)}},
					Token: func(context.Context) (string, error) { return "test", nil }}},
				System: req.System, Prefix: req.Prefix, History: req.History, Input: req.Input, Tools: req.Tools, OutputTokens: 128, Time: 5 * time.Second,
			})
			if err != nil || res.Status != http.StatusUnprocessableEntity {
				t.Fatalf("%s: SDK/validator refused built request: status %d, %v, %s\n%s", kind, res.Status, err, res.Detail,
					render(append(append([]agentloop.Message{}, req.History...), req.Input...)))
			}
		}
	})
}

func fuzzResultID(fallback string, pending []string, b byte) (string, []string) {
	if len(pending) == 0 || b&8 != 0 {
		return fallback, pending
	}
	at := int(b) % len(pending)
	id := pending[at]
	return id, append(pending[:at], pending[at+1:]...)
}

func fuzzAuthority(target Target, head string) string {
	if target.API == agentloop.AnthropicMessages || target.API == agentloop.AzureAnthropic {
		return "anthropic|" + head + "|"
	}
	return target.ReplayScope + "|" + target.Model + "|" + string(target.API) + "|" + head + "|"
}

func checkFuzzRequest(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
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
		http.Error(w, r.URL.Path, http.StatusNotFound)
		return
	}
	if err == nil {
		q := r.URL.Query()
		limit, parseErr := strconv.ParseInt(q.Get("opaque_through"), 10, 64)
		var shape any
		if err = json.Unmarshal(body, &shape); err == nil {
			if parseErr != nil || q.Get("scope") == "" {
				err = fmt.Errorf("missing mock provider's replay scope")
			} else {
				err = checkFuzzAuthority(shape, q.Get("scope"), limit)
			}
		}
	}
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":  "error",
			"error": map[string]string{"type": "invalid_request_error", "message": fmt.Sprintf("%v; POST %s: %s", err, r.URL.Path, body)},
		})
		return
	}
	// A distinct terminal status proves the provider inspected this request.
	w.WriteHeader(http.StatusUnprocessableEntity)
}

func checkFuzzAuthority(v any, authority string, rejectedThrough int64) error {
	switch x := v.(type) {
	case map[string]any:
		for k, p := range x {
			if k == "signature" || k == "encrypted_content" {
				token, _ := p.(string)
				suffix, ok := strings.CutPrefix(token, authority)
				seq, err := strconv.ParseInt(suffix, 10, 64)
				if !ok || err != nil || seq <= rejectedThrough {
					return fmt.Errorf("provider refused opaque history outside the request's scope or after revocation")
				}
			} else if err := checkFuzzAuthority(p, authority, rejectedThrough); err != nil {
				return err
			}
		}
	case []any:
		for _, p := range x {
			if err := checkFuzzAuthority(p, authority, rejectedThrough); err != nil {
				return err
			}
		}
	}
	return nil
}
